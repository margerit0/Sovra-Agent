package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/store"
)

func b06Policy() domain.Policy {
	return domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
}
func b06Record(t *testing.T, s *store.Store, pos int64, id, thread string, kind domain.EventKind, strength domain.Strength) int64 {
	t.Helper()
	p := b06Policy()
	e := domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: id}, Thread: thread, AuthorID: p.Requester, AuthorKind: domain.Human, Kind: kind, Scope: p.Scope, Strength: strength, Body: "永久停止这张工单"}
	if kind != domain.Comment {
		e.Body = "检查配置"
	}
	var first int64
	for range 3 {
		r, err := s.Record(t.Context(), e, pos)
		if err != nil || first != 0 && first != r.ID {
			t.Fatal(r, err)
		}
		first = r.ID
	}
	return first
}
func b06Switch(t *testing.T, s *store.Store, rev int64, p domain.Policy) {
	t.Helper()
	if n, err := s.SetPolicy(t.Context(), rev, p); err != nil || n != rev+1 {
		t.Fatal(n, err)
	}
	if _, err := s.SetPolicy(t.Context(), rev, p); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
}
func TestB06PolicyContinuous(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(map[bool]string{true: "stop", false: "accept"}[stop], func(t *testing.T) {
			ctx := t.Context()
			_, s, o := accepted(t)
			p := b06Policy()
			actor := domain.Principal{ID: p.Requester, Kind: domain.Human, Verified: true}
			if err := s.SetControls(ctx, actor, 0, nil); err != nil {
				t.Fatal(err)
			}
			var id int64
			if stop {
				id = b06Record(t, s, 2, "halt", "42", domain.Comment, domain.Read)
			} else {
				id = b06Record(t, s, 2, "work", "43", domain.Request, domain.Read)
			}
			ev := engine.Evaluator{Ledger: s}
			c := domain.Control{Source: p.Source, Repository: p.Repository, Thread: "42", EventID: "halt", Actor: actor, Visible: true, Explicit: true, Action: "stop", Ticket: o.TicketID, GrantRev: 1}
			begin := func() (*store.Assessment, store.Outcome, error) {
				if stop {
					return ev.BeginStop(ctx, id, c)
				}
				return s.BeginEval(ctx, id)
			}
			var refs []store.EvalRef
			for rev := int64(1); rev <= 3; rev++ {
				a, out, err := begin()
				if err != nil || a == nil || a.PolicyRev != rev {
					t.Fatalf("第 %d 版未进入评估 %+v %v", rev, out, err)
				}
				refs = append(refs, a.Ref)
				var wg sync.WaitGroup
				for range 4 {
					wg.Go(func() {
						again, out, err := begin()
						if again != nil || err != nil || out.State != "evaluating" {
							t.Error(again, out, err)
						}
					})
				}
				wg.Wait()
				if rev < 3 {
					p.RuleID += "x"
					b06Switch(t, s, rev, p)
				}
			}
			for _, ref := range refs[:2] {
				if stop {
					if _, err := ev.FinishStop(ctx, ref, c); !errors.Is(err, store.ErrStale) {
						t.Fatal(err)
					}
				}
				if _, err := s.FinishEval(ctx, store.Proposal{Ref: ref, Action: store.Accept}); !errors.Is(err, store.ErrStale) {
					t.Fatal(err)
				}
			}
			r, err := s.Restart(ctx, o.TicketID)
			if err != nil || r.Phase != "queued" {
				t.Fatal(r, err)
			}
			if err := (engine.Router{Ledger: s}).Sync(ctx); err != nil {
				t.Fatal(err)
			}
			turns, err := s.Turns(ctx, 0)
			if err != nil || len(turns) != 3 || turns[1].Outcome != "unavailable" || turns[2].Outcome != "unavailable" {
				t.Fatal(turns, err)
			}
			if stop {
				if _, err = s.FinishEval(ctx, store.Proposal{Ref: refs[2], Action: store.Accept}); err == nil {
					t.Fatal("控制候选不能接单")
				}
				bad := c
				bad.Ticket++
				if _, err = ev.FinishStop(ctx, refs[2], bad); !errors.Is(err, store.ErrStale) {
					t.Fatal(err)
				}
				d, err := ev.FinishStop(ctx, refs[2], c)
				if err != nil || d.State != "stopped" || d.PolicyRev != 3 {
					t.Fatal(d, err)
				}
			} else {
				got, err := s.FinishEval(ctx, store.Proposal{Ref: refs[2], Action: store.Accept})
				if err != nil || got.State != "accepted" || got.PolicyRev != 3 {
					t.Fatal(got, err)
				}
			}
			if a, o, err := begin(); err != nil || a != nil || o.PolicyRev != 3 || o.DecisionID == 0 {
				t.Fatal(a, o, err)
			}
		})
	}
}

type b06Channel struct {
	channel
	received []engine.Message
}

