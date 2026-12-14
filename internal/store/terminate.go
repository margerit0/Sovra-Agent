package store

import (
	"context"
	"database/sql"

	"sovra/internal/protocol"
)

// 原调用身份不能从进程号或名称反推。
type TreeTarget struct {
	Ticket                int64
	Call, Attempt, Runner string
}

type Termination struct {
	TreeTarget
	Managed                                bool
	Execution, ResultRef, Verdict          string
	Boundary, Risk, Normal, Forced, Reason string
	ObservedNS, DeadlineNS                 int64
}

const stopCallSQL = `SELECT c.ticket_id,c.call_id,c.attempt_id,a.runner_id,
 b.call_id IS NOT NULL AND c.action='verify',c.state,coalesce(c.result_ref,''),coalesce(b.verdict,''),
 x.boundary,x.risk,x.normal,x.forced,CASE WHEN c.state='completed' THEN '' ELSE x.reason END,x.observed_ns,x.deadline_ns
 FROM stop_calls x JOIN tool_calls c USING(call_id) JOIN assignments a ON a.attempt_id=c.attempt_id
 JOIN tickets t ON t.id=c.ticket_id JOIN mandates m ON m.id=t.mandate_id
 LEFT JOIN background_checks b ON b.call_id=c.call_id
 WHERE t.phase='stopped' AND m.status='withdrawn' AND t.id=?`

func scanTermination(row interface{ Scan(...any) error }) (Termination, error) {
	var v Termination
	err := row.Scan(&v.Ticket, &v.Call, &v.Attempt, &v.Runner, &v.Managed, &v.Execution, &v.ResultRef, &v.Verdict, &v.Boundary, &v.Risk, &v.Normal, &v.Forced, &v.Reason, &v.ObservedNS, &v.DeadlineNS)
	return v, err
}

// Terminations 列出停止时未明的原调用，已确认的终态直接读取原事实。
func (s *Store) Terminations(ctx context.Context, id int64) ([]Termination, error) {
	if s.snapshotID != "" {
		return nil, ErrRestoring
	}
	rows, err := s.reader.QueryContext(ctx, stopCallSQL+" ORDER BY c.rowid", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []Termination
	for rows.Next() {
		v, err := scanTermination(rows)
		if err != nil {
			return nil, err
		}
		calls = append(calls, v)
	}
	return calls, rows.Err()
}

type TerminationStep struct {
	Boundary, Risk, Reason string
	ObservedNS, DeadlineNS int64
	Verdict, ResultRef     string
	Signal                 string
}

// StepTermination 和 FinishCheck 按同一把锁仲裁。先持久化未知，再交给有界替身。
// 中断或回执缺失后只核对原任务，绝不重复发信号。
func (s *Store) StepTermination(ctx context.Context, target TreeTarget, inspect func(Termination) TerminationStep, signal func() (bool, int64)) error {
	if s.snapshotID != "" {
		return ErrRestoring
	}
	f := s.fence(target.Ticket)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	v, err := scanTermination(s.reader.QueryRowContext(ctx, stopCallSQL+" AND c.call_id=?", target.Ticket, target.Call))
	if err != nil {
		return err
	}
	if target != v.TreeTarget || inspect == nil {
		return protocol.ErrDenied
	}
	if v.Execution == "completed" {
		return nil
	}
	p := inspect(v)
	if p.Reason == "" || v.Boundary != "" && p.Boundary != v.Boundary || p.ObservedNS < v.ObservedNS || v.DeadlineNS != 0 && p.DeadlineNS != v.DeadlineNS {
		return protocol.ErrDenied
	}
	if (p.Signal != "" || p.Verdict != "") && (!v.Managed || p.Boundary == "") {
		return protocol.ErrDenied
	}
	if p.Verdict != "" && (p.Signal != "" || p.ResultRef == "" || p.Verdict != "passed" && p.Verdict != "failed" && p.Verdict != "terminated") {
		return protocol.ErrDenied
	}
	if p.Signal != "" && (signal == nil || p.Risk != "safe" || v.Forced != "none") {
		return protocol.ErrDenied
	}
	switch p.Signal {
	case "normal":
		if v.Normal != "none" {
			return protocol.ErrDenied
		}
		v.Normal = "unknown"
	case "force":
		if v.Normal != "received" || v.DeadlineNS <= 0 || p.ObservedNS < v.DeadlineNS || v.Boundary == "" {
			return protocol.ErrDenied
		}
		v.Forced = "unknown"
	case "":
	default:
		return protocol.ErrDenied
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE stop_calls SET boundary=?,risk=?,reason=?,observed_ns=?,deadline_ns=?,normal=?,forced=? WHERE call_id=?`,
			p.Boundary, p.Risk, p.Reason, p.ObservedNS, p.DeadlineNS, v.Normal, v.Forced, v.Call)
		if err != nil || p.Verdict == "" {
			return err
		}
		if _, err = tx.Exec("UPDATE background_checks SET verdict=? WHERE call_id=?", p.Verdict, v.Call); err != nil {
			return err
		}
		return setCallState(tx, v.Call, "completed", p.ResultRef)
	})
	if err != nil || p.Signal == "" {
		return err
	}
	ok, deadline := signal()
	if !ok {
		return protocol.ErrUnknown
	}
	return s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		if p.Signal == "normal" {
			_, err := tx.Exec("UPDATE stop_calls SET normal='received',deadline_ns=?,reason='exit_unconfirmed' WHERE call_id=?", deadline, v.Call)
			return err
		}
		_, err := tx.Exec("UPDATE stop_calls SET forced='received',reason='exit_unconfirmed' WHERE call_id=?", v.Call)
		return err
	})
}
