package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

// 在连接有效时固定角色与在办业务的关系。工作键、游标和绑定从活动库读取。
type trackedRole struct {
	RoleKey
	role, subject, attempt, device, session, slot string
	trigger, ticket, generation, binding, cursor  int64
}

func (r trackedRole) insert(tx *sql.Tx) error {
	_, err := tx.Exec(`INSERT INTO role_sessions VALUES(?,?,?,?,?,nullif(?,0),?,?,?,?,?,?,?)`,
		r.Ref, r.Epoch, r.role, r.subject, r.trigger, r.ticket, r.attempt, r.device, r.generation, r.session, r.binding, r.cursor, r.slot)
	return err
}

func (s *Store) TrackRole(ctx context.Context, in Preparation, generation int64, session string) (RoleKey, error) {
	t := in.Target
	r := trackedRole{role: t.Role, device: t.RunnerID, generation: generation, session: session, binding: t.BindingRevision}
	if !protocol.ValidRef(session) || generation <= 0 {
		return RoleKey{}, protocol.ErrDenied
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		w, denied, err := s.work(ctx, tx, in.Ref)
		if err != nil {
			return err
		}
		if denied || w.ID != t.WorkID {
			return protocol.ErrDenied
		}
		b, _, err := loadBinding(ctx, tx, w.ID, t.Role)
		if err != nil {
			return err
		}
		if b.Binding.Revision != r.binding || b.Binding.RunnerID != r.device || b.Binding.State != "bound" {
			return protocol.ErrDenied
		}
		if err = registeredRole(tx, r, generation); err != nil {
			return err
		}
		d := Dispatch{Target: t}
		if err = d.authorize(ctx, tx, w, in); err != nil {
			return err
		}
		r.trigger, r.ticket, r.attempt = w.TriggerID, w.TicketID, d.AttemptID
		if w.TicketID == 0 {
			r.Ref = "router"
			r.slot = "router"
			return trackEval(tx, &r)
		}
		a := in.Assignment
		if r.role != "worker" || a.Placement.RunnerID != r.device || a.Placement.SessionRef != session || a.Placement.Slot == "" {
			return protocol.ErrDenied
		}
		r.Ref = fmt.Sprintf("worker:%d", w.TicketID)
		r.Epoch = a.Epoch
		r.subject = fmt.Sprint(w.TicketID)
		r.slot = a.Placement.Slot
		r.cursor = d.Inputs.Cursor
		return r.insert(tx)
	})
	if err != nil {
		return RoleKey{}, err
	}
	return r.RoleKey, nil
}

