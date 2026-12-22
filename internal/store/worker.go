package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"sync"

	"sovra/internal/protocol"
)

// 同一张单的实际本机接收与撤权必须有唯一顺序；不占用数据库写连接等待工具。
func (s *Store) fence(ticket int64) *sync.Mutex {
	v, _ := s.fences.LoadOrStore(ticket, new(sync.Mutex))
	return v.(*sync.Mutex)
}

func interruptWorkers(tx *sql.Tx) error {
	_, err := tx.Exec(`UPDATE tool_calls SET state='unknown' WHERE state='dispatching';
 UPDATE local_receipts SET state='unknown' WHERE state='dispatching';
 UPDATE tool_calls SET state='unconfirmed' WHERE state='running';
 UPDATE local_receipts SET state='unconfirmed' WHERE state='running';
 UPDATE assignments SET state='interrupted' WHERE state='active';
 UPDATE tickets SET phase='reconciling',epoch=epoch+1 WHERE phase='running'`)
	return err
}

func currentWorker(tx *sql.Tx, a protocol.Assignment) error {
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runnable_tickets t JOIN assignments a ON a.ticket_id=t.id
 JOIN mandates m ON m.id=t.mandate_id JOIN workspace_bindings b ON b.ticket_id=t.id
 WHERE t.id=? AND t.phase='running' AND m.status='valid' AND t.epoch=? AND t.instruction_rev=?
 AND NOT EXISTS(SELECT 1 FROM detached_roles WHERE attempt_id=a.attempt_id)
 AND a.assignment_id=? AND a.attempt_id=? AND a.epoch=t.epoch AND a.state='active'
 AND a.session_ref=? AND a.runner_id=? AND a.slot=?
 AND b.workspace_id=? AND b.base_ref=? AND b.target=? AND m.repository=? AND m.scope=? AND m.strength=?)`, a.TicketID, a.Epoch, a.Instruction,
		a.AssignmentID, a.AttemptID, a.Placement.SessionRef, a.Placement.RunnerID, a.Placement.Slot,
		a.Workspace.ID, a.Workspace.Base, a.Workspace.Target, a.Workspace.Repository, a.Workspace.Scope, a.Strength).Scan(&ok)
	if err == nil && !ok {
		return protocol.ErrDenied
	}
	return err
}

// Revoke 只供 Engine 提交已经核准的撤权，不是外部控制入口。已发生的调用不回滚。
func (s *Store) Revoke(ctx context.Context, id int64) error {
	f := s.fence(id)
	f.Lock()
	defer f.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		var mandate int64
		err := tx.QueryRow(`UPDATE tickets SET phase='stopped',epoch=epoch+1 WHERE id=? AND phase<>'stopped' RETURNING mandate_id`, id).Scan(&mandate)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE mandates SET status='revoked' WHERE id=?`, mandate); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE assignments SET state='revoked' WHERE ticket_id=? AND state='active'`, id); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE tool_calls SET state='cancelled' WHERE ticket_id=? AND state IN ('planned','recorded','queued')`, id)
		return err
	})
}

// 冲突必须单独提交审计，不能随错误回滚。校验顺序：当前权力 → 原业务键 → 消息/状态。
func (s *Store) withCall(ctx context.Context, c protocol.Call, fn func(*sql.Tx, string) error) error {
	fp := c.Fingerprint()
	var conflict bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, c.Assignment); err != nil {
			return err
		}
		if err := verifyRemoteAction(ctx, tx, c); err != nil {
			return err
		}
		if session, ok := ctx.Value(roleSessionContext{}).(roleSessionValue); ok {
			if session.check != nil && session.check() != nil {
				return ErrRoleSession
			}
			role := session.role
			if session.live != nil && session.live.Err() != nil {
				return ErrRoleSession
			}
			if role.Request.Target.Role != "worker" || role.Assignment != c.Assignment {
				return ErrRoleSession
			}
			if err := s.checkRoleSession(ctx, tx, role, true, false); err != nil {
				return err
			}
		}
		if err := reviewedOperation(tx, c, false); err != nil {
			return err
		}
		if !c.Allows(c.Operation) {
			return protocol.ErrDenied
		}
		var id, attempt, state string
		var saved []byte
		err := tx.QueryRow(`SELECT call_id,attempt_id,fingerprint,state FROM tool_calls WHERE ticket_id=? AND operation_id=?`, c.TicketID, c.Operation.ID).Scan(&id, &attempt, &saved, &state)
		switch {
		case errors.Is(err, sql.ErrNoRows) && c.CallID == "":
			return fn(tx, "")
		case err != nil:
			return err
		case !bytes.Equal(saved, fp[:]) || c.CallID != "" && c.CallID != id:
			err = protocol.ErrConflict
		case c.AttemptID != attempt:
			return protocol.ErrDenied
		default:
			err = fn(tx, state)
		}
		if !errors.Is(err, protocol.ErrConflict) {
			return err
		}
		conflict = true
		_, err = tx.Exec(`INSERT OR IGNORE INTO operation_conflicts VALUES(?,?,?,'id_conflict')`, c.TicketID, c.Operation.ID, fp[:])
		return err
	})
	if err == nil && conflict {
		return protocol.ErrConflict
	}
	return err
}

