package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// Redirect 仅处理已定位的原单人工改令。旧计划、消费位置、主会话通知和
// 新验证意图一同提交，向原设备请求退出发生在提交以后。
func (s *Store) Redirect(ctx context.Context, a protocol.Assignment, p Progress, original string, signal func() bool) (protocol.Call, error) {
	f := s.fence(a.TicketID)
	f.Lock()
	defer f.Unlock()
	s.sourceGate.RLock()
	defer s.sourceGate.RUnlock()
	var state string
	next := protocol.Call{Assignment: a}
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		rev, policy, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		e, err := loadEvent(ctx, tx, p.TriggerID)
		if err != nil {
			return err
		}
		if e.Kind != domain.Comment || e.Strength != domain.Patch || a.Strength != domain.Patch || domain.Gate(policy, e, domain.History{Owned: true}).Route != domain.FollowUp {
			return protocol.ErrDenied
		}
		// 重投只取同一原调用和当前修订，不能用另一个目标替换已生效的决定。
		err = tx.QueryRow(`SELECT c.call_id,c.operation_id,c.expected_ref,old.state FROM redirects r JOIN tool_calls old ON old.call_id=r.original_id
 JOIN tool_calls c ON c.call_id=r.replacement_id JOIN worker_inputs i USING(trigger_id)
 WHERE r.trigger_id=? AND r.original_id=? AND i.pos=? AND i.consumed_by=? AND c.ticket_id=? AND c.instruction_rev=?`,
			p.TriggerID, original, p.Position, a.AttemptID, a.TicketID, a.Instruction).Scan(&next.CallID, &next.Operation.ID, &next.Operation.Expected, &state)
		if err == nil {
			next.Operation.Action = protocol.Verify
			if state != "unconfirmed" {
				state = ""
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		err = tx.QueryRow(`SELECT c.expected_ref FROM tool_calls c JOIN background_checks b USING(call_id)
 WHERE c.call_id=? AND c.ticket_id=? AND c.attempt_id=? AND c.instruction_rev=? AND b.target='full'`, original, a.TicketID, a.AttemptID, a.Instruction).Scan(&next.Operation.Expected)
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.ErrDenied
		}
		if err != nil {
			return err
		}
		if err = consumeInput(tx, a, p); err != nil {
			return err
		}
		state, err = cancelCheck(tx, a, original)
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE tool_calls SET state='cancelled' WHERE ticket_id=? AND instruction_rev=? AND state IN ('planned','recorded')`, a.TicketID, a.Instruction); err != nil {
			return err
		}
		if _, err = tx.Exec(`UPDATE local_receipts SET state='cancelled' WHERE ticket_id=? AND state='recorded' AND call_id IN (SELECT call_id FROM tool_calls WHERE state='cancelled')`, a.TicketID); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE tickets SET instruction_rev=instruction_rev+1 WHERE id=?", a.TicketID); err != nil {
			return err
		}
		next.Instruction++
		next.CallID = rand.Text()
		next.Operation.ID = fmt.Sprintf("redirect-%d", p.TriggerID)
		next.Operation.Action = protocol.Verify
		fp := next.Fingerprint()
		if _, err = tx.Exec(`INSERT INTO tool_calls(call_id,ticket_id,operation_id,attempt_id,instruction_rev,action,expected_ref,parameter_ref,fingerprint,state)
 VALUES(?,?,?,?,?,'verify',?,'',?,'planned')`, next.CallID, a.TicketID, next.Operation.ID, a.AttemptID, next.Instruction, next.Operation.Expected, fp[:]); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE worker_inputs SET instruction_rev=?,pending_ref=? WHERE trigger_id=?", next.Instruction, next.CallID, p.TriggerID); err != nil {
			return err
		}
		var turn int64
		if err = tx.QueryRow("INSERT INTO main_turns(trigger_id,ticket_id,outcome,result_ref) VALUES(?,?,'redirect',?) RETURNING seq", p.TriggerID, a.TicketID, next.CallID).Scan(&turn); err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO redirects VALUES(?,?,?,?,?)", p.TriggerID, original, next.CallID, rev, turn)
		return err
	})
	if err != nil {
		return protocol.Call{}, err
	}
	if state == "unconfirmed" {
		return next, protocol.ErrUnknown
	}
	if state != "" {
		err = s.signalCheck(context.WithoutCancel(ctx), state, original, signal)
	}
	return next, err
}

// 原验证未决或有更新的人工输入时，不能提前执行改令下的目标验证。
func checkRedirect(tx *sql.Tx, c protocol.Call) error {
	if c.Operation.Action != protocol.Verify {
		return nil
	}
	var blocked bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM redirects r JOIN tool_calls old ON old.call_id=r.original_id
 JOIN tool_calls n ON n.call_id=r.replacement_id WHERE n.ticket_id=? AND n.instruction_rev=?
 AND (n.call_id<>? OR old.state NOT IN ('completed','cancelled') OR EXISTS(
 SELECT 1 FROM worker_inputs WHERE ticket_id=n.ticket_id AND consumed_by IS NULL)))`, c.TicketID, c.Instruction, c.CallID).Scan(&blocked)
	if err == nil && blocked {
		return protocol.ErrUnknown
	}
	return err
}