func registeredRole(tx *sql.Tx, r trackedRole, generation int64) error {
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM device_connections c JOIN devices d USING(device_id,trust_rev)
 WHERE device_id=? AND generation=? AND state='online' AND disabled_at IS NULL
 AND EXISTS(SELECT 1 FROM json_each(c.capabilities,'$.roles') WHERE value=?)
 AND NOT EXISTS(SELECT 1 FROM control_messages m WHERE m.device_id=c.device_id AND m.generation=c.generation AND kind='offline_notice'))`, r.device, generation, r.role).Scan(&ok)
	if err == nil && !ok {
		return protocol.ErrDenied
	}
	return err
}

func trackEval(tx *sql.Tx, r *trackedRole) error {
	if err := tx.QueryRow(`SELECT e.position,t.thread,coalesce((SELECT max(seq) FROM main_turns),0) FROM evals e JOIN triggers t ON t.id=e.trigger_id WHERE attempt_id=? AND status='running'`, r.attempt).Scan(&r.Epoch, &r.subject, &r.cursor); err != nil {
		return err
	}
	return r.insert(tx)
}

type HandoffRequest struct {
	Deadline
	ClockTrusted bool
	// 恢复须证明原会话已同步。否则仅在原失联到期后考察云端。
	SyncedSession string
	Destination   string
	Observation   *provider.Observation
	Allowed       []provider.Route
	Quota         string
	Slots         int
}

func (*HandoffRequest) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

type HandoffResult struct {
	Continuation
	Reason     string
	Assessment *Assessment
	Assignment protocol.Assignment
}

func (s *Store) ContinueRole(ctx context.Context, in HandoffRequest) (HandoffResult, error) {
	var out HandoffResult
	if !in.ClockTrusted || in.At.IsZero() {
		return out, protocol.ErrDenied
	}
	var r trackedRole
	r.RoleKey = in.RoleKey
	// 只用不可变主键定位工单锁，权威状态在写事务内读取。
	var ticket int64
	if err := s.reader.QueryRowContext(ctx, "SELECT coalesce(ticket_id,0) FROM role_sessions WHERE role_ref=? AND epoch=?", r.Ref, r.Epoch).Scan(&ticket); err != nil {
		return out, err
	}
	f := s.fence(ticket)
	f.Lock()
	defer f.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT role,thread_or_ticket,trigger_id,coalesce(ticket_id,0),attempt_id,device_id,generation,session_ref,binding_rev,cursor,slot
 FROM role_sessions WHERE role_ref=? AND epoch=?`, r.Ref, r.Epoch).Scan(&r.role, &r.subject, &r.trigger, &r.ticket, &r.attempt, &r.device, &r.generation, &r.session, &r.binding, &r.cursor, &r.slot)
		if err != nil {
			return err
		}
		l, err := loadLoss(tx, in.LossID)
		if err != nil {
			return err
		}
		if ticket != r.ticket || l.Generation != r.generation || l.Device != r.device || in.At.UnixNano() < l.DetectedAt {
			return protocol.ErrDenied
		}
		if in.RestoredGeneration != 0 {
			if in.SyncedSession != r.session || in.Destination != r.device || in.RestoredGeneration <= r.generation {
				return protocol.ErrDenied
			}
			if err = registeredRole(tx, r, in.RestoredGeneration); err != nil {
				return err
			}
			reason, err := s.pathCheck(ctx, tx, r, in)
			if err != nil {
				return err
			}
			if reason != "" {
				return protocol.ErrDenied
			}
			var valid bool
			if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM evals WHERE attempt_id=? AND status='running'
 UNION ALL SELECT 1 FROM assignments a JOIN runnable_tickets t ON a.ticket_id=t.id JOIN mandates m ON m.id=t.mandate_id
 WHERE a.attempt_id=? AND a.state='active' AND a.epoch=t.epoch AND m.status='valid')`, r.attempt, r.attempt).Scan(&valid); err != nil {
				return err
			}
			if !valid {
				return ErrStale
			}
		}
		out.Continuation, err = resolveLoss(tx, in.Deadline)
		if err != nil {
			return err
		}
		if out.Status == "cancelled" && in.RestoredGeneration != 0 {
			_, err = tx.Exec("UPDATE role_sessions SET generation=? WHERE attempt_id=?", in.RestoredGeneration, r.attempt)
			return err
		}
		if out.Status != "waiting_capacity" {
			return nil
		}
		if in.At.UnixNano() < l.DueAt || in.RestoredGeneration != 0 || in.Hold {
			return protocol.ErrDenied
		}
		var current bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM device_connections JOIN devices USING(device_id,trust_rev) WHERE device_id=? AND disabled_at IS NULL AND generation>=?)", r.device, r.generation).Scan(&current); err != nil {
			return err
		}
		if !current {
			return protocol.ErrDenied
		}
		if r.role == "router" {
			err = s.moveRouter(ctx, tx, r, in, &out)
		} else {
			err = s.moveWorker(ctx, tx, r, in, &out)
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE continuations SET state=?,reason=?,next_epoch=nullif(?,0) WHERE decision_ref=?", out.Status, out.Reason, out.Next, out.Decision); err != nil {
			return err
		}
		if out.Status != "assigned" {
			return nil
		}
		attempt, rev := out.Assignment.AttemptID, out.Assignment.Instruction
		if out.Assessment != nil {
			attempt, rev = out.Assessment.Ref.AttemptID, out.Assessment.PolicyRev
		}
		_, err = tx.Exec("INSERT INTO role_dispatch VALUES(?,?,?,?)", out.Decision, attempt, rev, in.At.UnixNano())
		return err
	})
	if err != nil {
		return HandoffResult{}, err
	}
	return out, nil
}

// 原绑定只读。对目标设备独立核同一配置及候选集合。付费路径没有新许可，保持等待。
func (s *Store) pathCheck(ctx context.Context, tx *sql.Tx, r trackedRole, in HandoffRequest) (string, error) {
	w, denied, err := s.work(ctx, tx, WorkRef{TriggerID: r.trigger, TicketID: r.ticket})
	if err != nil {
		return "", err
	}
	if denied || w.TicketID != r.ticket {
		return "work_denied", nil
	}
	b, _, err := loadBinding(ctx, tx, w.ID, r.role)
	if err != nil {
		return "", err
	}
	if b.Binding.Revision != r.binding || b.Binding.RunnerID != r.device || b.Binding.State != "bound" {
		return "binding_changed", nil
	}
	frozen, err := usageFrozen(ctx, tx, w.ID, r.role, r.binding)
	if err != nil {
		return "", err
	}
	var unknown bool
	if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM provider_sends s JOIN provider_usage_requests u USING(request_id)
 WHERE u.work_id=? AND u.role=? AND s.state IN ('sending','unknown'))`, w.ID, r.role).Scan(&unknown); err != nil {
		return "", err
	}
	if frozen || unknown {
		return "outcome_unknown", nil
	}
	if r.role == "router" && in.RestoredGeneration == 0 {
		var occupied bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM role_sessions r JOIN evals e USING(attempt_id) WHERE role='router' AND device_id=? AND e.status='running')", in.Destination).Scan(&occupied); err != nil {
			return "", err
		}
		if occupied {
			return "no_capacity", nil
		}
	}
	if in.RestoredGeneration == 0 && (in.Destination == r.device || in.Slots <= 0) {
		return "no_capacity", nil
	}
	if !protocol.ValidRef(in.Destination) || in.Observation == nil || in.Observation.AuthClass != "login" || in.Observation.ObservedAt.After(in.At) {
		return "provider_unverified", nil
	}
	b.Binding.RunnerID = in.Destination
	d := Dispatch{Target: provider.UsageTarget{WorkID: w.ID, Role: r.role, BindingRevision: r.binding, RunnerID: in.Destination}}
	if err = d.checkRoutes(b, Preparation{Allowed: in.Allowed, Observation: in.Observation, Quota: in.Quota}); err != nil {
		return "", err
	}
	if d.Decision == "paused" {
		return d.Reason, nil
	}
	for _, route := range d.Observed.PossibleRoutes {
		if route.Billing != "subscription" {
			return "fee_unverified", nil
		}
	}
	return "", nil
}

