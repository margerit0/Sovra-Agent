package integration_test

import (
	"context"
	"errors"
	"sovra/internal/protocol"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func b06Closed(t *testing.T, auto bool) (store.Location, *store.Store, *runner.Workspace, engine.Report) {
	t.Helper()
	ctx := t.Context()
	loc, s := setup(t)
	i := issue()
	if auto {
		p := policy()
		p.Auto = true
		_, err := s.SetPolicy(ctx, 1, p)
		must(t, err)
		i.Kind = domain.Inferred
	}
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, i, 1).ID)
	must(t, err)
	b, err := runner.Bind(ctx, sampleRepo(t), i.Repository, i.Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, err)
	q, err := engine.NewScheduler(s, 1)
	must(t, err)
	must(t, q.Enqueue(o.TicketID, b.Ref(), domain.Placement{RunnerID: "local", SessionRef: "session"}))
	w, err := q.Next(ctx)
	must(t, err)
	report, err := w.Repair(ctx, b, "Sign in")
	must(t, err)
	must(t, (engine.Router{Ledger: s}).Submit(ctx, b, report))
	r, err := s.Restart(ctx, o.TicketID)
	if err != nil || r.Phase != "closed" {
		t.Fatal(r, err)
	}
	return loc, s, b, report
}
func TestB06Reopen(t *testing.T) {
	for _, mode := range []string{"valid", "unwatched", "rule"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, s, _, report := b06Closed(t, mode == "rule")
			p := policy()
			if mode == "unwatched" {
				p.UnwatchedThread = "42"
				_, err := s.SetPolicy(ctx, 1, p)
				must(t, err)
			}
			if mode == "rule" {
				p.Auto = true
				p.RuleDisabled = true
				_, err := s.SetPolicy(ctx, 2, p)
				must(t, err)
			}
			i := issue()
			i.Kind = domain.Comment
			i.EventID = "follow"
			i.Body = "请复核配置"
			id := record(t, s, i, 2).ID
			out, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, id)
			must(t, err)
			db := inspect(t, loc)
			if mode == "valid" {
				if out.TicketID != report.Assignment.TicketID || out.State != "follow_up" {
					t.Fatalf("正常结单追问未接续原单 %+v", out)
				}
				count(t, db, "worker_inputs", 1)
			} else {
				count(t, db, "mandates WHERE status='revoked'", 1)
				if mode == "rule" && (out.State != "accepted" || out.TicketID == report.Assignment.TicketID) {
					t.Fatal(out)
				}
				if mode == "unwatched" && out.State != "denied" {
					t.Fatal(out)
				}
			}
		})
	}
}
func TestB06ReopenBasis(t *testing.T) {
	for _, mode := range []string{"qualification", "list", "strength", "automatic", "changed_rule", "previous_requester", "disabled", "self", "bot", "unlisted_reviewer"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, s, _, _ := b06Closed(t, true)
			i := issue()
			i.Kind = domain.Comment
			i.EventID = "more"
			p := policy()
			p.Auto = true
			want := "denied"
			switch mode {
			case "qualification":
				p.Disqualified = true
			case "list":
				p.Delisted = true
			case "strength":
				p.MaxStrength = domain.Read
			case "automatic":
				p.Auto = false
				want = "accepted"
			case "changed_rule":
				p.RuleID = "other"
				want = "accepted"
			case "previous_requester":
				p.Requester = "new"
				i.Author.ID = "new"
				want = "accepted"
			case "disabled":
				p.Enabled = false
			case "self":
				i.Author.ID = p.AgentID
			case "bot":
				i.Author.Kind = domain.Bot
			case "unlisted_reviewer":
				i.Author.ID = "unlisted"
			}
			_, err := s.SetPolicy(ctx, 2, p)
			must(t, err)
			id := record(t, s, i, 2).ID
			var n atomic.Int32
			ev := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) { n.Add(1); return allow(ctx, a) }}
			var wg sync.WaitGroup
			for range 4 {
				wg.Go(func() {
					if _, err := ev.Eval(ctx, id); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			s.Close()
			s = start(t, loc)
			ev.Ledger = s
			got, err := ev.Eval(ctx, record(t, s, i, 2).ID)
			must(t, err)
			db := inspect(t, loc)
			if got.State != want {
				t.Fatal(got)
			}
			count(t, db, "worker_inputs", 0)
			count(t, db, "tickets WHERE id=1 AND phase='closed'", 1)
			if mode == "self" || mode == "bot" || mode == "unlisted_reviewer" {
				count(t, db, "reopen_checks", 0)
				count(t, db, "mandates WHERE status='valid'", 1)
			} else {
				count(t, db, "reopen_checks WHERE state='revoked'", 1)
				count(t, db, "mandates WHERE status='revoked'", 1)
			}
			calls := 0
			if want == "accepted" {
				calls = 1
			}
			if n.Load() != int32(calls) {
				t.Fatal(n.Load())
			}
			count(t, db, "tickets", 1+calls)
			count(t, db, "evals WHERE trigger_id=2", calls)
		})
	}
}

