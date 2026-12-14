package store

import (
	"errors"
	"strings"
	"testing"

	"modernc.org/sqlite"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

func TestStopFull(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	a, b := attemptTicket(t, s, 1, domain.Patch)
	c := domain.Control{Source: "ctl", EventID: strings.Repeat("x", 1<<20), Actor: domain.Principal{ID: "owner", Verified: true, Kind: domain.Human}, Direct: true, Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1, Ticket: a.TicketID, Action: "stop"}
	if err := s.SetControls(ctx, c.Actor, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.Exec("PRAGMA max_page_count=1"); err != nil {
		t.Fatal(err)
	}
	d, err := s.Stop(ctx, c)
	var full *sqlite.Error
	if !errors.As(err, &full) || full.Code() != 13 || d.State != "" || !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(d, err)
	}
	checkAttempt(t, s, c.Ticket, "queued", 0, 0)
	if _, err = s.Assign(ctx, c.Ticket, b); err == nil {
		t.Fatal("未明时派工")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	if _, err = s.Assign(ctx, c.Ticket, b); err == nil {
		t.Fatal("重开后派工")
	}
	if d, err = s.Stop(ctx, c); err != nil || d.State != "stopped" {
		t.Fatal(d, err)
	}
}
