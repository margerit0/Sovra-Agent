package engine_test

import (
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
	"testing"
	"time"
)

func TestPauseBarrier(t *testing.T) {
	ctx := t.Context()
	loc, s, o := accepted(t)
	a := inputWorker(t, s, o.TicketID)
	root := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	check := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	check(s.SetControls(ctx, root, 0, nil))
	replies, e := s.Replies(ctx, a.TicketID)
	check(e)
	before, ok, e := s.CheckDelivery(ctx, replies[0].Key, time.Now())
	check(e)
	if !ok {
		t.Fatal(before)
	}
	q := func(id string) protocol.Call {
		c, e := s.QueueCheck(ctx, a, protocol.Operation{ID: id, Action: protocol.Verify, Expected: "base"}, "full")
		check(e)
		return c
	}
	live, queued := q("live"), q("queued")
	check(s.ClaimCheck(ctx, live, func(string) bool { return true }))
	req := domain.Control{Source: "ctl", EventID: "freeze", Ticket: a.TicketID, Actor: root, Action: "pause", Direct: true, Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1}
	signals := 0
	signal := func(id string) bool {
		if id != live.CallID {
			t.Fatal(id)
		}
		signals++
		return true
	}
	p, e := engine.Pause(ctx, s, req, "snapshot", signal)
	check(e)
	for i := range 2 {
		if i == 1 {
			req.Actor.ID = "requester"
			req.EventID = "again"
		}
		dup, e := engine.Pause(ctx, s, req, "later", signal)
		check(e)
		if dup != p || dup.OpenedBy != "owner" || dup.ID == "" || dup.BaselineRef != "snapshot" || dup.PriorPhase != "running" {
			t.Error("暂停归属", dup)
		}
	}
	if signals != 1 {
		t.Error("正常退出请求", signals)
	}
	count := 0
	if s.ClaimCheck(ctx, queued, func(string) bool { count++; return true }) == nil || count != 0 {
		t.Error("排队启动")
	}
	if _, e = s.ResolveDelivery(ctx, before, time.Now(), store.Resolution{State: "sending"}, func() store.Resolution { count++; return store.Resolution{State: "sent"} }); e == nil || count != 0 {
		t.Error("旧回复收到", count)
	}
	f := follow(t, s, 2)
	_, e = s.Record(ctx, domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: "ci"}, Thread: "42", AuthorID: "ci", AuthorKind: domain.Bot, Kind: domain.Comment, Scope: "labels.json", Strength: domain.Patch, Body: "ci"}, 3)
	check(e)
	check(s.SetGlobalPaused(ctx, true))
	check(s.SetGlobalPaused(ctx, false))
	if _, e = s.TransferInput(ctx, a, 1, time.Now().Add(time.Hour), func(store.Input, bool) store.InputResult { count++; return store.Received }); e == nil || count != 0 {
		t.Error("自动唤醒", count)
	}
	state, e := s.BackgroundState(ctx, a.TicketID, live.CallID)
	check(e)
	if state.Cancellation != "acknowledged" || state.Execution != "running" {
		t.Error(state)
	}
	s.Close()
	s = open(t, loc)
	saved, e := s.CurrentPause(ctx, a.TicketID)
	check(e)
	if saved != p || saved.ID == "" {
		t.Error(saved)
	}
	id, pos, e := s.InputOwner(ctx, f.TriggerID)
	check(e)
	if id != a.TicketID || pos != 1 {
		t.Fatal(id, pos)
	}
	cp, e := s.WorkerCheckpoint(ctx, id)
	check(e)
	if len(cp.Calls) != 1 || cp.Calls[0] != live.CallID || cp.Cursor != 0 {
		t.Error(cp)
	}
	check(s.FinishCheck(ctx, protocol.Fact{Call: live, Version: "base", Verdict: "passed"}))
	if _, e = s.PlanCall(ctx, a, queued.Operation); e == nil {
		t.Fatal("迟到事实复活旧尝试")
	}
}

func TestPauseWaiting(t *testing.T) {
	ctx := t.Context()
	loc, s, o := accepted(t)
	a := inputWorker(t, s, o.TicketID)
	empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
	if err := s.CommitReport(ctx, store.Report{Assignment: a, Status: "waiting", QuestionRef: "needs_permission", Before: empty, Edit: empty, Verification: empty, Patch: empty}, nil, nil); err != nil {
		t.Fatal(err)
	}
	c := domain.Control{Source: "ctl", EventID: "freeze", Ticket: a.TicketID, Actor: domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, Action: "pause", Direct: true, Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1}
	if err := s.SetControls(ctx, c.Actor, 0, nil); err != nil {
		t.Fatal(err)
	}
	p, err := engine.Pause(ctx, s, c, "snapshot", nil)
	if err != nil || p.PriorPhase != "waiting" {
		t.Fatal(p, err)
	}
	s.Close()
	s = open(t, loc)
	turns, err := s.Turns(ctx, 0)
	if err != nil || len(turns) != 2 || turns[1].QuestionRef != "needs_permission" {
		t.Fatal(turns, err)
	}
	list, err := s.Terminations(ctx, a.TicketID)
	if err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}
