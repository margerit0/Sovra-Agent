package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

type RoleSite struct {
	Device      string
	Generation  int64
	Slots       int
	Observation *provider.Observation
	Allowed     []provider.Route
	Quota       string
}

func (*RoleSite) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

type RolePlacement struct {
	Key                             RoleKey
	Device, Session, Client, Reason string
	Assignment                      protocol.Assignment
	Reused                          bool
}

func (s *Store) connected(id string, generation int64) bool {
	for _, l := range s.links.live {
		if l.ID == id && l.generation == generation && generation > 0 {
			return true
		}
	}
	return false
}

func (s *Store) WorkspaceAvailable(ctx context.Context, a protocol.Assignment, id string, generation int64) (bool, error) {
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(id, generation) {
		return false, nil
	}
	var ok bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		return workspaceOnline(tx, a, id, generation, &ok)
	})
	return ok && err == nil, err
}

// PlaceRole 在同一事务核原工作和修订、选择并登记。只允许首次定位或复用，
// 已登记尝试换机必须另走接续。选择结果本身没有发送权。
func (s *Store) PlaceRole(ctx context.Context, in Preparation, sites []RoleSite, session string, at time.Time) (RolePlacement, error) {
	var out RolePlacement
	t := in.Target
	if at.IsZero() || len(sites) == 0 || (t.Role != "worker" && t.Role != "router") {
		return out, protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		w, denied, err := s.work(ctx, tx, in.Ref)
		if err != nil {
			return err
		}
		if denied || t.WorkID != w.ID || (w.TicketID != 0) != (t.Role == "worker") {
			return protocol.ErrDenied
		}
		request, err := loadUsageRequest(ctx, tx, t.RequestID)
		if err != nil {
			return err
		}
		if request.Target != t {
			return protocol.ErrDenied
		}
		d := Dispatch{Target: t}
		if err = d.authorize(ctx, tx, w, in); err != nil {
			return err
		}
		b, _, err := loadBinding(ctx, tx, w.ID, t.Role)
		if err != nil {
			return err
		}
		if b.Binding.State != "bound" || b.Binding.Revision != t.BindingRevision || b.Binding.RunnerID != t.RunnerID || b.Binding.Profile.Client != t.Client {
			out.Reason = "binding_changed"
			return nil
		}
		if out.Reason, err = bindingReady(ctx, tx, b.Binding); err != nil || out.Reason != "" {
			return err
		}
		r := trackedRole{role: t.Role, trigger: w.TriggerID, ticket: w.TicketID, attempt: d.AttemptID, binding: t.BindingRevision, cursor: d.Inputs.Cursor}
		var rev int64
		err = tx.QueryRow("SELECT role_ref,epoch,device_id,generation,session_ref,binding_rev FROM role_sessions WHERE attempt_id=?", r.attempt).Scan(&r.Ref, &r.Epoch, &r.device, &r.generation, &r.session, &rev)
		reuse := err == nil
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if reuse && (rev != r.binding || session != "") {
			return protocol.ErrConflict
		}
		if d.Inputs.Unknown != 0 {
			out.Reason = "input_unknown"
			return nil
		}
		a := in.Assignment
		out.Reason = "waiting_device"
		for _, site := range sites {
			if site.Device == "" || site.Generation < 0 || reuse && (site.Device != r.device || site.Generation != r.generation) {
				continue
			}
			if a.Placement.RunnerID != "" && a.Placement.RunnerID != site.Device {
				continue
			}
			why, e := s.siteReady(tx, r, site, reuse)
			if e != nil {
				return e
			}
			if why == "" {
				why, e = subscriptionPath(b, site, at)
				if e != nil {
					return e
				}
			}
			if why != "" {
				if out.Reason == "waiting_device" {
					out.Reason = why
				}
				continue
			}
			if !reuse {
				a, err = registerPlacement(tx, &r, site, session, a)
				if err != nil {
					return err
				}
			}
			out = RolePlacement{Key: r.RoleKey, Device: r.device, Session: r.session, Client: b.Binding.Profile.Client, Assignment: a, Reused: reuse}
			return nil
		}
		return nil
	})
	if err != nil {
		return RolePlacement{}, err
	}
	return out, nil
}

