package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

type ContinuityChange struct {
	OperationID, Kind, Subject, Position string
	Expected, Seconds                    int64
	Days                                 int
	Device                               protocol.Device
}

func (*ContinuityChange) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

// 配对描述是宿主在请求后解析的观测，不是人工请求的含义。
// 同一请求必须先按原意图核对，即使设备已换钥或不再能被解析。
func continuityFingerprint(ctx context.Context, actor string, in ContinuityChange) (string, error) {
	return managementFingerprint(ctx, actor, struct {
		Kind, Subject, Position string
		Expected, Seconds       int64
		Days                    int
	}{in.Kind, in.Subject, in.Position, in.Expected, in.Seconds, in.Days})
}

type ContinuitySetting struct {
	Kind, Subject, Position string
	Revision, Seconds       int64
	Days, EffectiveDays     int
	Disabled                bool
}
type ContinuityReply struct {
	Decision string
	Applied  int64
	Current  ContinuitySetting
}

func continuitySetting(tx *sql.Tx, kind, subject string) (ContinuitySetting, error) {
	out := ContinuitySetting{Kind: kind, Subject: subject}
	var err error
	switch kind {
	case "position", "grace":
		var value string
		err = tx.QueryRow("SELECT revision,value FROM continuity_settings WHERE kind=? AND subject=? ORDER BY revision DESC LIMIT 1", kind, subject).Scan(&out.Revision, &value)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
			if kind == "position" {
				value = "local"
			} else {
				value = "30"
			}
		}
		if kind == "position" {
			out.Position = value
		} else if err == nil {
			out.Seconds, err = strconv.ParseInt(value, 10, 64)
		}
	case "days":
		scope := "global"
		if subject != "" {
			scope = "project"
		}
		err = tx.QueryRow("SELECT revision,coalesce(days,0) FROM evidence_retention WHERE scope=? AND scope_ref=? ORDER BY revision DESC LIMIT 1", scope, subject).Scan(&out.Revision, &out.Days)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		if err == nil {
			err = tx.QueryRow(`SELECT days FROM current_retention WHERE scope='default' OR scope='global' OR scope='project' AND scope_ref=? ORDER BY CASE scope WHEN 'project' THEN 1 WHEN 'global' THEN 2 ELSE 3 END LIMIT 1`, subject).Scan(&out.EffectiveDays)
		}
	case "pair", "revoke":
		err = tx.QueryRow("SELECT trust_rev,disabled_at IS NOT NULL FROM devices WHERE device_id=?", subject).Scan(&out.Revision, &out.Disabled)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
	case "clear":
		err = tx.QueryRow("SELECT epoch FROM tickets WHERE id=?", subject).Scan(&out.Revision)
	case "switch":
		err = tx.QueryRow("SELECT epoch,device_id FROM role_sessions WHERE role_ref=? ORDER BY epoch DESC LIMIT 1", subject).Scan(&out.Revision, &out.Position)
	default:
		return out, protocol.ErrDenied
	}
	return out, err
}

// 原决定与当前设置分别返回；重复请求不写回旧值或重新撤销新连接。
func (s *Store) ContinuityRead(ctx context.Context, kind, subject, id string, expected int64) (ContinuityReply, error) {
	var out ContinuityReply
	if expected < 0 || id == "" && !validContinuitySubject(kind, subject) {
		return out, protocol.ErrDenied
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		actor, err := switchBackActor(ctx, tx)
		if err != nil {
			return err
		}
		if id != "" {
			if err = tx.QueryRow("SELECT kind,subject,applied,state FROM continuity_requests WHERE operation_id=? AND actor=?", id, actor).Scan(&kind, &subject, &out.Applied, &out.Decision); err != nil {
				return err
			}
		}
		out.Current, err = continuitySetting(tx, kind, subject)
		if err == nil && expected > 0 && expected != out.Current.Revision {
			return ErrStale
		}
		return err
	})
	return out, err
}

func validContinuitySubject(kind, subject string) bool {
	switch kind {
	case "position":
		return subject == "router" || subject == "worker"
	case "grace":
		return subject == ""
	case "days":
		return len(subject) <= 128 && strings.TrimSpace(subject) == subject && !strings.ContainsAny(subject, "\x00\r\n\\:")
	case "pair", "revoke":
		return protocol.ValidRef(subject)
	case "clear":
		id, err := strconv.ParseInt(subject, 10, 64)
		return err == nil && id > 0 && strconv.FormatInt(id, 10) == subject
	case "switch":
		return subject != "" && len(subject) <= 128 && !strings.ContainsAny(subject, "\x00\r\n")
	}
	return false
}

