package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// Gate 已核实当前来源和请求人，仍须匹配原 Mandate 的范围与上限。
func ownInput(tx *sql.Tx, o *Outcome) error {
	err := tx.QueryRow(`INSERT INTO worker_inputs(ticket_id,pos,trigger_id)
 SELECT t.id,1+coalesce((SELECT max(pos) FROM worker_inputs WHERE ticket_id=t.id),0),r.id
 FROM triggers r JOIN triggers origin ON origin.source=r.source AND origin.repository=r.repository AND origin.thread=r.thread
 JOIN decisions d ON d.trigger_id=origin.id JOIN mandates m ON m.decision_id=d.id JOIN tickets t ON t.mandate_id=m.id
 WHERE r.id=? AND (m.requester=r.author_id OR (r.kind='comment' AND EXISTS(
 SELECT 1 FROM policy_versions p WHERE p.revision=? AND p.requester=m.requester AND json_extract(p.conditions,'$.Reviewer')=r.author_id))) AND m.scope=r.scope AND m.strength>=r.strength
 AND m.status='valid' AND t.phase NOT IN ('closed','stopped') RETURNING ticket_id`, o.TriggerID, o.PolicyRev).Scan(&o.TicketID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

type Input struct {
	TicketID, Position, TriggerID int64
	Session, Runner, Delivery     string
	Failures                      int
	RetryNS                       int64
	Event                         domain.Event
}
type Checkpoint struct {
	Cursor, Instruction int64
	Progress, Pending   string
	Calls               []string
}

// 未决调用从原操作账本取同一快照，避免在游标提交和退出之间复制过期状态。
func (s *Store) WorkerCheckpoint(ctx context.Context, id int64) (Checkpoint, error) {
	var c Checkpoint
	tx, err := s.reader.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	err = tx.QueryRowContext(ctx, `SELECT coalesce(i.pos,0),t.instruction_rev,coalesce(i.progress_ref,''),coalesce(i.pending_ref,'')
 FROM tickets t LEFT JOIN worker_inputs i ON i.ticket_id=t.id AND i.consumed_by IS NOT NULL
 WHERE t.id=? ORDER BY i.pos DESC LIMIT 1`, id).Scan(&c.Cursor, &c.Instruction, &c.Progress, &c.Pending)
	if err != nil {
		return c, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT call_id FROM tool_calls WHERE ticket_id=? AND state NOT IN ('completed','cancelled') ORDER BY rowid`, id)
	if err != nil {
		return c, err
	}
	defer rows.Close()
	for rows.Next() {
		var call string
		if err = rows.Scan(&call); err != nil {
			return c, err
		}
		c.Calls = append(c.Calls, call)
	}
	return c, rows.Err()
}

type InputResult string

const (
	Received  InputResult = "delivered"
	Missing   InputResult = "missing"
	Uncertain InputResult = "unknown"
)

// TransferInput 在本机接收边界串行核权。先写未知，崩溃后只能向记录中的原会话查证。
// 接收端仅交接或查历史，不在此锁内执行 Worker 轮次。
func (s *Store) TransferInput(ctx context.Context, a protocol.Assignment, pos int64, now time.Time, transfer func(Input, bool) InputResult) (Input, error) {
	var i Input
	if a.Placement.SessionRef == "" || transfer == nil {
		return i, protocol.ErrDenied
	}
	f := s.fence(a.TicketID)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		err := tx.QueryRow(`SELECT ticket_id,pos,trigger_id,delivery,session_ref,runner_id,failures,retry_ns FROM worker_inputs
 WHERE ticket_id=? AND pos=? AND consumed_by IS NULL
 AND NOT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND pos<? AND delivery<>'delivered')`, a.TicketID, pos, a.TicketID, pos).Scan(&i.TicketID, &i.Position, &i.TriggerID, &i.Delivery, &i.Session, &i.Runner, &i.Failures, &i.RetryNS)
		if err != nil {
			return err
		}
		i.Event, err = loadEvent(ctx, tx, i.TriggerID)
		if err != nil {
			return err
		}
		if i.Delivery != "pending" {
			return nil
		}
		if now.UnixNano() < i.RetryNS {
			return protocol.ErrDenied
		}
		i.Session, i.Runner = a.Placement.SessionRef, a.Placement.RunnerID
		_, err = tx.Exec("UPDATE worker_inputs SET delivery='unknown',session_ref=?,runner_id=? WHERE ticket_id=? AND pos=?", i.Session, i.Runner, i.TicketID, pos)
		return err
	})
	if err != nil {
		return Input{}, err
	}
	if i.Delivery != "delivered" {
		result := transfer(i, i.Delivery == "unknown")
		switch result {
		case Received:
			i.Delivery = "delivered"
		case Missing:
			i.Failures++
			i.RetryNS = now.Add(time.Second * time.Duration(min(60, 2<<min(5, i.Failures-1)))).UnixNano()
			i.Delivery = "pending"
		default:
			i.Delivery = "unknown"
			return i, protocol.ErrUnknown
		}
		err = s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, err := tx.Exec("UPDATE worker_inputs SET delivery=?,failures=?,retry_ns=? WHERE ticket_id=? AND pos=?", i.Delivery, i.Failures, i.RetryNS, i.TicketID, pos)
			return err
		})
		if err != nil {
			return Input{}, err
		}
	}
	if i.Delivery != "delivered" || i.Session != a.Placement.SessionRef || i.Runner != a.Placement.RunnerID {
		return i, protocol.ErrDenied
	}
	return i, nil
}

type Progress struct {
	Position, TriggerID int64
	Ref, Pending        string
}

func consumeInput(tx *sql.Tx, a protocol.Assignment, p Progress) error {
	if p.Ref == "" {
		return protocol.ErrDenied
	}
	if err := currentWorker(tx, a); err != nil {
		return err
	}
	var pos int64
	err := tx.QueryRow(`UPDATE worker_inputs SET consumed_by=?,instruction_rev=?,progress_ref=?,pending_ref=?
 WHERE ticket_id=? AND pos=? AND trigger_id=? AND delivery='delivered' AND session_ref=? AND runner_id=?
 AND consumed_by IS NULL AND pos=(SELECT min(pos) FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NULL)
 RETURNING pos`, a.AttemptID, a.Instruction, p.Ref, p.Pending, a.TicketID, p.Position, p.TriggerID, a.Placement.SessionRef, a.Placement.RunnerID, a.TicketID).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ErrDenied
	}
	return err
}

func (s *Store) CommitProgress(ctx context.Context, a protocol.Assignment, p Progress) error {
	return s.write(ctx, func(tx *sql.Tx) error { return consumeInput(tx, a, p) })
}

// InputOwner 只返回 Gate 已分配的目标。消费后保留归属，重投不再唤醒。
func (s *Store) InputOwner(ctx context.Context, trigger int64) (ticket, pos int64, err error) {
	var consumed bool
	err = s.reader.QueryRowContext(ctx, "SELECT ticket_id,pos,consumed_by IS NOT NULL FROM worker_inputs WHERE trigger_id=?", trigger).Scan(&ticket, &pos, &consumed)
	if err == nil && consumed {
		err = protocol.ErrConsumed
	}
	return
}
