package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// SetControls 仅供受信配置加载。首次绑定维护者，后续仅本人可用当前版本替换。
func (s *Store) SetControls(ctx context.Context, by domain.Principal, expected int64, grants []domain.ControlGrant) error {
	s.sourceGate.Lock()
	defer s.sourceGate.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error { return replaceControls(tx, by, expected, grants) })
}
func replaceControls(tx *sql.Tx, by domain.Principal, expected int64, grants []domain.ControlGrant) error {
	if !by.Human() || expected < 0 {
		return protocol.ErrDenied
	}
	for _, g := range grants {
		if !g.Valid() {
			return protocol.ErrDenied
		}
	}
	raw, err := json.Marshal(grants)
	if err != nil {
		return err
	}

	var owner string
	var rev int64
	err = tx.QueryRow("SELECT owner,revision FROM control_rules ORDER BY revision DESC LIMIT 1").Scan(&owner, &rev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if rev != expected || rev > 0 && owner != by.ID {
		return protocol.ErrDenied
	}
	for _, g := range grants {
		var active bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tickets WHERE id=? AND phase NOT IN ('closed','stopped'))", g.Ticket).Scan(&active); err != nil {
			return err
		}
		if !active {
			return protocol.ErrDenied
		}
	}
	_, err = tx.Exec("INSERT INTO control_rules(owner,grants) VALUES(?,?)", by.ID, string(raw))
	return err
}

type ControlDecision struct {
	State, Reason       string
	PolicyRev, GrantRev int64
}

func controlFingerprint(c domain.Control) []byte {
	// 直接入口由服务端读取当前修订，重查时不把新的修订当作用户改写请求。
	if c.Direct && c.Source == "ctl" {
		c.PolicyRev = 0
		c.GrantRev = 0
	}
	return rawControlFingerprint(c)
}

func rawControlFingerprint(c domain.Control) []byte {
	data, _ := json.Marshal(c)
	fp := sha256.Sum256(data)
	return fp[:]
}

// 仅在内部按完整原请求查证。返回的历史决定不能作为执行许可。
func controlReceipt(ctx context.Context, db rowReader, c domain.Control) (ControlDecision, error) {
	var fp []byte
	var d ControlDecision
	err := db.QueryRowContext(ctx, `SELECT fingerprint,decision,reason,policy_rev,grant_rev FROM control_events WHERE source=? AND event_id=?`, c.Source, c.EventID).Scan(&fp, &d.State, &d.Reason, &d.PolicyRev, &d.GrantRev)
	if err == nil && !bytes.Equal(fp, controlFingerprint(c)) {
		// 029 以前的直接请求指纹还包含当时的服务端修订。
		c.PolicyRev, c.GrantRev = d.PolicyRev, d.GrantRev
		if !c.Direct || c.Source != "ctl" || !bytes.Equal(fp, rawControlFingerprint(c)) {
			return ControlDecision{}, protocol.ErrConflict
		}
	}
	return d, err
}

func (s *Store) ControlReceipt(ctx context.Context, c domain.Control) (ControlDecision, error) {
	if s.snapshotID != "" {
		return ControlDecision{}, ErrRestoring
	}
	return controlReceipt(ctx, s.reader, c)
}

func evaluateControl(ctx context.Context, db rowReader, c domain.Control) (ControlDecision, error) {
	scope := domain.ControlScope{Ticket: c.Ticket}
	var err error
	scope.PolicyRev, scope.Policy, err = currentPolicy(ctx, db)
	if err != nil {
		return ControlDecision{}, err
	}
	var raw string
	err = db.QueryRowContext(ctx, "SELECT owner,revision,grants FROM control_rules ORDER BY revision DESC LIMIT 1").Scan(&scope.Owner, &scope.GrantRev, &raw)
	if err == nil {
		err = json.Unmarshal([]byte(raw), &scope.Grants)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ControlDecision{}, err
	}
	// 正常结单仍可能有尚未实收的成果；有效原授权可被永久撤回。
	// 此例外只适用于 stop，不能借结单执行暂停、恢复或取消。
	err = db.QueryRowContext(ctx, `SELECT m.source,m.repository,r.thread,m.scope,m.requester,m.strength,t.pause_id,t.paused_by,
 m.status IN ('valid','stop_pending') AND t.phase<>'stopped' AND (t.phase<>'closed' OR ?='stop'),
 EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=t.id AND call_id=?)
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 JOIN triggers r ON r.id=d.trigger_id WHERE t.id=?`, c.Action, c.CallID, c.Ticket).Scan(&scope.Source, &scope.Repository, &scope.Thread, &scope.Scope, &scope.Requester, &scope.Strength, &scope.PauseID, &scope.PausedBy, &scope.Active, &scope.CallOwned)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ControlDecision{}, err
	}
	ok, reason := domain.EvaluateControl(c, scope)
	d := ControlDecision{"denied", reason, scope.PolicyRev, scope.GrantRev}
	if ok {
		d.State = "authorized"
	}
	return d, nil
}

// 决定与动作必须在同一写事务提交。冲突返回独立结果，以便提交隔离记录。
func decideControl(ctx context.Context, tx *sql.Tx, c domain.Control, apply func(*sql.Tx) (string, error)) (ControlDecision, error) {
	if !c.KeyValid() {
		return ControlDecision{}, protocol.ErrDenied
	}
	d, err := controlReceipt(ctx, tx, c)
	if errors.Is(err, protocol.ErrConflict) {
		_, err = tx.Exec("INSERT OR IGNORE INTO control_conflicts VALUES(?,?,?)", c.Source, c.EventID, controlFingerprint(c))
		return ControlDecision{State: "conflict", Reason: "id_conflict"}, err
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return d, err
	}
	d, err = evaluateControl(ctx, tx, c)
	if err != nil {
		return ControlDecision{}, err
	}
	if d.State == "authorized" {
		d.State, err = apply(tx)
		if err != nil {
			return ControlDecision{}, err
		}
	}
	_, err = tx.Exec("INSERT INTO control_events VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", c.Source, c.EventID, c.Actor.ID, c.Ticket, c.Action, c.CallID, c.PauseID, controlFingerprint(c), d.PolicyRev, d.GrantRev, d.State, d.Reason)
	return d, err
}