type b06Sink struct {
	seen   []engine.Message
	status string
}

func (c *b06Sink) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	obs := engine.Observation{Address: a, Status: c.status, Allowed: true}
	if c.status == "received" {
		obs.ReceiptID = "verified"
	}
	return obs, nil
}
func (c *b06Sink) ReceiveInline(_ context.Context, m engine.Message) (engine.Observation, error) {
	c.seen = append(c.seen, m)
	if m.Kind == "delivery" {
		return engine.Observation{}, errors.New("lost")
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: "ok"}, nil
}
func TestB06ReopenJourney(t *testing.T) {
	ctx := t.Context()
	loc, s, b, report := b06Closed(t, false)
	id := report.Assignment.TicketID
	ch := &b06Sink{status: "absent"}
	d := engine.Delivery{Router: engine.Router{Ledger: s}, Channel: ch}
	list, err := s.Replies(ctx, id)
	must(t, err)
	at := time.Unix(1000, 0)
	for _, r := range list {
		_, err = d.Deliver(ctx, r.Key, at)
		must(t, err)
	}
	if len(ch.seen) != 2 || ch.seen[0].Kind != "confirmation" || ch.seen[1].Kind != "delivery" {
		t.Fatal(ch.seen)
	}
	i := issue()
	i.Kind = domain.ReviewReopened
	i.EventID = "track"
	ev := engine.Evaluator{Ledger: s, Router: allow}
	for range 3 {
		out, err := ev.Eval(ctx, record(t, s, i, 2).ID)
		if err != nil || out.Reason != "tracking_only" {
			t.Fatal(out, err)
		}
	}
	db := inspect(t, loc)
	count(t, db, "reopen_checks WHERE state='tracking'", 1)
	count(t, db, "tickets WHERE phase='closed'", 1)
	count(t, db, "worker_inputs", 0)
	count(t, db, "assignments WHERE state='active'", 0)
	p := policy()
	p.Reviewer = "reviewer"
	_, err = s.SetPolicy(ctx, 1, p)
	must(t, err)
	i.Kind = domain.Comment
	i.EventID = "later"
	i.Author.ID = p.Reviewer
	i.Body = "停全量测试，只跑登录模块"
	trigger := record(t, s, i, 3).ID
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			o, err := ev.Eval(ctx, trigger)
			if err != nil || o.TicketID != id || o.State != "follow_up" {
				t.Error(o, err)
			}
		})
	}
	wg.Wait()
	if err = (engine.Router{Ledger: s}).Submit(ctx, b, report); err == nil {
		t.Fatal("迟到报告覆盖")
	}
	count(t, db, "worker_inputs", 1)
	count(t, db, "assignments", 1)
	count(t, db, "evals", 1)
	s.Close()
	s = start(t, loc)
	d.Router.Ledger = s
	at = at.Add(time.Hour)
	state, err := d.Deliver(ctx, list[1].Key, at)
	if err != nil || state.State != "unknown" || len(ch.seen) != 2 {
		t.Fatal(state, err)
	}
	ch.status = "received"
	state, err = d.Deliver(ctx, list[1].Key, at)
	if err != nil || state.State != "sent" || len(ch.seen) != 2 {
		t.Fatal(state, err)
	}
	q, err := engine.NewScheduler(s, 1)
	must(t, err)
	plan := engine.RecoveryPlan{Workspace: b, Now: at}
	workers := make(chan *engine.Worker, 5)
	for range 5 {
		wg.Go(func() {
			x, err := q.Reopen(ctx, trigger, plan)
			if err != nil && !errors.Is(err, protocol.ErrConsumed) {
				t.Error(err)
			}
			if x.Worker != nil {
				workers <- x.Worker
			}
		})
	}
	wg.Wait()
	if len(workers) != 1 {
		t.Fatalf("接续执行者 %d", len(workers))
	}
	w := <-workers
	if w.Assignment().TicketID != id || w.Assignment().Workspace != b.Ref() || w.Assignment().AttemptID == report.Assignment.AttemptID {
		t.Fatal(w.Assignment())
	}
	session := &originalSession{}
	for range 3 {
		in, err := w.DeliverInput(ctx, 1, at, session)
		if err != nil || in.TriggerID != trigger {
			t.Fatal(in, err)
		}
	}
	if session.reads != 1 {
		t.Fatal(session.reads)
	}
	count(t, db, "assignments WHERE state='active'", 1)
	count(t, db, "tickets", 1)
	t.Log("实际顺序", ch.seen[0].Kind, ch.seen[1].Kind, "重开仅跟踪，追问接续同一会话", session.reads)
}

