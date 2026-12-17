package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// SQLite 在同一事务恢复原表。先核对控制、归属、消费位置与待发关联；
// 不通过重新插入输入或待发来重建队列。任一断链都不能开始新尝试。
func checkContinuity(tx *sql.Tx) error {
	var broken bool
	err := tx.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM tickets t LEFT JOIN pauses p ON p.ticket_id=t.id AND p.state='open'
 WHERE t.pause_id<>coalesce(p.pause_id,'') OR t.paused_by<>coalesce(p.opened_by,'')
 UNION ALL
 SELECT 1 FROM worker_inputs i LEFT JOIN assignments a ON a.attempt_id=i.consumed_by
 WHERE i.consumed_by IS NOT NULL AND (i.delivery<>'delivered' OR a.ticket_id<>i.ticket_id)
 UNION ALL
 SELECT 1 FROM worker_inputs GROUP BY ticket_id
 HAVING min(pos)<>1 OR count(*)<>max(pos) OR count(consumed_by)<>coalesce(max(pos) FILTER(WHERE consumed_by IS NOT NULL),0)
 UNION ALL
 SELECT 1 FROM outbox o JOIN main_turns u ON u.seq=o.turn
 WHERE o.ticket_id IS NOT u.ticket_id OR o.trigger_id<>u.trigger_id
 UNION ALL
 SELECT 1 FROM attention_content c JOIN outbox o USING(key) LEFT JOIN questions q ON q.question_id=c.question_id
 WHERE o.kind NOT IN ('request_confirmation','status_answer','question') OR
 (o.kind='question' AND (q.question_id IS NULL OR q.ticket_id IS NOT o.ticket_id OR q.trigger_id<>o.trigger_id)))`).Scan(&broken)
	if err == nil && broken {
		return errors.New("暂停、输入或回复归属不一致")
	}
	return err
}

type Restart struct {
	Ticket, Epoch int64
	Phase         string
	Workspace     protocol.Workspace
	Inputs        []Input
	Calls         []string
}

// 只读原会话和操作的身份。核对端不需要取得原始正文。
func (s *Store) Restart(ctx context.Context, id int64) (Restart, error) {
	r := Restart{Ticket: id}
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT t.epoch,CASE WHEN m.status<>'valid' THEN 'stopped' WHEN t.pause_id<>'' THEN 'paused'
 WHEN EXISTS(SELECT 1 FROM global_hold) THEN 'global' ELSE t.phase END,
 coalesce(b.workspace_id,''),coalesce(b.base_ref,''),coalesce(b.target,''),m.repository,m.scope
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id LEFT JOIN workspace_bindings b ON b.ticket_id=t.id WHERE t.id=?`, id).Scan(&r.Epoch, &r.Phase, &r.Workspace.ID, &r.Workspace.Base, &r.Workspace.Target, &r.Workspace.Repository, &r.Workspace.Scope)
		if err != nil || r.Phase != "reconciling" {
			return err
		}
		rows, err := tx.Query(`SELECT pos,trigger_id,session_ref,runner_id,failures FROM worker_inputs
 WHERE ticket_id=? AND delivery='unknown' AND consumed_by IS NULL ORDER BY pos`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			i := Input{TicketID: id, Delivery: "unknown"}
			if err = rows.Scan(&i.Position, &i.TriggerID, &i.Session, &i.Runner, &i.Failures); err != nil {
				return err
			}
			r.Inputs = append(r.Inputs, i)
		}
		if err = rows.Err(); err != nil {
			return err
		}
		calls, err := tx.Query("SELECT call_id FROM tool_calls WHERE ticket_id=? AND state IN ('unknown','unconfirmed') ORDER BY rowid", id)
		if err != nil {
			return err
		}
		defer calls.Close()
		for calls.Next() {
			var call string
			if err = calls.Scan(&call); err != nil {
				return err
			}
			r.Calls = append(r.Calls, call)
		}
		return calls.Err()
	})
	return r, err
}

