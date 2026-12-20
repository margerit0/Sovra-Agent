package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

const exitText = "合成的限定输入"

type exitCase struct {
	s       *store.Store
	loc     store.Location
	p       domain.Policy
	event   domain.Event
	profile provider.Profile
	in      store.Preparation
}

func exitCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func exitWork(t *testing.T, role, billing string, strength domain.Strength, client string) *exitCase {
	t.Helper()
	ctx := t.Context()
	x := &exitCase{loc: store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}}
	x.s = exitOpen(t, x.loc)
	x.p = domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	_, err := x.s.SetPolicy(ctx, 0, x.p)
	exitCheck(t, err)
	x.event = domain.Event{Key: domain.EventKey{Source: x.p.Source, Repository: x.p.Repository, EventID: "issue"}, Thread: "42", AuthorID: x.p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: x.p.Scope, Strength: strength, Body: "合成请求"}
	r, err := x.s.Record(ctx, x.event, 1)
	exitCheck(t, err)
	a, _, err := x.s.BeginEval(ctx, r.ID)
	exitCheck(t, err)
	x.in.Ref = store.WorkRef{TriggerID: r.ID}
	if role == "worker" {
		o, err := x.s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
		exitCheck(t, err)
		x.in.Ref.TicketID = o.TicketID
		x.in.Assignment, err = x.s.Assign(ctx, o.TicketID, protocol.Workspace{ID: "ws", Repository: x.p.Repository, Scope: x.p.Scope, Base: "base", Target: "target"})
		exitCheck(t, err)
	} else {
		x.in.Eval = a.Ref
	}
	x.bind(t, role, billing, "req", client)
	return x
}

func (x *exitCase) bind(t *testing.T, role, billing, id, client string) {
	t.Helper()
	routes := []provider.Route{{Service: "service", AccountRef: "a", Billing: billing}, {Service: "service", AccountRef: "b", Billing: billing}}
	p := provider.Profile{ID: "profile", Revision: 2, Client: client, Manager: "native", Forwarded: new(false), Routes: routes}
	x.profile = p
	o := &provider.Observation{Trusted: true, RunnerID: "runner", Client: p.Client, ClientVersion: "1.2.3", ProfileID: p.ID, ProfileRevision: p.Revision, Manager: p.Manager, Forwarded: p.Forwarded, AuthClass: "login", PossibleRoutes: routes, Constrained: true, EvidenceRef: "proof", ObservedAt: time.Now()}
	b, err := x.s.Bind(t.Context(), x.in.Ref, provider.SelectionInput{Role: role, RunnerID: o.RunnerID, Client: p.Client, External: &p}, o)
	exitCheck(t, err)
	digest := provider.CodexInputFingerprint(exitText)
	if client == "claude" {
		digest = provider.ClaudeInputFingerprint(exitText)
	}
	r, err := x.s.RecordUsageRequest(t.Context(), x.in.Ref, provider.UsageRequestInput{RequestID: id, Role: role, RunnerID: o.RunnerID, BindingRevision: b.Binding.Revision, OperationID: "op-" + id, Fingerprint: digest})
	exitCheck(t, err)
	x.in.Target = r.Target
	x.in.Observation = o
	x.in.Allowed = routes
	x.in.Quota = "available"
}

func (x *exitCase) run(t *testing.T, decision, reason string) store.Dispatch {
	t.Helper()
	d, err := engine.Prepare(t.Context(), x.s, x.in, exitText)
	exitCheck(t, err)
	if d.Decision != decision || d.Reason != reason || d.Target != x.in.Target || decision == "paused" && (d.NextAction == "" || d.Reserved != 0) {
		t.Fatalf("准备结果 %+v", d)
	}
	return d
}

func (x *exitCase) db(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(x.loc.Dir, "engine.sqlite")))
	exitCheck(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}

func exitCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var n int
	exitCheck(t, db.QueryRow(query).Scan(&n))
	if n != want {
		t.Fatalf("%s = %d, want %d", query, n, want)
	}
}

func exitManager(t *testing.T) context.Context {
	id, err := provider.TrustManagementIdentity("owner", true)
	exitCheck(t, err)
	return provider.WithManagementIdentity(t.Context(), id)
}

