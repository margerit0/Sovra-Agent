package integration_test

import (
	"context"
	"database/sql/driver"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

func bindingFixture(id string) (provider.SelectionInput, provider.Observation) {
	f := false
	p := provider.Profile{ID: id, Revision: 1, Client: "codex", Manager: "cc_switch", Forwarded: &f,
		Routes: []provider.Route{{Service: "service-1", AccountRef: "account-1", Billing: "subscription"}}}
	o := provider.Observation{Trusted: true, RunnerID: "local-1", ProfileID: id, ProfileRevision: 1, Client: "codex", ClientVersion: "0.177.1",
		Manager: "cc_switch", Forwarded: &f, AuthClass: "login", PossibleRoutes: append([]provider.Route(nil), p.Routes...),
		Constrained: true, EvidenceRef: "observation-1", ObservedAt: time.Unix(1000, 0)}
	return provider.SelectionInput{RunnerID: "local-1", Role: "router", External: &p}, o
}

func TestBindingEventToTicketAndNewWork(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	// 让 Trigger 和 Ticket 的数值不同，防止把二者当作同一种 ID。
	noise := issue()
	noise.EventID, noise.Author.ID = "noise-1", "not-allowed"
	record(t, s, noise, 1)
	ev := engine.Evaluator{Ledger: s, Router: allow}
	_, err := ev.Eval(ctx, 1)
	must(t, err)
	r := record(t, s, issue(), 2)
	ref := store.WorkRef{TriggerID: r.ID}
	a, ao := bindingFixture("profile-a")
	b, bo := bindingFixture("profile-b")
	initial, err := s.Bind(ctx, ref, a, &ao)
	must(t, err)
	count(t, inspect(t, loc), "tickets", 0)
	// 首次评估已经能够沿原事件取回绑定，模型建议不能提交新的工作身份。
	ev.Router = func(ctx context.Context, assessment store.Assessment) (store.Proposal, error) {
		current, err := s.Bind(ctx, store.WorkRef{TriggerID: assessment.TriggerID}, b, &ao)
		must(t, err)
		if !reflect.DeepEqual(current.Binding, initial.Binding) {
			t.Fatal("Eval 重选配置", current)
		}
		return allow(ctx, assessment)
	}
	o, err := ev.Eval(ctx, r.ID)
	must(t, err)
	if o.TicketID == r.ID || o.TicketID == 0 {
		t.Fatal("对照未区分 ID", o, r)
	}
	for range 3 {
		if replay := record(t, s, issue(), 2); !replay.Replay || replay.ID != r.ID {
			t.Fatal(replay)
		}
		current, err := s.Bind(ctx, store.WorkRef{TicketID: o.TicketID}, b, &ao)
		must(t, err)
		if !reflect.DeepEqual(current.Binding, initial.Binding) {
			t.Fatal("转为工单后重新继承", current)
		}
	}
	if _, err = s.Bind(ctx, store.WorkRef{TriggerID: 1, TicketID: o.TicketID}, b, &bo); err == nil {
		t.Fatal("错配事件和工单")
	}
	// 同一工作两角色独立；只有尚未绑定的角色采用其自己的初始选择。
	worker := b
	worker.Role, worker.Client = "worker", "codex"
	w, err := s.Bind(ctx, store.WorkRef{TicketID: o.TicketID}, worker, &bo)
	must(t, err)
	if w.Binding.WorkID != initial.Binding.WorkID || w.Binding.Profile.ID != "profile-b" {
		t.Fatal(w)
	}
	newIssue := issue()
	newIssue.Number++
	newIssue.EventID = "issue:102:opened"
	r2 := record(t, s, newIssue, 3)
	newWork, err := s.Bind(ctx, store.WorkRef{TriggerID: r2.ID}, b, &bo)
	must(t, err)
	if newWork.Binding.WorkID == initial.Binding.WorkID || newWork.Binding.Profile.ID != "profile-b" {
		t.Fatal("新工作未继承 B", newWork)
	}
	must(t, s.Close())
	s = start(t, loc)
	resumed, err := s.Bind(ctx, store.WorkRef{TicketID: o.TicketID}, b, &ao)
	must(t, err)
	if !reflect.DeepEqual(resumed.Binding, initial.Binding) {
		t.Fatal("重启后原工作改变", resumed)
	}
	work, err := s.Work(ctx, store.WorkRef{TicketID: o.TicketID})
	must(t, err)
	if work.ID != initial.Binding.WorkID || work.TriggerID != r.ID || work.TicketID != o.TicketID {
		t.Fatal(work)
	}
	if again, err := s.Outcome(ctx, r.ID); err != nil || again != o {
		t.Fatal("绑定改写接单事实", again, err)
	}
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "provider_bindings", 3)
	count(t, db, "assignments", 0)
	count(t, db, "outbox", 0)
}