func (s *Store) PlanCall(ctx context.Context, a protocol.Assignment, op protocol.Operation) (protocol.Call, error) {
	return s.planCall(ctx, a, op, "", false)
}

func (s *Store) planCall(ctx context.Context, a protocol.Assignment, op protocol.Operation, target string, device bool) (protocol.Call, error) {
	c := protocol.Call{Assignment: a, Operation: op}
	fp := c.Fingerprint()
	err := s.withCall(ctx, c, func(tx *sql.Tx, state string) error {
		var remote bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM role_dispatch WHERE attempt_id=?)", a.AttemptID).Scan(&remote); err != nil {
			return err
		}
		if remote != device {
			return protocol.ErrDenied
		}
		if target != "" {
			if err := reviewedOperation(tx, c, true); err != nil {
				return err
			}
			var redirected bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM redirects r JOIN tool_calls c ON c.call_id=r.replacement_id WHERE c.ticket_id=? AND c.instruction_rev=?)", a.TicketID, a.Instruction).Scan(&redirected); err != nil {
				return err
			}
			if redirected {
				return protocol.ErrDenied
			}
		}
		if state != "" {
			var saved string
			if err := tx.QueryRow(`SELECT c.call_id,coalesce(b.target,'') FROM tool_calls c LEFT JOIN background_checks b ON b.call_id=c.call_id WHERE c.ticket_id=? AND c.operation_id=?`, a.TicketID, op.ID).Scan(&c.CallID, &saved); err != nil {
				return err
			}
			if target != saved {
				return protocol.ErrConflict
			}
			return nil
		}
		c.CallID = rand.Text()
		_, err := tx.Exec(`INSERT INTO tool_calls(call_id,ticket_id,operation_id,attempt_id,instruction_rev,action,expected_ref,parameter_ref,fingerprint,state)
 VALUES(?,?,?,?,?,?,?,?,?,'planned')`, c.CallID, a.TicketID, op.ID, a.AttemptID, a.Instruction, op.Action, op.Expected, op.Parameter, fp[:])
		if err == nil && target != "" {
			if _, err = tx.Exec("INSERT INTO background_checks(call_id,target) VALUES(?,?)", c.CallID, target); err == nil {
				_, err = tx.Exec("UPDATE tool_calls SET state='queued' WHERE call_id=?", c.CallID)
			}
		}
		return err
	})
	if err != nil {
		return protocol.Call{}, err
	}
	return c, nil
}