func (x *exitCase) paid(t *testing.T) provider.GrantChange {
	ctx := exitManager(t)
	scope := provider.GrantScope{Role: x.in.Target.Role, Project: x.p.Repository, Purpose: "repair"}
	if scope.Role == "router" {
		scope.Purpose = "assess"
	}
	g := provider.GrantChange{OperationID: "grant", GrantID: "g", Action: "grant", ProfileID: x.profile.ID, Routes: x.profile.Routes, Scope: []provider.GrantScope{scope}}
	_, err := x.s.ChangePaidGrant(ctx, x.profile, g)
	exitCheck(t, err)
	p, err := x.s.SetBudgetPolicy(ctx, x.profile, provider.BudgetChange{OperationID: "budget", ProfileID: x.profile.ID, Rule: provider.BudgetRule{Limit: new(int64(300)), Currency: "USD", Precision: new(2), Period: "day", Timezone: "UTC"}})
	exitCheck(t, err)
	w, err := store.BudgetWindow(p, time.Now())
	exitCheck(t, err)
	e := provider.BudgetEvidence{Target: x.in.Target, PolicyRevision: p.Revision, PeriodID: w.ID(), Period: p.Period, Timezone: p.Timezone, Currency: p.Currency, Precision: p.Precision, Proof: provider.UsageProof{Source: "test", ID: "cost", Ref: "bound"}}
	x.in.Facts = provider.BudgetFacts{BudgetEvidence: e, HistoryComplete: true, Bound: &provider.CallBound{BudgetEvidence: e, Routes: x.profile.Routes, Upper: new(int64(200)), Input: true, Output: true, InternalCalls: true, Retries: true, Fallbacks: true, Surcharges: true}}
	return g
}

func exitOpen(t *testing.T, loc store.Location) *store.Store {
	s, err := store.Open(t.Context(), loc)
	exitCheck(t, err)
	t.Cleanup(func() { s.Close() })
	return s
}

func (x *exitCase) exit(before func(), r provider.Route) *runner.ModelExit {
	return runner.NewSyntheticModelExit(r, func() (store.Preparation, string) {
		if before != nil {
			before()
		}
		return x.in, exitText
	})
}

func (x *exitCase) revoke(t *testing.T) {
	_, err := x.s.ChangePaidGrant(exitManager(t), x.profile, provider.GrantChange{OperationID: "revoke", Action: "revoke", GrantID: "g", ProfileID: x.profile.ID, ExpectedRevision: 1})
	exitCheck(t, err)
}

