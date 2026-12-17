package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"

	"sovra/internal/protocol"
)

type RemoteCall struct {
	Call             protocol.Call
	State, ResultRef string
}

// RemoteControl 只从当前认证通道的权威库取数，不含本机路径或凭据。
type RemoteControl struct {
	Device                                                                 string
	Generation, Ticket, Epoch, Instruction, ControlRevision, InputPosition int64
	Phase, Mandate, Pause, InstructionText                                 string
	Global                                                                 bool
	Calls                                                                  []RemoteCall
}

func (*RemoteControl) UnmarshalJSON([]byte) error { return protocol.ErrDenied }
func (p RemoteControl) Ref() string {
	p.Calls = nil
	b, _ := json.Marshal(p)
	return protocol.Digest(b)
}

func readRemoteControl(ctx context.Context, db rowReader, device string, generation, ticket int64) (RemoteControl, error) {
	p := RemoteControl{Device: device, Generation: generation, Ticket: ticket}
	b, err := readWriter(ctx, db, ticket)
	if err != nil || b.DeviceID != device {
		return p, protocol.ErrDenied
	}
	err = db.QueryRowContext(ctx, `SELECT t.epoch,t.instruction_rev,t.phase,m.status,t.pause_id,
 EXISTS(SELECT 1 FROM global_hold),(SELECT count(*) FROM control_events WHERE ticket_id=t.id),
 coalesce((SELECT max(pos) FROM worker_inputs WHERE ticket_id=t.id),0),
 coalesce((SELECT r.body FROM worker_inputs i JOIN triggers r ON r.id=i.trigger_id WHERE i.ticket_id=t.id ORDER BY i.pos DESC LIMIT 1),'')
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=?`, ticket).Scan(&p.Epoch, &p.Instruction, &p.Phase, &p.Mandate, &p.Pause, &p.Global, &p.ControlRevision, &p.InputPosition, &p.InstructionText)
	return p, err
}
func readRemoteCalls(ctx context.Context, tx *sql.Tx, ticket int64) ([]RemoteCall, error) {
	rows, err := tx.QueryContext(ctx, `SELECT t.call_id,t.operation_id,t.attempt_id,t.instruction_rev,t.action,t.expected_ref,t.parameter_ref,t.state,coalesce(t.result_ref,''),
 a.assignment_id,a.epoch,a.session_ref,a.runner_id,a.slot,w.workspace_id,w.base_ref,w.target,m.repository,m.scope,m.strength
 FROM tool_calls t JOIN assignments a ON a.attempt_id=t.attempt_id JOIN workspace_bindings w ON w.ticket_id=t.ticket_id
 JOIN tickets k ON k.id=t.ticket_id JOIN mandates m ON m.id=k.mandate_id WHERE t.ticket_id=? ORDER BY t.call_id`, ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteCall
	for rows.Next() {
		r := RemoteCall{}
		c := &r.Call
		c.TicketID = ticket
		if err = rows.Scan(&c.CallID, &c.Operation.ID, &c.AttemptID, &c.Instruction, &c.Operation.Action, &c.Operation.Expected, &c.Operation.Parameter, &r.State, &r.ResultRef,
			&c.AssignmentID, &c.Epoch, &c.Placement.SessionRef, &c.Placement.RunnerID, &c.Placement.Slot, &c.Workspace.ID, &c.Workspace.Base, &c.Workspace.Target, &c.Workspace.Repository, &c.Workspace.Scope, &c.Strength); err != nil {
			return nil, err
		}
		out = append(out, r)
		if len(out) > 1024 {
			return nil, protocol.ErrDenied
		}
	}
	return out, rows.Err()
}
func (s *Store) CaptureRemote(ctx context.Context, connection net.Conn, ticket int64) (RemoteControl, error) {
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[connection]
	if !ok || link.generation == 0 {
		return RemoteControl{}, protocol.ErrDenied
	}
	var p RemoteControl
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = readRemoteControl(ctx, tx, link.ID, link.generation, ticket)
		if err != nil {
			return err
		}
		p.Calls, err = readRemoteCalls(ctx, tx, ticket)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO remote_sync VALUES(?,?,?,?,'syncing') ON CONFLICT(device_id,generation,ticket_id)
 DO UPDATE SET control_ref=excluded.control_ref,state='syncing'`, p.Device, p.Generation, p.Ticket, p.Ref())
		return err
	})
	return p, err
}
func checkRemoteControl(ctx context.Context, tx *sql.Tx, p RemoteControl, state string) error {
	actual, err := readRemoteControl(ctx, tx, p.Device, p.Generation, p.Ticket)
	if err != nil {
		return err
	}
	if actual.Ref() != p.Ref() {
		return protocol.ErrDenied
	}
	var saved, current string
	err = tx.QueryRow("SELECT control_ref,state FROM remote_sync WHERE device_id=? AND generation=? AND ticket_id=?", p.Device, p.Generation, p.Ticket).Scan(&saved, &current)
	if err != nil {
		return err
	}
	if saved != p.Ref() || state != "" && current != state {
		return protocol.ErrUnknown
	}
	return nil
}
func (s *Store) MarkRemoteSynced(ctx context.Context, p RemoteControl) error {
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(p.Device, p.Generation) {
		return protocol.ErrDenied
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRemoteControl(ctx, tx, p, "syncing"); err != nil {
			return err
		}
		_, err := tx.Exec("UPDATE remote_sync SET state='synced' WHERE device_id=? AND generation=? AND ticket_id=?", p.Device, p.Generation, p.Ticket)
		return err
	})
}

// LocalFact 来自原设备独立记录，missing 不能证明已登记的操作未执行。
type LocalFact struct {
	Device           string
	Call             protocol.Call
	State, Ownership string
	Fact             protocol.Fact
}

func (s *Store) ReconcileRemote(ctx context.Context, p RemoteControl, local LocalFact) error {
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(p.Device, p.Generation) || local.Device != p.Device || local.Call.TicketID != p.Ticket {
		return protocol.ErrDenied
	}
	f := s.fence(p.Ticket)
	f.Lock()
	defer f.Unlock()
	var conflict bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRemoteControl(ctx, tx, p, "synced"); err != nil {
			return err
		}
		calls, err := readRemoteCalls(ctx, tx, p.Ticket)
		if err != nil {
			return err
		}
		var original *RemoteCall
		for i := range calls {
			if calls[i].Call.Operation.ID == local.Call.Operation.ID {
				original = &calls[i]
				break
			}
		}
		if original == nil {
			return protocol.ErrDenied
		}
		if original.Call != local.Call {
			fp := local.Call.Fingerprint()
			conflict = true
			_, err = tx.Exec("INSERT OR IGNORE INTO operation_conflicts VALUES(?,?,?,'id_conflict')", p.Ticket, local.Call.Operation.ID, fp[:])
			return err
		}
		state, receipt := "unknown", ""
		switch local.State {
		case "completed":
			fact := local.Fact
			if fact.Call != local.Call || !digestPattern.MatchString(fact.DataDigest) || !digestPattern.MatchString(fact.Version) || local.Ownership == "" {
				return protocol.ErrDenied
			}
			if fact.Call.Operation.Action == protocol.Verify && (fact.Version != fact.Call.Operation.Expected || fact.Verdict != "passed" && fact.Verdict != "failed" && fact.Verdict != "terminated") {
				return protocol.ErrDenied
			}
			receipt = fact.Ref()
			if original.State == "completed" && original.ResultRef != receipt || original.State == "planned" || original.State == "cancelled" {
				return protocol.ErrConflict
			}
			fp := fact.Call.Fingerprint()
			_, err = tx.Exec(`INSERT INTO local_receipts(ticket_id,operation_id,call_id,fingerprint,state,result_ref) VALUES(?,?,?,?,'completed',?)
 ON CONFLICT(ticket_id,operation_id) DO UPDATE SET state='completed',result_ref=excluded.result_ref
 WHERE local_receipts.call_id=excluded.call_id AND local_receipts.fingerprint=excluded.fingerprint`, p.Ticket, local.Call.Operation.ID, local.Call.CallID, fp[:], receipt)
			if err != nil {
				return err
			}
			if err = setCallState(tx, local.Call.CallID, "completed", receipt); err != nil {
				return err
			}
			state = "completed"
		case "recorded":
			if original.State == "planned" || original.State == "recorded" || original.State == "cancelled" {
				state = "absent"
			}
		case "running":
			if local.Ownership != "" {
				state = "running"
			}
		case "missing":
			// planned 是原 Engine 未进入执行窗口的正向事实，不是工具端空查询。
			if original.State == "planned" || original.State == "cancelled" {
				state = "absent"
			}
		case "unknown":
		default:
			return protocol.ErrDenied
		}
		_, err = tx.Exec(`INSERT INTO remote_checks VALUES(?,?,?,?,?,?,?) ON CONFLICT(device_id,generation,ticket_id,call_id)
 DO UPDATE SET control_ref=excluded.control_ref,state=excluded.state,receipt_ref=excluded.receipt_ref`, p.Device, p.Generation, p.Ticket, local.Call.CallID, p.Ref(), state, receipt)
		return err
	})
	if err == nil && conflict {
		return protocol.ErrConflict
	}
	return err
}
func (s *Store) FinishRemoteSync(ctx context.Context, p RemoteControl) (string, error) {
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(p.Device, p.Generation) {
		return "", protocol.ErrDenied
	}
	state := "held"
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := checkRemoteControl(ctx, tx, p, "synced"); err != nil {
			return err
		}
		var held bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls t LEFT JOIN remote_checks r ON r.call_id=t.call_id
 AND r.device_id=? AND r.generation=? AND r.ticket_id=t.ticket_id AND r.control_ref=?
 WHERE t.ticket_id=? AND t.state<>'planned' AND (r.state IS NULL OR r.state IN ('running','unknown')))`, p.Device, p.Generation, p.Ref(), p.Ticket).Scan(&held)
		if err != nil {
			return err
		}
		if !held {
			state = "ready"
		}
		_, err = tx.Exec("UPDATE remote_sync SET state=? WHERE device_id=? AND generation=? AND ticket_id=?", state, p.Device, p.Generation, p.Ticket)
		return err
	})
	return state, err
}

