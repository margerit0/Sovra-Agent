package integration_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestB07ProviderRouter(t *testing.T) {
	ctx := t.Context()
	x := exitWork(t, "router", "subscription", domain.Patch, "codex")
	exitCheck(t, x.s.AbandonEval(ctx, x.in.Eval))
	choice := provider.SelectionInput{Role: "router", RunnerID: "runner"}
	_, err := x.s.Bind(ctx, x.in.Ref, choice, nil)
	exitCheck(t, err)
	observe := x.in.Observation
	x.in.Observation = nil
	out := x.exit(nil, x.profile.Routes[0])
	eval := engine.ProviderEval{Ledger: x.s, Choice: choice, Preparation: x.in, RequestID: "req", Text: exitText, Review: func(ctx context.Context, a store.Assessment, in store.Preparation, d store.Dispatch) (store.Proposal, error) {
		x.in = in
		r, err := engine.Send(ctx, x.s, d, out)
		if err != nil || r.State != "sent" {
			return store.Proposal{}, store.ErrUsageDenied
		}
		_, err = x.s.ReconcileUsage(ctx, "req", &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "review", Ref: "decision", Time: time.Now(), Kind: "result", Business: "completed"})
		if err != nil {
			return store.Proposal{}, err
		}
		return allow(ctx, a)
	}}
	for range 3 {
		r, err := x.s.Record(ctx, x.event, 1)
		exitCheck(t, err)
		_, _ = eval.Eval(ctx, r.ID)
		o, err := x.s.Outcome(ctx, r.ID)
		exitCheck(t, err)
		if o.State != "pending" || o.TicketID != 0 || o.Reason == "" || out.Count() != 0 {
			t.Fatal(o, out.Count())
		}
	}
	exitCheck(t, x.s.Close())
	x.s = exitOpen(t, x.loc)
	eval.Ledger = x.s
	eval.Preparation.Observation = observe
	trigger := x.in.Ref.TriggerID
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { _, _ = eval.Eval(ctx, trigger) })
	}
	wg.Wait()
	o, err := x.s.Outcome(ctx, x.in.Ref.TriggerID)
	exitCheck(t, err)
	if o.TicketID == 0 || out.Count() != 1 || out.Last() != x.in.Target {
		t.Fatalf("原配置恢复后三投结果 %+v，实收 %d", o, out.Count())
	}
	db := x.db(t)
	for _, table := range []string{"tickets", "mandates", "decisions", "confirmation_intents", "provider_sends"} {
		exitCount(t, db, "SELECT count(*) FROM "+table, 1)
	}
}

func providerWorker(t *testing.T) (*exitCase, *engine.Worker, *runner.Workspace) {
	ctx := t.Context()
	loc, s := setup(t)
	b, err := runner.Bind(ctx, sampleRepo(t), issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	exitCheck(t, err)
	_, w := scheduled(t, s, b)
	x := &exitCase{s: s, loc: loc, p: policy(), in: store.Preparation{Ref: store.WorkRef{TicketID: w.Assignment().TicketID}, Assignment: w.Assignment()}}
	x.bind(t, "worker", "subscription", "req", "codex")
	return x, w, b
}

func TestB07ProviderCursor(t *testing.T) {
	for _, mode := range []string{"unknown", "consumed", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			x, w, _ := providerWorker(t)
			o := change(t, x.s)
			id := o.TicketID
			d := x.run(t, "prepared", "")
			out := x.exit(func() {
				switch mode {
				case "unknown":
					_, err := x.s.TransferInput(ctx, x.in.Assignment, 1, time.Now(), func(store.Input, bool) store.InputResult { return store.Uncertain })
					if err == nil {
						t.Fatal("未知被确认")
					}
				case "consumed":
					_, err := w.DeliverInput(ctx, 1, time.Now(), &originalSession{})
					exitCheck(t, err)
					exitCheck(t, w.Progress(ctx, store.Progress{Position: 1, TriggerID: o.TriggerID, Ref: "reviewed", Pending: "tests"}))
				case "stopped":
					exitCheck(t, x.s.Revoke(ctx, id))
				}
			}, x.profile.Routes[0])
			r, err := engine.Send(ctx, x.s, d, out)
			if err != nil || r.State != "not_sent" || out.Count() != 0 {
				t.Errorf("旧游标仍交接 %s %d %v", r.State, out.Count(), err)
			}
			x.in.Observation = nil
			if mode == "stopped" {
				return
			}
			recovered, err := engine.RecoverProvider(ctx, x.s, x.in, exitText)
			paused := recovered.Dispatch
			exitCheck(t, err)
			cp := recovered.Checkpoint
			exitCheck(t, err)
			if paused.Decision != "paused" || paused.NextAction == "" || cp.Cursor == 1 && (cp.Progress != "reviewed" || cp.Pending != "tests") || mode != "consumed" && cp.Cursor != 0 {
				t.Fatal(paused, cp)
			}
		})
	}
}

