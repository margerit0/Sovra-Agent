package store

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"reflect"

	"sovra/internal/protocol"
)

// 原设备来自已提交的交接决定，操作、版本和终态沿用 F03 的同一份记录。
type DeviceStep struct {
	Ticket, Instruction                                                   int64
	CallID, Device, Operation, Version, State, Reason, Verdict, ResultRef string
}

const deviceStepFrom = ` FROM tool_calls t JOIN background_checks b USING(call_id)
 JOIN role_dispatch d ON d.attempt_id=t.attempt_id JOIN continuations h ON h.decision_ref=d.decision_ref
 JOIN losses l ON l.loss_id=h.loss_id JOIN workspace_bindings w ON w.ticket_id=t.ticket_id `

func (s *Store) DeviceStep(ctx context.Context, ticket int64, call string) (DeviceStep, error) {
	var step DeviceStep
	err := s.reader.QueryRowContext(ctx, `SELECT t.ticket_id,t.instruction_rev,t.call_id,l.device_id,t.operation_id,t.expected_ref,t.state,
 CASE WHEN t.state='queued' THEN 'waiting_device' WHEN t.state IN ('unknown','unconfirmed') THEN 'outcome_unknown' ELSE '' END,
 b.verdict,coalesce(t.result_ref,'')`+deviceStepFrom+" WHERE t.ticket_id=? AND t.call_id=?", ticket, call).Scan(&step.Ticket, &step.Instruction, &step.CallID, &step.Device, &step.Operation, &step.Version, &step.State, &step.Reason, &step.Verdict, &step.ResultRef)
	return step, err
}

// 只供同机有界收件。同步及版本核对来自受信执行端，不能从控制消息解码。
type DeviceReady struct {
	Connection net.Conn
	Workspace  protocol.Workspace
	Version    string
	Synced     bool
	Limit      int
}

func (*DeviceReady) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

func (s *Store) ClaimDevice(ctx context.Context, c protocol.Call, ready DeviceReady, start func(string) bool) error {
	if !ready.Synced || ready.Version != c.Operation.Expected || ready.Workspace != c.Workspace || ready.Limit <= 0 {
		return protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[ready.Connection]
	if !ok || link.generation == 0 {
		return protocol.ErrDenied
	}
	return s.claimCheck(ctx, c, start, &link, ready.Limit)
}

func verifyClaim(tx *sql.Tx, c protocol.Call, link *deviceLink, limit int) error {
	var remote bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM role_dispatch WHERE attempt_id=?)", c.AttemptID).Scan(&remote); err != nil {
		return err
	}
	if !remote && link == nil {
		return nil
	}
	if !remote || link == nil {
		return protocol.ErrDenied
	}
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1`+deviceStepFrom+`
 JOIN device_connections p ON p.device_id=l.device_id JOIN devices v ON v.device_id=p.device_id AND v.trust_rev=p.trust_rev
 WHERE t.call_id=? AND p.device_id=? AND p.generation=? AND p.generation>l.generation AND p.state='online'
 AND v.disabled_at IS NULL AND v.cert_ref=? AND EXISTS(SELECT 1 FROM json_each(p.capabilities,'$.workspace_refs') WHERE value=w.workspace_id)
 AND NOT EXISTS(SELECT 1 FROM control_messages m WHERE m.device_id=p.device_id AND m.generation=p.generation AND kind='offline_notice')
 AND NOT EXISTS(SELECT 1 FROM losses n WHERE n.device_id=p.device_id AND n.generation=p.generation)
 AND NOT EXISTS(SELECT 1 FROM worker_inputs i WHERE i.ticket_id=t.ticket_id AND i.consumed_by IS NULL)
 AND NOT EXISTS(SELECT 1 FROM tool_calls k WHERE k.ticket_id=t.ticket_id AND k.state IN ('running','unknown','dispatching','unconfirmed')))`, c.CallID, link.ID, link.generation, link.CertRef).Scan(&ok)
	if err != nil {
		return err
	}
	if !ok {
		return protocol.ErrDenied
	}
	if c.Placement.Slot != "" {
		return nil
	}
	// 等待领取时不占位。开始后台验证前在同一写事务重新争取普通名额。
	err = tx.QueryRow(`UPDATE assignments SET slot='ordinary' WHERE attempt_id=? AND state='active' AND slot=''
 AND (SELECT count(*) FROM assignments WHERE state='active' AND slot='ordinary')<
 min(?,coalesce((SELECT slots FROM control_limits ORDER BY revision DESC LIMIT 1),?)) RETURNING 1`, c.AttemptID, limit, limit).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ErrDenied
	}
	return err
}

// 披露历史摘要前再读不可变来源、现行绑定、当前领单者和权限。
func (s *Store) CheckHistory(ctx context.Context, a protocol.Assignment, expected HandoffFacts, receive func()) error {
	if s.snapshotID != "" || receive == nil || a.TicketID != expected.Work.TicketID || expected.Target.Role != "worker" || expected.BindingState != "bound" || expected.PauseReason != "" {
		return ErrHandoffTarget
	}
	return s.transactThen(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		var ok bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM role_dispatch JOIN role_sessions USING(attempt_id)
 WHERE attempt_id=? AND role='worker' AND binding_rev=? AND device_id=?)`, a.AttemptID, expected.Target.BindingRevision, a.Placement.RunnerID).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return ErrHandoffTarget
		}
		got, err := s.handoffFacts(ctx, tx, WorkRef{TicketID: a.TicketID}, expected.Target)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, expected) {
			return ErrHandoffFacts
		}
		return nil
	}, receive)
}

// ParkDevice 与领取、输入和控制变更争用同一写事务。仅余设备步骤时才释放名额。
func (s *Store) ParkDevice(ctx context.Context, c protocol.Call) error {
	return s.withCall(ctx, c, func(tx *sql.Tx, state string) error {
		if state != "queued" || c.CallID == "" {
			return protocol.ErrDenied
		}
		var ok bool
		err := tx.QueryRow(`UPDATE assignments SET slot='' WHERE attempt_id=? AND state='active'
 AND EXISTS(SELECT 1 FROM role_dispatch WHERE attempt_id=?)
 AND NOT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NULL)
 AND NOT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('running','dispatching','planned'))
 RETURNING 1`, c.AttemptID, c.AttemptID, c.TicketID, c.TicketID).Scan(&ok)
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.ErrDenied
		}
		return err
	})
}
