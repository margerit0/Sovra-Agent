package store

import (
	"database/sql"
	"testing"

	"sovra/internal/domain"
)

func TestControlRevocationAndReplay(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	a, _ := attemptTicket(t, s, 1, domain.Patch)
	owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	c := domain.Control{Source: "github", EventID: "queued", Ticket: a.TicketID, Actor: domain.Principal{ID: "bob", Kind: domain.Human, Verified: true}, Action: "stop", Repository: "owner/demo", Thread: "1", Explicit: true, Visible: true, PolicyRev: 1, GrantRev: 1}
	grants := []domain.ControlGrant{{Actor: "bob", Ticket: a.TicketID, Action: "stop"}}
	if err := s.SetControls(ctx, owner, 0, grants); err != nil {
		t.Fatal(err)
	}
	if d, err := evaluateControl(ctx, s.reader, c); err != nil || d.State != "authorized" {
		t.Fatal(d, err)
	}
	if s.SetControls(ctx, c.Actor, 1, nil) == nil || s.SetControls(ctx, owner, 0, nil) == nil {
		t.Fatal("冒用维护者或旧修订")
	}
	if err := s.SetControls(ctx, owner, 1, nil); err != nil {
		t.Fatal(err)
	}
	var applied int
	decide := func(want string) {
		t.Helper()
		var d ControlDecision
		err := s.write(ctx, func(tx *sql.Tx) error {
			var err error
			d, err = decideControl(ctx, tx, c, func(*sql.Tx) (string, error) { applied++; return "applied", nil })
			return err
		})
		if err != nil || d.State != want || applied != 0 {
			t.Fatal(d, applied, err)
		}
	}
	decide("denied")
	if err := s.SetControls(ctx, owner, 2, grants); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	decide("denied")
	if d, err := s.ControlReceipt(ctx, c); err != nil || d.Reason != "policy_changed" || d.GrantRev != 2 {
		t.Fatal(d, err)
	}
	c.GrantRev = 3
	decide("conflict")
	c.Action = "pause"
	decide("conflict")
	decide("conflict")
	var n int
	if err := s.reader.QueryRow("SELECT count(*) FROM control_conflicts").Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	checkAttempt(t, s, a.TicketID, "queued", 0, 0)
}