func TestB06ReopenReplace(t *testing.T) {
	for _, decision := range []store.Action{store.Accept, store.Ignore} {
		t.Run(string(decision), func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			ev := engine.Evaluator{Ledger: s, Router: allow}
			a, err := ev.Eval(ctx, record(t, s, issue(), 1).ID)
			must(t, err)
			p := policy()
			owner := domain.Principal{ID: p.Requester, Kind: domain.Human, Verified: true}
			must(t, s.SetControls(ctx, owner, 0, nil))
			i := issue()
			i.Kind = domain.Replacement
			i.EventID = "replace"
			i.Body = "停止这张工单，改做乙"
			id := record(t, s, i, 2).ID
			c := domain.Control{Source: p.Source, Repository: p.Repository, Thread: "42", EventID: i.EventID, Actor: owner, Visible: true, Ticket: a.TicketID, PolicyRev: 1, GrantRev: 1}
			var calls atomic.Int32
			ev.Router = func(_ context.Context, x store.Assessment) (store.Proposal, error) {
				calls.Add(1)
				return store.Proposal{Ref: x.Ref, Action: decision}, nil
			}
			var wg sync.WaitGroup
			for range 5 {
				wg.Go(func() {
					d, _, err := ev.StopAndReplace(ctx, id, c)
					if err != nil || d.State != "stopped" {
						t.Error(d, err)
					}
				})
			}
			wg.Wait()
			s.Close()
			s = start(t, loc)
			ev.Ledger = s
			d, out, err := ev.StopAndReplace(ctx, id, c)
			if err != nil || d.State != "stopped" || calls.Load() != 1 {
				t.Fatal(d, out, err, calls.Load())
			}
			db := inspect(t, loc)
			count(t, db, "control_events WHERE decision='stopped'", 1)
			count(t, db, "tickets WHERE phase='stopped'", 1)
			count(t, db, "mandates WHERE status='withdrawn'", 1)
			count(t, db, "decisions WHERE trigger_id=2", 1)
			if decision == store.Accept {
				count(t, db, "tickets", 2)
				if out.TicketID == a.TicketID || out.State != "accepted" {
					t.Fatal(out)
				}
			} else {
				count(t, db, "tickets", 1)
				if out.State != "ignored" {
					t.Fatal(out)
				}
			}
			i.Kind = domain.ReviewReopened
			i.EventID = "again"
			o, err := ev.Eval(ctx, record(t, s, i, 3).ID)
			if err != nil || o.TicketID == a.TicketID {
				t.Fatal(o, err)
			}
			i.Kind = domain.Comment
			i.EventID = "comment"
			i.Body = "继续"
			o, err = ev.Eval(ctx, record(t, s, i, 4).ID)
			if err != nil || o.TicketID == a.TicketID {
				t.Fatal(o, err)
			}
			count(t, db, "worker_inputs WHERE ticket_id=1", 0)
			count(t, db, "reopen_checks WHERE ticket_id=1", 0)
			count(t, db, "tickets WHERE id=1 AND phase='stopped'", 1)
		})
	}
}
func TestB06ReopenOrder(t *testing.T) {
	for _, mode := range []string{"before_close", "stop_before_recover", "late_receipt", "replacement_policy"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			ev := engine.Evaluator{Router: allow}
			if mode == "before_close" {
				loc, s := setup(t)
				b, r := repair(t, s, sampleRepo(t), "Sign in")
				out := change(t, s)
				if out.TicketID != r.Assignment.TicketID {
					t.Fatal(out)
				}
				if err := (engine.Router{Ledger: s}).Submit(ctx, b, r); !errors.Is(err, protocol.ErrDenied) {
					t.Fatal(err)
				}
				db := inspect(t, loc)
				count(t, db, "tickets WHERE phase='running'", 1)
				count(t, db, "reopen_checks", 0)
				return
			}
			loc, s, b, r := b06Closed(t, mode == "replacement_policy")
			ev.Ledger = s
			i := issue()
			i.Kind = domain.Comment
			i.EventID = "after"
			i.Body = "请复核配置"
			id := record(t, s, i, 2).ID
			p := policy()
			db := inspect(t, loc)
			switch mode {
			case "stop_before_recover":
				out, err := ev.Eval(ctx, id)
				must(t, err)
				owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
				must(t, s.SetControls(ctx, owner, 0, nil))
				_, err = engine.Stop(ctx, s, domain.Control{Source: "ctl", Direct: true, Actor: owner, Visible: true, Explicit: true, Action: "stop", EventID: "done", Ticket: out.TicketID, PolicyRev: 1, GrantRev: 1})
				must(t, err)
				q, err := engine.NewScheduler(s, 1)
				must(t, err)
				result, err := q.Reopen(ctx, id, engine.RecoveryPlan{Workspace: b})
				if !errors.Is(err, protocol.ErrConsumed) || result.Worker != nil {
					t.Fatal(result, err)
				}
				count(t, db, "assignments WHERE state='active'", 0)
				count(t, db, "tickets WHERE phase='stopped'", 1)
			case "replacement_policy":
				_, err := s.SetPolicy(ctx, 2, p)
				must(t, err)
				a, _, err := s.BeginEval(ctx, id)
				if err != nil || a == nil {
					t.Fatal(err)
				}
				p.Auto = true
				_, err = s.SetPolicy(ctx, 3, p)
				must(t, err)
				if _, err = s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept}); !errors.Is(err, store.ErrStale) {
					t.Fatal(err)
				}
				for range 3 {
					out, err := ev.Eval(ctx, id)
					if err != nil || out.State != "accepted" || out.PolicyRev != 4 || out.TicketID == r.Assignment.TicketID {
						t.Fatal(out, err)
					}
				}
				count(t, db, "reopen_checks WHERE state='revoked'", 1)
				count(t, db, "evals WHERE trigger_id=2 AND policy_rev=4", 1)
				count(t, db, "tickets", 2)
			case "late_receipt":
				at := time.Unix(1000, 0)
				c := &b06Sink{status: "absent"}
				d := engine.Delivery{Router: engine.Router{Ledger: s}, Channel: c}
				list, err := s.Replies(ctx, r.Assignment.TicketID)
				must(t, err)
				for _, m := range list {
					_, err = d.Deliver(ctx, m.Key, at)
					must(t, err)
				}
				at = at.Add(time.Hour)
				prior, ok, err := s.CheckDelivery(ctx, list[1].Key, at)
				if err != nil || !ok || prior.State != "unknown" {
					t.Fatal(prior, ok, err)
				}
				p.Delisted = true
				_, err = s.SetPolicy(ctx, 1, p)
				must(t, err)
				out, err := ev.Eval(ctx, id)
				if err != nil || out.State != "denied" {
					t.Fatal(out, err)
				}
				sent := store.Resolution{State: "sent", Reason: "received", ReceiptID: "proof"}
				bad := prior
				bad.Destination.Thread = "wrong"
				if _, err = s.ResolveDelivery(ctx, bad, at, sent, nil); !errors.Is(err, protocol.ErrDenied) {
					t.Fatal(err)
				}
				got, err := s.ResolveDelivery(ctx, prior, at, sent, nil)
				if err != nil || got.State != "sent" || len(c.seen) != 2 {
					t.Fatal(got, err)
				}
				count(t, db, "mandates WHERE status='revoked'", 1)
			}
		})
	}
}
