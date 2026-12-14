package runner_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"sovra/internal/protocol"
	"sovra/internal/runner"
)

func TestBackgroundIndependent(t *testing.T) {
	ctx := t.Context()
	w, _, s := workerStore(t, repo(t))
	a := w.Assignment()
	type check struct {
		ctx  context.Context
		exit chan runner.Result
	}
	checks := map[string]check{}
	bg := runner.NewBackground(s, func(task context.Context, c protocol.Call, target string) <-chan runner.Result {
		if _, ok := checks[target]; ok {
			t.Fatal("重复启动")
		}
		v := check{task, make(chan runner.Result, 1)}
		checks[target] = v
		return v.exit
	})
	submit := func(id, target string) protocol.Call {
		c, err := bg.Submit(ctx, a, protocol.Operation{ID: id, Action: protocol.Verify, Expected: "version"}, target)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	claim := func(c protocol.Call) <-chan error {
		done, err := bg.Claim(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	state := func(c protocol.Call, execution, cancel, verdict string) {
		t.Helper()
		got, err := s.BackgroundState(ctx, a.TicketID, c.CallID)
		if err != nil || got.Execution != execution || got.Cancellation != cancel || got.Verdict != verdict {
			t.Fatal(got, err)
		}
	}
	early := submit("early", "full")
	if err := bg.Cancel(ctx, a, early.CallID); err != nil {
		t.Fatal(err)
	}
	if _, err := bg.Claim(ctx, early); err == nil || len(checks) != 0 {
		t.Fatal("未领即取消仍执行")
	}
	state(early, "cancelled", "acknowledged", "")
	full, lint := submit("full", "full"), submit("lint", "independent")
	done, other := claim(full), claim(lint)
	if submit("full", "full") != full {
		t.Fatal("重投换号")
	}
	if _, err := bg.Claim(ctx, full); err == nil {
		t.Fatal("重复领取")
	}
	wrong := a
	wrong.TicketID++
	if bg.Cancel(ctx, wrong, full.CallID) == nil || checks["full"].ctx.Err() != nil {
		t.Fatal("跨单取消")
	}
	for range 2 {
		if err := bg.Cancel(ctx, a, full.CallID); err != nil {
			t.Fatal(err)
		}
	}
	if checks["full"].ctx.Err() == nil || checks["independent"].ctx.Err() != nil {
		t.Fatal("取消目标不符")
	}
	state(full, "running", "acknowledged", "")
	checks["independent"].exit <- runner.Result{Call: lint, Version: "version", Verdict: "passed"}
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	if err := bg.Cancel(ctx, a, lint.CallID); err != nil {
		t.Fatal(err)
	}
	state(lint, "completed", "none", "passed")
	checks["full"].exit <- runner.Result{Call: full, Version: "version", Verdict: "terminated"}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	state(full, "completed", "acknowledged", "terminated")
	if _, err := bg.Claim(ctx, full); err == nil {
		t.Fatal("退出后重启")
	}
}

func TestBackgroundOffline(t *testing.T) {
	ctx := t.Context()
	w, _, s := workerStore(t, repo(t))
	a := w.Assignment()
	var starts atomic.Int32
	lost := make(chan runner.Result)
	bg := runner.NewBackground(s, func(context.Context, protocol.Call, string) <-chan runner.Result { starts.Add(1); return lost })
	c, err := bg.Submit(ctx, a, protocol.Operation{ID: "full", Action: protocol.Verify, Expected: "v"}, "full")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			done, err := bg.Claim(ctx, c)
			if err == nil {
				if !errors.Is(<-done, protocol.ErrUnknown) {
					t.Error("失联误报退出")
				}
			} else if !errors.Is(err, protocol.ErrConsumed) {
				t.Error(err)
			}
		})
	}
	close(lost)
	wg.Wait()
	if starts.Load() != 1 || !errors.Is(bg.Cancel(ctx, a, c.CallID), protocol.ErrUnknown) {
		t.Fatal(starts.Load())
	}
	b, err := s.BackgroundState(ctx, a.TicketID, c.CallID)
	if err != nil || b.Execution != "unconfirmed" || b.Cancellation != "requested" || b.ResultRef != "" {
		t.Fatal(b, err)
	}
	if _, err = s.ReplaceAttempt(ctx, a, a.Placement); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	fact := runner.Result{Call: c, Version: "v", Verdict: "passed"}.Fact()
	if err = s.FinishCheck(ctx, fact); err != nil {
		t.Fatal(err)
	}
	if s.FinishCheck(ctx, fact) == nil {
		t.Fatal("重复退出")
	}
	b, err = s.BackgroundState(ctx, a.TicketID, c.CallID)
	if err != nil || b.Verdict != "passed" || b.ResultRef != fact.Ref() {
		t.Fatal(b, err)
	}
}