func TestBindingProcessRecovery(t *testing.T) {
	ctx := t.Context()
	if dir := os.Getenv("SOVRA_T024_CRASH_DB"); dir != "" {
		if os.Getenv("SOVRA_T024_CRASH_POINT") == "before" {
			sqlite.MustRegisterScalarFunction("binding_crash", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { os.Exit(51); return nil, nil })
			sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
				if !strings.Contains(dsn, "_txlock=immediate") {
					return nil
				}
				_, err := c.ExecContext(ctx, `CREATE TEMP TRIGGER binding_crash_before_commit AFTER INSERT ON provider_binding_checks BEGIN SELECT binding_crash(); END`, nil)
				return err
			})
		}
		s := start(t, store.Location{Dir: dir})
		r := record(t, s, issue(), 1)
		in, obs := bindingFixture("profile-a")
		_, err := s.Bind(ctx, store.WorkRef{TriggerID: r.ID}, in, &obs)
		must(t, err)
		os.Exit(52)
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			loc, s := setup(t)
			r := record(t, s, issue(), 1)
			work, err := s.Work(t.Context(), store.WorkRef{TriggerID: r.ID})
			must(t, err)
			must(t, s.Close())
			cmd := exec.Command(os.Args[0], "-test.run=^TestBindingProcessRecovery$")
			cmd.Env = append(os.Environ(), "SOVRA_T024_CRASH_DB="+loc.Dir, "SOVRA_T024_CRASH_POINT="+point)
			out, err := cmd.CombinedOutput()
			want := 51
			if point == "after" {
				want = 52
			}
			if err == nil || cmd.ProcessState.ExitCode() != want {
				t.Fatalf("%v: %s", err, out)
			}
			s = start(t, loc)
			db := inspect(t, loc)
			n := 0
			if point == "after" {
				n = 1
			}
			count(t, db, "provider_bindings", n)
			count(t, db, "provider_binding_checks", n)
			assertBundle(t, db, 0)
			in, obs := bindingFixture("profile-b")
			id := "profile-b"
			if point == "after" {
				_, obs = bindingFixture("profile-a")
				id = "profile-a"
			}
			got, err := s.Bind(t.Context(), store.WorkRef{TriggerID: r.ID}, in, &obs)
			must(t, err)
			if got.Binding.WorkID != work.ID || got.Binding.Profile.ID != id || got.Binding.State != "bound" {
				t.Fatal("崩溃后更换了已提交绑定", got)
			}
			accepted, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), r.ID)
			must(t, err)
			got, err = s.Binding(t.Context(), store.WorkRef{TicketID: accepted.TicketID}, "router")
			must(t, err)
			if got.Binding.WorkID != work.ID || got.Binding.Profile.ID != id {
				t.Fatal(got)
			}
			assertBundle(t, db, 1)
			count(t, db, "provider_bindings", 1)
		})
	}
}

func TestBindingRestoreRemainsBlocked(t *testing.T) {
	ctx := t.Context()
	_, live := setup(t)
	r := record(t, live, issue(), 1)
	in, obs := bindingFixture("profile-a")
	initial, err := live.Bind(ctx, store.WorkRef{TriggerID: r.ID}, in, &obs)
	must(t, err)
	snapshot, dst := fresh(t, "绑定快照"), fresh(t, "绑定恢复")
	must(t, live.Backup(ctx, snapshot))
	must(t, store.Restore(ctx, snapshot, dst))
	for range 2 {
		s := start(t, dst)
		prior, err := s.Binding(ctx, store.WorkRef{TriggerID: r.ID}, "router")
		must(t, err)
		if !reflect.DeepEqual(prior.Binding, initial.Binding) {
			t.Fatal("快照丢失原绑定", prior)
		}
		for _, role := range []string{"router", "worker"} {
			request := in
			request.Role, request.Client = role, "codex"
			got, err := s.Bind(ctx, store.WorkRef{TriggerID: r.ID}, request, &obs)
			if !errors.Is(err, store.ErrRestoring) || !reflect.DeepEqual(got, provider.Selection{}) {
				t.Fatal("绑定绕过恢复保护", got, err)
			}
		}
		_, _, err = s.BeginEval(ctx, r.ID)
		if !errors.Is(err, store.ErrRestoring) {
			t.Fatal(err)
		}
		count(t, inspect(t, dst), "provider_bindings", 1)
		count(t, inspect(t, dst), "tickets", 0)
		must(t, s.Close())
	}
}

func TestBindingCannotReviveStoppedWork(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	r := record(t, s, issue(), 1)
	in, obs := bindingFixture("profile-a")
	original, err := s.Bind(ctx, store.WorkRef{TriggerID: r.ID}, in, &obs)
	must(t, err)
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, r.ID)
	must(t, err)
	must(t, s.Revoke(ctx, o.TicketID))
	next, _ := bindingFixture("profile-b")
	got, err := s.Bind(ctx, store.WorkRef{TicketID: o.TicketID}, next, &obs)
	must(t, err)
	if got.Binding.State != "paused" || got.Binding.WorkID != original.Binding.WorkID || got.Binding.Profile.ID != "profile-a" {
		t.Fatal(got)
	}
	denied := false
	for _, d := range got.Inspection.Diagnostics {
		denied = denied || d.Code == "work_denied"
	}
	if !denied {
		t.Fatal("停止后仅观测不能恢复", got)
	}
	db := inspect(t, loc)
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "mandates WHERE status='revoked'", 1)
	count(t, db, "assignments", 0)
	count(t, db, "provider_bindings", 1)
}
