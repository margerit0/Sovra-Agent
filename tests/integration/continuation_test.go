package integration_test

import (
	"net"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func registeredRunner(t *testing.T, s *store.Store) net.Conn {
	ctx := t.Context()
	pc, other := net.Pipe()
	t.Cleanup(func() { pc.Close(); other.Close() })
	must(t, s.BindDevice(ctx, pc, protocol.Digest([]byte("runner")), time.Now().Add(time.Hour)))
	_, err := s.RegisterControl(ctx, pc, []byte(`{"v":1,"id":"reg","device_id":"runner","generation":0,"type":"register","body":{"trust_rev":1,"roles":["router","worker"],"workspace_refs":["ws"],"slots":1}}`))
	must(t, err)
	return pc
}

func lostRole(t *testing.T, role, client string, before ...func(*exitCase)) (*exitCase, store.HandoffRequest) {
	t.Helper()
	ctx := t.Context()
	x := exitWork(t, role, "subscription", domain.Patch, client)
	s := x.s
	must(t, s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), Roles: []string{"router", "worker"}, Workspaces: []string{"ws"}, TrustRev: 1}))
	pc := registeredRunner(t, s)
	if role == "worker" {
		a, err := s.ReplaceAttempt(ctx, x.in.Assignment, domain.Placement{RunnerID: "runner", SessionRef: "original", Slot: "ordinary"})
		must(t, err)
		x.in.Assignment = a
	}
	for _, prepare := range before {
		prepare(x)
	}
	key, err := s.TrackRole(ctx, x.in, 1, "original")
	must(t, err)
	s.CloseControl(pc)
	d := engine.Deployment{Cloud: true, Ledger: s}
	now := time.Now()
	l, err := d.Detect(ctx, "runner", 1, now, time.Second, nil, key)
	must(t, err)
	o := *x.in.Observation
	o.RunnerID = "cloud"
	o.ObservedAt = now.Add(30 * time.Second)
	return x, store.HandoffRequest{Deadline: store.Deadline{LossID: l.ID, RoleKey: key, At: o.ObservedAt}, ClockTrusted: true, Destination: "cloud", Observation: &o, Allowed: x.in.Allowed, Quota: "available", Slots: 1}
}

func handoff(t *testing.T, x *exitCase, in store.HandoffRequest) store.HandoffResult {
	t.Helper()
	r, e := (engine.Deployment{Cloud: true, Ledger: x.s}).Continue(t.Context(), in)
	must(t, e)
	return r
}

func TestB11OldDecision(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			ctx := t.Context()
			x, in := lostRole(t, "router", client)
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			must(t, x.s.BindDevice(ctx, a, protocol.Digest([]byte("runner")), time.Now().Add(time.Hour)))
			for range 3 {
				_, err := x.s.Record(ctx, x.event, 1)
				must(t, err)
			}
			missing := in
			missing.Observation = nil
			if r := handoff(t, x, missing); r.Status != "waiting_capacity" || r.Reason == "" {
				t.Fatal(r)
			}
			if _, err := x.s.FinishEval(ctx, store.Proposal{Ref: x.in.Eval, Action: store.Accept}); err == nil {
				t.Fatal("旧评估仍生效")
			}
			db := x.db(t)
			count(t, db, "tickets", 0)
			count(t, db, "triggers WHERE state='pending'", 1)
			must(t, x.s.Close())
			x.s = exitOpen(t, x.loc)
			r := handoff(t, x, in)
			if r.Assessment == nil || r.Status != "assigned" {
				t.Fatal(r)
			}
			o, err := x.s.FinishEval(ctx, store.Proposal{Ref: r.Assessment.Ref, Action: store.Accept})
			must(t, err)
			if o.TicketID == 0 {
				t.Fatal(o)
			}
			if again := handoff(t, x, in); again.Assessment != nil || again.Decision != r.Decision {
				t.Fatal(again)
			}
			for _, table := range []string{"decisions", "tickets", "mandates", "confirmation_intents", "role_dispatch"} {
				count(t, db, table, 1)
			}
		})
	}
}