func TestModelExitIntentBarrier(t *testing.T) {
	for _, name := range []string{"stop", "revoke", "internal_retry", "fallback", "extra_paid", "quota", "authority", "observation", "epoch", "bound", "policy", "freeze", "payload", "alternate", "operation", "period"} {
		t.Run(name, func(t *testing.T) {
			// 同一条出口路径按合成时序推进。许可生效前的拒绝另验，不能因系统回拨跳过载荷检查。
			synctest.Test(t, func(t *testing.T) {
				x := exitWork(t, "worker", "metered", domain.Patch, "codex")
				ctx := t.Context()
				x.paid(t)
				time.Sleep(time.Second)
				d := x.run(t, "prepared", "")
				db := x.db(t)
				route := x.profile.Routes[0]
				if name == "alternate" {
					route.Billing = "extra_paid"
				}
				reached := false
				out := runner.NewSyntheticModelExit(route, func() (store.Preparation, string) {
					reached = true
					exitCount(t, db, "SELECT count(*) FROM provider_sends WHERE state='sending'", 1)
					u, err := x.s.Usage(ctx, "req")
					exitCheck(t, err)
					if u.Delivery != "possible" {
						t.Fatal(u)
					}
					if _, err := x.s.ReserveCharge(ctx, x.in.Ref, "repair", x.in.Facts); err == nil {
						t.Fatal("意图后又可预留")
					}
					x.run(t, "paused", "outcome_unknown")
					text := exitText
					switch name {
					case "stop":
						exitCheck(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
					case "revoke":
						x.revoke(t)
					case "internal_retry":
						retry := x.exit(nil, route)
						if _, err := engine.Send(ctx, x.s, d, retry); err == nil || retry.Count() != 0 {
							t.Fatal("重入")
						}
						x.revoke(t)
					case "fallback":
						x.in.Allowed = x.profile.Routes[:1]
					case "extra_paid":
						x.in.Observation.PossibleRoutes = append(x.profile.Routes, provider.Route{Service: "service", AccountRef: "a", Billing: "extra_paid"})
					case "quota":
						x.in.Quota = "exhausted"
					case "authority":
						x.in.Observation = nil
					case "observation":
						x.in.Observation.Constrained = false
					case "epoch":
						x.in.Assignment.Epoch++
					case "operation":
						x.in.Target.OperationID = "other"
					case "bound":
						x.in.Facts.Bound.Retries = false
					case "period":
						x.in.Facts.PeriodID = "old"
					case "policy":
						_, err = x.s.SetBudgetPolicy(exitManager(t), x.profile, provider.BudgetChange{OperationID: "off", ExpectedRevision: 1, ProfileID: x.profile.ID, Rule: provider.BudgetRule{Mode: "off"}})
						exitCheck(t, err)
					case "freeze":
						_, err = x.s.ReconcileUsage(ctx, "req", &provider.UsageEvidence{Target: d.Target, Trusted: true, Kind: "usage", Source: "fixture", ID: "claim", Ref: "claim", Time: time.Now(), Scope: "request", ActualRoute: &provider.Route{Service: "other", AccountRef: "a", Billing: "metered"}})
						exitCheck(t, err)
					case "payload":
						text += "changed"
					}
					return x.in, text
				})
				result, err := engine.Send(ctx, x.s, d, out)
				if !reached || out.Count() != 0 || result.State == "sent" || (err == nil && result.Reason == "") {
					t.Fatal(reached, out.Count(), result, err)
				}
				if name == "stop" || name == "revoke" {
					exitCount(t, db, "SELECT released FROM provider_charges", 1)
				}
				if name == "freeze" {
					exitCount(t, db, "SELECT hold FROM provider_charges", 200)
				}
			})
		})
	}
}

func TestModelExitOnce(t *testing.T) {
	for _, billing := range []string{"subscription", "extra_paid", "metered"} {
		t.Run(billing, func(t *testing.T) {
			x := exitWork(t, "worker", billing, domain.Patch, "claude")
			if billing != "subscription" {
				x.paid(t)
			}
			ctx := t.Context()
			d := x.run(t, "prepared", "")
			out := x.exit(nil, x.profile.Routes[1])
			var wg sync.WaitGroup
			for range 8 {
				wg.Go(func() { _, _ = engine.Send(ctx, x.s, d, out) })
			}
			wg.Wait()
			u, err := x.s.Usage(ctx, "req")
			exitCheck(t, err)
			if out.Count() != 1 || out.Last() != d.Target || u.Delivery != "sent" || u.State != "pending" {
				t.Fatal(out.Count(), u)
			}
			if billing != "subscription" {
				x.revoke(t)
			}
			exitCheck(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
			_, _ = engine.Send(ctx, x.s, d, out)
			if out.Count() != 1 {
				t.Fatal("重复交接")
			}
			exitCount(t, x.db(t), "SELECT count(*) FROM provider_sends WHERE state='sent'", 1)
		})
	}
}

func TestModelExitRetry(t *testing.T) {
	x := exitWork(t, "router", "metered", domain.Patch, "codex")
	x.paid(t)
	ctx := t.Context()
	old := x.run(t, "prepared", "")
	out := x.exit(func() { x.in.Quota = "exhausted" }, x.profile.Routes[0])
	r, err := engine.Send(ctx, x.s, old, out)
	exitCheck(t, err)
	if r.State != "not_sent" || out.Count() != 0 {
		t.Fatal(r)
	}
	x.in.Quota = "available"
	fresh := x.run(t, "prepared", "")
	if fresh.PreparationID == old.PreparationID || fresh.Reserved != 200 {
		t.Fatal(fresh)
	}
	retry := x.exit(nil, x.profile.Routes[1])
	if _, err = engine.Send(ctx, x.s, old, retry); err == nil || retry.Count() != 0 {
		t.Fatal("旧轮次")
	}
	r, err = engine.Send(ctx, x.s, fresh, retry)
	exitCheck(t, err)
	if r.State != "sent" || retry.Count() != 1 {
		t.Fatal(r)
	}
}

func TestModelExitDisabledAndRestored(t *testing.T) {
	x := exitWork(t, "router", "subscription", domain.Patch, "codex")
	ctx := t.Context()
	d := x.run(t, "prepared", "")
	for _, disabled := range []*runner.ModelExit{nil, {}, runner.NewSyntheticModelExit(x.profile.Routes[0], nil)} {
		if _, err := engine.Send(ctx, x.s, d, disabled); err == nil {
			t.Fatal("不可排序路径")
		}
	}
	backup := store.Location{Dir: filepath.Join(t.TempDir(), "copy")}
	dst := store.Location{Dir: filepath.Join(t.TempDir(), "restored")}
	exitCheck(t, x.s.Backup(ctx, backup))
	exitCheck(t, store.Restore(ctx, backup, dst))
	out := x.exit(nil, x.profile.Routes[0])
	if _, err := engine.Send(ctx, exitOpen(t, dst), d, out); !errors.Is(err, store.ErrRestoring) || out.Count() != 0 {
		t.Fatal(err)
	}
}

func (x *exitCase) restart(t *testing.T) {
	exitCheck(t, x.s.Close())
	x.s = exitOpen(t, x.loc)
	a, _, err := x.s.BeginEval(t.Context(), x.in.Ref.TriggerID)
	exitCheck(t, err)
	x.in.Eval = a.Ref
}

func deliveryFact(d store.Dispatch, state, ref string) *provider.UsageEvidence {
	return &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "proof-" + ref, Ref: ref, Time: time.Now(), Kind: "delivery", Delivery: state}
}

func TestModelExitProcessCrash(t *testing.T) {
	ctx := t.Context()
	if dir := os.Getenv("SOVRA_EXIT_DIR"); dir != "" {
		s := exitOpen(t, store.Location{Dir: dir})
		u, err := s.Usage(ctx, "req")
		exitCheck(t, err)
		d := store.Dispatch{Target: u.Request.Target, PreparationID: os.Getenv("SOVRA_EXIT_ID")}
		out := runner.NewSyntheticModelExit(u.Request.Binding.Profile.Routes[0], func() (store.Preparation, string) {
			os.Exit(43)
			return store.Preparation{}, ""
		})
		_, err = engine.Send(ctx, s, d, out)
		t.Fatal(err)
	}
	x := exitWork(t, "router", "metered", domain.Patch, "codex")
	x.paid(t)
	d := x.run(t, "prepared", "")
	exitCheck(t, x.s.Close())
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestModelExitProcessCrash$")
	cmd.Env = []string{"SOVRA_EXIT_DIR=" + x.loc.Dir, "SOVRA_EXIT_ID=" + d.PreparationID, "TMPDIR=" + t.TempDir(), "TEMP=" + t.TempDir()}
	data, err := cmd.CombinedOutput()
	var status *exec.ExitError
	if !errors.As(err, &status) || status.ExitCode() != 43 {
		t.Fatal(err, string(data))
	}
	x.restart(t)
	db := x.db(t)
	exitCount(t, db, "SELECT count(*) FROM provider_sends WHERE state='unknown'", 1)
	x.run(t, "paused", "outcome_unknown")
	if _, err = x.s.ReserveCharge(ctx, x.in.Ref, "assess", x.in.Facts); err == nil {
		t.Fatal("未知重新预留")
	}
	if _, err = x.s.ReconcileUsage(ctx, "req", deliveryFact(d, "not_sent", "wrong")); err == nil {
		t.Fatal("错轮次释放")
	}
	exitCount(t, db, "SELECT hold FROM provider_charges", 200)
	proof := deliveryFact(d, "not_sent", d.PreparationID)
	_, err = x.s.ReconcileUsage(ctx, "req", proof)
	exitCheck(t, err)
	exitCount(t, db, "SELECT released FROM provider_charges", 1)
	fresh := x.run(t, "prepared", "")
	if fresh.Reserved != 200 {
		t.Fatal(fresh)
	}
	retry := x.exit(func() {
		_, err = x.s.ReconcileUsage(ctx, "req", proof)
		exitCheck(t, err)
		stale := deliveryFact(d, "not_sent", d.PreparationID)
		stale.ID = "delayed"
		if _, err = x.s.ReconcileUsage(ctx, "req", stale); err == nil {
			t.Fatal("旧证明取消新交接")
		}
		exitCount(t, db, "SELECT hold FROM provider_charges", 200)
	}, x.profile.Routes[1])
	result, err := engine.Send(ctx, x.s, fresh, retry)
	exitCheck(t, err)
	if retry.Count() != 1 || result.State != "sent" {
		t.Fatal(result)
	}
}

func TestModelExitLostReceipt(t *testing.T) {
	// 回执回滚与重启使用稳定的合成时间；许可生效前的拒绝另行验证。
	synctest.Test(t, func(t *testing.T) {
		x := exitWork(t, "router", "metered", domain.Patch, "codex")
		x.paid(t)
		ctx := t.Context()
		d := x.run(t, "prepared", "")
		out := x.exit(nil, x.profile.Routes[0])
		db := x.db(t)
		_, err := db.Exec("CREATE TRIGGER reject_intent BEFORE INSERT ON provider_sends BEGIN SELECT RAISE(ABORT,'rollback'); END")
		exitCheck(t, err)
		if _, err = engine.Send(ctx, x.s, d, out); err == nil || out.Count() != 0 {
			t.Fatal("意图提交失败仍发送")
		}
		exitCount(t, db, "SELECT count(*) FROM provider_sends", 0)
		_, err = db.Exec("DROP TRIGGER reject_intent; CREATE TRIGGER reject_receipt BEFORE UPDATE ON provider_sends WHEN new.state='sent' BEGIN SELECT RAISE(ABORT,'rollback'); END")
		exitCheck(t, err)
		r, err := engine.Send(ctx, x.s, d, out)
		if err == nil || out.Count() != 1 || r.State != "unknown" {
			t.Fatal(r, err)
		}
		_, err = db.Exec("DROP TRIGGER reject_receipt")
		exitCheck(t, err)
		exitCheck(t, db.Close())
		x.restart(t)
		db = x.db(t)
		x.run(t, "paused", "outcome_unknown")
		_, _ = engine.Send(ctx, x.s, d, out)
		if out.Count() != 1 {
			t.Fatal("重启后再次交接")
		}
		exitCount(t, db, "SELECT hold FROM provider_charges", 200)
		x.revoke(t)
		e := deliveryFact(d, "sent", d.PreparationID)
		_, err = x.s.ReconcileUsage(ctx, "req", e)
		exitCheck(t, err)
		exitCount(t, db, "SELECT count(*) FROM provider_sends WHERE state='sent'", 1)
		e.Kind, e.Delivery, e.ID, e.Scope, e.Amount = "usage", "", "bill", "request", &provider.UsageAmount{Units: 123, Currency: "USD", Precision: 2, Basis: "settled"}
		for range 2 {
			_, err = x.s.ReconcileUsage(ctx, "req", e)
			exitCheck(t, err)
		}
		exitCount(t, db, "SELECT actual FROM provider_charges WHERE hold IS NULL", 123)
	})
}

func TestModelExitLiveProof(t *testing.T) {
	x := exitWork(t, "router", "metered", domain.Patch, "codex")
	x.paid(t)
	d := x.run(t, "prepared", "")
	out := x.exit(func() {
		if _, err := x.s.ReconcileUsage(t.Context(), "req", deliveryFact(d, "not_sent", d.PreparationID)); err == nil {
			t.Fatal("仍在交接时退款")
		}
	}, x.profile.Routes[0])
	r, err := engine.Send(t.Context(), x.s, d, out)
	exitCheck(t, err)
	if out.Count() != 1 || r.State != "sent" {
		t.Fatal(r)
	}
}

func TestModelExitRouterPolicyAndRebind(t *testing.T) {
	for _, policy := range []bool{false, true} {
		x := exitWork(t, "router", "subscription", domain.Patch, "codex")
		d := x.run(t, "prepared", "")
		ctx := t.Context()
		out := x.exit(func() {
			if policy {
				_, err := x.s.SetPolicy(ctx, 1, x.p)
				exitCheck(t, err)
			} else {
				x.in.Observation.PossibleRoutes = x.profile.Routes[:1]
				_, err := x.s.Bind(ctx, x.in.Ref, provider.SelectionInput{Role: "router", RunnerID: "runner"}, x.in.Observation)
				exitCheck(t, err)
			}
		}, x.profile.Routes[0])
		r, err := engine.Send(ctx, x.s, d, out)
		if err != nil || r.State != "not_sent" || out.Count() != 0 {
			t.Fatal(r, err)
		}
	}
}

func TestModelExitAdditionalEvidence(t *testing.T) {
	for _, state := range []string{"possible", "sent"} {
		t.Run(state, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, "codex")
			x.paid(t)
			d := x.run(t, "prepared", "")
			out := x.exit(func() {
				_, err := x.s.ReconcileUsage(t.Context(), "req", deliveryFact(d, state, "independent"))
				exitCheck(t, err)
			}, x.profile.Routes[0])
			_, err := engine.Send(t.Context(), x.s, d, out)
			exitCheck(t, err)
			if out.Count() != 0 {
				t.Fatal("收到独立交接证据后仍发送")
			}
			db := x.db(t)
			exitCount(t, db, "SELECT hold FROM provider_charges", 200)
			if state == "sent" {
				exitCount(t, db, "SELECT count(*) FROM provider_sends WHERE state='sent'", 1)
			}
		})
	}
}

