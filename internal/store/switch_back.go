package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

// SwitchBackChange 来自明确的人工委托；设备观测由受信宿主独立提供。
// 原角色主键是唯一目标，不按最近工单、设备或工作目录猜测。
type SwitchBackChange struct {
	OperationID string
	RoleKey
	Local        RoleSite
	At           time.Time
	ClockTrusted bool
}

func (*SwitchBackChange) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

type SwitchInput struct {
	Position, Trigger int64
	Delivery          string
	Consumed          bool
}

// 只保存原授权范围、最新指令、处理位置和已确认事实引用，不复制客户端目录或详细正文。
type SwitchBackContext struct {
	RoleKey
	Role, Device, LocalSession, Latest, Progress, Pending string
	Trigger, Ticket, Instruction, Cursor, Updates         int64
	Control                                               string
	Assignment                                            protocol.Assignment
	Inputs                                                []SwitchInput
	Calls                                                 []RemoteCall
}

func (*SwitchBackContext) UnmarshalJSON([]byte) error { return protocol.ErrDenied }
func (c SwitchBackContext) Ref() string {
	b, _ := json.Marshal(c)
	return protocol.Digest(b)
}
func (c SwitchBackContext) Clone() SwitchBackContext {
	c.Inputs, c.Calls = slices.Clone(c.Inputs), slices.Clone(c.Calls)
	return c
}

// Ready 只是同步或重建的准备证据，不是客户端启动、工具执行或输入重投许可。
type SwitchBackReady struct{ Session, ContextRef, Mode string }

func (*SwitchBackReady) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

type SwitchBackResult struct {
	RoleKey
	Current     RoleKey
	State, Mode string
	Reused      bool
	Context     SwitchBackContext
	Assignment  protocol.Assignment
	Assessment  *Assessment
}

func switchBackActor(ctx context.Context, tx *sql.Tx) (string, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return "", protocol.ErrDenied
	}
	var owner string
	if err = tx.QueryRow("SELECT owner FROM control_rules ORDER BY revision DESC LIMIT 1").Scan(&owner); err != nil || owner != actor {
		return "", protocol.ErrDenied
	}
	return actor, nil
}

// 同号重查只返回原决定和当前角色代次，不再返回可派发的 Assignment。
func switchBackReceipt(ctx context.Context, tx *sql.Tx, in SwitchBackChange, actor, fp string) (SwitchBackResult, bool, error) {
	var out SwitchBackResult
	var who, digest string
	err := tx.QueryRow("SELECT actor,fingerprint,role_ref,next_epoch,mode FROM session_switches WHERE operation_id=?", in.OperationID).
		Scan(&who, &digest, &out.Ref, &out.Epoch, &out.Mode)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if who != actor || digest != fp {
		return SwitchBackResult{}, false, protocol.ErrConflict
	}
	out.State, out.Reused = "switched", true
	out.Current.Ref = out.Ref
	err = tx.QueryRow("SELECT max(epoch) FROM role_sessions WHERE role_ref=?", out.Ref).Scan(&out.Current.Epoch)
	return out, true, err
}

func readSwitchRole(tx *sql.Tx, key RoleKey) (trackedRole, error) {
	r := trackedRole{RoleKey: key}
	err := tx.QueryRow(`SELECT role,thread_or_ticket,trigger_id,coalesce(ticket_id,0),attempt_id,device_id,generation,session_ref,binding_rev,cursor,slot
 FROM role_sessions WHERE role_ref=? AND epoch=? AND epoch=(SELECT max(epoch) FROM role_sessions WHERE role_ref=?)`, key.Ref, key.Epoch, key.Ref).
		Scan(&r.role, &r.subject, &r.trigger, &r.ticket, &r.attempt, &r.device, &r.generation, &r.session, &r.binding, &r.cursor, &r.slot)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrStale
	}
	return r, err
}

