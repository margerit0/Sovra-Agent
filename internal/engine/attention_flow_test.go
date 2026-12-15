package engine_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func attentionDB(t *testing.T, loc store.Location) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(loc.Dir, "engine.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
func attentionCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
		t.Fatalf("%s = %d，预期 %d，%v", query, got, want, err)
	}
}
func attentionWaiting(t *testing.T, s *store.Store, a protocol.Assignment, resource string) {
	t.Helper()
	empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
	if err := s.CommitReport(t.Context(), store.Report{Assignment: a, Status: "waiting", QuestionRef: resource, Before: empty, Edit: empty, Verification: empty, Patch: empty}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAttentionQueryDoesNotWake(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	router := engine.Router{Ledger: s}
	if err := router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	q, err := engine.NewScheduler(s, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = q.Enqueue(o.TicketID, protocol.Workspace{ID: "w", Base: "base", Target: "login", Repository: "org/repo", Scope: "labels.json"}, domain.Placement{SessionRef: "original", RunnerID: "local"}); err != nil {
		t.Fatal(err)
	}
	a := engine.Attention{Router: router}
	f := follow(t, s, 2)
	var key string
	for range 3 {
		r, e := a.Query(ctx, f.TriggerID)
		if e != nil || r.Kind != "status_answer" || key != "" && key != r.Key {
			t.Fatal(r, e)
		}
		key = r.Key
	}
	text, err := router.Preview(ctx, key, destination)
	if err != nil || !strings.Contains(text, "已保存 1 条") || !strings.Contains(text, "已处理 0 条") || !strings.Contains(text, "尚无") || strings.Contains(text, "已收到") {
		t.Fatal(text, err)
	}
	if _, err = a.Receive(ctx, f.TriggerID, engine.WorkIntent{Action: "verify", Target: "login"}); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
	db := attentionDB(t, loc)
	attentionCount(t, db, "SELECT count(*) FROM assignments", 0)
	attentionCount(t, db, "SELECT count(*) FROM outbox WHERE kind='request_confirmation'", 0)
	s.Close()
	s = open(t, loc)
	list, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(list) != 2 || list[1].Key != key {
		t.Fatal(list, err)
	}
}

func TestAttentionOneQuestionAndDelivery(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	assignment := inputWorker(t, s, o.TicketID)
	attentionWaiting(t, s, assignment, "needed_permission")
	a := engine.Attention{Router: engine.Router{Ledger: s}}
	request := store.QuestionRequest{TicketID: o.TicketID, TriggerID: o.TriggerID, Kind: "permission", Resource: "needed_permission"}
	var question store.Question
	for range 3 {
		q, err := a.Ask(ctx, request)
		if err != nil || question.ID != "" && question != q {
			t.Fatal(q, err)
		}
		question = q
	}
	text, err := a.Router.Preview(ctx, question.ReplyKey, destination)
	if err != nil || strings.Count(text, "？") != 1 || strings.Contains(text, "SECRET") || strings.Contains(text, "密钥") {
		t.Fatal(text, err)
	}
	c := &channel{status: "absent", lose: true}
	d := engine.Delivery{Router: a.Router, Channel: c}
	list, err := s.Replies(ctx, o.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Deliver(ctx, list[0].Key, now); err != nil {
		t.Fatal(err)
	}
	// 前序确认先核实收到，再交接问题；渠道没有去重能力。
	c.lose = false
	c.status = "received"
	if _, err = d.Deliver(ctx, list[0].Key, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	c.status = "absent"
	c.lose = true
	if _, err = d.Deliver(ctx, question.ReplyKey, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	db := attentionDB(t, loc)
	attentionCount(t, db, "SELECT count(*) FROM questions", 1)
	s.Close()
	s = open(t, loc)
	a.Router.Ledger = s
	d.Router = a.Router
	c.status = "unknown"
	if _, err = d.Deliver(ctx, question.ReplyKey, now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	c.status = "received"
	state, err := d.Deliver(ctx, question.ReplyKey, now.Add(3*time.Minute))
	if err != nil || state.State != "sent" || c.count.Load() != 2 {
		t.Fatal(state, err, c.count.Load())
	}
	again, err := a.Ask(ctx, request)
	if err != nil || again.ID != question.ID {
		t.Fatal(again, err)
	}
	if err = s.QuestionState(ctx, question.ID, "expired"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.Router.Preview(ctx, question.ReplyKey, destination); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
}

func TestAttentionAudienceAndStatusSilence(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	assignment := inputWorker(t, s, o.TicketID)
	a := engine.Attention{Router: engine.Router{Ledger: s}}
	db := attentionDB(t, loc)
	if err := (engine.Attention{Router: engine.Router{Ledger: s}}).Block(ctx, assignment, "needed_permission", false); err != nil {
		t.Fatal(err)
	}
	attentionCount(t, db, "SELECT count(*) FROM outbox", 1)
	if _, err := a.Ask(ctx, store.QuestionRequest{TicketID: o.TicketID, TriggerID: o.TriggerID, Kind: "permission", Resource: "no_committed_obstacle"}); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	attentionCount(t, db, "SELECT count(*) FROM questions", 0)
	f := follow(t, s, 2)
	r, err := a.Receive(ctx, f.TriggerID, engine.WorkIntent{Action: "verify", Target: "login"})
	if err != nil {
		t.Fatal(err)
	}
	wrong := destination
	wrong.Audience = "other"
	if _, err = a.Router.Preview(ctx, r.Key, wrong); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	c := &channel{status: "absent"}
	d := engine.Delivery{Router: a.Router, Channel: c}
	list, err := s.Replies(ctx, o.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = d.Deliver(ctx, list[0].Key, now); err != nil {
		t.Fatal(err)
	}
	c.during = func() {
		if e := s.Revoke(ctx, assignment.TicketID); e != nil {
			t.Fatal(e)
		}
	}
	if _, err = d.Deliver(ctx, r.Key, now); !errors.Is(err, protocol.ErrDenied) || c.count.Load() != 1 {
		t.Fatal(err, c.count.Load())
	}
}

func TestAttentionRetryBounds(t *testing.T) {
	_, s, o := accepted(t)
	ctx := t.Context()
	assignment := inputWorker(t, s, o.TicketID)
	a := engine.Attention{Router: engine.Router{Ledger: s}}
	var count int
	at := now
	f, err := a.Fault(ctx, assignment, "network", "network", "failure_ref", at)
	if err != nil || !f.Next.Equal(at.Add(2*time.Second)) {
		t.Fatal(f, err)
	}
	for i, delay := range []int{4, 8, 0} {
		if _, err = a.Retry(ctx, assignment, "network", f.Next.Add(-time.Nanosecond), func() store.RetryOutcome {
			count++
			return store.RetryOutcome{State: "transient", OutputRef: "failure_ref"}
		}); err != nil || count != i {
			t.Fatal(err, count)
		}
		at = f.Next
		f, err = a.Retry(ctx, assignment, "network", at, func() store.RetryOutcome {
			count++
			return store.RetryOutcome{State: "transient", OutputRef: "failure_ref"}
		})
		if err != nil || count != i+1 || f.Retries != i+1 || delay > 0 && !f.Next.Equal(at.Add(time.Duration(delay)*time.Second)) {
			t.Fatal(f, err, count)
		}
	}
	if f.State != "exhausted" || !f.Next.IsZero() {
		t.Fatal(f)
	}
	if _, err = a.Retry(ctx, assignment, "network", at.Add(time.Hour), func() store.RetryOutcome { count++; return store.RetryOutcome{} }); err != nil || count != 3 {
		t.Fatal(err, count)
	}
	for _, kind := range []string{"preparation", "unknown"} {
		f, err = a.Fault(ctx, assignment, kind, kind, "original_output", now)
		if err != nil {
			t.Fatal(err)
		}
		f, err = a.Retry(ctx, assignment, kind, now.Add(time.Hour), func() store.RetryOutcome { count++; return store.RetryOutcome{} })
		if err != nil || count != 3 || f.OutputRef != "original_output" || f.Retries != 0 {
			t.Fatal(f, err, count)
		}
	}
	list, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
}

func TestAttentionRetryRaceAndPause(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	assignment := inputWorker(t, s, o.TicketID)
	a := engine.Attention{Router: engine.Router{Ledger: s}}
	if _, err := a.Fault(ctx, assignment, "model", "model", "failure_ref", now); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := a.Retry(ctx, assignment, "model", now.Add(2*time.Second), func() store.RetryOutcome {
				calls.Add(1)
				return store.RetryOutcome{State: "transient", OutputRef: "failure_ref"}
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
	owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	if err := s.SetControls(ctx, owner, 0, nil); err != nil {
		t.Fatal(err)
	}
	c := domain.Control{Source: "ctl", EventID: "pause", Actor: owner, Ticket: o.TicketID, Action: "pause", Direct: true, Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1}
	if _, err := engine.Pause(ctx, s, c, "base", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Retry(ctx, assignment, "model", now.Add(time.Hour), func() store.RetryOutcome { calls.Add(1); return store.RetryOutcome{} }); !errors.Is(err, protocol.ErrDenied) || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
	s.Close()
	s = open(t, loc)
	a.Router.Ledger = s
	if _, err := a.Retry(ctx, assignment, "model", now.Add(time.Hour), func() store.RetryOutcome { calls.Add(1); return store.RetryOutcome{} }); !errors.Is(err, protocol.ErrDenied) || calls.Load() != 1 {
		t.Fatal(err, calls.Load())
	}
}

func TestAttentionBlockedAdvance(t *testing.T) {
	for _, kind := range []string{"automatic", "human_input", "manual_retry", "denied_retry", "paused"} {
		t.Run(kind, func(t *testing.T) {
			loc, s, o := accepted(t)
			ctx := t.Context()
			assignment := inputWorker(t, s, o.TicketID)
			db := attentionDB(t, loc)
			owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
			if err := s.SetControls(ctx, owner, 0, nil); err != nil {
				t.Fatal(err)
			}
			if err := (engine.Attention{Router: engine.Router{Ledger: s}}).Block(ctx, assignment, "needed_permission", false); err != nil {
				t.Fatal(err)
			}
			q, err := engine.NewScheduler(s, 1)
			if err != nil {
				t.Fatal(err)
			}
			r := store.WakeRequest{Source: "ctl", EventID: "retry", Kind: "manual_retry", TicketID: o.TicketID, Actor: owner, PolicyRev: 1, GrantRev: 1}
			if kind == "human_input" {
				f := follow(t, s, 2)
				r.Source = "main"
				r.EventID = "comment2"
				r.Kind = kind
				r.TriggerID = f.TriggerID
				r.Actor.ID = "requester"
			}
			if kind == "automatic" {
				r.Kind = "automatic"
				r.Actor.Kind = domain.Bot
			}
			if kind == "denied_retry" {
				r.Actor.ID = "viewer"
			}
			if kind == "paused" {
				c := domain.Control{Source: "ctl", EventID: "freeze", Actor: owner, Ticket: o.TicketID, Action: "pause", Direct: true, Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1}
				if _, err = engine.Pause(ctx, s, c, "base", nil); err != nil {
					t.Fatal(err)
				}
			}
			w, state, err := q.AdvanceAttention(ctx, r)
			if err != nil {
				t.Fatal(err)
			}
			want := kind == "human_input" || kind == "manual_retry"
			if want {
				if w == nil || state != "continued" || w.Assignment().AttemptID == assignment.AttemptID {
					t.Fatal(w, state)
				}
				if kind == "human_input" {
					input, e := w.DeliverInput(ctx, 1, now, &attentionInput{})
					if e != nil {
						t.Fatal(e)
					}
					if e = w.Progress(ctx, store.Progress{Position: 1, TriggerID: input.TriggerID, Ref: "handled"}); e != nil {
						t.Fatal(e)
					}
				}
				call, e := w.Plan(ctx, protocol.Operation{ID: "read", Action: protocol.Read, Expected: "base"})
				if e != nil {
					t.Fatal(e)
				}
				receipt, e := w.Claim(ctx, "message", call)
				if e != nil {
					t.Fatal(e)
				}
				count := 0
				if e = w.Execute(ctx, receipt, func() (string, error) { count++; return "read_fact", nil }); e != nil || count != 1 {
					t.Fatal(e, count)
				}
				again, _, e := q.AdvanceAttention(ctx, r)
				if e != nil || again != nil {
					t.Fatal(again, e)
				}
			} else if w != nil || state != "held" {
				t.Fatal(w, state)
			}
			attentionCount(t, db, "SELECT count(*) FROM outbox", 1)
		})
	}
}

type attentionInput struct{}

func (*attentionInput) Deliver(store.Input) store.InputResult { return store.Received }
func (*attentionInput) Lookup(store.Input) store.InputResult  { return store.Received }

func TestAttentionClearedFact(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			_, s, o := accepted(t)
			ctx := t.Context()
			assignment := inputWorker(t, s, o.TicketID)
			owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
			if err := s.SetControls(ctx, owner, 0, nil); err != nil {
				t.Fatal(err)
			}
			call, err := s.QueueCheck(ctx, assignment, protocol.Operation{ID: "needed_test", Action: protocol.Verify, Expected: "base"}, "full")
			if err != nil {
				t.Fatal(err)
			}
			if err = s.ClaimCheck(ctx, call, func(string) bool { return true }); err != nil {
				t.Fatal(err)
			}
			a := engine.Attention{Router: engine.Router{Ledger: s}}
			if err = a.Block(ctx, assignment, "needed_test", false); err != nil {
				t.Fatal(err)
			}
			if _, err = a.Ask(ctx, store.QuestionRequest{TicketID: o.TicketID, TriggerID: o.TriggerID, Kind: "verification", Resource: "needed_test"}); err != nil {
				t.Fatal(err)
			}
			fact := protocol.Fact{Call: call, Version: "base", Verdict: "passed", DataDigest: protocol.Digest([]byte("verified"))}
			if err = s.FinishCheck(ctx, fact); err != nil {
				t.Fatal(err)
			}
			q, err := engine.NewScheduler(s, 1)
			if err != nil {
				t.Fatal(err)
			}
			if late {
				w, _, e := q.AdvanceAttention(ctx, store.WakeRequest{Source: "ctl", EventID: "retry", Kind: "manual_retry", TicketID: o.TicketID, Actor: owner, PolicyRev: 1, GrantRev: 1})
				if e != nil || w == nil {
					t.Fatal(w, e)
				}
				if e = a.Block(ctx, w.Assignment(), "needed_test", false); e != nil {
					t.Fatal(e)
				}
			}
			w, state, err := q.AdvanceAttention(ctx, store.WakeRequest{Source: "executor", EventID: "clear", Kind: "cleared", TicketID: o.TicketID, Cleared: fact})
			if err != nil || late && (w != nil || state != "held") || !late && (w == nil || state != "continued" || w.Assignment().AttemptID == assignment.AttemptID) {
				t.Fatal(w, state, err)
			}
		})
	}
}
