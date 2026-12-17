package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

var ErrThreadBusy = errors.New("同一对话有更早的输入待处理")

type EvalRef struct{ EvalID, AttemptID string }

type Assessment struct {
	Ref       EvalRef
	Position  int64
	PolicyRev int64
	TriggerID int64
	Event     domain.Event
}

type Action string

const (
	Accept Action = "accept"
	Ignore Action = "ignore"
)

// Proposal 不携带主体、授权范围或工单状态；仅能建议接受原范围或忽略。
type Proposal struct {
	Ref    EvalRef
	Action Action
}

// Outcome 是已保存的处置事实，不能用作执行许可。
type Outcome struct {
	TriggerID      int64
	State, Reason  string
	PolicyRev      int64
	DecisionID     int64
	TicketID       int64
	MandateID      int64
	ConfirmationID int64
}

func outcome(ctx context.Context, db rowReader, id int64) (Outcome, error) {
	var o Outcome
	err := db.QueryRowContext(ctx, `SELECT r.id,r.state,r.reason,coalesce(d.policy_rev,a.policy_rev,0),coalesce(d.id,0),
 coalesce(t.id,(SELECT ticket_id FROM worker_inputs WHERE trigger_id=r.id),0),coalesce(m.id,0),coalesce(c.id,0) FROM triggers r
 LEFT JOIN evals a ON a.trigger_id=r.id AND a.status='running'
 LEFT JOIN decisions d ON d.trigger_id=r.id LEFT JOIN mandates m ON m.decision_id=d.id
 LEFT JOIN tickets t ON t.mandate_id=m.id LEFT JOIN confirmation_intents c ON c.trigger_id=r.id
 WHERE r.id=?`, id).Scan(&o.TriggerID, &o.State, &o.Reason, &o.PolicyRev, &o.DecisionID, &o.TicketID, &o.MandateID, &o.ConfirmationID)
	return o, err
}

func (s *Store) Outcome(ctx context.Context, id int64) (Outcome, error) {
	return outcome(ctx, s.reader, id)
}

func gate(ctx context.Context, tx *sql.Tx, p domain.Policy, e domain.Event) (domain.Admission, error) {
	var h domain.History
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM triggers r JOIN decisions d ON d.trigger_id=r.id
 JOIN mandates m ON m.decision_id=d.id JOIN tickets t ON t.mandate_id=m.id
 WHERE r.source=? AND r.repository=? AND r.thread=? AND m.scope=? AND m.status='valid')`, e.Key.Source, e.Key.Repository, e.Thread, e.Scope).Scan(&h.Owned)
	if err != nil {
		return domain.Admission{}, err
	}
	g := domain.Gate(p, e, h)
	if g.Reason == "comment" {
		// 仅允许因原授权失效而退回的这条人工输入进入一次新接单评估。
		var returned bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM reopen_checks x JOIN triggers r ON r.id=x.trigger_id
 WHERE x.state='revoked' AND r.source=? AND r.repository=? AND r.event_id=?)`, e.Key.Source, e.Key.Repository, e.Key.EventID).Scan(&returned)
		if returned {
			g = domain.Admission{Route: domain.Assess, Reason: "explicit_allowlist"}
		}
	}
	return g, err
}

// BeginEval 先提交主会话输入和尝试，再交给 Router。nil 表示无新评估可启动。
func (s *Store) BeginEval(ctx context.Context, id int64) (*Assessment, Outcome, error) {
	// 复核可能使旧发布失效，必须与实际发送有确定的先后顺序。
	s.sourceGate.Lock()
	defer s.sourceGate.Unlock()
	return s.beginEval(ctx, id, nil)
}
func (s *Store) beginEval(ctx context.Context, id int64, stop *domain.Control) (*Assessment, Outcome, error) {
	var a *Assessment
	var o Outcome
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		o, err = outcome(ctx, tx, id)
		if err != nil {
			return err
		}
		if err = bindStop(tx, id, stop, o.State); err != nil {
			return err
		}
		var detached bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM detached_roles WHERE trigger_id=? AND role='router')", id).Scan(&detached); err != nil {
			return err
		}
		if detached {
			return ErrThreadBusy
		}
		if o.State != "pending" {
			return err
		}
		e, err := loadEvent(ctx, tx, id)
		if err != nil {
			return err
		}
		// 明确叫停可以越过普通待评估输入。任何入口都不能占用已有评估的对话。
		var earlier bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM triggers WHERE source=? AND repository=? AND thread=?
 AND (state='evaluating' OR (? AND id<? AND state='pending')))`, e.Key.Source, e.Key.Repository, e.Thread, stop == nil, id).Scan(&earlier)
		if err != nil {
			return err
		}
		if earlier {
			return ErrThreadBusy
		}
		rev, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		g := domain.Admission{Route: domain.Assess, Reason: "stop"}
		if stop != nil && p.Watches(e.Thread) && !domain.ControlGate(p, e) {
			return protocol.ErrDenied
		}
		if stop == nil {
			checked, done, checkErr := reopen(ctx, tx, id, rev, p, e)
			if checkErr != nil || done {
				o = checked
				return checkErr
			}
			g, err = gate(ctx, tx, p, e)
		}
		if err != nil {
			return err
		}
		if g.Route != domain.Assess {
			o, err = decide(ctx, tx, id, rev, "", string(g.Route), g.Reason)
			return err
		}
		a = &Assessment{Ref: EvalRef{rand.Text(), rand.Text()}, TriggerID: id, PolicyRev: rev, Event: e}
		err = tx.QueryRowContext(ctx, `INSERT INTO evals(eval_id,attempt_id,trigger_id,policy_rev,status,reason)
 VALUES(?,?,?,?,'running',?) RETURNING position`, a.Ref.EvalID, a.Ref.AttemptID, id, rev, g.Reason).Scan(&a.Position)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE triggers SET state='evaluating',reason=? WHERE id=?`, g.Reason, id)
		o.PolicyRev = rev
		o.State = "evaluating"
		o.Reason = g.Reason
		return err
	})
	if err != nil {
		return nil, Outcome{}, err
	}
	return a, o, nil
}