// 调用时持有连接锁。核当前受信连接、原配置、原授权和原业务事实。
func (s *Store) switchBackContext(ctx context.Context, tx *sql.Tx, in SwitchBackChange) (SwitchBackContext, trackedRole, error) {
	var c SwitchBackContext
	r, err := readSwitchRole(tx, in.RoleKey)
	if err != nil {
		return c, r, err
	}
	if r.device == in.Local.Device || r.generation != 0 {
		return c, r, protocol.ErrDenied
	}
	w, denied, err := s.work(ctx, tx, WorkRef{TriggerID: r.trigger, TicketID: r.ticket})
	if err != nil || denied {
		return c, r, protocol.ErrDenied
	}
	b, _, err := loadBinding(ctx, tx, w.ID, r.role)
	if err != nil {
		return c, r, err
	}
	if b.Binding.Revision != r.binding || b.Binding.RunnerID != in.Local.Device || b.Binding.State != "bound" {
		return c, r, protocol.ErrDenied
	}
	if why, err := bindingReady(ctx, tx, b.Binding); err != nil || why != "" {
		return c, r, protocol.ErrUnknown
	}
	if _, why, err := bindingHold(ctx, tx, w.ID, r.role, r.binding); err != nil || why != "" {
		return c, r, protocol.ErrDenied
	}
	if why, err := s.siteReady(tx, r, in.Local, false); err != nil || why != "" {
		return c, r, protocol.ErrDenied
	}
	if why, err := subscriptionPath(b, in.Local, in.At); err != nil || why != "" {
		return c, r, protocol.ErrDenied
	}
	if _, err = switchBackActor(ctx, tx); err != nil {
		return c, r, err
	}
	c.RoleKey, c.Role, c.Device, c.Trigger, c.Ticket = r.RoleKey, r.role, in.Local.Device, r.trigger, r.ticket
	err = tx.QueryRow("SELECT session_ref FROM role_sessions WHERE role_ref=? AND device_id=? ORDER BY epoch DESC LIMIT 1", r.Ref, in.Local.Device).Scan(&c.LocalSession)
	if err != nil {
		return c, r, protocol.ErrDenied
	}
	e, err := loadEvent(ctx, tx, r.trigger)
	if err != nil {
		return c, r, err
	}
	c.Latest = e.Body
	if r.role == "router" {
		d := Dispatch{Target: provider.UsageTarget{Role: "router"}}
		var id string
		if err = tx.QueryRow("SELECT eval_id FROM evals WHERE attempt_id=?", r.attempt).Scan(&id); err != nil {
			return c, r, err
		}
		if err = d.authorize(ctx, tx, w, Preparation{Eval: EvalRef{EvalID: id, AttemptID: r.attempt}}); err != nil {
			return c, r, err
		}
		c.Instruction = d.PolicyRevision
		err = tx.QueryRow("SELECT coalesce(max(seq),0) FROM main_turns").Scan(&c.Cursor)
		c.Updates = c.Cursor
		return c, r, err
	}
	p, err := readRemoteControl(ctx, tx, in.Local.Device, in.Local.Generation, r.ticket)
	if err != nil {
		return c, r, err
	}
	if err = checkRemoteControl(ctx, tx, p, ""); err != nil {
		return c, r, err
	}
	var state string
	if err = tx.QueryRow("SELECT state FROM remote_sync WHERE device_id=? AND generation=? AND ticket_id=?", p.Device, p.Generation, p.Ticket).Scan(&state); err != nil {
		return c, r, err
	}
	if state != "ready" && state != "held" {
		return c, r, protocol.ErrUnknown
	}
	c.Control, c.Instruction = p.Ref(), p.Instruction
	a := &c.Assignment
	a.TicketID, a.Epoch, a.Instruction = r.ticket, r.Epoch, c.Instruction
	err = tx.QueryRow(`SELECT a.assignment_id,a.attempt_id,a.session_ref,a.runner_id,a.slot,w.workspace_id,w.base_ref,w.target,m.repository,m.scope,m.strength
 FROM assignments a JOIN workspace_bindings w ON w.ticket_id=a.ticket_id JOIN tickets t ON t.id=a.ticket_id JOIN mandates m ON m.id=t.mandate_id
 WHERE a.attempt_id=?`, r.attempt).Scan(&a.AssignmentID, &a.AttemptID, &a.Placement.SessionRef, &a.Placement.RunnerID, &a.Placement.Slot,
		&a.Workspace.ID, &a.Workspace.Base, &a.Workspace.Target, &a.Workspace.Repository, &a.Workspace.Scope, &a.Strength)
	if err != nil {
		return c, r, err
	}
	if err = currentWorker(tx, *a); err != nil {
		return c, r, err
	}
	d := Dispatch{TicketID: r.ticket}
	if err = d.inputPosition(tx); err != nil || d.Inputs.Unknown != 0 {
		return c, r, protocol.ErrUnknown
	}
	c.Cursor = d.Inputs.Cursor
	err = tx.QueryRow(`SELECT coalesce((SELECT progress_ref FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NOT NULL ORDER BY pos DESC LIMIT 1),''),
 coalesce((SELECT pending_ref FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NOT NULL ORDER BY pos DESC LIMIT 1),''),
 coalesce((SELECT max(seq) FROM main_turns WHERE ticket_id=?),0)`, r.ticket, r.ticket, r.ticket).Scan(&c.Progress, &c.Pending, &c.Updates)
	if err != nil {
		return c, r, err
	}
	if p.InputPosition > 0 {
		c.Latest = p.InstructionText
	}
	rows, err := tx.Query("SELECT pos,trigger_id,delivery,consumed_by IS NOT NULL FROM worker_inputs WHERE ticket_id=? ORDER BY pos", r.ticket)
	if err != nil {
		return c, r, err
	}
	for rows.Next() {
		var i SwitchInput
		if err = rows.Scan(&i.Position, &i.Trigger, &i.Delivery, &i.Consumed); err != nil {
			break
		}
		c.Inputs = append(c.Inputs, i)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return c, r, err
	}
	c.Calls, err = readRemoteCalls(ctx, tx, r.ticket)
	if err != nil {
		return c, r, err
	}
	for i, call := range c.Calls {
		if call.State == "planned" || call.State == "cancelled" {
			continue
		}
		var checked, receipt string
		err = tx.QueryRow(`SELECT state,receipt_ref FROM remote_checks WHERE device_id=? AND generation=? AND ticket_id=? AND call_id=? AND control_ref=?`,
			p.Device, p.Generation, p.Ticket, call.Call.CallID, p.Ref()).Scan(&checked, &receipt)
		if err != nil || checked == "unknown" || call.State == "completed" && (checked != "completed" || receipt != call.ResultRef) {
			return c, r, protocol.ErrUnknown
		}
		c.Calls[i].State = checked
	}
	return c, r, nil
}

