package store

import (
	"context"
	"database/sql"
	"errors"

	"sovra/internal/protocol"
)

type BackgroundState struct {
	Target, Execution, Cancellation, Verdict, ResultRef string
}

func (s *Store) BackgroundState(ctx context.Context, id int64, call string) (BackgroundState, error) {
	var b BackgroundState
	err := s.reader.QueryRowContext(ctx, `SELECT b.target,c.state,b.cancellation,b.verdict,coalesce(c.result_ref,'')
 FROM tool_calls c JOIN background_checks b USING(call_id) WHERE c.ticket_id=? AND c.call_id=?`, id, call).Scan(&b.Target, &b.Execution, &b.Cancellation, &b.Verdict, &b.ResultRef)
	return b, err
}

func (s *Store) QueueCheck(ctx context.Context, a protocol.Assignment, op protocol.Operation, target string) (protocol.Call, error) {
	if op.Action != protocol.Verify || (target != "full" && target != "independent") {
		return protocol.Call{}, protocol.ErrDenied
	}
	return s.planCall(ctx, a, op, target, false)
}

func (s *Store) QueueDevice(ctx context.Context, a protocol.Assignment, op protocol.Operation) (protocol.Call, error) {
	if op.Action != protocol.Verify {
		return protocol.Call{}, protocol.ErrDenied
	}
	return s.planCall(ctx, a, op, "independent", true)
}

// ClaimCheck 交付前落账。接收端必须只做有界启动，不能在回调内等待退出。
func (s *Store) ClaimCheck(ctx context.Context, c protocol.Call, start func(string) bool) error {
	return s.claimCheck(ctx, c, start, nil, 0)
}

func (s *Store) claimCheck(ctx context.Context, c protocol.Call, start func(string) bool, link *deviceLink, limit int) error {
	if c.CallID == "" || start == nil {
		return protocol.ErrDenied
	}
	f := s.fence(c.TicketID)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	var target string
	err := s.withCall(ctx, c, func(tx *sql.Tx, state string) error {
		if state != "queued" {
			return protocol.ErrConsumed
		}
		if err := verifyClaim(tx, c, link, limit); err != nil {
			return err
		}
		var blocked bool
		err := tx.QueryRow(`SELECT target,EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('unknown','dispatching','unconfirmed'))
 FROM background_checks WHERE call_id=? AND cancellation='none'`, c.TicketID, c.CallID).Scan(&target, &blocked)
		if err != nil {
			return err
		}
		if blocked {
			return protocol.ErrUnknown
		}
		fp := c.Fingerprint()
		if _, err = tx.Exec("INSERT INTO local_receipts(ticket_id,operation_id,call_id,fingerprint,state) VALUES(?,?,?,?,'running')", c.TicketID, c.Operation.ID, c.CallID, fp[:]); err != nil {
			return err
		}
		return setCallState(tx, c.CallID, "running", "")
	})
	if err != nil {
		return err
	}
	if !start(target) {
		return errors.Join(protocol.ErrUnknown, s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error { return setCallState(tx, c.CallID, "unconfirmed", "") }))
	}
	return nil
}

// FinishCheck 仅允许执行端补记原操作，即使指令已变化。失联没有终态证据。
func (s *Store) FinishCheck(ctx context.Context, fact protocol.Fact) error {
	c := fact.Call
	if c.CallID == "" || c.Operation.Action != protocol.Verify {
		return protocol.ErrDenied
	}
	lock := s.fence(c.TicketID)
	lock.Lock()
	defer lock.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		fp := c.Fingerprint()
		var state string
		err := tx.QueryRow(`SELECT state FROM tool_calls JOIN background_checks USING(call_id)
 WHERE ticket_id=? AND call_id=? AND attempt_id=? AND fingerprint=?`, c.TicketID, c.CallID, c.AttemptID, fp[:]).Scan(&state)
		if err != nil {
			return err
		}
		if state != "running" && state != "unconfirmed" {
			return protocol.ErrConsumed
		}
		if fact.Version != c.Operation.Expected || (fact.Verdict != "passed" && fact.Verdict != "failed" && fact.Verdict != "terminated") {
			return setCallState(tx, c.CallID, "unconfirmed", "")
		}
		if _, err = tx.Exec("UPDATE background_checks SET verdict=? WHERE call_id=?", fact.Verdict, c.CallID); err != nil {
			return err
		}
		return setCallState(tx, c.CallID, "completed", fact.Ref())
	})
}

func cancelCheck(tx *sql.Tx, a protocol.Assignment, id string) (string, error) {
	var state, cancel string
	err := tx.QueryRow(`SELECT c.state,b.cancellation FROM tool_calls c JOIN background_checks b USING(call_id)
 WHERE c.call_id=? AND c.ticket_id=? AND c.attempt_id=? AND c.instruction_rev=?`, id, a.TicketID, a.AttemptID, a.Instruction).Scan(&state, &cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", protocol.ErrDenied
	}
	if err != nil {
		return "", err
	}
	if state == "completed" || state == "cancelled" || cancel == "acknowledged" {
		return "", nil
	}
	if state == "queued" {
		if err = setCallState(tx, id, "cancelled", ""); err != nil {
			return "", err
		}
		_, err = tx.Exec("UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?", id)
		return "", err
	}
	if state != "running" && state != "unconfirmed" {
		return "", protocol.ErrDenied
	}
	_, err = tx.Exec("UPDATE background_checks SET cancellation='requested' WHERE call_id=?", id)
	return state, err
}

// 只操作本单当前尝试的独占验证。正常退出信号送达不代表进程退出。
func (s *Store) CancelCheck(ctx context.Context, a protocol.Assignment, id string, signal func() bool) error {
	f := s.fence(a.TicketID)
	f.Lock()
	defer f.Unlock()
	var state string
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		var err error
		state, err = cancelCheck(tx, a, id)
		return err
	})
	if err != nil || state == "" {
		return err
	}
	return s.signalCheck(context.WithoutCancel(ctx), state, id, signal)
}

func (s *Store) signalCheck(ctx context.Context, state, id string, signal func() bool) error {
	if state != "running" || signal == nil || !signal() {
		return errors.Join(protocol.ErrUnknown, s.write(ctx, func(tx *sql.Tx) error { return setCallState(tx, id, "unconfirmed", "") }))
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?", id)
		return err
	})
}