func TestB07ProviderLate(t *testing.T) {
	ctx := t.Context()
	x := exitWork(t, "worker", "metered", domain.Patch, "claude")
	x.paid(t)
	d := x.run(t, "prepared", "")
	out := x.exit(nil, x.profile.Routes[0])
	r, err := engine.Send(ctx, x.s, d, out)
	exitCheck(t, err)
	if r.State != "sent" {
		t.Fatal(r)
	}
	x.revoke(t)
	exitCheck(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
	exitCheck(t, x.s.Close())
	x.s = exitOpen(t, x.loc)
	e := &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "late", Ref: "invoice", Time: time.Now(), Kind: "usage", Scope: "request", Amount: &provider.UsageAmount{Units: 97, Currency: "USD", Precision: 2, Basis: "settled"}}
	for range 2 {
		_, err = x.s.ReconcileUsage(ctx, "req", e)
		exitCheck(t, err)
	}
	x.run(t, "paused", "work_denied")
	_, _ = engine.Send(ctx, x.s, d, out)
	if out.Count() != 1 {
		t.Fatal("已停工单复活")
	}
	exitCount(t, x.db(t), "SELECT actual FROM provider_charges WHERE hold IS NULL", 97)
}
func TestB07ProviderWorkerRestart(t *testing.T) {
	ctx := t.Context()
	x, w, b := providerWorker(t)
	o := change(t, x.s)
	_, err := w.DeliverInput(ctx, 1, time.Now(), &originalSession{})
	must(t, err)
	must(t, w.Progress(ctx, store.Progress{Position: 1, TriggerID: o.TriggerID, Ref: "reviewed", Pending: "login"}))
	obs := x.in.Observation
	x.in.Observation = nil
	paused, err := engine.RecoverProvider(ctx, x.s, x.in, exitText)
	must(t, err)
	cp := paused.Checkpoint
	if cp.Cursor != 1 || cp.Progress != "reviewed" || cp.Pending != "login" || paused.Dispatch.Decision != "paused" || paused.Dispatch.NextAction == "" || paused.Dispatch.Target != x.in.Target {
		t.Fatal(paused)
	}
	// Router 只读已提交进度，不能把尚待验证的步骤写成完成。
	router := &exitCase{s: x.s, in: store.Preparation{Ref: x.in.Ref}}
	router.bind(t, "router", "subscription", "status", "claude")
	facts, err := engine.RecoverProvider(ctx, x.s, router.in, exitText)
	must(t, err)
	if facts.Dispatch.Purpose != "progress" || facts.Dispatch.Decision != "prepared" || facts.Checkpoint.Pending != "login" || facts.Checkpoint.Progress != "reviewed" {
		t.Fatal(facts)
	}
	must(t, x.s.Close())
	x.s = exitOpen(t, x.loc)
	q, err := engine.NewScheduler(x.s, 1)
	must(t, err)
	recovered, err := q.Recover(ctx, o.TicketID, engine.RecoveryPlan{Workspace: b, Now: time.Now()})
	must(t, err)
	if recovered.Worker == nil || recovered.Checkpoint.Cursor != 1 {
		t.Fatal(recovered)
	}
	x.in.Assignment = recovered.Worker.Assignment()
	wrong := *obs
	wrong.ProfileID = "other"
	x.in.Observation = &wrong
	denied, err := engine.RecoverProvider(ctx, x.s, x.in, exitText)
	must(t, err)
	if denied.Dispatch.Decision != "paused" {
		t.Fatal(denied)
	}
	x.in.Observation = obs
	resume, err := engine.RecoverProvider(ctx, x.s, x.in, exitText)
	must(t, err)
	if resume.Dispatch.Decision != "prepared" || resume.Dispatch.Target != x.in.Target || resume.Dispatch.AttemptID == w.Assignment().AttemptID {
		t.Fatal(resume)
	}
	out := x.exit(nil, x.profile.Routes[0])
	_, err = engine.Send(ctx, x.s, resume.Dispatch, out)
	must(t, err)
	late, err := engine.RecoverProvider(ctx, x.s, x.in, exitText)
	must(t, err)
	if out.Count() != 1 || late.Dispatch.Reason != "outcome_unknown" {
		t.Fatal(late, out.Count())
	}
}