func (s *Store) RecordedContinuity(ctx context.Context, in ContinuityChange) (ContinuityReply, bool, error) {
	var out ContinuityReply
	var found bool
	if !protocol.ValidRef(in.OperationID) || strings.HasPrefix(in.OperationID, "q-") || in.Expected < 0 || !validContinuitySubject(in.Kind, in.Subject) {
		return out, false, protocol.ErrDenied
	}
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return out, false, protocol.ErrDenied
	}
	fp, err := continuityFingerprint(ctx, actor, in)
	if err != nil {
		return out, false, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := switchBackActor(ctx, tx); err != nil {
			return err
		}
		var err error
		out, found, err = knownContinuity(tx, in.OperationID, actor, fp)
		return err
	})
	return out, found, err
}

func knownContinuity(tx *sql.Tx, id, actor, fp string) (ContinuityReply, bool, error) {
	var out ContinuityReply
	var who, digest, kind, subject string
	err := tx.QueryRow("SELECT actor,fingerprint,kind,subject,applied,state FROM continuity_requests WHERE operation_id=?", id).Scan(&who, &digest, &kind, &subject, &out.Applied, &out.Decision)
	if errors.Is(err, sql.ErrNoRows) {
		var other bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM control_events WHERE source='ctl' AND event_id=? UNION ALL SELECT 1 FROM provider_management_operations WHERE operation_id=?)`, id, id).Scan(&other)
		if other {
			return out, false, protocol.ErrConflict
		}
		return out, false, err
	}
	if err != nil {
		return out, false, err
	}
	if who != actor || digest != fp {
		return out, false, protocol.ErrConflict
	}
	out.Current, err = continuitySetting(tx, kind, subject)
	return out, true, err
}

func validContinuity(in ContinuityChange) bool {
	if !protocol.ValidRef(in.OperationID) || strings.HasPrefix(in.OperationID, "q-") || in.Expected < 0 || !validContinuitySubject(in.Kind, in.Subject) {
		return false
	}
	switch in.Kind {
	case "pair":
		return in.Device.Valid() && in.Device.ID == in.Subject && in.Device.TrustRev == in.Expected+1
	case "revoke":
		return protocol.ValidRef(in.Subject) && in.Expected > 0
	case "position":
		return (in.Subject == "router" || in.Subject == "worker") && (in.Position == "local" || in.Position == "cloud")
	case "grace":
		return in.Subject == "" && validGrace(time.Now(), in.Seconds)
	case "days":
		return len(in.Subject) <= 128 && strings.TrimSpace(in.Subject) == in.Subject && !strings.ContainsAny(in.Subject, "\x00\r\n\\:") && in.Days >= 0 && int64(in.Days) <= (1<<63-1-time.Now().UnixMilli())/86400000
	case "clear":
		id, err := strconv.ParseInt(in.Subject, 10, 64)
		return err == nil && id > 0 && strconv.FormatInt(id, 10) == in.Subject && in.Expected > 0
	}
	return false
}

func (s *Store) ChangeContinuity(ctx context.Context, in ContinuityChange) (ContinuityReply, error) {
	var out ContinuityReply
	if !validContinuity(in) {
		return out, protocol.ErrDenied
	}
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return out, protocol.ErrDenied
	}
	fp, err := continuityFingerprint(ctx, actor, in)
	if err != nil {
		return out, err
	}
	gate, _ := s.switchBacks.LoadOrStore("continuity:"+in.OperationID, new(sync.Mutex))
	gate.(*sync.Mutex).Lock()
	defer gate.(*sync.Mutex).Unlock()
	var found bool
	s.links.Lock()
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := switchBackActor(ctx, tx); err != nil {
			return err
		}
		var err error
		out, found, err = knownContinuity(tx, in.OperationID, actor, fp)
		if err != nil || found {
			return err
		}
		out.Current, err = continuitySetting(tx, in.Kind, in.Subject)
		if err != nil {
			return err
		}
		if out.Current.Revision != in.Expected {
			out.Decision = "stale"
		} else {
			out.Decision = "configured"
			switch in.Kind {
			case "pair":
				roles, _ := json.Marshal(in.Device.Roles)
				refs, _ := json.Marshal(in.Device.Workspaces)
				err = pairDevice(tx, in.Expected, in.Device, string(roles), string(refs))
			case "revoke":
				if out.Current.Disabled {
					return protocol.ErrDenied
				}
				_, err = tx.Exec("UPDATE devices SET disabled_at=? WHERE device_id=? AND trust_rev=? AND disabled_at IS NULL", time.Now().UnixNano(), in.Subject, in.Expected)
			case "days":
				scope := "global"
				if in.Subject != "" {
					scope = "project"
				}
				_, err = tx.Exec("INSERT INTO evidence_retention(scope,scope_ref,days) VALUES(?,?,nullif(?,0))", scope, in.Subject, in.Days)
			case "position", "grace":
				value := in.Position
				if in.Kind == "grace" {
					value = strconv.FormatInt(in.Seconds, 10)
				}
				// 请求与修订同一事务。设置表的外键延迟到本事务结束。
				_, err = tx.Exec("PRAGMA defer_foreign_keys=ON")
				if err == nil {
					_, err = tx.Exec("INSERT INTO continuity_settings VALUES(?,?,?,?,?)", in.Kind, in.Subject, in.Expected+1, value, in.OperationID)
				}
			case "clear":
				var phase string
				if err = tx.QueryRow("SELECT phase FROM tickets WHERE id=?", in.Subject).Scan(&phase); err != nil {
					return err
				}
				if phase != "closed" && phase != "stopped" {
					return protocol.ErrDenied
				}
				_, err = tx.Exec("UPDATE cloud_evidence SET state='inaccessible',reason='early' WHERE ticket_id=? AND state<>'purged'", in.Subject)
				out.Decision = "clearing"
			}
			if err != nil {
				return err
			}
			out.Current, err = continuitySetting(tx, in.Kind, in.Subject)
			if err != nil {
				return err
			}
			out.Applied = out.Current.Revision
		}
		_, err = tx.Exec("INSERT INTO continuity_requests VALUES(?,?,?,?,?,?,?,?,?)", in.OperationID, actor, fp, in.Kind, in.Subject, in.Expected, out.Applied, out.Decision, time.Now().UnixNano())
		return err
	})
	if err == nil && !found && out.Decision == "configured" && (in.Kind == "pair" || in.Kind == "revoke") {
		s.links.drop(in.Subject)
	}
	s.links.Unlock()
	if err != nil {
		return ContinuityReply{}, err
	}
	if in.Kind == "clear" && out.Decision == "clearing" {
		id, _ := strconv.ParseInt(in.Subject, 10, 64)
		if err = s.purgeEvidence(ctx, id, false); err != nil {
			return out, err
		}
		err = s.write(ctx, func(tx *sql.Tx) error {
			if _, err := switchBackActor(ctx, tx); err != nil {
				return err
			}
			_, err := tx.Exec("UPDATE continuity_requests SET state='cleared' WHERE operation_id=? AND actor=? AND state='clearing'", in.OperationID, actor)
			return err
		})
		if err != nil {
			return out, err
		}
		out.Decision = "cleared"
	}
	return out, nil
}

// 原手动请求可在设备不可用时核对；按原指纹，不能借查询重新切回。
func (s *Store) RecordedSwitchBack(ctx context.Context, in SwitchBackChange) (SwitchBackResult, bool, error) {
	var out SwitchBackResult
	var found bool
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return out, false, protocol.ErrDenied
	}
	fp, err := managementFingerprint(ctx, actor, struct {
		Key    RoleKey
		Device string
	}{in.RoleKey, in.Local.Device})
	if err != nil {
		return out, false, err
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if _, err := switchBackActor(ctx, tx); err != nil {
			return err
		}
		var err error
		out, found, err = switchBackReceipt(ctx, tx, in, actor, fp)
		if err != nil || found {
			return err
		}
		_, exists, err := knownContinuity(tx, in.OperationID, actor, fp)
		if exists {
			return protocol.ErrConflict
		}
		return err
	})
	return out, found, err
}

func (s *Store) DisconnectGrace(ctx context.Context) (int64, error) {
	var value string
	err := s.reader.QueryRowContext(ctx, "SELECT value FROM continuity_settings WHERE kind='grace' AND subject='' ORDER BY revision DESC LIMIT 1").Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 30, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(value, 10, 64)
}

// 只影响尚未定位的角色。PlaceRole 仍会按原尝试复用已有会话。
func (s *Store) RolePosition(ctx context.Context, role string) (string, error) {
	if role != "router" && role != "worker" {
		return "", protocol.ErrDenied
	}
	var value string
	err := s.reader.QueryRowContext(ctx, "SELECT value FROM continuity_settings WHERE kind='position' AND subject=? ORDER BY revision DESC LIMIT 1", role).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "local", nil
	}
	return value, err
}

type ContinuityStatus struct {
	TicketStatus
	Router, WorkspaceDevice, Waiting, RouterState, WorkerState string
	RouterKey, WorkerKey                                       RoleKey
}

func optionalContinuity(row *sql.Row, dest ...any) error {
	err := row.Scan(dest...)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

// 查询不唤醒角色。位置、目标和等待原因按当次受众过滤，在同一读快照取数。
func (s *Store) ContinuityStatus(ctx context.Context, by domain.Principal, view TicketView, id int64) (ContinuityStatus, error) {
	var out ContinuityStatus
	if !by.Human() || s.snapshotID != "" || view == nil || id <= 0 {
		return out, protocol.ErrDenied
	}
	ok, details := view(by, id)
	if !ok {
		return out, protocol.ErrDenied
	}
	tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	err = tx.QueryRow("SELECT id,phase,pause_id,instruction_rev FROM tickets WHERE id=?", id).Scan(&out.Ticket, &out.Phase, &out.Pause, &out.Instruction)
	if err != nil {
		return out, err
	}
	if err = readTicket(tx, &out.TicketStatus, details); err != nil {
		return out, err
	}
	if !details {
		out.Calls = nil
		out.Waiting = "details_restricted"
		return out, nil
	}
	out.RouterState, out.WorkerState = "unassigned", "unassigned"
	if err = optionalContinuity(tx.QueryRow("SELECT r.role_ref,r.epoch,r.device_id,CASE e.status WHEN 'running' THEN 'active' ELSE 'inactive' END FROM role_sessions r JOIN evals e USING(attempt_id) WHERE r.role='router' ORDER BY r.epoch DESC LIMIT 1"), &out.RouterKey.Ref, &out.RouterKey.Epoch, &out.Router, &out.RouterState); err != nil {
		return ContinuityStatus{}, err
	}
	if err = optionalContinuity(tx.QueryRow("SELECT device_id FROM workspace_writers WHERE ticket_id=?", id), &out.WorkspaceDevice); err != nil {
		return ContinuityStatus{}, err
	}
	if err = optionalContinuity(tx.QueryRow("SELECT runner_id,CASE state WHEN 'active' THEN 'active' ELSE 'inactive' END FROM assignments WHERE ticket_id=? ORDER BY epoch DESC LIMIT 1", id), &out.Worker, &out.WorkerState); err != nil {
		return ContinuityStatus{}, err
	}
	if err = optionalContinuity(tx.QueryRow("SELECT role_ref,epoch,device_id FROM role_sessions WHERE role='worker' AND ticket_id=? ORDER BY epoch DESC LIMIT 1", id), &out.WorkerKey.Ref, &out.WorkerKey.Epoch, &out.Worker); err != nil {
		return ContinuityStatus{}, err
	}
	var global, valid bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM global_hold),m.status='valid' FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=?", id).Scan(&global, &valid); err != nil {
		return ContinuityStatus{}, err
	}
	switch {
	case out.Phase == "stopped" || !valid:
		out.Waiting = "stopped"
	case out.Phase == "closed":
	case out.Pause != "" || global:
		out.Waiting = "paused"
	default:
		for _, call := range out.Calls {
			if call.Reason != "" {
				out.Waiting = call.Reason
				break
			}
		}
		if out.Waiting == "" && out.WorkerState != "active" {
			out.Waiting = "waiting_device"
		}
		if out.Waiting == "" && out.WorkspaceDevice != "" {
			var online bool
			if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM device_connections c JOIN devices d USING(device_id,trust_rev) WHERE device_id=? AND state='online' AND disabled_at IS NULL)", out.WorkspaceDevice).Scan(&online); err != nil {
				return ContinuityStatus{}, err
			}
			if !online {
				out.Waiting = "waiting_device"
			}
		}
	}
	return out, nil
}
