package integration_test

import (
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
	"sync"
	"testing"
	"time"
)

func TestB12TrackGuards(t *testing.T) {
	for _, name := range []string{"new-default", "borrow", "quota", "switch", "paid"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			billing := "subscription"
			if name == "paid" {
				billing = "metered"
			}
			x := exitWork(t, "router", billing, domain.Patch, "codex")
			must(t, x.s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), Roles: []string{"router"}, Workspaces: []string{"ws"}, TrustRev: 1}))
			registeredRunner(t, x.s)
			switch name {
			case "new-default":
				x.in.Observation = switchObservation(switchProfile("codex", "subscription"))
			case "borrow":
				x.in.Observation.RunnerID = "cloud"
			case "quota":
				x.in.Quota = "exhausted"
			case "switch":
				_, _, e := x.s.BeginSwitch(exitManager(t), switchChange(x, "switch", "router", switchProfile("claude", "subscription")))
				must(t, e)
			}
			if key, e := x.s.TrackRole(ctx, x.in, 1, "original"); e == nil {
				t.Errorf("不应登记 %+v", key)
			}
			count(t, x.db(t), "role_sessions", 0)
		})
	}
}
func b12Sites(x *exitCase) engine.Locations {
	o := *x.in.Observation
	local := store.RoleSite{Device: "runner", Generation: 1, Observation: &o, Allowed: x.in.Allowed, Quota: "available", Slots: 1}
	remote := local
	remote.Device = "cloud"
	remote.Generation = 0
	cloud := o
	cloud.RunnerID = remote.Device
	remote.Observation = &cloud
	return engine.Locations{Local: local, Cloud: remote, At: time.Now()}
}

func TestB12Placement(t *testing.T) {
	for _, pair := range []struct {
		router, worker           string
		localRouter, localWorker bool
	}{
		{"codex", "codex", false, false}, {"codex", "claude", false, false}, {"claude", "codex", false, false}, {"claude", "claude", false, false},
		{"codex", "claude", true, false}, {"claude", "codex", false, true},
	} {
		name := pair.router + "-" + pair.worker
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			x := exitWork(t, "router", "subscription", domain.Patch, pair.router)
			d := engine.Deployment{Cloud: true, Ledger: x.s}
			roles := []string{}
			if pair.localRouter || pair.localWorker {
				roles = []string{"router", "worker"}
			}
			must(t, x.s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), Roles: roles, Workspaces: []string{"ws"}, TrustRev: 1}))
			registeredRunner(t, x.s)
			place := func(local bool, client string) store.RolePlacement {
				sites := b12Sites(x)
				sites.PreferCloud = !local
				if len(roles) == 0 {
					sites.Local.Observation = nil
				}
				r, e := d.Place(ctx, x.in, sites)
				must(t, e)
				want := "cloud"
				if local {
					want = "runner"
				}
				if r.Device != want || r.Client != client || r.Session == "" || r.Reused {
					t.Fatal(r)
				}
				return r
			}
			router := place(pair.localRouter, pair.router)
			out, e := x.s.FinishEval(ctx, store.Proposal{Ref: x.in.Eval, Action: store.Accept})
			must(t, e)
			x.in = store.Preparation{Ref: store.WorkRef{TicketID: out.TicketID}}
			x.in.Assignment, e = x.s.Assign(ctx, out.TicketID, protocol.Workspace{ID: "ws", Repository: x.p.Repository, Scope: x.p.Scope, Base: "base", Target: "target"})
			must(t, e)
			x.bind(t, "worker", "subscription", "worker-request", pair.worker)
			worker := place(pair.localWorker, pair.worker)
			if worker.Session == router.Session || worker.Assignment.Placement.RunnerID != worker.Device {
				t.Fatal(worker)
			}
			x.in.Assignment = worker.Assignment
			ok, e := d.WorkspaceAvailable(ctx, x.in.Assignment, "runner", 1)
			must(t, e)
			if !ok {
				t.Fatal("工具端被要求登录")
			}
			if !pair.localWorker {
				registeredRunner(t, x.s)
				ok, e = d.WorkspaceAvailable(ctx, x.in.Assignment, "runner", 1)
				must(t, e)
				if ok {
					t.Fatal("旧连接")
				}
				ok, e = d.WorkspaceAvailable(ctx, x.in.Assignment, "runner", 2)
				must(t, e)
				if !ok {
					t.Fatal("重连工具")
				}
				sites := b12Sites(x)
				sites.Local.Generation = 2
				again, e := d.Place(ctx, x.in, sites)
				must(t, e)
				if !again.Reused || again.Session != worker.Session || again.Device != "cloud" {
					t.Fatal(again)
				}
			}
			b, e := x.s.Binding(ctx, x.in.Ref, "worker")
			must(t, e)
			if b.Binding.RunnerID != "runner" || b.Binding.Revision != 1 {
				t.Fatal("原配置被改写")
			}
			db := x.db(t)
			count(t, db, "role_sessions", 2)
			count(t, db, "provider_sends", 0)
		})
	}
}

