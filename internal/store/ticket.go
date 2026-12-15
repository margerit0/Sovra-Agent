package store

import (
	"context"
	"database/sql"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// ControlVersions 在入口接收时固定，提交仍由 decideControl 核对。
func (s *Store) ControlVersions(ctx context.Context, c *domain.Control) error {
	if s.snapshotID != "" {
		return ErrRestoring
	}
	return s.reader.QueryRowContext(ctx, `SELECT (SELECT max(revision) FROM policy_versions),
 (SELECT max(revision) FROM control_rules)`).Scan(&c.PolicyRev, &c.GrantRev)
}

func (s *Store) CancelControl(ctx context.Context, c domain.Control, signal func(string) bool) error {
	if c.Action != "cancel" {
		return protocol.ErrDenied
	}
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	var id string
	var d ControlDecision
	err := s.write(ctx, func(tx *sql.Tx) error {
		var e error
		d, e = decideControl(ctx, tx, c, func(tx *sql.Tx) (string, error) {
			var err error
			id, err = cancelControl(tx, c)
			if errors.Is(err, protocol.ErrDenied) {
				return "denied", nil
			}
			return "cancel_requested", err
		})
		return e
	})
	if err != nil {
		return err
	}
	if d.State == "conflict" {
		return protocol.ErrConflict
	}
	if id != "" && signal != nil && signal(id) {
		return s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
			_, e := tx.Exec("UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?", id)
			return e
		})
	}
	return nil
}

type TicketCall struct {
	ID, Action, State, Cancellation, Reason string
	Result, Verdict                         string
}
type TicketStatus struct {
	Ticket, Instruction                                                     int64
	Deployment, Phase, Pause, Worker, Workspace, Latest, Executed, Verified string
	Calls                                                                   []TicketCall
}
type TicketReply struct {
	Decision, Action, Pause, Call, Reason        string
	Current                                      []TicketStatus
	LimitRevision, PolicyRevision, GrantRevision int64
	Limit                                        int
}

// TicketView 由受信宿主分别核对工单和原资料的受众。工作区只显示逻辑标识。
type TicketView func(domain.Principal, int64) (visible, details bool)

// TicketRead 在同一读快照取得原决定和现状。只允许本人查看历史。
func (s *Store) TicketRead(ctx context.Context, by domain.Principal, view TicketView, id int64, event string) (TicketReply, error) {
	var r TicketReply
	if !by.Human() || s.snapshotID != "" {
		return r, protocol.ErrDenied
	}
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return r, err
	}
	defer tx.Rollback()
	if event != "" {
		err = tx.QueryRow(`SELECT ticket_id,decision,action,pause_id,call_id,reason FROM control_events
 WHERE source='ctl' AND event_id=? AND actor=?`, event, by.ID).Scan(&id, &r.Decision, &r.Action, &r.Pause, &r.Call, &r.Reason)
		if err != nil {
			return TicketReply{}, err
		}
		if id == 0 {
			err = tx.QueryRow(`SELECT coalesce((SELECT max(revision) FROM control_limits),0),
 coalesce((SELECT slots FROM control_limits ORDER BY revision DESC LIMIT 1),0),
 (SELECT max(revision) FROM policy_versions), revision FROM control_rules
 WHERE owner=? ORDER BY revision DESC LIMIT 1`, by.ID).Scan(&r.LimitRevision, &r.Limit, &r.PolicyRevision, &r.GrantRevision)
			if err != nil {
				return TicketReply{}, err
			}
			return r, nil
		}
	}
	if view == nil {
		return TicketReply{}, protocol.ErrDenied
	}
	rows, err := tx.Query("SELECT id,phase,pause_id,instruction_rev FROM tickets WHERE ?=0 OR id=? ORDER BY id", id, id)
	if err != nil {
		return TicketReply{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var t TicketStatus
		if err = rows.Scan(&t.Ticket, &t.Phase, &t.Pause, &t.Instruction); err != nil {
			return TicketReply{}, err
		}
		ok, details := view(by, t.Ticket)
		if !ok {
			continue
		}
		if err = readTicket(tx, &t, details); err != nil {
			return TicketReply{}, err
		}
		r.Current = append(r.Current, t)
	}
	if err = rows.Err(); err != nil {
		return TicketReply{}, err
	}
	if id != 0 && len(r.Current) == 0 {
		return TicketReply{}, protocol.ErrDenied
	}
	return r, nil
}

func readTicket(tx *sql.Tx, t *TicketStatus, details bool) error {
	if details {
		t.Deployment = "local"
		err := tx.QueryRow(`SELECT coalesce((SELECT runner_id FROM assignments WHERE ticket_id=t.id ORDER BY epoch DESC LIMIT 1),''),
 coalesce((SELECT workspace_id FROM workspace_bindings WHERE ticket_id=t.id),''),
 coalesce((SELECT e.body FROM worker_inputs i JOIN triggers e ON e.id=i.trigger_id WHERE i.ticket_id=t.id AND e.author_kind='human' ORDER BY i.pos DESC LIMIT 1),r.body),
 coalesce((SELECT version FROM reports WHERE ticket_id=t.id AND edit_id IS NOT NULL ORDER BY id DESC LIMIT 1),''),
 coalesce((SELECT version FROM reports WHERE ticket_id=t.id AND status='ready' AND verdict='passed' ORDER BY id DESC LIMIT 1),'')
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id WHERE t.id=?`, t.Ticket).Scan(&t.Worker, &t.Workspace, &t.Latest, &t.Executed, &t.Verified)
		if err != nil {
			return err
		}
	}
	rows, err := tx.Query(`SELECT c.call_id,c.action,c.state,coalesce(b.cancellation,''),
 CASE WHEN c.state IN ('running','unknown','dispatching','unconfirmed') THEN coalesce(x.reason,'outcome_unknown') ELSE '' END,
 coalesce(c.result_ref,''),coalesce(b.verdict,'')
 FROM tool_calls c LEFT JOIN background_checks b USING(call_id) LEFT JOIN stop_calls x USING(call_id)
 WHERE c.ticket_id=? ORDER BY c.rowid`, t.Ticket)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a TicketCall
		if err = rows.Scan(&a.ID, &a.Action, &a.State, &a.Cancellation, &a.Reason, &a.Result, &a.Verdict); err != nil {
			return err
		}
		if !details {
			a.Result = ""
			a.Verdict = ""
		}
		t.Calls = append(t.Calls, a)
	}
	return rows.Err()
}
