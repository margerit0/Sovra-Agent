package integration_test

import (
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func stopRequest(ticket int64) domain.Control {
	return domain.Control{Source: "ctl", EventID: "stop-a", Ticket: ticket, Direct: true, Actor: domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, Action: "stop", Explicit: true, Visible: true, PolicyRev: 1, GrantRev: 1}
}

func stopWorkspace(id string) protocol.Workspace {
	return protocol.Workspace{ID: id, Repository: issue().Repository, Scope: issue().Scope, Base: "base", Target: "login"}
}

func TestStopWithdraw(t *testing.T) {
	for _, direct := range []bool{false, true} {
		ctx := t.Context()
		loc, s := setup(t)
		id, r := queued(t, s)
		req := stopRequest(id)
		must(t, s.SetControls(ctx, req.Actor, 0, nil))
		if !direct {
			req.Direct = false
			req.Source = r.Destination.Source
			req.Repository = r.Destination.Repository
			req.Thread = r.Destination.Thread
		}
		i := issue()
		i.Number++
		i.EventID = "second"
		b, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, i, 2).ID)
		must(t, err)
		a, err := s.Assign(ctx, id, stopWorkspace("a"))
		must(t, err)
		other, err := s.Assign(ctx, b.TicketID, stopWorkspace("b"))
		must(t, err)
		now := time.Now()
		prior, ok, err := s.CheckDelivery(ctx, r.Key, now)
		must(t, err)
		if !ok {
			t.Fatal(prior)
		}
		op := protocol.Operation{ID: "inflight", Action: protocol.Verify, Expected: "base"}
		c, err := s.QueueCheck(ctx, a, op, "full")
		must(t, err)
		op.ID = "queued"
		q, err := s.QueueCheck(ctx, a, op, "independent")
		must(t, err)
		edit, err := s.PlanCall(ctx, a, protocol.Operation{ID: "edit", Action: protocol.Edit, Expected: "base", Parameter: "x"})
		must(t, err)
		receipt := protocol.Receipt{Call: edit, MessageID: "old"}
		must(t, s.RecordLocal(ctx, receipt))
		started := 0
		startTask := func(string) bool { started++; return true }
		must(t, s.ClaimCheck(ctx, c, startTask))
		db := inspect(t, loc)
		snap, dst := fresh(t, "snapshot"), fresh(t, "restored")
		must(t, s.Backup(ctx, snap))
		read, err := db.BeginTx(ctx, nil)
		must(t, err)
		var phase string
		old := func() {
			must(t, read.QueryRow("SELECT phase FROM tickets WHERE id=?", id).Scan(&phase))
			if phase != "running" {
				t.Fatal(phase)
			}
		}
		old()
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				d, err := engine.Stop(ctx, s, req)
				if err != nil || d.State != "stopped" || d.Reason != "maintainer" {
					t.Error(d, err)
				}
			})
		}
		wg.Wait()
		old()
		must(t, read.Rollback())
		count(t, db, "control_events WHERE decision='stopped'", 1)
		count(t, db, "outbox WHERE state='cancelled'", 1)
		count(t, db, "tickets WHERE phase='stopped' AND epoch=2", 1)
		count(t, db, "mandates WHERE status='withdrawn'", 1)
		count(t, db, "assignments WHERE state='revoked'", 1)
		count(t, db, "tool_calls WHERE state='cancelled'", 2)
		count(t, db, "local_receipts WHERE state='cancelled'", 1)
		count(t, db, "tool_calls WHERE state='running'", 1)
		bad := req
		bad.Ticket = b.TicketID
		if _, err = engine.Stop(ctx, s, bad); !errors.Is(err, protocol.ErrConflict) {
			t.Fatal(err)
		}
		count(t, db, "control_conflicts", 1)
		if s.ClaimCheck(ctx, q, startTask) == nil || started != 1 {
			t.Fatal(started)
		}
		if err = s.DispatchLocal(ctx, receipt, func() (string, error) { t.Fatal("撤权后写入"); return "", nil }); err == nil {
			t.Fatal("旧写入")
		}
		if _, err = s.ResolveDelivery(ctx, prior, now, store.Resolution{State: "sending"}, func() store.Resolution { t.Fatal("撤权后发信"); return store.Resolution{} }); err == nil {
			t.Fatal("旧发布")
		}
		must(t, s.FinishCheck(ctx, protocol.Fact{Call: c, Version: "base", Verdict: "passed"}))
		count(t, db, "tool_calls WHERE state='completed'", 1)
		if _, err = s.PlanCall(ctx, a, op); err == nil {
			t.Fatal("迟到复活")
		}
		_, err = s.PlanCall(ctx, other, op)
		must(t, err)
		must(t, store.Restore(ctx, snap, dst))
		restored := start(t, dst)
		if _, err = engine.Stop(ctx, restored, req); !errors.Is(err, store.ErrRestoring) {
			t.Fatal(err)
		}
		must(t, restored.ReconcileRestore(ctx, s))
		count(t, inspect(t, dst), "mandates WHERE status='withdrawn'", 1)
		must(t, s.Close())
		s = start(t, loc)
		d, err := engine.Stop(ctx, s, req)
		must(t, err)
		if d.State != "stopped" {
			t.Fatal(d)
		}
		count(t, db, "tickets WHERE phase='stopped' AND epoch=2", 1)
	}
}