func TestB12PlacementBarriers(t *testing.T) {
	ctx := t.Context()
	x := exitWork(t, "router", "subscription", domain.Patch, "codex")
	d := engine.Deployment{Cloud: true, Ledger: x.s}
	for _, name := range []string{"revision", "profile", "login", "route", "quota", "slots", "manager", "target", "future", "api", "account", "unknown"} {
		t.Run(name, func(t *testing.T) {
			in := x.in
			sites := b12Sites(x)
			sites.Local = store.RoleSite{}
			o := sites.Cloud.Observation
			switch name {
			case "revision":
				in.Target.BindingRevision++
			case "profile":
				o.ProfileRevision++
			case "login":
				o.RunnerID = "runner"
			case "route":
				sites.Cloud.Allowed = nil
			case "quota":
				sites.Cloud.Quota = "exhausted"
			case "slots":
				sites.Cloud.Slots = 0
			case "manager":
				o.Manager = "magpie"
			case "target":
				in.Target.ProfileID = "other"
			case "future":
				o.ObservedAt = sites.At.Add(time.Second)
			case "api":
				o.AuthClass = "api_key"
			case "account":
				o.PossibleRoutes = o.PossibleRoutes[:1]
			case "unknown":
				o.Trusted = false
			}
			r, e := d.Place(ctx, in, sites)
			if r.Session != "" || e == nil && r.Reason == "" {
				t.Fatal(r, e)
			}
		})
	}
	count(t, x.db(t), "role_sessions", 0)
	sites := b12Sites(x)
	var wg sync.WaitGroup
	results := make(chan store.RolePlacement, 3)
	for range 3 {
		wg.Go(func() {
			r, e := d.Place(ctx, x.in, sites)
			if e != nil {
				t.Error(e)
			}
			results <- r
		})
	}
	wg.Wait()
	close(results)
	first := ""
	created := 0
	for r := range results {
		if first == "" {
			first = r.Session
		}
		if !r.Reused {
			created++
		}
		if first == "" || r.Session != first || r.Device != "cloud" {
			t.Fatal(r)
		}
	}
	if created != 1 {
		t.Fatal(created)
	}
	count(t, x.db(t), "role_sessions", 1)
	_, _, e := x.s.BeginSwitch(exitManager(t), switchChange(x, "switch", "router", switchProfile("claude", "subscription")))
	must(t, e)
	if r, e := d.Place(ctx, x.in, sites); e == nil && r.Reason != "binding_changed" {
		t.Fatal(r)
	}
}

func TestB12LocalOnly(t *testing.T) {
	x := exitWork(t, "router", "subscription", domain.Patch, "claude")
	d := engine.Deployment{Ledger: x.s}
	sites := b12Sites(x)
	sites.Local.Generation = 0
	sites.Local.Quota = "exhausted"
	if r, e := d.Place(t.Context(), x.in, sites); e != nil || r.Reason != "quota_exhausted" {
		t.Fatal(r, e)
	}
	sites.Local.Quota = "available"
	if r, e := d.Place(t.Context(), x.in, sites); e != nil || r.Device != "runner" {
		t.Fatal(r, e)
	}
}

func TestB12PlacementHandoff(t *testing.T) {
	for _, role := range []string{"router", "worker"} {
		t.Run(role, func(t *testing.T) {
			ctx := t.Context()
			x, in := lostRole(t, role, "codex")
			h := handoff(t, x, in)
			if h.Status != "assigned" {
				t.Fatal(h)
			}
			if role == "router" {
				x.in.Eval = h.Assessment.Ref
			} else {
				x.in.Assignment = h.Assignment
			}
			registeredRunner(t, x.s)
			sites := b12Sites(x)
			sites.At = in.At
			sites.Local.Generation = 2
			d := engine.Deployment{Cloud: true, Ledger: x.s}
			again, e := d.Place(ctx, x.in, sites)
			must(t, e)
			if !again.Reused || again.Device != "cloud" || again.Key.Epoch != h.Next {
				t.Fatal(again)
			}
			sites.Cloud.Quota = "exhausted"
			denied, e := d.Place(ctx, x.in, sites)
			must(t, e)
			if denied.Reason != "quota_exhausted" || denied.Device != "" {
				t.Fatal(denied)
			}
			if role == "worker" {
				must(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
				sites.Cloud.Quota = "available"
				if _, e = d.Place(ctx, x.in, sites); e == nil {
					t.Fatal("撤权仍有位置")
				}
			}
			count(t, x.db(t), "role_sessions", 2)
		})
	}
}
