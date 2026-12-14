package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type originalSession struct{ reads int }

func (s *originalSession) Deliver(i store.Input) store.InputResult {
	if i.Session != "session" || i.Runner != "local" || i.Event.Body != "停全量测试，只跑登录模块" {
		return store.Missing
	}
	s.reads++
	return store.Received
}

func (s *originalSession) Lookup(store.Input) store.InputResult { return store.Uncertain }

func scheduled(t *testing.T, s *store.Store, b *runner.Workspace) (*engine.Scheduler, *engine.Worker) {
	ctx := t.Context()
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, issue(), 1).ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = (engine.Router{Ledger: s}).Sync(ctx); err != nil {
		t.Fatal(err)
	}
	q, err := engine.NewScheduler(s, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err = q.Enqueue(o.TicketID, b.Ref(), domain.Placement{RunnerID: "local", SessionRef: "session"}); err != nil {
		t.Fatal(err)
	}
	w, err := q.Next(ctx)
	if err != nil || w == nil {
		t.Fatal(w, err)
	}
	return q, w
}

func change(t *testing.T, s *store.Store) store.Outcome {
	i := issue()
	i.EventID, i.Kind, i.Body = "comment:102", domain.Comment, "停全量测试，只跑登录模块"
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), record(t, s, i, 2).ID)
	if err != nil || o.State != "follow_up" {
		t.Fatal(o, err)
	}
	return o
}