func TestModelExitConcurrentControl(t *testing.T) {
	for _, stop := range []bool{false, true} {
		x := exitWork(t, "worker", "extra_paid", domain.Patch, "codex")
		x.paid(t)
		d := x.run(t, "prepared", "")
		ctx := t.Context()
		ready, start, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		out := x.exit(func() { close(ready); <-start }, x.profile.Routes[1])
		go func() {
			defer close(done)
			_, err := engine.Send(ctx, x.s, d, out)
			if err != nil {
				t.Error(err)
			}
		}()
		select {
		case <-ready:
		case <-done:
			t.Fatal("未到交接屏障")
		}
		close(start)
		if stop {
			exitCheck(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
		} else {
			x.revoke(t)
		}
		count := out.Count()
		<-done
		if out.Count() != count || count > 1 {
			t.Fatal("撤权提交后仍交接")
		}
		db := x.db(t)
		exitCount(t, db, "SELECT count(*) FROM provider_sends WHERE state='sent'", int(count))
		exitCount(t, db, "SELECT released FROM provider_charges", 1-int(count))
	}
}

func TestModelExitBudgetModes(t *testing.T) {
	for _, mode := range []string{"off", "advisory"} {
		for _, revoke := range []bool{false, true} {
			x := exitWork(t, "worker", "extra_paid", domain.Patch, "codex")
			x.paid(t)
			rule := provider.BudgetRule{Mode: mode}
			if mode == "advisory" {
				rule = provider.BudgetRule{Mode: mode, AdvisoryChosen: true, Limit: new(int64(1)), Currency: "USD", Precision: new(2), Period: "day", Timezone: "UTC"}
			}
			_, err := x.s.SetBudgetPolicy(exitManager(t), x.profile, provider.BudgetChange{OperationID: "change", ExpectedRevision: 1, ProfileID: x.profile.ID, Rule: rule})
			exitCheck(t, err)
			x.in.Facts.PolicyRevision = 2
			x.in.Facts.Bound = nil
			x.in.Facts.Forecast = new(int64(500))
			reason := ""
			if mode == "advisory" {
				reason = "advisory_threshold"
			}
			d := x.run(t, "prepared", reason)
			out := x.exit(func() {
				if revoke {
					x.revoke(t)
				}
			}, x.profile.Routes[1])
			r, err := engine.Send(t.Context(), x.s, d, out)
			exitCheck(t, err)
			if revoke {
				if r.Reason != "grant_denied" || out.Count() != 0 {
					t.Fatal(r)
				}
			} else if out.Count() != 1 || r.State != "sent" || mode == "advisory" && r.Budget.Reason != "advisory_threshold" {
				t.Fatal(r)
			}
		}
	}
}

func TestModelExitUnknownWindow(t *testing.T) {
	x := exitWork(t, "router", "metered", domain.Patch, "codex")
	x.paid(t)
	d := x.run(t, "prepared", "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out := x.exit(cancel, x.profile.Routes[0])
	if r, err := engine.Send(ctx, x.s, d, out); err == nil || r.State != "unknown" || out.Count() != 0 {
		t.Fatal(r, err)
	}
	x.restart(t)
	db := x.db(t)
	_, err := db.Exec("UPDATE provider_charges SET start_utc=start_utc-86400,end_utc=end_utc-86400,booked_utc=booked_utc-86400; UPDATE provider_budget_windows SET start_utc=start_utc-86400,end_utc=end_utc-86400")
	exitCheck(t, err)
	if _, err = x.s.ReserveCharge(t.Context(), x.in.Ref, "assess", x.in.Facts); !errors.Is(err, store.ErrUsageConflict) {
		t.Fatal(err)
	}
	x.run(t, "paused", "outcome_unknown")
	exitCount(t, db, "SELECT hold FROM provider_charges WHERE end_utc<=unixepoch()", 200)
}
