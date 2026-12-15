package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strconv"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

var (
	ErrHandoffTarget = errors.New("交接的原工作或当前角色目标不匹配")
	ErrHandoffFacts  = errors.New("交接事实不完整、已变化或超过范围")
)

// HandoffTarget 只标识接收对象，不提供执行、费用或资料许可。
type HandoffTarget struct {
	WorkID, Role, RunnerID, Client, ProfileID string
	BindingRevision, ProfileRevision          int64
}

func (*HandoffTarget) UnmarshalJSON([]byte) error { return ErrHandoffTarget }

func HandoffTargetFor(b provider.Binding) HandoffTarget {
	return HandoffTarget{WorkID: b.WorkID, Role: b.Role, RunnerID: b.RunnerID, Client: b.Profile.Client, ProfileID: b.Profile.ID,
		BindingRevision: b.Revision, ProfileRevision: b.Profile.Revision}
}

// Origin 只包含原账本的身份、修订及可核对状态，没有事件、命令或结果正文。
type HandoffOrigin struct {
	Ref, Kind, ID, State, ResultRef string
	Instruction, BindingRevision    int64
	Action                          protocol.Action
	Confirmed                       bool
	Fingerprint                     [32]byte
	Expected, Version, Verdict      string
}

type HandoffFacts struct {
	Work                                                                              Work
	Target                                                                            HandoffTarget
	PreviousRevision, MandateID, PolicyRevision, Epoch, Instruction, ProgressRevision int64
	Repository, Scope                                                                 string
	Strength                                                                          domain.Strength
	Workspace                                                                         protocol.Workspace
	BindingState, PauseReason                                                         string
	Routes                                                                            []provider.Route
	Origins                                                                           []HandoffOrigin
}

// ReadHandoffFacts 是活动账本中的一次短核对；结果没有可延迟兑现的披露权。
func (s *Store) ReadHandoffFacts(ctx context.Context, ref WorkRef, target HandoffTarget) (HandoffFacts, error) {
	var result HandoffFacts
	err := s.write(ctx, func(tx *sql.Tx) error { var err error; result, err = s.handoffFacts(ctx, tx, ref, target); return err })
	if err != nil {
		return HandoffFacts{}, err
	}
	return result, nil
}

// CheckHandoffFacts 重读原事实。只有提交成功且同一写连接尚未归还时，才执行
// 调用端固定、有界、无 I/O 的进程内接收；资料访问锁由 Engine 保持到接收结束。
func (s *Store) CheckHandoffFacts(ctx context.Context, ref WorkRef, expected HandoffFacts, receive func()) error {
	if s.snapshotID != "" {
		return ErrRestoring
	}
	if receive == nil {
		return ErrHandoffTarget
	}
	accepted := false
	err := s.transactThen(ctx, func(tx *sql.Tx) error {
		current, err := s.handoffFacts(ctx, tx, ref, expected.Target)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(current, expected) {
			return ErrHandoffFacts
		}
		return nil
	}, func() {
		if ctx.Err() == nil {
			receive()
			accepted = true
		}
	})
	if err != nil {
		return err
	}
	if !accepted {
		return ctx.Err()
	}
	return nil
}