func (s *Store) RecordLocal(ctx context.Context, r protocol.Receipt) error {
	c := r.Call
	if c.CallID == "" || r.MessageID == "" {
		return protocol.ErrDenied
	}
	fp := c.Fingerprint()
	return s.withCall(ctx, c, func(tx *sql.Tx, state string) error {
		var existing string
		err := tx.QueryRow(`SELECT call_id FROM local_messages WHERE message_id=?`, r.MessageID).Scan(&existing)
		if err == nil && existing != c.CallID {
			return protocol.ErrConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if state == "planned" {
			if _, err = tx.Exec(`INSERT INTO local_receipts(ticket_id,operation_id,call_id,fingerprint,state) VALUES(?,?,?,?,'recorded')`, c.TicketID, c.Operation.ID, c.CallID, fp[:]); err != nil {
				return err
			}
			if _, err = tx.Exec(`UPDATE tool_calls SET state='recorded' WHERE call_id=?`, c.CallID); err != nil {
				return err
			}
		} else {
			var saved []byte
			if err = tx.QueryRow(`SELECT fingerprint FROM local_receipts WHERE call_id=?`, c.CallID).Scan(&saved); err != nil || !bytes.Equal(fp[:], saved) {
				return protocol.ErrUnknown
			}
		}
		_, err = tx.Exec(`INSERT INTO local_messages VALUES(?,?) ON CONFLICT DO NOTHING`, r.MessageID, c.CallID)
		return err
	})
}

func (s *Store) CallState(ctx context.Context, id string) (string, error) {
	var state string
	err := s.reader.QueryRowContext(ctx, "SELECT state FROM tool_calls WHERE call_id=?", id).Scan(&state)
	return state, err
}

func setCallState(tx *sql.Tx, id, state, result string) error {
	if _, err := tx.Exec(`UPDATE tool_calls SET state=?,result_ref=? WHERE call_id=?`, state, result, id); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE local_receipts SET state=?,result_ref=? WHERE call_id=?`, state, result, id)
	return err
}

func (s *Store) DispatchLocal(ctx context.Context, r protocol.Receipt, effect func() (string, error)) error {
	c := r.Call
	if c.CallID == "" || r.MessageID == "" {
		return protocol.ErrDenied
	}
	action, _ := ctx.Value(workspaceKey{}).(*WorkspaceAction)
	if action != nil {
		s.links.Lock()
		online := s.connected(action.Binding.DeviceID, action.Binding.Generation)
		s.links.Unlock()
		if !online {
			return protocol.ErrDenied
		}
	}
	fp := c.Fingerprint()
	f := s.fence(c.TicketID)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	err := s.withCall(ctx, c, func(tx *sql.Tx, state string) error {
		if state == "completed" {
			return protocol.ErrConsumed
		}
		if err := checkRedirect(tx, c); err != nil {
			return err
		}
		var blocked bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND (state IN ('dispatching','unknown','unconfirmed') OR (state='running' AND ?='edit')))`, c.TicketID, c.Operation.Action).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return protocol.ErrUnknown
		}
		var recorded bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM local_receipts r JOIN local_messages m ON m.call_id=r.call_id
 WHERE m.message_id=? AND r.call_id=? AND r.state='recorded' AND r.fingerprint=?)`, r.MessageID, c.CallID, fp[:]).Scan(&recorded)
		if err != nil {
			return err
		}
		if !recorded || state != "recorded" {
			return protocol.ErrDenied
		}
		if err := verifyWriter(ctx, tx, c, action); err != nil {
			return err
		}
		return setCallState(tx, c.CallID, "dispatching", "")
	})
	if err != nil {
		return err
	}
	// 提交后至回写之间的任何中断均按未知处理；不从登记回执推断成功。
	result, runErr := effect()
	state := "completed"
	if runErr != nil || result == "" {
		state = "unknown"
		result = ""
		runErr = errors.Join(protocol.ErrUnknown, runErr)
	}
	err = s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		if action != nil && state == "completed" && c.Operation.Action == protocol.Edit {
			if action.Next == "" {
				return protocol.ErrUnknown
			}
			var epoch int64
			if err := tx.QueryRow("UPDATE workspace_writers SET content_ref=?,writer_epoch=writer_epoch+1 WHERE ticket_id=? AND writer_epoch=? RETURNING writer_epoch", action.Next, c.TicketID, action.Binding.WriterEpoch).Scan(&epoch); err != nil {
				return err
			}
		}
		return setCallState(tx, c.CallID, state, result)
	})
	return errors.Join(runErr, err)
}

// AwaitingAssignment 用于恢复分流，不能代替 Assign 中的写事务复核。
func (s *Store) AwaitingAssignment(ctx context.Context, ticket int64) (bool, error) {
	if s.snapshotID != "" {
		return false, ErrRestoring
	}
	s.priority.RLock()
	defer s.priority.RUnlock()
	if s.pendingStops[ticket] {
		return false, nil
	}
	var pending bool
	err := s.reader.QueryRowContext(ctx, `SELECT t.phase='queued' AND t.pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold) AND m.status='valid' FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=?`, ticket).Scan(&pending)
	return pending, err
}
