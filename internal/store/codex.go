package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"

	"sovra/internal/domain"
	"sovra/internal/provider"
)

func loadCodex(ctx context.Context, db rowReader, key provider.CodexKey) (provider.CodexCheckpoint, string, error) {
	var data string
	err := db.QueryRowContext(ctx, "SELECT checkpoint FROM provider_codex_sessions WHERE work_id=? AND role=? AND binding_revision=?",
		key.WorkID, key.Role, key.BindingRevision).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return provider.CodexCheckpoint{Key: key}, "", nil
	}
	if err != nil {
		return provider.CodexCheckpoint{}, "", err
	}
	var state provider.CodexCheckpoint
	if json.Unmarshal([]byte(data), &state) != nil || state.Validate() != nil || state.Key != key {
		return provider.CodexCheckpoint{}, "", provider.ErrUsageIdentity
	}
	return state, data, nil
}

// LoadCodex 只读历史，不证明当前工作、费用或出口仍获准。
func (s *Store) LoadCodex(ctx context.Context, key provider.CodexKey) (provider.CodexCheckpoint, error) {
	if err := key.Validate(); err != nil {
		return provider.CodexCheckpoint{}, err
	}
	state, _, err := loadCodex(ctx, s.reader, key)
	return state, err
}

func normalizeCodex(s provider.CodexCheckpoint) provider.CodexCheckpoint {
	s = s.Clone()
	if len(s.Turns) == 0 {
		s.Turns = nil
	}
	if len(s.Inputs) == 0 {
		s.Inputs = nil
	}
	if len(s.Approvals) == 0 {
		s.Approvals = nil
	}
	if len(s.Interrupts) == 0 {
		s.Interrupts = nil
	}
	if len(s.Tokens) == 0 {
		s.Tokens = nil
	}
	return s
}

func codexMonotonic(old, next provider.CodexCheckpoint) error {
	if old.ThreadID != "" && old.ThreadID != next.ThreadID || old.Blocked != "" && old.Blocked != next.Blocked {
		return provider.ErrCodexMismatch
	}
	for _, previous := range old.Inputs {
		i := slices.IndexFunc(next.Inputs, func(r provider.CodexInputReceipt) bool { return r.Target.RequestID == previous.Target.RequestID })
		if i < 0 {
			return provider.ErrCodexMismatch
		}
		r := next.Inputs[i]
		if r.Target != previous.Target || r.Attempt < previous.Attempt || r.Attempt > previous.Attempt+1 ||
			previous.Delivery == "unknown" && r.Attempt != previous.Attempt || previous.Delivery == "accepted" &&
			(r.Delivery != "accepted" || r.Attempt != previous.Attempt || r.Method != previous.Method || r.RPCID != previous.RPCID ||
				r.TurnID != previous.TurnID || r.ExpectedTurnID != previous.ExpectedTurnID) {
			return provider.ErrCodexMismatch
		}
	}
	for _, previous := range old.Turns {
		i := slices.IndexFunc(next.Turns, func(t provider.CodexTurn) bool { return t.ID == previous.ID })
		if i < 0 || previous.Status != "inProgress" && next.Turns[i].Status != previous.Status {
			return provider.ErrCodexMismatch
		}
	}
	for _, previous := range old.Approvals {
		i := slices.IndexFunc(next.Approvals, func(a provider.CodexApproval) bool { return a.RPCID == previous.RPCID })
		if i < 0 || next.Approvals[i].Digest != previous.Digest || next.Approvals[i].Method != previous.Method ||
			next.Approvals[i].ThreadID != previous.ThreadID || next.Approvals[i].TurnID != previous.TurnID || next.Approvals[i].ItemID != previous.ItemID {
			return provider.ErrCodexMismatch
		}
	}
	return nil
}

func (s *Store) codexCurrent(ctx context.Context, tx *sql.Tx, key provider.CodexKey) error {
	var triggerID int64
	if err := tx.QueryRowContext(ctx, "SELECT trigger_id FROM provider_bindings WHERE work_id=? AND role=? AND revision=?",
		key.WorkID, key.Role, key.BindingRevision).Scan(&triggerID); err != nil {
		return err
	}
	w, denied, err := s.work(ctx, tx, WorkRef{TriggerID: triggerID})
	if err != nil {
		return err
	}
	if denied || w.ID != key.WorkID {
		return provider.ErrCodexDenied
	}
	if w.TicketID == 0 {
		_, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		e, err := loadEvent(ctx, tx, triggerID)
		if err != nil {
			return err
		}
		admission, err := gate(ctx, tx, p, e)
		if err != nil {
			return err
		}
		if admission.Route != domain.Assess {
			return provider.ErrCodexDenied
		}
	}
	b, _, err := loadBinding(ctx, tx, key.WorkID, key.Role)
	if err != nil {
		return err
	}
	frozen, err := usageFrozen(ctx, tx, key.WorkID, key.Role, key.BindingRevision)
	if err != nil {
		return err
	}
	if b.Binding.Revision != key.BindingRevision || b.Binding.State != "bound" || frozen {
		return provider.ErrCodexDenied
	}
	return nil
}