type remoteAction struct {
	device             string
	generation, ticket int64
	ref                string
}
type remoteActionKey struct{}

func WithRemoteAction(ctx context.Context, p RemoteControl) context.Context {
	return context.WithValue(ctx, remoteActionKey{}, remoteAction{p.Device, p.Generation, p.Ticket, p.Ref()})
}
func verifyRemoteAction(ctx context.Context, tx *sql.Tx, c protocol.Call) error {
	v, ok := ctx.Value(remoteActionKey{}).(remoteAction)
	if !ok {
		return nil
	}
	if v.ticket != c.TicketID {
		return protocol.ErrDenied
	}
	p, err := readRemoteControl(ctx, tx, v.device, v.generation, v.ticket)
	if err != nil {
		return err
	}
	if p.Ref() != v.ref {
		return protocol.ErrDenied
	}
	return checkRemoteControl(ctx, tx, p, "ready")
}
func (s *Store) RemoteReady(ctx context.Context, device string, generation, ticket int64) (RemoteControl, error) {
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(device, generation) {
		return RemoteControl{}, protocol.ErrDenied
	}
	var p RemoteControl
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = readRemoteControl(ctx, tx, device, generation, ticket)
		if err != nil {
			return err
		}
		return checkRemoteControl(ctx, tx, p, "ready")
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = protocol.ErrUnknown
	}
	return p, err
}