func TestB11Worker(t *testing.T) {
	ctx := t.Context()
	x, in := lostRole(t, "worker", "claude")
	old := x.in.Assignment
	early := in
	early.At = in.At.Add(-time.Second)
	if r := handoff(t, x, early); r.Status != "pending" {
		t.Fatal(r)
	}
	must(t, x.s.Close())
	x.s = exitOpen(t, x.loc)
	pending, err := x.s.PendingRoles(ctx)
	must(t, err)
	if len(pending) != 1 || pending[0].RoleKey != in.RoleKey || pending[0].DueAt != in.At.UnixNano() {
		t.Fatal(pending)
	}
	in.LossID = pending[0].ID
	for i := range 2 {
		bad := in
		if i == 0 {
			bad.ClockTrusted = false
		} else {
			bad.At = in.At.Add(-time.Hour)
		}
		if _, err := x.s.ContinueRole(ctx, bad); err == nil {
			t.Fatal("时钟不可信")
		}
	}
	wrong := in
	wrong.Allowed = nil
	if r := handoff(t, x, wrong); r.Reason != "route_unapproved" {
		t.Fatal(r)
	}
	busy := in
	busy.Slots = 0
	changed := in
	wrongProfile := *in.Observation
	wrongProfile.ProfileRevision++
	changed.Observation = &wrongProfile
	if r := handoff(t, x, changed); r.Status != "waiting_capacity" || r.Reason == "" {
		t.Fatal(r)
	}
	if r := handoff(t, x, busy); r.Reason != "no_capacity" {
		t.Fatal(r)
	}
	db := x.db(t)
	count(t, db, "tickets", 1)
	count(t, db, "assignments WHERE state='active'", 0)
	_, err = db.Exec("CREATE TRIGGER fail_dispatch BEFORE INSERT ON role_dispatch BEGIN SELECT RAISE(ABORT,'inject');END")
	must(t, err)
	if _, err = x.s.ContinueRole(ctx, in); err == nil {
		t.Fatal("未触发故障")
	}
	count(t, db, "assignments WHERE state='active'", 0)
	count(t, db, "continuations WHERE state='waiting_capacity'", 1)
	_, err = db.Exec("DROP TRIGGER fail_dispatch")
	must(t, err)
	var wg sync.WaitGroup
	results := make(chan store.HandoffResult, 3)
	for range 3 {
		wg.Go(func() {
			r, err := x.s.ContinueRole(ctx, in)
			if err != nil {
				t.Error(err)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	starts := 0
	for r := range results {
		if r.Status != "assigned" || r.DueAt != in.At.UnixNano() {
			t.Fatal(r)
		}
		if r.Assignment.AttemptID != "" {
			starts++
			if r.Assignment.Workspace != old.Workspace || r.Assignment.Epoch <= old.Epoch {
				t.Fatal(r)
			}
		}
	}
	if starts != 1 {
		t.Fatal(starts)
	}
	count(t, db, "role_dispatch", 1)
	count(t, db, "assignments WHERE state='active' AND runner_id='cloud'", 1)
	if err = x.s.SetSlot(ctx, old, "ordinary"); err == nil {
		t.Fatal("旧尝试复活")
	}
}

func TestB11Revoked(t *testing.T) {
	x, in := lostRole(t, "worker", "codex")
	must(t, x.s.Revoke(t.Context(), x.in.Ref.TicketID))
	if r := handoff(t, x, in); r.Status != "held" {
		t.Fatal(r)
	}
	count(t, x.db(t), "role_dispatch", 0)
}

func TestB11RecoveryOrder(t *testing.T) {
	for _, role := range []string{"worker", "router"} {
		t.Run(role, func(t *testing.T) {
			x, in := lostRole(t, role, "codex")
			ctx := t.Context()
			pc := registeredRunner(t, x.s)
			local := in
			local.RestoredGeneration = 2
			local.Destination = "runner"
			local.Observation = x.in.Observation
			if _, e := x.s.ContinueRole(ctx, local); e == nil {
				t.Fatal("只注册未同步")
			}
			local.SyncedSession = "original"
			if r := handoff(t, x, local); r.Status != "cancelled" {
				t.Fatal(r)
			}
			x.s.CloseControl(pc)
			d := engine.Deployment{Cloud: true, Ledger: x.s}
			l, e := d.Detect(ctx, "runner", 2, in.At, time.Second, nil, in.RoleKey)
			must(t, e)
			if _, e = x.s.ContinueRole(ctx, in); e == nil {
				t.Fatal("旧代次影响新失联")
			}
			in.LossID = l.ID
			in.At = in.At.Add(30 * time.Second)
			in.Observation.ObservedAt = in.At
			if r := handoff(t, x, in); r.Status != "assigned" {
				t.Fatal(r)
			}
			registeredRunner(t, x.s)
			if again := handoff(t, x, in); again.Assignment.AttemptID != "" || again.Assessment != nil {
				t.Fatal("重连切回")
			}
			count(t, x.db(t), "role_dispatch", 1)
		})
	}
}

func TestB11Atomic(t *testing.T) {
	x, in := lostRole(t, "worker", "codex")
	db := x.db(t)
	_, err := db.Exec("CREATE TRIGGER reject_handoff BEFORE INSERT ON role_dispatch BEGIN SELECT RAISE(ABORT,'rollback'); END")
	must(t, err)
	if _, err = x.s.ContinueRole(t.Context(), in); err == nil {
		t.Fatal("提交故障未触发")
	}
	count(t, db, "assignments WHERE state='active' AND runner_id='runner'", 1)
	count(t, db, "continuations WHERE state='pending'", 1)
	count(t, db, "role_dispatch", 0)
	if err = x.s.SetSlot(t.Context(), x.in.Assignment, "ordinary"); err == nil {
		t.Fatal("失联期间仍能推进")
	}
	_, err = db.Exec("DROP TRIGGER reject_handoff")
	must(t, err)
	if r := handoff(t, x, in); r.Status != "assigned" {
		t.Fatal(r)
	}
}