func (c *b06Channel) ReceiveInline(ctx context.Context, m engine.Message) (engine.Observation, error) {
	c.received = append(c.received, m)
	return c.channel.ReceiveInline(ctx, m)
}
func TestB06PolicyNotice(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	id := b06Record(t, s, 2, "other", "43", domain.Request, domain.Read)
	a, _, err := s.BeginEval(ctx, id)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	other, err := s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	if err != nil {
		t.Fatal(err)
	}
	p := b06Policy()
	p.MaxStrength = domain.Read
	b06Switch(t, s, 1, p)
	b06Switch(t, s, 2, p)
	router := engine.Router{Ledger: s}
	if err = router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	first, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(first) != 2 || first[0].Kind != "confirmation" {
		t.Fatalf("甲应先确认再说明一次，实际 %+v %v", first, err)
	}
	second, err := s.Replies(ctx, other.TicketID)
	if err != nil || len(second) != 1 {
		t.Fatal(second, err)
	}
	c := &b06Channel{}
	c.status = "absent"
	d := engine.Delivery{Router: router, Channel: c}
	if _, err = d.Deliver(ctx, first[0].Key, now); err != nil || len(c.received) != 0 {
		t.Fatal(err)
	}
	b06Switch(t, s, 3, b06Policy())
	if _, err = d.Deliver(ctx, first[1].Key, now); err != nil || len(c.received) != 0 {
		t.Fatal(err)
	}
	if _, err = d.Deliver(ctx, first[0].Key, now); err != nil || len(c.received) != 1 {
		t.Fatal(err)
	}
	c.lose = true
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, e := d.Deliver(ctx, first[1].Key, now); e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	if len(c.received) != 2 || c.received[0].Kind != "confirmation" || c.received[1].TicketID != o.TicketID || !strings.Contains(c.received[1].Text, "规则") {
		t.Fatal(c.received)
	}
	s.Close()
	s = open(t, loc)
	d.Router.Ledger = s
	c.status = "received"
	state, err := d.Deliver(ctx, first[1].Key, now.Add(time.Hour))
	if err != nil || state.State != "sent" || len(c.received) != 2 {
		t.Fatal(state, err)
	}
	t.Log(c.received)
}
func TestB06PolicyControlRevocation(t *testing.T) {
	ctx := t.Context()
	loc, s, o := accepted(t)
	p := b06Policy()
	owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	actor := domain.Principal{ID: p.Requester, Kind: domain.Human, Verified: true}
	c := domain.Control{Source: p.Source, Repository: p.Repository, Thread: "42", EventID: "halt", Actor: actor, Visible: true, Explicit: true, Action: "stop", Ticket: o.TicketID, GrantRev: 1}
	if err := s.SetControls(ctx, owner, 0, []domain.ControlGrant{{Actor: actor.ID, Ticket: o.TicketID, Action: "stop"}}); err != nil {
		t.Fatal(err)
	}
	id := b06Record(t, s, 2, "halt", "42", domain.Comment, domain.Read)
	ev := engine.Evaluator{Ledger: s}
	a, _, err := ev.BeginStop(ctx, id, c)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	b06Switch(t, s, 1, p)
	s.Close()
	s = open(t, loc)
	ev.Ledger = s
	b, _, err := ev.BeginStop(ctx, id, c)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if err = s.SetControls(ctx, owner, 1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = ev.FinishStop(ctx, a.Ref, c); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	d, err := ev.FinishStop(ctx, b.Ref, c)
	if err != nil || d.State != "denied" || d.GrantRev != 2 {
		t.Fatal(d, err)
	}
	r, err := s.Restart(ctx, o.TicketID)
	if err != nil || r.Phase != "queued" {
		t.Fatal(r, err)
	}
}
func TestB06PolicyRuleNotice(t *testing.T) {
	ctx := t.Context()
	_, s, o := accepted(t)
	p := b06Policy()
	p.Auto = true
	b06Switch(t, s, 1, p)
	id := b06Record(t, s, 2, "automatic", "43", domain.Inferred, domain.Read)
	a, _, err := s.BeginEval(ctx, id)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	x, err := s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	if err != nil {
		t.Fatal(err)
	}
	router := engine.Router{Ledger: s}
	if err = router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	p.RuleDisabled = true
	b06Switch(t, s, 2, p)
	explicit, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(explicit) != 1 {
		t.Fatal(explicit, err)
	}
	auto, err := s.Replies(ctx, x.TicketID)
	if err != nil || len(auto) != 2 || auto[1].Strength != domain.Read {
		t.Fatal(auto, err)
	}
	c := &b06Channel{}
	c.status = "absent"
	d := engine.Delivery{Router: router, Channel: c}
	for _, r := range auto {
		if _, err = d.Deliver(ctx, r.Key, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.received) != 2 || c.received[1].TicketID != x.TicketID || !strings.Contains(c.received[1].Text, "规则") {
		t.Fatal(c.received)
	}
	t.Log(c.received)
}
func TestB06PolicyDisabledDuringStop(t *testing.T) {
	ctx := t.Context()
	_, s, o := accepted(t)
	p := b06Policy()
	actor := domain.Principal{ID: p.Requester, Kind: domain.Human, Verified: true}
	c := domain.Control{Source: p.Source, Repository: p.Repository, Thread: "42", EventID: "halt", Actor: actor, Visible: true, Explicit: true, Action: "stop", Ticket: o.TicketID, GrantRev: 1}
	if err := s.SetControls(ctx, actor, 0, nil); err != nil {
		t.Fatal(err)
	}
	id := b06Record(t, s, 2, "halt", "42", domain.Comment, domain.Read)
	ev := engine.Evaluator{Ledger: s}
	a, _, err := ev.BeginStop(ctx, id, c)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	p.UnwatchedThread = "42"
	b06Switch(t, s, 1, p)
	b, _, err := ev.BeginStop(ctx, id, c)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	if _, err = ev.FinishStop(ctx, a.Ref, c); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	d, err := ev.FinishStop(ctx, b.Ref, c)
	if err != nil || d.State != "denied" || d.Reason != "source_denied" {
		t.Fatal(d, err)
	}
}