// 只有原会话明确证明未收才安排重投。已收到也不能推进游标。
func (s *Store) ReconcileInput(ctx context.Context, i Input, result InputResult, now time.Time) error {
	if i.Failures < 0 || result != Received && result != Missing {
		return protocol.ErrUnknown
	}
	var retry int64
	delivery := "delivered"
	if result == Missing {
		if now.IsZero() {
			return protocol.ErrDenied
		}
		delivery = "pending"
		retry = now.Add(time.Second * time.Duration(min(60, 2<<min(5, i.Failures)))).UnixNano()
		i.Failures++
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE worker_inputs SET delivery=?,retry_ns=?,failures=? WHERE ticket_id=? AND pos=? AND trigger_id=?
 AND session_ref=? AND runner_id=? AND consumed_by IS NULL AND delivery='unknown'`, delivery, retry, i.Failures, i.TicketID, i.Position, i.TriggerID, i.Session, i.Runner)
		return err
	})
}

// 只接收可信设备查到的终态。未明写入不能凭文件相似或超时推断完成。
func (s *Store) ReconcileCall(ctx context.Context, id int64, key string, fact protocol.Fact) error {
	c := fact.Call
	if c.TicketID != id || key != c.CallID || !digestPattern.MatchString(fact.DataDigest) || fact.Version == "" {
		return protocol.ErrDenied
	}
	var check bool
	if err := s.reader.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM background_checks WHERE call_id=?)", key).Scan(&check); err != nil {
		return err
	}
	if check {
		return s.FinishCheck(ctx, fact)
	}
	f := s.fence(id)
	f.Lock()
	defer f.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		fp := c.Fingerprint()
		var completed bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls t JOIN local_receipts l USING(call_id)
 WHERE t.ticket_id=? AND t.call_id=? AND t.attempt_id=? AND t.fingerprint=? AND t.state='completed'
 AND t.result_ref=? AND l.state='completed' AND l.fingerprint=t.fingerprint AND l.result_ref=t.result_ref)`, id, key, c.AttemptID, fp[:], fact.Ref()).Scan(&completed); err != nil {
			return err
		}
		if completed {
			return nil
		}
		var ok bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls t JOIN local_receipts l USING(call_id)
 WHERE t.ticket_id=? AND t.call_id=? AND t.attempt_id=? AND t.fingerprint=? AND l.fingerprint=t.fingerprint
 AND t.state='unknown' AND l.state='unknown')`, id, key, c.AttemptID, fp[:]).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return protocol.ErrDenied
		}
		return setCallState(tx, key, "completed", fact.Ref())
	})
}

func (s *Store) RestartAttempt(ctx context.Context, r Restart, limit int) (protocol.Assignment, string, error) {
	var next protocol.Assignment
	var reason string
	f := s.fence(r.Ticket)
	f.Lock()
	defer f.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		reason, err = s.holdReason(ctx, tx, r.Ticket)
		if err != nil || reason != "" {
			return err
		}
		var valid, unknown bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runnable_tickets WHERE id=? AND phase='reconciling' AND epoch=? AND NOT EXISTS(SELECT 1 FROM detached_roles WHERE ticket_id=runnable_tickets.id)),
 EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND delivery='unknown')`, r.Ticket, r.Epoch, r.Ticket).Scan(&valid, &unknown)
		if err != nil {
			return err
		}
		if !valid || unknown {
			reason = "state_changed"
			return nil
		}
		a, hold, err := continuation(tx, r.Ticket, limit)
		if err != nil {
			return err
		}
		if hold != "" {
			reason = hold
			return nil
		}
		if a.Workspace != r.Workspace {
			return protocol.ErrDenied
		}
		// 未交付的旧计划失去执行者，保留原业务键，不由恢复路径自动补跑。
		if _, err = tx.Exec("UPDATE local_receipts SET state='cancelled' WHERE ticket_id=? AND state='recorded'", r.Ticket); err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE tool_calls SET state='cancelled' WHERE ticket_id=? AND state IN ('planned','queued','recorded')", r.Ticket); err != nil {
			return err
		}
		if err = startAttempt(tx, &a, domain.Reconciling); err != nil {
			return err
		}
		next = a
		return nil
	})
	if err != nil {
		return protocol.Assignment{}, "", err
	}
	return next, reason, nil
}
