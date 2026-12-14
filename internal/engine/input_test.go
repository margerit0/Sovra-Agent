package engine_test

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func follow(t *testing.T, s *store.Store, n int64) store.Outcome {
	t.Helper()
	ctx := t.Context()
	r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: fmt.Sprint("comment", n)}, Thread: "42", AuthorID: "requester", AuthorKind: domain.Human, Kind: domain.Comment, Scope: "labels.json", Strength: domain.Patch, Body: "只测登录"}, n)
	if err != nil {
		t.Fatal(err)
	}
	a, o, err := s.BeginEval(ctx, r.ID)
	if err != nil || a != nil || o.State != "follow_up" {
		t.Fatal(a, o, err)
	}
	return o
}

func inputWorker(t *testing.T, s *store.Store, id int64) protocol.Assignment {
	t.Helper()
	a, err := s.AssignAt(t.Context(), id, protocol.Workspace{ID: "w", Repository: "org/repo", Scope: "labels.json", Base: "base", Target: "login"}, domain.Placement{RunnerID: "local", SessionRef: "original", Slot: "ordinary"})
	if err != nil {
		t.Fatal(err)
	}
	if err = (engine.Router{Ledger: s}).Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestInputUnprocessed(t *testing.T) {
	_, s, o := accepted(t)
	a := inputWorker(t, s, o.TicketID)
	f := follow(t, s, 2)
	if f.TicketID != o.TicketID {
		t.Errorf("追问无原单归属 %+v", f)
	}
	empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
	r := store.Report{Assignment: a, Status: "waiting", Before: empty, Edit: empty, Verification: empty, Patch: empty}
	if err := s.CommitReport(t.Context(), r, nil, nil); err == nil {
		t.Fatal("未消费追问便结束原尝试")
	}
}

func TestInputOrderAndReopen(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	a := inputWorker(t, s, o.TicketID)
	first, second := follow(t, s, 2), follow(t, s, 3)
	if replay, err := s.Outcome(ctx, first.TriggerID); err != nil || replay != first {
		t.Fatal(replay, err)
	}
	call, err := s.PlanCall(ctx, a, protocol.Operation{ID: "full", Action: protocol.Verify, Expected: "base"})
	if err != nil {
		t.Fatal(err)
	}
	send := func(i store.Input, lookup bool) store.InputResult {
		if lookup || i.Session != "original" {
			t.Fatal(i)
		}
		return store.Received
	}
	if _, err = s.TransferInput(ctx, a, 2, time.Now(), send); err == nil {
		t.Fatal("越过未送达缺口")
	}
	for _, pos := range []int64{1, 2} {
		if _, err = s.TransferInput(ctx, a, pos, time.Now(), send); err != nil {
			t.Fatal(err)
		}
	}
	p := store.Progress{Position: 2, TriggerID: second.TriggerID, Ref: "done"}
	if s.CommitProgress(ctx, a, p) == nil {
		t.Fatal("跨过缺口")
	}
	if c, err := s.WorkerCheckpoint(ctx, a.TicketID); err != nil || c.Cursor != 0 {
		t.Fatal(c, err)
	}
	b, err := s.ReplaceAttempt(ctx, a, a.Placement)
	if err != nil {
		t.Fatal(err)
	}
	p1 := store.Progress{Position: 1, TriggerID: first.TriggerID, Ref: "progress", Pending: "todo"}
	if s.CommitProgress(ctx, a, p1) == nil {
		t.Fatal("旧尝试推进")
	}
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(loc.Dir, "engine.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TRIGGER reject_progress AFTER UPDATE OF consumed_by ON worker_inputs BEGIN SELECT RAISE(ABORT,'rollback'); END"); err != nil {
		t.Fatal(err)
	}
	if s.CommitProgress(ctx, b, p1) == nil {
		t.Fatal("故障未触发")
	}
	if c, err := s.WorkerCheckpoint(ctx, a.TicketID); err != nil || c.Cursor != 0 || c.Progress != "" {
		t.Fatal(c, err)
	}
	if _, err = db.Exec("DROP TRIGGER reject_progress"); err != nil {
		t.Fatal(err)
	}
	if err = s.CommitProgress(ctx, b, p1); err != nil {
		t.Fatal(err)
	}
	if s.CommitProgress(ctx, b, p1) == nil {
		t.Fatal("重复消费")
	}
	s.Close()
	s = open(t, loc)
	c, err := s.WorkerCheckpoint(ctx, a.TicketID)
	if err != nil || c.Cursor != 1 || c.Progress != "progress" || c.Pending != "todo" || c.Instruction != 1 || len(c.Calls) != 1 || c.Calls[0] != call.CallID {
		t.Fatal(c, err)
	}
	if s.CommitProgress(ctx, b, p) == nil {
		t.Fatal("重开后旧尝试生效")
	}
}

func TestInputRetry(t *testing.T) {
	_, s, o := accepted(t)
	a := inputWorker(t, s, o.TicketID)
	follow(t, s, 2)
	ctx := t.Context()
	now := time.Unix(1000, 0)
	var sends, checks int
	result := store.Missing
	transfer := func(i store.Input, lookup bool) store.InputResult {
		if lookup {
			checks++
		} else {
			sends++
		}
		return result
	}
	for _, sec := range []int{2, 4, 8, 16, 32, 60, 60} {
		i, err := s.TransferInput(ctx, a, 1, now, transfer)
		now = now.Add(time.Duration(sec) * time.Second)
		if err == nil || i.RetryNS != now.UnixNano() {
			t.Fatal(i, err)
		}
		if _, err = s.TransferInput(ctx, a, 1, now.Add(-1), transfer); err == nil {
			t.Fatal("提前重试")
		}
	}
	result = store.Uncertain
	for range 2 {
		if _, err := s.TransferInput(ctx, a, 1, now, transfer); !errors.Is(err, protocol.ErrUnknown) {
			t.Fatal(err)
		}
	}
	result = store.Received
	for range 2 {
		if _, err := s.TransferInput(ctx, a, 1, now, transfer); err != nil {
			t.Fatal(err)
		}
	}
	if sends != 8 || checks != 2 {
		t.Fatal(sends, checks)
	}
}
