package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

type Pause struct {
	ID, OpenedBy, BaselineRef, PriorPhase, State string
	TicketID, OpenedNS                           int64
}

const pauseFields = `SELECT p.pause_id,p.opened_by,p.baseline_ref,p.prior_phase,p.state,p.ticket_id,p.opened_ns FROM pauses p `

func readPause(row *sql.Row) (Pause, error) {
	var p Pause
	err := row.Scan(&p.ID, &p.OpenedBy, &p.BaselineRef, &p.PriorPhase, &p.State, &p.TicketID, &p.OpenedNS)
	return p, err
}
func (s *Store) CurrentPause(ctx context.Context, ticket int64) (Pause, error) {
	return readPause(s.reader.QueryRowContext(ctx, pauseFields+"WHERE ticket_id=? AND state='open'", ticket))
}

// SetGlobalPaused 只供受信 Engine 同步全局状态，不能修改单工单的暂停。
func (s *Store) SetGlobalPaused(ctx context.Context, paused bool) error {
	s.outlets.Lock()
	defer s.outlets.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		q := "DELETE FROM global_hold"
		if paused {
			q = "INSERT OR IGNORE INTO global_hold VALUES(1)"
		}
		_, err := tx.Exec(q)
		return err
	})
}

// fence 串行化同单出口和控制。先持久化再请求退出，重投不会重复发信号。
func (s *Store) Pause(ctx context.Context, c domain.Control, baseline string, signal func(string) bool) (Pause, error) {
	if c.Action != "pause" {
		return Pause{}, protocol.ErrDenied
	}
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	var p Pause
	var calls []string
	var d ControlDecision
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = decideControl(ctx, tx, c, func(tx *sql.Tx) (string, error) {
			var id string
			if err := tx.QueryRow("SELECT pause_id FROM tickets WHERE id=?", c.Ticket).Scan(&id); err != nil {
				return "", err
			}
			if id != "" {
				return "paused", nil
			}
			calls, err = freeze(tx, c, baseline)
			return "paused", err
		})
		if err != nil || d.State != "paused" {
			return err
		}
		// 原事件即使在下一次暂停后重放也只返回当时的暂停。
		if _, err = tx.Exec(`UPDATE control_events SET pause_id=(SELECT pause_id FROM tickets WHERE id=?)
 WHERE source=? AND event_id=? AND pause_id=''`, c.Ticket, c.Source, c.EventID); err != nil {
			return err
		}
		p, err = readPause(tx.QueryRow(pauseFields+"JOIN control_events e ON e.pause_id=p.pause_id WHERE e.source=? AND e.event_id=?", c.Source, c.EventID))
		return err
	})
	if err != nil {
		return Pause{}, err
	}
	if d.State == "conflict" {
		return Pause{}, protocol.ErrConflict
	}
	if d.State != "paused" {
		return Pause{}, protocol.ErrDenied
	}
	for _, id := range calls {
		if signal == nil || !signal(id) {
			continue
		}
		err = errors.Join(err, s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, e := tx.Exec("UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?", id)
			return e
		}))
	}
	return p, err
}

func freeze(tx *sql.Tx, c domain.Control, baseline string) ([]string, error) {
	id := rand.Text()
	_, err := tx.Exec(`INSERT INTO pauses SELECT ?,id,?,?,phase,?,'open' FROM tickets WHERE id=?`, id, c.Actor.ID, time.Now().UnixNano(), baseline, c.Ticket)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(`UPDATE tickets SET pause_id=?,paused_by=?,epoch=epoch+1,
 phase=CASE phase WHEN 'running' THEN 'reconciling' ELSE phase END WHERE id=?`, id, c.Actor.ID, c.Ticket); err != nil {
		return nil, err
	}
	for _, q := range []string{
		"UPDATE assignments SET state='interrupted' WHERE ticket_id=? AND state='active'",
		"UPDATE local_receipts SET state='cancelled' WHERE ticket_id=? AND state='recorded'",
		"UPDATE tool_calls SET state='cancelled' WHERE ticket_id=? AND state IN ('planned','queued','recorded')",
	} {
		if _, err = tx.Exec(q, c.Ticket); err != nil {
			return nil, err
		}
	}
	// 仅 background_checks 证明是独占、支持协作退出且只读的验证。
	rows, err := tx.Query(`UPDATE background_checks SET cancellation='requested' WHERE cancellation='none'
 AND call_id IN (SELECT call_id FROM tool_calls WHERE ticket_id=? AND state='running') RETURNING call_id`, c.Ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var calls []string
	for rows.Next() {
		var call string
		if err = rows.Scan(&call); err != nil {
			return nil, err
		}
		calls = append(calls, call)
	}
	return calls, rows.Err()
}