// Prepare 在连接锁、工单锁和事务外同步上下文。最终条件提交再次核对，
// 更换会话不会改变工具原调用、原工作区写权、已处理输入或 Outbox。
func (s *Store) SwitchBack(ctx context.Context, in SwitchBackChange, prepare func(SwitchBackContext) (SwitchBackReady, error)) (SwitchBackResult, error) {
	var out SwitchBackResult
	if !in.ClockTrusted || in.At.IsZero() || !protocol.ValidRef(in.OperationID) || in.Ref == "" || in.Epoch <= 0 || in.Local.Generation <= 0 || prepare == nil {
		return out, protocol.ErrDenied
	}
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return out, protocol.ErrDenied
	}
	fp, err := managementFingerprint(ctx, actor, struct {
		Key    RoleKey
		Device string
	}{in.RoleKey, in.Local.Device})
	if err != nil {
		return out, err
	}
	gate, _ := s.switchBacks.LoadOrStore(in.OperationID, new(sync.Mutex))
	gate.(*sync.Mutex).Lock()
	defer gate.(*sync.Mutex).Unlock()
	var facts SwitchBackContext
	var r trackedRole
	var found bool
	s.links.Lock()
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := switchBackActor(ctx, tx); err != nil {
			return err
		}
		var err error
		out, found, err = switchBackReceipt(ctx, tx, in, actor, fp)
		if err != nil || found {
			return err
		}
		facts, r, err = s.switchBackContext(ctx, tx, in)
		return err
	})
	s.links.Unlock()
	if err != nil || found {
		return out, err
	}
	raw, _ := json.Marshal(facts)
	if len(raw) > 32<<10 {
		return SwitchBackResult{}, protocol.ErrUnknown
	}
	ready, err := prepare(facts.Clone())
	if err != nil {
		return SwitchBackResult{}, err
	}
	if !protocol.ValidRef(ready.Session) || ready.ContextRef != facts.Ref() ||
		ready.Mode != "synced" && ready.Mode != "rebuilt" ||
		ready.Mode == "synced" && ready.Session != facts.LocalSession ||
		ready.Mode == "rebuilt" && (ready.Session == facts.LocalSession || ready.Session == r.session) {
		return SwitchBackResult{}, protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	fence := s.fence(r.ticket)
	fence.Lock()
	defer fence.Unlock()
	err = s.write(ctx, func(tx *sql.Tx) error {
		actual, role, err := s.switchBackContext(ctx, tx, in)
		if err != nil {
			return err
		}
		if actual.Ref() != facts.Ref() {
			return protocol.ErrUnknown
		}
		a := facts.Assignment
		if role.role == "worker" {
			if err = endAttempt(tx, a); err != nil {
				return err
			}
			a.Placement = domain.Placement{RunnerID: in.Local.Device, SessionRef: ready.Session, Slot: role.slot}
			if err = startAttempt(tx, &a, domain.Running); err != nil {
				return err
			}
			// 已送达未处理的输入已在同步上下文中。保留送达，避免再次发送。
			if _, err = tx.Exec(`UPDATE worker_inputs SET session_ref=?,runner_id=? WHERE ticket_id=? AND consumed_by IS NULL AND delivery='delivered'`, ready.Session, in.Local.Device, role.ticket); err != nil {
				return err
			}
			role.Epoch, role.attempt, role.cursor = a.Epoch, a.AttemptID, facts.Cursor
			out.Assignment = a
		} else {
			var rev int64
			if err = tx.QueryRow("SELECT policy_rev FROM evals WHERE attempt_id=? AND status='running'", role.attempt).Scan(&rev); err != nil {
				return err
			}
			if _, err = tx.Exec("UPDATE evals SET status='unavailable',reason='manual_switch' WHERE attempt_id=?", role.attempt); err != nil {
				return err
			}
			event, err := loadEvent(ctx, tx, role.trigger)
			if err != nil {
				return err
			}
			assessment := &Assessment{Ref: EvalRef{rand.Text(), rand.Text()}, TriggerID: role.trigger, PolicyRev: rev, Event: event}
			if _, err = tx.Exec("INSERT INTO evals(eval_id,attempt_id,trigger_id,policy_rev,status,reason) VALUES(?,?,?,?,'running','manual_switch')", assessment.Ref.EvalID, assessment.Ref.AttemptID, role.trigger, rev); err != nil {
				return err
			}
			if err = tx.QueryRow("SELECT position FROM evals WHERE attempt_id=?", assessment.Ref.AttemptID).Scan(&role.Epoch); err != nil {
				return err
			}
			assessment.Position, role.attempt, role.cursor = role.Epoch, assessment.Ref.AttemptID, facts.Cursor
			out.Assessment = assessment
		}
		role.device, role.generation, role.session = in.Local.Device, in.Local.Generation, ready.Session
		if err = role.insert(tx); err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO session_switches VALUES(?,?,?,?,?,?,?,?,?,?,?,?)", in.OperationID, actor, fp, role.Ref, in.Epoch, role.Epoch, role.attempt, role.device, role.generation, ready.Mode, facts.Ref(), in.At.UnixNano())
		out.RoleKey, out.Current, out.State, out.Mode, out.Context = role.RoleKey, role.RoleKey, "switched", ready.Mode, facts
		return err
	})
	if err != nil {
		return SwitchBackResult{}, err
	}
	return out, nil
}