func active(ctx context.Context, tx *sql.Tx, ref EvalRef) (int64, int64, error) {
	var id, rev int64
	err := tx.QueryRowContext(ctx, `SELECT e.trigger_id,e.policy_rev FROM evals e JOIN triggers r ON r.id=e.trigger_id
 WHERE e.eval_id=? AND e.attempt_id=? AND e.status='running' AND r.state='evaluating' AND NOT EXISTS(SELECT 1 FROM detached_roles WHERE attempt_id=e.attempt_id)`, ref.EvalID, ref.AttemptID).Scan(&id, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrStale
	}
	return id, rev, err
}

// AbandonEval 仅退回本次评估，迟到错误不能中断后续尝试。
func (s *Store) AbandonEval(ctx context.Context, ref EvalRef) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		id, _, err := active(ctx, tx, ref)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE evals SET status='unavailable',reason='assessment_unavailable' WHERE eval_id=?`, ref.EvalID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE triggers SET state='pending',reason='assessment_unavailable' WHERE id=?`, id)
		return err
	})
}

// FinishEval 只信任原评估引用。在同一短写事务中重读授权依据并提交全部接单事实。
func (s *Store) FinishEval(ctx context.Context, suggestion Proposal) (Outcome, error) {
	var o Outcome
	err := s.write(ctx, func(tx *sql.Tx) error {
		id, rev, err := active(ctx, tx, suggestion.Ref)
		if err != nil {
			return err
		}
		current, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		if current != rev {
			return ErrStale
		}
		e, err := loadEvent(ctx, tx, id)
		if err != nil {
			return err
		}
		if err = bindStop(tx, id, nil, "evaluating"); err != nil {
			return err
		}
		g, err := gate(ctx, tx, p, e)
		if err != nil {
			return err
		}
		if g.Route != domain.Assess {
			return ErrStale
		}
		var state, reason string
		switch suggestion.Action {
		case Accept:
			state, reason = "accepted", g.Reason
		case Ignore:
			state, reason = "ignored", "router_ignored"
		default:
			return errors.New("无效的评估建议")
		}
		if _, err = tx.ExecContext(ctx, `UPDATE evals SET status='committed' WHERE eval_id=?`, suggestion.Ref.EvalID); err != nil {
			return err
		}
		o, err = decide(ctx, tx, id, rev, suggestion.Ref.EvalID, state, reason)
		if err != nil || suggestion.Action != Accept {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO mandates(decision_id,policy_rev,basis,rule_id,source,requester,repository,scope,strength)
 VALUES(?,?,?,?,?,?,?,?,?) RETURNING id`, o.DecisionID, rev, g.Reason, p.RuleID, e.Key.Source, e.AuthorID, e.Key.Repository, e.Scope, e.Strength).Scan(&o.MandateID)
		if err != nil {
			return err
		}
		if err = tx.QueryRowContext(ctx, "INSERT INTO tickets(mandate_id) VALUES(?) RETURNING id", o.MandateID).Scan(&o.TicketID); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, "INSERT INTO confirmation_intents(trigger_id,ticket_id) VALUES(?,?) RETURNING id", id, o.TicketID).Scan(&o.ConfirmationID)
	})
	if err != nil {
		return Outcome{}, err
	}
	return o, nil
}

func decide(ctx context.Context, tx *sql.Tx, id, rev int64, evalID, state, reason string) (Outcome, error) {
	o := Outcome{TriggerID: id, State: state, Reason: reason, PolicyRev: rev}
	err := tx.QueryRowContext(ctx, `INSERT INTO decisions(trigger_id,policy_rev,eval_id,state,reason) VALUES(?,?,nullif(?,''),?,?) RETURNING id`, id, rev, evalID, state, reason).Scan(&o.DecisionID)
	if err != nil {
		return Outcome{}, err
	}
	_, err = tx.ExecContext(ctx, "UPDATE triggers SET state=?,reason=? WHERE id=?", state, reason, id)
	if err == nil && state == "follow_up" && reason == "owned_thread" {
		err = ownInput(tx, &o)
	}
	return o, err
}