func (s *Store) siteReady(tx *sql.Tx, r trackedRole, site RoleSite, reuse bool) (string, error) {
	slots := site.Slots
	if site.Generation > 0 {
		if !s.connected(site.Device, site.Generation) {
			return "waiting_device", nil
		}
		var capacity int
		err := tx.QueryRow(`SELECT json_extract(capabilities,'$.slots') FROM device_connections c JOIN devices d USING(device_id,trust_rev)
 WHERE device_id=? AND generation=? AND state='online' AND disabled_at IS NULL
 AND EXISTS(SELECT 1 FROM json_each(c.capabilities,'$.roles') WHERE value=?)
 AND NOT EXISTS(SELECT 1 FROM control_messages m WHERE m.device_id=c.device_id AND m.generation=c.generation AND kind='offline_notice')
 AND NOT EXISTS(SELECT 1 FROM losses l WHERE l.device_id=c.device_id AND l.generation=c.generation)`, site.Device, site.Generation, r.role).Scan(&capacity)
		if errors.Is(err, sql.ErrNoRows) {
			return "waiting_device", nil
		}
		if err != nil {
			return "", err
		}
		slots = min(slots, capacity)
	}
	if slots <= 0 {
		return "no_capacity", nil
	}
	var busy bool
	var err error
	if r.role == "router" {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM global_hold UNION ALL SELECT 1 FROM role_sessions r JOIN evals e USING(attempt_id) WHERE e.status='running' AND attempt_id<>?)`, r.attempt).Scan(&busy)
	} else if !reuse {
		err = tx.QueryRow(`SELECT count(*) FILTER(WHERE runner_id=?)>=? OR count(*)>=coalesce((SELECT slots FROM control_limits ORDER BY revision DESC LIMIT 1),9223372036854775807)
 FROM assignments WHERE state='active' AND slot='ordinary' AND attempt_id<>?`, site.Device, slots, r.attempt).Scan(&busy)
	}
	if busy {
		return "no_capacity", nil
	}
	return "", err
}

func registerPlacement(tx *sql.Tx, r *trackedRole, site RoleSite, session string, a protocol.Assignment) (protocol.Assignment, error) {
	r.device, r.generation, r.session = site.Device, site.Generation, session
	if r.session == "" {
		r.session = rand.Text()
	}
	if r.role == "router" {
		r.Ref, r.slot = "router", "router"
		if err := trackEval(tx, r); err != nil {
			return a, err
		}
	} else {
		if a.Placement == (domain.Placement{}) {
			if session != "" {
				return a, protocol.ErrDenied
			}
			if err := settledWorker(tx, a); err != nil {
				return a, err
			}
			if err := endAttempt(tx, a); err != nil {
				return a, err
			}
			a.Placement = domain.Placement{RunnerID: r.device, SessionRef: r.session, Slot: "ordinary"}
			if err := startAttempt(tx, &a, domain.Running); err != nil {
				return a, err
			}
		} else {
			if a.Placement.Slot == "" || session != "" && session != a.Placement.SessionRef {
				return a, protocol.ErrDenied
			}
			r.session = a.Placement.SessionRef
		}
		r.Ref, r.Epoch, r.subject = fmt.Sprintf("worker:%d", a.TicketID), a.Epoch, fmt.Sprint(a.TicketID)
		r.attempt, r.slot = a.AttemptID, a.Placement.Slot
		if err := r.insert(tx); err != nil {
			return a, err
		}
	}
	return a, nil
}

func workspaceOnline(tx *sql.Tx, a protocol.Assignment, id string, generation int64, ok *bool) error {
	return tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM device_connections c JOIN devices d USING(device_id,trust_rev)
 WHERE device_id=? AND generation=? AND state='online' AND disabled_at IS NULL
 AND EXISTS(SELECT 1 FROM json_each(c.capabilities,'$.workspace_refs') WHERE value=?)
 AND NOT EXISTS(SELECT 1 FROM control_messages m WHERE m.device_id=c.device_id AND m.generation=c.generation AND kind='offline_notice')
 AND NOT EXISTS(SELECT 1 FROM losses l WHERE l.device_id=c.device_id AND l.generation=c.generation)
 AND NOT EXISTS(SELECT 1 FROM workspace_writers w WHERE w.ticket_id=? AND w.device_id<>c.device_id))`, id, generation, a.Workspace.ID, a.TicketID).Scan(ok)
}