func TestStopRollback(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	id, r := queued(t, s)
	req := stopRequest(id)
	must(t, s.SetControls(ctx, req.Actor, 0, nil))
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	must(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER reject_stop AFTER INSERT ON control_events BEGIN SELECT RAISE(ABORT,'interrupted'); END")
	must(t, err)
	d, err := engine.Stop(ctx, s, req)
	if d.State != "" || !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(d, err)
	}
	count(t, db, "control_events", 0)
	count(t, db, "outbox WHERE state='pending'", 1)
	count(t, db, "tickets WHERE phase='queued' AND epoch=0", 1)
	count(t, db, "mandates WHERE status='valid'", 1)
	if _, ok, err := s.CheckDelivery(ctx, r.Key, time.Now()); ok || !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(ok, err)
	}
	_, err = db.Exec("DROP TRIGGER reject_stop")
	must(t, err)
	_, err = engine.Stop(ctx, s, req)
	must(t, err)
	count(t, db, "control_events WHERE decision='stopped'", 1)
}

func TestStopCrash(t *testing.T) {
	ctx := t.Context()
	c := stopRequest(1)
	if dir := os.Getenv("SOVRA_STOP_CHILD"); dir != "" {
		loc := store.Location{Dir: dir}
		s := start(t, loc)
		if os.Getenv("SOVRA_STOP_BUSY") == "yes" {
			db, err := sql.Open("sqlite", filepath.Join(dir, "engine.sqlite"))
			must(t, err)
			_, err = db.Exec("BEGIN IMMEDIATE")
			must(t, err)
			d, err := engine.Stop(ctx, s, c)
			var busy *sqlite.Error
			if d.State != "" || !errors.As(err, &busy) || busy.Code() != 5 || !errors.Is(err, protocol.ErrUnknown) {
				t.Fatal(d, err)
			}
			_, err = db.Exec("ROLLBACK")
			must(t, err)
			if _, err = s.Assign(ctx, 1, stopWorkspace("a")); err == nil {
				t.Fatal("锁忙放行")
			}
			os.Exit(41)
		}
		_, err := engine.Stop(ctx, s, c)
		must(t, err)
		os.Exit(42)
	}
	loc, s := setup(t)
	id, _ := queued(t, s)
	must(t, s.SetControls(ctx, c.Actor, 0, nil))
	for index, busy := range []string{"yes", "no"} {
		must(t, s.Close())
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStopCrash$")
		cmd.Env = []string{"SOVRA_STOP_CHILD=" + loc.Dir, "SOVRA_STOP_BUSY=" + busy, "TEMP=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
		out, err := cmd.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 41+index {
			t.Fatal(err, string(out))
		}
		s = start(t, loc)
		if _, err = s.Assign(ctx, id, stopWorkspace("b")); err == nil {
			t.Fatal("重开后继续")
		}
		d, err := s.ControlReceipt(ctx, c)
		if index == 0 && !errors.Is(err, sql.ErrNoRows) || index == 1 && (err != nil || d.State != "stopped") {
			t.Fatal(d, err)
		}
	}
}

func TestStopPaidBarrier(t *testing.T) {
	x := exitWork(t, "worker", "metered", domain.Patch, "codex")
	ctx := t.Context()
	x.paid(t)
	d := x.run(t, "prepared", "")
	req := stopRequest(x.in.Ref.TicketID)
	must(t, x.s.SetControls(ctx, req.Actor, 0, nil))
	out := x.exit(func() { _, err := engine.Stop(ctx, x.s, req); must(t, err) }, x.profile.Routes[0])
	r, err := engine.Send(ctx, x.s, d, out)
	must(t, err)
	if r.State != "not_sent" || out.Count() != 0 {
		t.Fatal(r, out.Count())
	}
}

func TestStopRace(t *testing.T) {
	ctx := t.Context()
	_, s := setup(t)
	id, _ := queued(t, s)
	c := stopRequest(id)
	must(t, s.SetControls(ctx, c.Actor, 0, []domain.ControlGrant{{Actor: "delegate", Ticket: id, Action: "stop"}}))
	a, err := s.Assign(ctx, id, stopWorkspace("a"))
	must(t, err)
	q, err := s.QueueCheck(ctx, a, protocol.Operation{ID: "race", Action: protocol.Verify, Expected: "base"}, "full")
	must(t, err)
	entered, release := make(chan struct{}), make(chan struct{})
	var received atomic.Int64
	done := make(chan error, 1)
	go func() {
		done <- s.ClaimCheck(ctx, q, func(string) bool { received.Add(1); close(entered); <-release; return true })
	}()
	<-entered
	req := c
	req.Actor.ID = "delegate"
	stopped := make(chan error, 1)
	go func() { _, err := engine.Stop(ctx, s, req); stopped <- err }()
	err = s.SetControls(ctx, c.Actor, 1, nil)
	close(release)
	must(t, err)
	must(t, <-done)
	if err = <-stopped; !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	if d, err := s.ControlReceipt(ctx, req); err != nil || d.Reason != "policy_changed" {
		t.Fatal(d, err)
	}
	c.GrantRev = 2
	c.EventID = "owner-stop"
	_, err = engine.Stop(ctx, s, c)
	must(t, err)
	if received.Load() != 1 {
		t.Fatal(received.Load())
	}
}

func TestStopLateReceipt(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	id, r := queued(t, s)
	req := stopRequest(id)
	must(t, s.SetControls(ctx, req.Actor, 0, nil))
	now := time.Now()
	prior, _, err := s.CheckDelivery(ctx, r.Key, now)
	must(t, err)
	n := 0
	lost, err := s.ResolveDelivery(ctx, prior, now, store.Resolution{State: "sending", Reason: "first_submission"}, func() store.Resolution {
		n++
		return store.Resolution{State: "unknown", Reason: "outcome_unknown"}
	})
	must(t, err)
	if !lost.Attempted || n != 1 {
		t.Fatal(lost, n)
	}
	lookup, ok, err := s.CheckDelivery(ctx, r.Key, lost.Next)
	must(t, err)
	if !ok {
		t.Fatal(lookup)
	}
	_, err = engine.Stop(ctx, s, req)
	must(t, err)
	db := inspect(t, loc)
	count(t, db, "outbox WHERE state='unknown'", 1)
	result := store.Resolution{State: "sent", Reason: "received", ReceiptID: "original"}
	wrong := lookup
	wrong.Destination.Thread = "other"
	if _, err = s.ResolveDelivery(ctx, wrong, lost.Next, result, nil); err == nil {
		t.Fatal("错目标")
	}
	d, err := s.ResolveDelivery(ctx, lookup, lost.Next, result, nil)
	must(t, err)
	if d.State != "sent" || n != 1 {
		t.Fatal(d, n)
	}
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "outbox WHERE state='sent' AND receipt_id='original'", 1)
}

