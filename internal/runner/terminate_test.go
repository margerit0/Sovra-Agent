package runner_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestTerminateOnStop(t *testing.T) {
	ctx := t.Context()
	w, _, s := workerStore(t, repo(t))
	a := w.Assignment()
	var task context.Context
	results := make(chan runner.Result)
	b := runner.NewBackground(s, func(work context.Context, c protocol.Call, target string) <-chan runner.Result {
		task = work
		return results
	})
	c, err := b.Submit(ctx, a, protocol.Operation{ID: "full", Action: protocol.Verify, Expected: "base"}, "full")
	if err != nil {
		t.Fatal(err)
	}
	done, err := b.Claim(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { close(results); <-done }()
	req := domain.Control{Source: "ctl", EventID: "x", Ticket: a.TicketID, Actor: domain.Principal{ID: "owner", Verified: true, Kind: domain.Human}, Direct: true, Visible: true, Explicit: true, Action: "stop", PolicyRev: 1, GrantRev: 1}
	if err = s.SetControls(ctx, req.Actor, 0, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = engine.Stop(ctx, s, req); err != nil {
		t.Fatal(err)
	}
	if err = b.StopChecks(ctx, a.TicketID); err != nil {
		t.Fatal(err)
	}
	if task.Err() == nil {
		t.Fatal("撤权后独占检查未收到协作退出")
	}
}

// 执行端独立计数，不提供去重，接收时再次核实整个边界。
type fakeTrees struct {
	proofs        map[string]runner.TreeProof
	normal, force []string
	lose, change  string
}

func (f *fakeTrees) Inspect(k store.TreeTarget) runner.TreeProof { return f.proofs[k.Call] }
func (f *fakeTrees) Request(p runner.TreeProof, force bool) bool {
	id := p.Target.Call
	if f.change == id {
		q := f.proofs[id]
		q.Exclusive = false
		f.proofs[id] = q
	}
	if f.proofs[id] != p || !p.Online || !p.Safe || !p.Exclusive || p.Live < 1 {
		return false
	}
	if force {
		f.force = append(f.force, id)
	} else {
		f.normal = append(f.normal, id)
	}
	return id != f.lose
}

type terminationCase struct {
	runner.Terminator
	trees   *fakeTrees
	loc     store.Location
	ticket  int64
	now     time.Time
	trusted bool
	ids     []string
}

func stoppedChecks(t *testing.T, n int) *terminationCase {
	t.Helper()
	ctx := t.Context()
	x := &terminationCase{loc: store.Location{Dir: filepath.Join(t.TempDir(), "state")}, trees: &fakeTrees{proofs: map[string]runner.TreeProof{}}, trusted: true, now: time.Unix(100, 0)}
	w, _, s := workerAt(t, repo(t), x.loc)
	a := w.Assignment()
	x.ticket = a.TicketID
	x.Terminator = runner.Terminator{Ledger: s, Trees: x.trees, Grace: 10 * time.Second, Clock: func() (time.Time, bool) { return x.now, x.trusted }}
	for i := range n {
		c, err := s.QueueCheck(ctx, a, protocol.Operation{ID: string(rune('a' + i)), Action: protocol.Verify, Expected: "base"}, "full")
		if err != nil {
			t.Fatal(err)
		}
		err = s.ClaimCheck(ctx, c, func(string) bool {
			x.ids = append(x.ids, c.CallID)
			x.trees.proofs[c.CallID] = runner.TreeProof{Target: store.TreeTarget{Ticket: a.TicketID, Call: c.CallID, Attempt: a.AttemptID, Runner: a.Placement.RunnerID}, Generation: "boundary-" + c.CallID, Kind: runner.TreeKind, Online: true, Exclusive: true, Safe: true, Complete: true, Live: 2, NoBreakaway: true, SurvivesClose: true, NoMigration: true, Descendants: true}
			return true
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	req := domain.Control{Source: "ctl", EventID: "x", Ticket: a.TicketID, Actor: domain.Principal{ID: "owner", Verified: true, Kind: domain.Human}, Direct: true, Visible: true, Explicit: true, Action: "stop", PolicyRev: 1, GrantRev: 1}
	if err := s.SetControls(ctx, req.Actor, 0, nil); err != nil {
		t.Fatal(err)
	}
	if err := x.Sweep(ctx, x.ticket); err != nil || len(x.trees.normal) != 0 {
		t.Fatal(err)
	}
	if _, err := engine.Stop(ctx, s, req); err != nil {
		t.Fatal(err)
	}
	return x
}
func (x *terminationCase) sweep(t *testing.T) []store.Termination {
	t.Helper()
	if err := x.Sweep(t.Context(), x.ticket); err != nil {
		t.Fatal(err)
	}
	calls, err := x.Ledger.Terminations(t.Context(), x.ticket)
	if err != nil || len(calls) != len(x.ids) {
		t.Fatal(calls, err)
	}
	return calls
}
func (x *terminationCase) reopen(t *testing.T) {
	if err := x.Ledger.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(t.Context(), x.loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	x.Ledger = s
}

func TestTerminateGrace(t *testing.T) {
	x := stoppedChecks(t, 2)
	f := x.trees
	a, b := x.ids[0], x.ids[1]
	calls := x.sweep(t)
	deadline := x.now.Add(x.Grace)
	if len(f.normal) != 2 || f.normal[0] != a || f.normal[1] != b || len(f.force) != 0 || calls[1].DeadlineNS != deadline.UnixNano() {
		t.Fatal(f, calls)
	}
	first, second := f.proofs[a], f.proofs[b]
	first.Live = 0
	first.Verdict = "passed"
	first.ResultRef = "early"
	second.Live = 1 // 父先退，子进程仍运行
	f.proofs[a], f.proofs[b] = first, second
	x.now = deadline.Add(-time.Nanosecond)
	x.Grace = time.Hour
	x.reopen(t)
	calls = x.sweep(t)
	if calls[0].Verdict != "passed" || calls[1].Execution == "completed" || calls[1].DeadlineNS != deadline.UnixNano() || len(f.force) != 0 {
		t.Fatal(calls)
	}
	x.now = deadline
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := x.Sweep(t.Context(), x.ticket); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	x.reopen(t)
	calls = x.sweep(t)
	if len(f.normal) != 2 || len(f.force) != 1 || f.force[0] != b || calls[1].Forced != "received" || calls[1].Execution == "completed" {
		t.Fatal(calls, f)
	}
	second.Live = 0
	f.proofs[b] = second
	if got := x.sweep(t)[1]; got.Execution == "completed" {
		t.Fatal(got)
	}
	second.ResultRef = "whole-tree"
	second.Verdict = "terminated"
	f.proofs[b] = second
	if got := x.sweep(t)[1]; got.Execution != "completed" || got.ResultRef != "whole-tree" || len(f.force) != 1 {
		t.Fatal(got)
	}
}

func TestTerminateSafety(t *testing.T) {
	x := stoppedChecks(t, 8)
	f := x.trees
	for i, id := range x.ids {
		p := f.proofs[id]
		switch i {
		case 0:
			p.Online = false
		case 1:
			p.Exclusive = false
		case 2:
			p.Safe = false
		case 3:
			p.Target.Ticket++
		case 4:
			p.Complete = false
		case 5:
			p.NoMigration = false
			p.NoBreakaway = false
		}
		f.proofs[id] = p
	}
	x.sweep(t)
	if len(f.normal) != 2 {
		t.Fatal(f)
	}
	x.now = x.now.Add(11 * time.Second)
	p := f.proofs[x.ids[6]]
	p.Generation = "reused"
	f.proofs[x.ids[6]] = p
	p = f.proofs[x.ids[7]]
	p.Safe = false
	f.proofs[x.ids[7]] = p
	calls := x.sweep(t)
	for i, want := range []string{"offline", "shared", "unsafe_to_interrupt", "owner_unknown", "owner_unknown", "owner_unknown", "owner_changed", "unsafe_to_interrupt"} {
		if calls[i].Reason != want || calls[i].Execution == "completed" {
			t.Fatal(i, calls[i])
		}
	}
	p = f.proofs[x.ids[0]]
	p.Online = true
	f.proofs[x.ids[0]] = p
	x.sweep(t)
	x.sweep(t)
	if len(f.force) != 0 || len(f.normal) != 3 || f.normal[2] != x.ids[0] {
		t.Fatal(f)
	}
}

func TestTerminateClockAndLoss(t *testing.T) {
	x := stoppedChecks(t, 2)
	f := x.trees
	f.lose = x.ids[0]
	if err := x.Sweep(t.Context(), x.ticket); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	x.reopen(t)
	x.now = x.now.Add(-time.Second)
	if calls := x.sweep(t); calls[1].Reason != "clock_untrusted" || calls[0].Normal != "unknown" {
		t.Fatal(calls)
	}
	x.now = x.now.Add(time.Hour)
	x.trusted = false
	if x.sweep(t)[1].Reason != "clock_untrusted" || len(f.force) > 0 {
		t.Fatal(f)
	}
	x.trusted = true
	f.change = x.ids[1]
	if err := x.Sweep(t.Context(), x.ticket); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	x.sweep(t)
	if len(f.normal) != 2 || len(f.force) != 0 {
		t.Fatal(f)
	}
}

func TestTerminateLostForce(t *testing.T) {
	x := stoppedChecks(t, 1)
	x.sweep(t)
	x.now = x.now.Add(x.Grace)
	x.trees.lose = x.ids[0]
	if err := x.Sweep(t.Context(), x.ticket); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	x.reopen(t)
	v := x.sweep(t)[0]
	if v.Forced != "unknown" || v.Reason != "signal_unknown" || len(x.trees.force) != 1 || v.Execution == "completed" {
		t.Fatal(v, x.trees)
	}
}
