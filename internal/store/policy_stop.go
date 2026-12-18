package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// 原控制授权修订参与指纹，只有 Policy 版本随重排改变。
func stopFingerprint(c domain.Control) []byte {
	c.PolicyRev = 0
	return controlFingerprint(c)
}

func bindStop(tx *sql.Tx, id int64, c *domain.Control, state string) error {
	var fp []byte
	err := tx.QueryRow("SELECT fingerprint FROM stop_candidates WHERE trigger_id=?", id).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		if c == nil {
			return nil
		}
		if state != "pending" {
			return protocol.ErrConflict
		}
		_, err = tx.Exec("INSERT INTO stop_candidates VALUES(?,?)", id, stopFingerprint(*c))
		return err
	}
	if err != nil {
		return err
	}
	if c == nil || !bytes.Equal(fp, stopFingerprint(*c)) {
		return protocol.ErrConflict
	}
	return nil
}

func (s *Store) BeginStopEval(ctx context.Context, id int64, c domain.Control) (*Assessment, Outcome, error) {
	e, err := s.ControlCandidate(ctx, id, c)
	if err != nil {
		return nil, Outcome{}, err
	}
	if !c.Actor.Human() || !c.Visible || !c.Explicit || c.Action != "stop" || c.Ticket <= 0 || e.Kind != domain.Comment {
		return nil, Outcome{}, protocol.ErrDenied
	}
	a, out, err := s.beginEval(ctx, id, &c)
	if err != nil {
		// Eval 写入未明不等于没有停止请求。只对重新核实仍获准的原事件
		// 留持久阻断；没有 Eval 的持久决定仍不得称为撤权或自动补交。
		err = errors.Join(protocol.ErrUnknown, err, s.holdFailedStopEval(ctx, id, c))
	}
	return a, out, err
}

func (s *Store) holdFailedStopEval(ctx context.Context, id int64, c domain.Control) error {
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	s.priority.Lock()
	defer s.priority.Unlock()
	if _, err := s.ControlInput(ctx, id, c); err != nil {
		return err
	}
	d, err := evaluateControl(ctx, s.reader, c)
	if err != nil {
		return err
	}
	if d.State != "authorized" {
		return protocol.ErrDenied
	}
	return s.sealStop(c.Ticket, filepath.Join(filepath.Dir(s.lock.Name()), holdPrefix+strconv.FormatInt(c.Ticket, 10)))
}

// 调用方已独占停止优先通道，直至撤权与评估结果一同提交。
func stopReference(ctx context.Context, db rowReader, ref EvalRef, c domain.Control) (int64, int64, error) {
	var id, rev int64
	err := db.QueryRowContext(ctx, `SELECT e.trigger_id,e.policy_rev FROM evals e JOIN stop_candidates b USING(trigger_id)
 JOIN triggers r ON r.id=e.trigger_id
 WHERE e.eval_id=? AND e.attempt_id=? AND e.status='running' AND r.state='evaluating'
 AND e.policy_rev=(SELECT max(revision) FROM policy_versions) AND b.fingerprint=?`, ref.EvalID, ref.AttemptID, stopFingerprint(c)).Scan(&id, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrStale
	}
	return id, rev, err
}

func (s *Store) FinishStopEval(ctx context.Context, ref EvalRef, c domain.Control) (ControlDecision, error) {
	return s.stopQuestion(ctx, c, "", "", nil, &ref)
}

// 同一提交记录 Eval、原请求、问题和撤权，不留重放两次动作的间隙。
func (s *Store) FinishStopIntent(ctx context.Context, ref EvalRef, r IntentRequest) (ControlDecision, error) {
	if r.Kind != "stop" || r.Control.Direct {
		return ControlDecision{}, protocol.ErrDenied
	}
	return s.stopQuestion(ctx, r.Control, r.QuestionID, r.PauseID, &r, &ref)
}