func TestStopDelegation(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	id, r := queued(t, s)
	c := stopRequest(id)
	owner := c.Actor
	must(t, s.SetControls(ctx, owner, 0, []domain.ControlGrant{{Actor: "delegate", Ticket: id, Action: "stop"}}))
	c.Source = r.Destination.Source
	c.Repository = r.Destination.Repository
	c.Thread = r.Destination.Thread
	c.Direct = false
	c.Actor.ID = "delegate"
	for i, bad := range []func(*domain.Control){
		func(v *domain.Control) { v.Actor.ID = issue().Author.ID },
		func(v *domain.Control) { v.Actor.Kind = domain.Bot },
		func(v *domain.Control) { v.Explicit = false },
		func(v *domain.Control) { v.PolicyRev++ },
		func(v *domain.Control) { v.Thread = "other" },
		func(v *domain.Control) { v.Actor.Verified = false },
	} {
		r := c
		r.EventID = string(rune('a' + i))
		bad(&r)
		if d, err := engine.Stop(ctx, s, r); !errors.Is(err, protocol.ErrDenied) || d.State != "denied" {
			t.Fatal(d, err)
		}
	}
	db := inspect(t, loc)
	count(t, db, "control_events WHERE decision='denied'", 6)
	count(t, db, "mandates WHERE status='valid'", 1)
	a, err := s.Assign(ctx, id, stopWorkspace("a"))
	must(t, err)
	edit, err := s.PlanCall(ctx, a, protocol.Operation{ID: "prior", Action: protocol.Edit, Expected: "base", Parameter: "x"})
	must(t, err)
	receipt := protocol.Receipt{Call: edit, MessageID: "prior"}
	must(t, s.RecordLocal(ctx, receipt))
	path := filepath.Join(t.TempDir(), "synthetic")
	must(t, s.DispatchLocal(ctx, receipt, func() (string, error) { return "applied", os.WriteFile(path, []byte("preserved"), 0600) }))
	d, err := engine.Stop(ctx, s, c)
	must(t, err)
	if d.Reason != "explicit_grant" {
		t.Fatal(d)
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if string(data) != "preserved" {
		t.Fatal("自动回滚")
	}
	count(t, db, "tool_calls WHERE state='completed' AND result_ref='applied'", 1)
	count(t, db, "provider_paid_grants", 0)
}