func (s *Store) moveRouter(ctx context.Context, tx *sql.Tx, r trackedRole, in HandoffRequest, out *HandoffResult) error {
	var rev int64
	err := tx.QueryRow(`SELECT e.policy_rev FROM evals e JOIN triggers t ON t.id=e.trigger_id
 WHERE e.attempt_id=? AND t.id=? AND (e.status='running' AND t.state='evaluating' OR
 e.status='unavailable' AND t.state='pending' AND e.reason IN ('engine_restarted','handoff'))
 AND NOT EXISTS(SELECT 1 FROM evals n WHERE n.trigger_id=t.id AND n.position>e.position)`, r.attempt, r.trigger).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		out.Status = "held"
		out.Reason = "stale_attempt"
		return nil
	}
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE evals SET status='unavailable',reason='handoff' WHERE attempt_id=?", r.attempt); err != nil {
		return err
	}
	current, p, err := currentPolicy(ctx, tx)
	if err != nil {
		return err
	}
	event, err := loadEvent(ctx, tx, r.trigger)
	if err != nil {
		return err
	}
	g, err := gate(ctx, tx, p, event)
	if err != nil {
		return err
	}
	var paused bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM global_hold)").Scan(&paused); err != nil {
		return err
	}
	if current != rev || g.Route != domain.Assess || paused {
		out.Reason = "policy_changed"
		out.Status = "held"
	} else {
		out.Reason, err = s.pathCheck(ctx, tx, r, in)
		if err != nil {
			return err
		}
	}
	if out.Reason != "" {
		_, err = tx.Exec("UPDATE triggers SET state='pending',reason=? WHERE id=?", out.Reason, r.trigger)
		return err
	}
	a := &Assessment{Ref: EvalRef{rand.Text(), rand.Text()}, TriggerID: r.trigger, PolicyRev: rev, Event: event}
	if _, err = tx.Exec("UPDATE triggers SET state='evaluating',reason=? WHERE id=?", g.Reason, r.trigger); err != nil {
		return err
	}
	if _, err = tx.Exec("INSERT INTO evals(eval_id,attempt_id,trigger_id,policy_rev,status,reason) VALUES(?,?,?,?,'running',?)", a.Ref.EvalID, a.Ref.AttemptID, r.trigger, rev, g.Reason); err != nil {
		return err
	}
	r.attempt, r.device, r.session, r.generation = a.Ref.AttemptID, in.Destination, rand.Text(), 0
	if err = trackEval(tx, &r); err != nil {
		return err
	}
	a.Position = r.Epoch
	out.Next = r.Epoch
	out.Status = "assigned"
	out.Assessment = a
	return nil
}

