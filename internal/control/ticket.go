package control

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Tickets struct {
	Scheduler *engine.Scheduler
	View      store.TicketView
	Baseline  func(int64) string
	Review    func(int64) engine.ResumePlan
	Settings  func(string, string) (store.Settings, bool)
	Signal    func(string) bool
}

type ticketArgs struct {
	Ticket int64
	Call   string `json:",omitempty"`
	Pause  string `json:",omitempty"`
}

func (t Tickets) Routes() map[string]Handler {
	m := map[string]Handler{}
	for _, a := range []string{"list", "status", "receipt", "cancel", "pause", "resume", "stop", "policy", "controls", "limit"} {
		m[a] = t.handle
	}
	return m
}

func (t Tickets) handle(ctx context.Context, c Call) (json.RawMessage, error) {
	if t.Scheduler == nil || !c.Principal().Human() {
		return nil, ErrDenied
	}
	s := t.Scheduler.Ledger()
	by := c.Principal()
	read := func(ticket int64, event string) (json.RawMessage, error) {
		r, err := s.TicketRead(ctx, by, t.View, ticket, event)
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, protocol.ErrDenied) {
			if event != "" {
				return nil, ErrUnknown
			}
			return nil, ErrDenied
		}
		if err != nil {
			return nil, ErrUnknown
		}
		return json.Marshal(r)
	}
	switch c.Action {
	case "limit", "policy", "controls":
		var arg Lookup
		if decode(c.Args, &arg) != nil || !label.MatchString(arg.ID) || t.Settings == nil || !s.Maintainer(ctx, by) {
			return nil, ErrDenied
		}
		in, ok := t.Settings(c.Action, arg.ID)
		if !ok {
			return nil, ErrDenied
		}
		return mutation(t.Scheduler.Configure(ctx, by, c.ID, c.Action, c.Fingerprint(), c.Expected, in), func() (json.RawMessage, error) { return read(0, c.ID) })
	}
	if c.Expected != 0 {
		return nil, ErrDenied
	}
	switch c.Action {
	case "list":
		if decode(c.Args, &struct{}{}) != nil {
			return nil, ErrDenied
		}
		return read(0, "")
	case "receipt":
		var arg Lookup
		if decode(c.Args, &arg) != nil || !label.MatchString(arg.ID) {
			return nil, ErrDenied
		}
		return read(0, arg.ID)
	}
	var a ticketArgs
	if decode(c.Args, &a) != nil || a.Ticket < 1 || t.View == nil ||
		(c.Action == "cancel") != (a.Call != "") || (c.Action == "resume") != (a.Pause != "") ||
		a.Call != "" && !label.MatchString(a.Call) || a.Pause != "" && !label.MatchString(a.Pause) {
		return nil, ErrDenied
	}
	if c.Action == "status" {
		return read(a.Ticket, "")
	}
	if ok, _ := t.View(by, a.Ticket); !ok {
		return nil, ErrDenied
	}
	req := domain.Control{Source: "ctl", Direct: true, Visible: true, Explicit: true, Ticket: a.Ticket, Actor: by, Action: c.Action, EventID: c.ID, CallID: a.Call, PauseID: a.Pause}
	if err := s.ControlVersions(ctx, &req); err != nil {
		return nil, ErrDenied
	}
	var err error
	switch c.Action {
	case "stop":
		_, err = engine.Stop(ctx, s, req)
	case "pause":
		var base string
		if t.Baseline != nil {
			base = t.Baseline(a.Ticket)
		}
		_, err = engine.Pause(ctx, s, req, base, t.Signal)
	case "resume":
		var plan engine.ResumePlan
		if t.Review != nil {
			plan = t.Review(a.Ticket)
		}
		_, err = t.Scheduler.Resume(ctx, req, plan)
	case "cancel":
		err = s.CancelControl(ctx, req, t.Signal)
	default:
		return nil, ErrDenied
	}
	if errors.Is(err, protocol.ErrDenied) {
		if _, e := s.ControlReceipt(ctx, req); e == nil {
			err = nil
		}
	}
	return mutation(err, func() (json.RawMessage, error) { return read(0, c.ID) })
}

func mutation(err error, receipt func() (json.RawMessage, error)) (json.RawMessage, error) {
	switch {
	case err == nil:
		return receipt()
	case errors.Is(err, protocol.ErrConflict):
		return json.Marshal(store.TicketReply{Decision: "conflict"})
	case errors.Is(err, protocol.ErrDenied), errors.Is(err, store.ErrStale):
		return nil, ErrDenied
	default:
		return nil, ErrUnknown
	}
}
