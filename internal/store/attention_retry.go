package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"sovra/internal/protocol"
)

type Fault struct {
	TicketID                               int64
	Key, AttemptID, Kind, OutputRef, State string
	Retries                                int
	Next                                   time.Time
}
type RetryOutcome struct{ State, OutputRef string }

func fault(tx *sql.Tx, ticket int64, key string) (Fault, error) {
	var f Fault
	var next int64
	err := tx.QueryRow(`SELECT ticket_id,key,attempt_id,kind,output_ref,retries,next_ns,state FROM attention_retries WHERE ticket_id=? AND key=?`, ticket, key).
		Scan(&f.TicketID, &f.Key, &f.AttemptID, &f.Kind, &f.OutputRef, &f.Retries, &next, &f.State)
	if next != 0 {
		f.Next = time.Unix(0, next)
	}
	return f, err
}

// 首次故障已经发生；只有确认可安全重试的临时网络或服务故障才排重试。
// 输出仅保存脱敏引用。准备失败和收件不明均不自动执行。
func (s *Store) RecordFault(ctx context.Context, a protocol.Assignment, key, kind, output string, now time.Time) (Fault, error) {
	if !attentionName.MatchString(key) || !attentionName.MatchString(output) || now.IsZero() ||
		(kind != "network" && kind != "model" && kind != "preparation" && kind != "unknown") {
		return Fault{}, protocol.ErrDenied
	}
	var f Fault
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		f, err = fault(tx, a.TicketID, key)
		if err == nil {
			if f.AttemptID != a.AttemptID || f.Kind != kind {
				return protocol.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err = currentWorker(tx, a); err != nil {
			return err
		}
		state := "pending"
		var next int64
		switch kind {
		case "preparation":
			state = "failed"
		case "unknown":
			state = "unknown"
		default:
			next = now.Add(2 * time.Second).UnixNano()
		}
		_, err = tx.Exec(`INSERT INTO attention_retries VALUES(?,?,?,?,?,0,?,?)`, a.TicketID, key, a.AttemptID, kind, output, next, state)
		if err != nil {
			return err
		}
		f, err = fault(tx, a.TicketID, key)
		return err
	})
	return f, err
}

// 每次仅交接一次；暂时失败必须明确没有执行，可能已收则返回 unknown。
// 计数及运行窗口先持久提交；退出重开不会把不明窗口当成新的重试理由。
func (s *Store) RetryFault(ctx context.Context, a protocol.Assignment, key string, now time.Time, attempt func() RetryOutcome) (Fault, error) {
	if now.IsZero() || attempt == nil {
		return Fault{}, protocol.ErrDenied
	}
	fence := s.fence(a.TicketID)
	fence.Lock()
	defer fence.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	var f Fault
	var outcome RetryOutcome
	var run bool
	err := s.transactThen(ctx, func(tx *sql.Tx) error {
		if s.snapshotID != "" {
			return ErrRestoring
		}
		var err error
		f, err = fault(tx, a.TicketID, key)
		if err != nil {
			return err
		}
		if f.State != "pending" || now.Before(f.Next) || f.Retries >= 3 {
			return nil
		}
		if f.AttemptID != a.AttemptID {
			return protocol.ErrDenied
		}
		if err = currentWorker(tx, a); err != nil {
			return err
		}
		f.Retries++
		f.State = "running"
		run = true
		_, err = tx.Exec(`UPDATE attention_retries SET retries=?,state='running',next_ns=0 WHERE ticket_id=? AND key=?`, f.Retries, a.TicketID, key)
		return err
	}, func() {
		if run {
			outcome = attempt()
		}
	})
	if err != nil || !run {
		return f, err
	}
	if !attentionName.MatchString(outcome.OutputRef) {
		outcome = RetryOutcome{"unknown", f.OutputRef}
	}
	state := outcome.State
	var next int64
	switch state {
	case "recovered", "failed", "unknown":
	case "transient":
		state = "pending"
		if f.Retries >= 3 {
			state = "exhausted"
		} else {
			next = now.Add(time.Duration(2<<f.Retries) * time.Second).UnixNano()
		}
	default:
		state = "unknown"
	}
	err = s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attention_retries SET state=?,output_ref=?,next_ns=? WHERE ticket_id=? AND key=?`, state, outcome.OutputRef, next, a.TicketID, key)
		if err != nil {
			return err
		}
		f, err = fault(tx, a.TicketID, key)
		return err
	})
	return f, err
}