func (s *Store) moveWorker(ctx context.Context, tx *sql.Tx, r trackedRole, in HandoffRequest, out *HandoffResult) error {
	var phase string
	err := tx.QueryRow(`SELECT t.phase FROM runnable_tickets t JOIN assignments a ON a.ticket_id=t.id JOIN mandates m ON m.id=t.mandate_id
 WHERE t.id=? AND a.attempt_id=? AND a.epoch=? AND m.status='valid' AND
 ((t.phase='running' AND t.epoch=a.epoch AND a.state='active') OR
 (t.phase='reconciling' AND t.epoch=a.epoch+1 AND a.state='interrupted'))`, r.ticket, r.attempt, r.Epoch).Scan(&phase)
	if errors.Is(err, sql.ErrNoRows) {
		out.Status = "held"
		out.Reason = "work_denied"
		return nil
	}
	if err != nil {
		return err
	}
	if phase == "running" {
		if _, err = tx.Exec("UPDATE assignments SET state='interrupted' WHERE attempt_id=?", r.attempt); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE tickets SET phase='reconciling',epoch=epoch+1 WHERE id=?", r.ticket); err != nil {
			return err
		}
	}
	out.Reason, err = s.pathCheck(ctx, tx, r, in)
	if err != nil || out.Reason != "" {
		return err
	}
	var limit int
	if err = tx.QueryRow("SELECT min(?,coalesce((SELECT slots FROM control_limits ORDER BY revision DESC LIMIT 1),?))", in.Slots, in.Slots).Scan(&limit); err != nil {
		return err
	}
	a, why, err := continuation(tx, r.ticket, limit)
	if err != nil {
		return err
	}
	if why != "" {
		out.Reason = why
		return nil
	}
	d := Dispatch{TicketID: r.ticket}
	if err = d.inputPosition(tx); err != nil {
		return err
	}
	if d.Inputs.Unknown != 0 {
		out.Reason = "input_unknown"
		return nil
	}
	a.Placement = domain.Placement{RunnerID: in.Destination, SessionRef: rand.Text(), Slot: "ordinary"}
	if err = startAttempt(tx, &a, domain.Reconciling); err != nil {
		return err
	}
	if _, err = tx.Exec(`UPDATE worker_inputs SET delivery='pending',session_ref='',runner_id='',retry_ns=0
 WHERE ticket_id=? AND consumed_by IS NULL AND delivery='delivered'`, r.ticket); err != nil {
		return err
	}
	r.attempt, r.device, r.session, r.generation = a.AttemptID, in.Destination, a.Placement.SessionRef, 0
	r.slot, r.cursor, r.Epoch = "ordinary", d.Inputs.Cursor, a.Epoch
	if err = r.insert(tx); err != nil {
		return err
	}
	out.Next = a.Epoch
	out.Status = "assigned"
	out.Assignment = a
	return nil
}

// PendingRoles 从原期限重建待处理队列。重开后每次仍要重验连接与配置。
func (s *Store) PendingRoles(ctx context.Context) ([]Continuation, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT l.loss_id,l.device_id,l.generation,l.reason,l.detected_at,l.grace_s,l.due_at,l.state,
 r.role_ref,r.epoch,c.state,c.decision_ref FROM detached_roles r JOIN losses l USING(device_id,generation)
 JOIN continuations c ON c.loss_id=l.loss_id AND c.role_ref=r.role_ref AND c.prior_epoch=r.epoch
 WHERE c.state IN ('pending','waiting_capacity') ORDER BY l.due_at,l.loss_id,r.role_ref`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []Continuation
	for rows.Next() {
		var c Continuation
		if err = rows.Scan(&c.ID, &c.Device, &c.Generation, &c.Reason, &c.DetectedAt, &c.GraceSeconds, &c.DueAt, &c.State, &c.Ref, &c.Epoch, &c.Status, &c.Decision); err != nil {
			return nil, err
		}
		pending = append(pending, c)
	}
	return pending, rows.Err()
}