// SaveCodex 是协议事实的持久化入口，不进行模型交付。参数来自受信适配器，
// 原 UsageRequest 和每个输入仍从账本重读；没有重复建单、第二套配置或费用账。
// 序列化及正文指纹在事务外，事务只读有界摘要并提交条件更新和追加历史。
func (s *Store) SaveCodex(ctx context.Context, request provider.UsageRequest, next provider.CodexCheckpoint, action string) (provider.CodexCheckpoint, error) {
	if request.Validate() != nil || request.Target.Client != "codex" || next.Key != provider.CodexKeyFor(request) {
		return provider.CodexCheckpoint{}, provider.ErrUsageIdentity
	}
	if err := next.Validate(); err != nil {
		return provider.CodexCheckpoint{}, err
	}
	if !slices.Contains([]string{"initialize", "thread_start", "thread_resume", "input", "history", "interrupt", "approval_reply", "event", "blocked", "recheck"}, action) || next.Revision == math.MaxInt64 {
		return provider.CodexCheckpoint{}, provider.ErrCodexProtocol
	}
	next = normalizeCodex(next)
	priorJSON, err := json.Marshal(next)
	if err != nil {
		return provider.CodexCheckpoint{}, err
	}
	committed := next.Clone()
	committed.Revision++
	data, err := json.Marshal(committed)
	if err != nil {
		return provider.CodexCheckpoint{}, err
	}
	var result provider.CodexCheckpoint
	err = s.write(ctx, func(tx *sql.Tx) error {
		r, err := loadUsageRequest(ctx, tx, request.Target.RequestID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(r, request) {
			return provider.ErrUsageIdentity
		}
		old, oldData, err := loadCodex(ctx, tx, next.Key)
		if err != nil {
			return err
		}
		if old.Revision != next.Revision {
			return provider.ErrCodexStale
		}
		if err = codexMonotonic(old, next); err != nil {
			return err
		}
		for _, input := range next.Inputs {
			known, err := loadUsageRequest(ctx, tx, input.Target.RequestID)
			if err != nil {
				return err
			}
			if known.Target != input.Target || provider.CodexKeyFor(known) != next.Key {
				return provider.ErrUsageIdentity
			}
		}
		// 停止或冻结后可补记原协议事实，不能继续发控制/输入。恢复库则所有普通
		// 写入（含重复及事件）仍被 write 拒绝；本层不提升快照为活动 Engine。
		if (action == "event" || action == "blocked") && len(next.Inputs) != len(old.Inputs) {
			return provider.ErrCodexProtocol
		}
		if action != "event" && action != "blocked" || old.Revision == 0 {
			if err = s.codexCurrent(ctx, tx, next.Key); err != nil {
				return err
			}
		}
		if oldData == string(priorJSON) {
			result = old
			return nil
		}
		key := next.Key
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_codex_sessions(work_id,role,binding_revision,revision,checkpoint) VALUES(?,?,?,?,?)
 ON CONFLICT(work_id,role,binding_revision) DO UPDATE SET revision=excluded.revision,checkpoint=excluded.checkpoint`,
			key.WorkID, key.Role, key.BindingRevision, committed.Revision, string(data))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_codex_checks(work_id,role,binding_revision,revision,request_id,action,checkpoint) VALUES(?,?,?,?,?,?,?)`,
			key.WorkID, key.Role, key.BindingRevision, committed.Revision, request.Target.RequestID, action, string(data))
		result = committed
		return err
	})
	if err != nil {
		return provider.CodexCheckpoint{}, err
	}
	return result, nil
}

type CodexEntry struct {
	ID         int64                    `json:"id"`
	RequestID  string                   `json:"request_id"`
	Action     string                   `json:"action"`
	Checkpoint provider.CodexCheckpoint `json:"checkpoint"`
}

// CodexHistory 释放一页读快照后返回，只提供历史事实。
func (s *Store) CodexHistory(ctx context.Context, key provider.CodexKey, after int64, limit int) ([]CodexEntry, error) {
	if key.Validate() != nil || after < 0 || limit < 1 || limit > 100 {
		return nil, provider.ErrCodexProtocol
	}
	rows, err := s.reader.QueryContext(ctx, "SELECT id,request_id,action,checkpoint FROM provider_codex_checks WHERE work_id=? AND role=? AND binding_revision=? AND id>? ORDER BY id LIMIT ?",
		key.WorkID, key.Role, key.BindingRevision, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []CodexEntry{}
	for rows.Next() {
		var entry CodexEntry
		var data string
		if err = rows.Scan(&entry.ID, &entry.RequestID, &entry.Action, &data); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(data), &entry.Checkpoint) != nil || entry.Checkpoint.Validate() != nil || entry.Checkpoint.Key != key {
			return nil, provider.ErrCodexProtocol
		}
		page = append(page, entry)
	}
	return page, rows.Err()
}