func TestRedirect(t *testing.T) {
	for _, mode := range []string{"running", "before-claim", "finished", "offline", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			b, err := runner.Bind(ctx, sampleRepo(t), issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
			if err != nil {
				t.Fatal(err)
			}
			q, w := scheduled(t, s, b)
			a := w.Assignment()
			tool := func(id string, act protocol.Action, expected, value string) runner.Result {
				t.Helper()
				r, err := w.Tool(ctx, b, id, act, expected, value)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			read := tool("read", protocol.Read, a.Workspace.Base, "")
			before := tool("before", protocol.Verify, read.Version, "")
			edit := tool("edit", protocol.Edit, read.Version, "Sign in")
			old, err := w.Plan(ctx, protocol.Operation{ID: "old", Action: protocol.Verify, Expected: edit.Version})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = w.Claim(ctx, "old", old); err != nil {
				t.Fatal(err)
			}
			type barrier struct {
				task   context.Context
				result chan runner.Result
			}
			tasks := map[string]barrier{}
			bg := runner.NewBackground(s, func(task context.Context, c protocol.Call, target string) <-chan runner.Result {
				if c.Assignment != a || tasks[target].task != nil {
					t.Fatal(c)
				}
				tasks[target] = barrier{task, make(chan runner.Result, 1)}
				return tasks[target].result
			})
			submit := func(id string) protocol.Call {
				c, err := bg.Submit(ctx, a, protocol.Operation{ID: id, Action: protocol.Verify, Expected: edit.Version}, id)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			full, lint := submit("full"), submit("independent")
			claim := func(c protocol.Call) <-chan error {
				done, err := bg.Claim(ctx, c)
				if err != nil {
					t.Fatal(err)
				}
				return done
			}
			other := claim(lint)
			var done <-chan error
			if mode != "before-claim" {
				done = claim(full)
			}
			passed := runner.Result{Call: full, Version: edit.Version, Verdict: "passed"}
			finish := func(target string, r runner.Result, ch <-chan error) {
				tasks[target].result <- r
				if err := <-ch; err != nil {
					t.Fatal(err)
				}
			}
			if mode == "finished" {
				finish("full", passed, done)
			}
			if mode == "offline" {
				close(tasks["full"].result)
				if !errors.Is(<-done, protocol.ErrUnknown) {
					t.Fatal("离线误报退出")
				}
			}
			if err = q.Activity(ctx, w, engine.Background); err != nil {
				t.Fatal(err)
			}
			if err = q.Activity(ctx, w, engine.Idle); err == nil {
				t.Fatal("后台仍在运行却释放名额")
			}
			o := change(t, s)
			session := &originalSession{}
			active, in, err := q.RouteInput(ctx, o.TriggerID, time.Now(), session)
			if err != nil || active != w {
				t.Fatal(err)
			}
			if _, err = w.Redirect(ctx, bg, in, lint.CallID); err == nil {
				t.Fatal("误取消无关检查")
			}
			if mode == "revoked" {
				p := policy()
				p.Enabled = false
				if _, err = s.SetPolicy(ctx, 1, p); err != nil {
					t.Fatal(err)
				}
				if _, err = w.Redirect(ctx, bg, in, full.CallID); err == nil || w.Assignment() != a || tasks["full"].task.Err() != nil {
					t.Fatal("许可失效仍改令")
				}
				finish("full", passed, done)
				finish("independent", runner.Result{Call: lint, Version: edit.Version, Verdict: "passed"}, other)
				return
			}
			if mode == "running" {
				fault, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(loc.Dir, "engine.sqlite")))
				if err != nil {
					t.Fatal(err)
				}
				defer fault.Close()
				if _, err = fault.Exec("CREATE TRIGGER reject_redirect AFTER INSERT ON redirects BEGIN SELECT RAISE(ABORT,'rollback'); END"); err != nil {
					t.Fatal(err)
				}
				if _, err = w.Redirect(ctx, bg, in, full.CallID); err == nil || w.Assignment() != a || tasks["full"].task.Err() != nil {
					t.Fatal("失败事务发出退出请求")
				}
				count(t, fault, "worker_inputs WHERE consumed_by IS NOT NULL", 0)
				count(t, fault, "main_turns WHERE outcome='redirect'", 0)
				count(t, fault, "tool_calls WHERE state='recorded'", 1)
				if _, err = fault.Exec("DROP TRIGGER reject_redirect"); err != nil {
					t.Fatal(err)
				}
			}
			next, err := active.Redirect(ctx, bg, in, full.CallID)
			if mode == "offline" {
				if !errors.Is(err, protocol.ErrUnknown) {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			current := a
			current.Instruction++
			if w.Assignment() != current || next.Assignment != current || session.reads != 1 {
				t.Fatal(next, session)
			}
			if state, err := s.CallState(ctx, old.CallID); err != nil || state != "cancelled" {
				t.Fatal("旧计划", state, err)
			}
			if tasks["independent"].task.Err() != nil {
				t.Fatal("无关检查被中断")
			}
			db := inspect(t, loc)
			count(t, db, "tickets WHERE phase='running' AND instruction_rev=2", 1)
			count(t, db, "assignments WHERE state='active'", 1)
			count(t, db, "mandates WHERE status='valid'", 1)
			turns, err := s.Turns(ctx, 0)
			if err != nil || len(turns) != 2 || turns[1].Outcome != "redirect" || turns[1].TriggerID != o.TriggerID || turns[1].ResultRef != next.CallID {
				t.Fatal(turns, err)
			}
			checkpoint, err := s.WorkerCheckpoint(ctx, a.TicketID)
			if err != nil || checkpoint.Cursor != 1 || checkpoint.Pending != next.CallID || checkpoint.Instruction != 2 {
				t.Fatal(checkpoint, err)
			}
			st, err := s.BackgroundState(ctx, a.TicketID, full.CallID)
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "running":
				if tasks["full"].task.Err() == nil || st.Execution != "running" || st.Cancellation != "acknowledged" {
					t.Fatal(st)
				}
				if _, err = w.VerifyRedirect(ctx, b, next); !errors.Is(err, protocol.ErrUnknown) {
					t.Fatal(err)
				}
				// 消费、Router 和退出请求均已观察到，才放行旧结果。
				finish("full", passed, done)
			case "before-claim":
				if st.Execution != "cancelled" || tasks["full"].task != nil {
					t.Fatal(st)
				}
				if _, err = bg.Claim(ctx, full); err == nil {
					t.Fatal("旧验证启动")
				}
			case "offline":
				if st.Execution != "unconfirmed" || st.Cancellation != "requested" {
					t.Fatal(st)
				}
				if _, err = w.VerifyRedirect(ctx, b, next); !errors.Is(err, protocol.ErrUnknown) {
					t.Fatal(err)
				}
				if duplicate, err := w.Redirect(ctx, bg, in, full.CallID); !errors.Is(err, protocol.ErrUnknown) || duplicate != next {
					t.Fatal("重投丢失未知状态", duplicate, err)
				}
				if err = s.FinishCheck(ctx, passed.Fact()); err != nil {
					t.Fatal(err)
				}
			case "finished":
				if st.Verdict != "passed" || st.Cancellation != "none" {
					t.Fatal(st)
				}
			}
			finish("independent", runner.Result{Call: lint, Version: edit.Version, Verdict: "passed"}, other)
			for range 2 {
				dup := change(t, s)
				if dup != o {
					t.Fatal(dup)
				}
				if _, _, err := q.RouteInput(ctx, dup.TriggerID, time.Now(), session); !errors.Is(err, protocol.ErrConsumed) || session.reads != 1 {
					t.Fatal("重复送达", err)
				}
				again, err := w.Redirect(ctx, bg, in, full.CallID)
				if err != nil || again != next {
					t.Fatal(again, err)
				}
			}
			count(t, db, "main_turns WHERE outcome='redirect'", 1)
			count(t, db, "tool_calls WHERE instruction_rev=2", 1)
			report := engine.Report{Assignment: current, Before: before, Edit: edit, Verification: passed, Status: "ready", Patch: tool("patch", protocol.Patch, edit.Version, "")}
			router := engine.Router{Ledger: s}
			if router.Submit(ctx, b, report) == nil {
				t.Fatal("旧全量结果证明新要求")
			}
			count(t, db, "outbox WHERE kind='delivery'", 0)
			var wg sync.WaitGroup
			var verified atomic.Int32
			for range 6 {
				wg.Go(func() {
					r, err := w.VerifyRedirect(ctx, b, next)
					if err == nil {
						if verified.Add(1) == 1 {
							report.Verification = r
						}
					} else if !errors.Is(err, protocol.ErrConsumed) {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			if verified.Load() != 1 || report.Verification.Verdict != "passed" || report.Verification.Call != next {
				t.Fatal(verified.Load(), report.Verification)
			}
			if err = router.Submit(ctx, b, report); err != nil {
				t.Fatal(err)
			}
			count(t, db, "reports WHERE status='ready' AND instruction_rev=2", 1)
			count(t, db, "outbox WHERE kind='delivery'", 1)
		})
	}
}