func (s *Store) handoffFacts(ctx context.Context, tx *sql.Tx, ref WorkRef, target HandoffTarget) (HandoffFacts, error) {
	var f HandoffFacts
	if target.Role != "router" && target.Role != "worker" {
		return f, ErrHandoffTarget
	}
	w, denied, err := s.work(ctx, tx, ref)
	if err != nil {
		return f, ErrHandoffTarget
	}
	if denied || w.ID != target.WorkID {
		return f, ErrHandoffTarget
	}
	b, _, err := loadBinding(ctx, tx, w.ID, target.Role)
	if err != nil {
		return f, err
	}
	if HandoffTargetFor(b.Binding) != target {
		return f, ErrHandoffTarget
	}
	e, err := loadEvent(ctx, tx, w.TriggerID)
	if err != nil {
		return f, err
	}
	f.Work, f.Target, f.PreviousRevision = w, target, max(int64(1), target.BindingRevision-1)
	f.Repository, f.Scope, f.Strength = e.Key.Repository, e.Scope, e.Strength
	f.BindingState, f.Routes = b.Binding.State, slices.Clone(b.Binding.Profile.Routes)
	_, f.PauseReason, err = bindingHold(ctx, tx, w.ID, target.Role, target.BindingRevision)
	if err != nil {
		return HandoffFacts{}, err
	}
	frozen, err := usageFrozen(ctx, tx, w.ID, target.Role, target.BindingRevision)
	if err != nil {
		return HandoffFacts{}, err
	}
	if frozen {
		f.BindingState, f.PauseReason = "paused", "evidence_mismatch"
	}
	if f.BindingState == "paused" && f.PauseReason == "" {
		f.PauseReason = "isolation_lost"
	}
	if w.TicketID == 0 {
		a, err := s.switchAuthority(ctx, tx, w, target.Role)
		if err != nil {
			return HandoffFacts{}, err
		}
		f.PolicyRevision, f.Instruction = a.PolicyRevision, 1
	} else {
		if ref.TicketID != w.TicketID {
			return HandoffFacts{}, ErrHandoffTarget
		}
		err = tx.QueryRowContext(ctx, `SELECT m.id,m.policy_rev,m.repository,m.scope,m.strength,t.epoch,t.instruction_rev
 FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 WHERE t.id=? AND d.trigger_id=? AND d.state='accepted' AND m.status='valid'
 AND t.phase IN ('queued','running','reconciling','waiting','failed','closed')`, w.TicketID, w.TriggerID).
			Scan(&f.MandateID, &f.PolicyRevision, &f.Repository, &f.Scope, &f.Strength, &f.Epoch, &f.Instruction)
		if err != nil {
			return HandoffFacts{}, ErrHandoffTarget
		}
		if f.Repository != e.Key.Repository || f.Scope != e.Scope || f.Strength != e.Strength {
			return HandoffFacts{}, ErrHandoffFacts
		}
		var id, base, goal string
		err = tx.QueryRowContext(ctx, "SELECT workspace_id,base_ref,target FROM workspace_bindings WHERE ticket_id=?", w.TicketID).Scan(&id, &base, &goal)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return HandoffFacts{}, err
		}
		if err == nil {
			f.Workspace = protocol.Workspace{ID: id, Repository: f.Repository, Scope: f.Scope, Base: base, Target: goal}
		}
		err = tx.QueryRowContext(ctx, "SELECT coalesce(max(seq),0) FROM main_turns WHERE ticket_id=?", w.TicketID).Scan(&f.ProgressRevision)
		if err != nil {
			return HandoffFacts{}, err
		}
	}
	f.Origins = append(f.Origins, HandoffOrigin{Ref: "trigger:" + strconv.FormatInt(w.TriggerID, 10), Kind: "trigger", ID: strconv.FormatInt(w.TriggerID, 10), State: "accepted", Instruction: 1, Confirmed: true})
	// 只有原来源、对话、请求人和范围内已被路由的人工追问可成为指令出处。
	rows, err := tx.QueryContext(ctx, `SELECT r.id FROM triggers r JOIN decisions d ON d.trigger_id=r.id
 WHERE r.source=? AND r.repository=? AND r.thread=? AND r.scope=? AND r.author_id=?
 AND r.author_kind='human' AND r.kind='comment' AND r.strength<=? AND d.state='follow_up'
 ORDER BY r.id LIMIT 257`, e.Key.Source, e.Key.Repository, e.Thread, e.Scope, e.AuthorID, e.Strength)
	if err != nil {
		return HandoffFacts{}, err
	}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			break
		}
		sid := strconv.FormatInt(id, 10)
		f.Origins = append(f.Origins, HandoffOrigin{Ref: "trigger:" + sid, Kind: "trigger", ID: sid, State: "received", Confirmed: true})
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return HandoffFacts{}, err
	}
	if w.TicketID != 0 {
		if err = handoffCalls(ctx, tx, &f); err != nil {
			return HandoffFacts{}, err
		}
		if err = handoffReports(ctx, tx, &f); err != nil {
			return HandoffFacts{}, err
		}
	}
	if err = handoffRequests(ctx, tx, &f); err != nil {
		return HandoffFacts{}, err
	}
	if len(f.Origins) > 256 {
		return HandoffFacts{}, ErrHandoffFacts
	}
	return f, nil
}

func handoffCalls(ctx context.Context, tx *sql.Tx, f *HandoffFacts) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.call_id,c.instruction_rev,c.action,c.state,coalesce(c.result_ref,''),c.fingerprint,c.expected_ref,
 coalesce(c.state='completed' AND l.state='completed' AND c.result_ref<>'' AND c.result_ref=l.result_ref
 AND c.ticket_id=l.ticket_id AND c.operation_id=l.operation_id AND c.fingerprint=l.fingerprint,0)
 FROM tool_calls c LEFT JOIN local_receipts l ON l.call_id=c.call_id
 WHERE c.ticket_id=? ORDER BY c.call_id LIMIT 257`, f.Work.TicketID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		o := HandoffOrigin{Kind: "call"}
		var fingerprint []byte
		if err = rows.Scan(&o.ID, &o.Instruction, &o.Action, &o.State, &o.ResultRef, &fingerprint, &o.Expected, &o.Confirmed); err != nil {
			return err
		}
		if len(fingerprint) != len(o.Fingerprint) {
			return ErrHandoffFacts
		}
		copy(o.Fingerprint[:], fingerprint)
		o.Ref = "call:" + o.ID
		if o.State == "completed" && !o.Confirmed {
			o.State, o.ResultRef = "unknown", ""
		}
		f.Origins = append(f.Origins, o)
	}
	return rows.Err()
}

func handoffReports(ctx context.Context, tx *sql.Tx, f *HandoffFacts) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,instruction_rev,status,coalesce(verification_id,''),version,verdict FROM reports WHERE ticket_id=? ORDER BY id LIMIT 257`, f.Work.TicketID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var verification string
		o := HandoffOrigin{Kind: "report"}
		if err = rows.Scan(&id, &o.Instruction, &o.State, &verification, &o.Version, &o.Verdict); err != nil {
			return err
		}
		o.ID = strconv.FormatInt(id, 10)
		o.Ref = "report:" + o.ID
		for _, call := range f.Origins {
			if call.Kind == "call" && call.ID == verification && call.Confirmed && call.Instruction == o.Instruction && call.Action == protocol.Verify {
				o.Confirmed, o.ResultRef = true, call.ResultRef
				o.Expected = call.Expected
			}
		}
		f.Origins = append(f.Origins, o)
	}
	return rows.Err()
}

func handoffRequests(ctx context.Context, tx *sql.Tx, f *HandoffFacts) error {
	rows, err := tx.QueryContext(ctx, "SELECT request_id FROM provider_usage_requests WHERE work_id=? AND role=? ORDER BY request_id LIMIT 257", f.Work.ID, f.Target.Role)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if len(ids) > 256 {
		return ErrHandoffFacts
	}
	for _, id := range ids {
		r, err := loadUsageRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		u, err := loadUsage(ctx, tx, r)
		if err != nil {
			return err
		}
		f.Origins = append(f.Origins, HandoffOrigin{Ref: "request:" + id, Kind: "request", ID: id, State: u.Delivery, BindingRevision: r.Target.BindingRevision})
	}
	return nil
}
