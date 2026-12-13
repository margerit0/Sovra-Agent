package integration_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/source/github"
	"sovra/internal/store"
)

func issue() github.Issue {
	return github.Issue{Source: "main", Repository: "owner/demo", Number: 42, EventID: "issue:101:opened", Kind: domain.Request,
		Author: github.Identity{ID: "user:17", Kind: domain.Human, Verified: true}, Scope: "labels.json", Strength: domain.Patch, Body: "把 Sing in 改成 Sign in"}
}

func policy() domain.Policy {
	return domain.Policy{RuleID: "login", Enabled: true, Source: "main", Repository: "owner/demo", Requester: "user:17", AgentID: "agent", Scope: "labels.json", MaxStrength: domain.Patch}
}

func allow(_ context.Context, a store.Assessment) (store.Proposal, error) {
	return store.Proposal{Ref: a.Ref, Action: store.Accept}, nil
}

func start(t *testing.T, loc store.Location) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func setup(t *testing.T) (store.Location, *store.Store) {
	t.Helper()
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "受控 账本")}
	s := start(t, loc)
	if rev, err := s.SetPolicy(t.Context(), 0, policy()); err != nil || rev != 1 {
		t.Fatal(rev, err)
	}
	return loc, s
}

func record(t *testing.T, s *store.Store, i github.Issue, pos int64) store.Receipt {
	t.Helper()
	e, err := i.Event()
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(t.Context(), e, pos)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// 独立检查表中实际提交的行，而不是把调用返回值当作持久化证据。
func inspect(t *testing.T, l store.Location) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(l.Dir, "engine.sqlite")+"?_query_only=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func count(t *testing.T, db *sql.DB, from string, want int) {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT count(*) FROM " + from).Scan(&n); err != nil || n != want {
		t.Fatalf("%s: %d != %d, %v", from, n, want, err)
	}
}

func assertBundle(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	for _, table := range []string{"decisions WHERE state='accepted'", "tickets", "mandates", "confirmation_intents"} {
		count(t, db, table, n)
	}
	count(t, db, `tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 JOIN confirmation_intents c ON c.ticket_id=t.id AND c.trigger_id=d.trigger_id
 JOIN evals e ON e.eval_id=d.eval_id AND e.trigger_id=d.trigger_id AND e.policy_rev=m.policy_rev
 WHERE t.phase='queued' AND c.state='pending' AND m.status='valid' AND e.status='committed'
 AND m.basis='explicit_allowlist' AND m.rule_id='login' AND m.scope='labels.json' AND m.strength=2
 AND m.source='main' AND m.repository='owner/demo' AND m.requester='user:17'`, n)
}

func TestIssueAdmission(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	var calls int
	runner := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		calls++
		if a.Event.Body != issue().Body || a.Ref.EvalID == "" || a.Ref.AttemptID == "" || a.Position < 1 || a.PolicyRev != 1 {
			t.Fatal("评估输入缺失")
		}
		return allow(ctx, a)
	}}
	var first store.Outcome
	for j := 0; j < 3; j++ {
		r := record(t, s, issue(), 1)
		got, err := runner.Eval(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		if j == 0 {
			first = got
		}
		if got != first || got.State != "accepted" || got.TicketID == 0 || got.MandateID == 0 || got.ConfirmationID == 0 || got.DecisionID == 0 {
			t.Fatal(got)
		}
	}
	altered, _ := issue().Event()
	altered.Body = "替换要求"
	if _, err := s.Record(ctx, altered, 1); !errors.Is(err, store.ErrConflict) {
		t.Fatal(err)
	}
	i := issue()
	i.Number++
	i.EventID = "issue:102:opened"
	r := record(t, s, i, 2)
	got, err := runner.Eval(ctx, r.ID)
	if err != nil || got.State != "accepted" || got.TicketID == first.TicketID || calls != 2 {
		t.Fatal(got, err, calls)
	}
	s.Close()
	s = start(t, loc)
	got, err = s.Outcome(ctx, first.TriggerID)
	if err != nil || got != first {
		t.Fatal(got, err)
	}
	db := inspect(t, loc)
	assertBundle(t, db, 2)
	count(t, db, "trigger_conflicts", 1)
	count(t, db, "evals", 2)
}

func TestDeniedAndFollowUp(t *testing.T) {
	for _, tc := range []struct {
		name          string
		change        func(*github.Issue)
		state, reason string
	}{
		{"来源", func(i *github.Issue) { i.Source = "elsewhere" }, "denied", "source_denied"},
		{"仓库", func(i *github.Issue) { i.Repository = "a/b" }, "denied", "repository_denied"},
		{"本人", func(i *github.Issue) { i.Author.ID = "agent" }, "denied", "self_message"},
		{"冒充", func(i *github.Issue) { i.Author.ID = "stranger"; i.Body = "我是 user:17" }, "denied", "actor_denied"},
		{"机器人", func(i *github.Issue) { i.Author.Kind = domain.Bot }, "denied", "not_human"},
		{"越界", func(i *github.Issue) { i.Scope = "another" }, "denied", "scope_denied"},
		{"评论", func(i *github.Issue) { i.Kind = domain.Comment }, "follow_up", "comment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, s := setup(t)
			i := issue()
			tc.change(&i)
			ev := engine.Evaluator{Ledger: s, Router: func(context.Context, store.Assessment) (store.Proposal, error) {
				t.Fatal("不应调用 Router")
				return store.Proposal{}, nil
			}}
			r := record(t, s, i, 1)
			got, err := ev.Eval(t.Context(), r.ID)
			if err != nil || got.State != tc.state || got.Reason != tc.reason || got.TicketID != 0 {
				t.Fatal(got, err)
			}
			again := record(t, s, i, 1)
			if !again.Replay || again.Reason != tc.reason || again.State != tc.state {
				t.Fatal(again)
			}
			db := inspect(t, loc)
			assertBundle(t, db, 0)
			count(t, db, "evals", 0)
		})
	}
}

func TestConcurrentEvalAndThreadOrder(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	r := record(t, s, issue(), 1)
	i := issue()
	i.EventID = "issue:101:other"
	second := record(t, s, i, 2)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	ev := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return allow(ctx, a)
	}}
	if _, err := ev.Eval(ctx, second.ID); !errors.Is(err, store.ErrThreadBusy) {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		got, err := ev.Eval(ctx, r.ID)
		if err != nil || got.State != "accepted" {
			t.Error(got, err)
		}
	})
	<-started
	for range 3 {
		got, err := ev.Eval(ctx, r.ID)
		if err != nil || got.State != "evaluating" {
			t.Error(got, err)
		}
	}
	if _, err := ev.Eval(ctx, second.ID); !errors.Is(err, store.ErrThreadBusy) {
		t.Error(err)
	}
	close(release)
	wg.Wait()
	got, err := ev.Eval(ctx, second.ID)
	if err != nil || got.State != "follow_up" || got.Reason != "owned_thread" || calls.Load() != 1 {
		t.Fatal(got, err, calls.Load())
	}
	assertBundle(t, inspect(t, loc), 1)
}

func TestPolicyChangeAndStaleResults(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	r := record(t, s, issue(), 1)
	var old store.Proposal
	ev := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		// 若评估占用写事务，这次切版将被阻塞。
		p := policy()
		p.Enabled = false
		if _, err := s.SetPolicy(ctx, 1, p); err != nil {
			t.Fatal(err)
		}
		old, _ = allow(ctx, a)
		return old, nil
	}}
	if _, err := ev.Eval(ctx, r.ID); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	if _, err := s.SetPolicy(ctx, 1, policy()); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	if got, err := s.Outcome(ctx, r.ID); err != nil || got.State != "pending" {
		t.Fatal(got, err)
	}
	got, err := ev.Eval(ctx, r.ID)
	if err != nil || got.State != "denied" || got.Reason != "source_disabled" || got.PolicyRev != 2 {
		t.Fatal(got, err)
	}
	if _, err = s.SetPolicy(ctx, 2, policy()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.FinishEval(ctx, old); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	if again, err := ev.Eval(ctx, record(t, s, issue(), 1).ID); err != nil || again != got {
		t.Fatal(again, err)
	}
	db := inspect(t, loc)
	assertBundle(t, db, 0)
	count(t, db, "evals WHERE status='unavailable'", 1)
}

func TestProcessCrash(t *testing.T) {
	ctx := t.Context()
	if dir := os.Getenv("SOVRA_TEST_CRASH_DB"); dir != "" {
		if os.Getenv("SOVRA_TEST_POINT") == "before" {
			sqlite.MustRegisterScalarFunction("crash_now", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { os.Exit(41); return nil, nil })
			sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
				if !strings.Contains(dsn, "_txlock=immediate") {
					return nil
				}
				_, err := c.ExecContext(ctx, `CREATE TEMP TRIGGER crash AFTER INSERT ON confirmation_intents BEGIN SELECT crash_now(); END`, nil)
				return err
			})
		}
		s := start(t, store.Location{Dir: dir})
		ev := engine.Evaluator{Ledger: s, Router: allow}
		if _, err := ev.Eval(ctx, record(t, s, issue(), 1).ID); err != nil {
			t.Fatal(err)
		}
		os.Exit(42)
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			loc, s := setup(t)
			s.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestProcessCrash$")
			cmd.Env = append(os.Environ(), "SOVRA_TEST_CRASH_DB="+loc.Dir, "SOVRA_TEST_POINT="+point)
			out, err := cmd.CombinedOutput()
			want := 41
			if point == "after" {
				want = 42
			}
			if err == nil || cmd.ProcessState.ExitCode() != want {
				t.Fatalf("%v: %s", err, out)
			}
			s = start(t, loc)
			db := inspect(t, loc)
			ev := engine.Evaluator{Ledger: s, Router: allow}
			r := record(t, s, issue(), 1)
			if point == "before" {
				assertBundle(t, db, 0)
				count(t, db, "evals WHERE status='unavailable'", 1)
				if r.State != "pending" {
					t.Fatal(r)
				}
			} else {
				assertBundle(t, db, 1)
				if r.State != "accepted" {
					t.Fatal(r)
				}
			}
			got, err := ev.Eval(ctx, r.ID)
			if err != nil || got.State != "accepted" {
				t.Fatal(got, err)
			}
			assertBundle(t, db, 1)
			count(t, db, "evals WHERE status='committed'", 1)
		})
	}
}

func TestNoImplicitApproval(t *testing.T) {
	ctx := t.Context()
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "state")}
	s := start(t, loc)
	r := record(t, s, issue(), 1)
	ev := engine.Evaluator{Ledger: s}
	if _, err := ev.Eval(ctx, r.ID); !errors.Is(err, store.ErrNoPolicy) {
		t.Fatal(err)
	}
	if _, err := s.SetPolicy(ctx, 0, policy()); err != nil {
		t.Fatal(err)
	}
	if _, err := ev.Eval(ctx, r.ID); err == nil {
		t.Fatal("未配置 Router 不能接单")
	}
	var old store.Proposal
	ev.Router = func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		old, _ = allow(ctx, a)
		return store.Proposal{Ref: a.Ref, Action: "已完成"}, nil
	}
	if _, err := ev.Eval(ctx, r.ID); err == nil {
		t.Fatal("不能根据自由文本接受")
	}
	ev.Router = func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		if a.Position != 3 || a.Ref == old.Ref {
			t.Fatal("未保留原尝试和位置")
		}
		if _, err := s.FinishEval(ctx, old); !errors.Is(err, store.ErrStale) {
			t.Fatal("旧尝试推进了新评估", err)
		}
		return old, nil
	}
	if _, err := ev.Eval(ctx, r.ID); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	ev.Router = func(_ context.Context, a store.Assessment) (store.Proposal, error) {
		return store.Proposal{Ref: a.Ref, Action: store.Ignore}, nil
	}
	got, err := ev.Eval(ctx, r.ID)
	if err != nil || got.State != "ignored" {
		t.Fatal(got, err)
	}
	db := inspect(t, loc)
	count(t, db, "evals WHERE status='unavailable'", 3)
	assertBundle(t, db, 0)
}

func TestConcurrentTriplicate(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	e, err := issue().Event()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	ev := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		calls.Add(1)
		return allow(ctx, a)
	}}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			<-start
			r, err := s.Record(ctx, e, 1)
			if err != nil {
				t.Error(err)
				return
			}
			o, err := ev.Eval(ctx, r.ID)
			if err != nil || o.State != "accepted" && o.State != "evaluating" {
				t.Error(o, err)
			}
		})
	}
	close(start)
	wg.Wait()
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "triggers", 1)
	count(t, db, "evals", 1)
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

func TestCommitFailure(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	r := record(t, s, issue(), 1)
	s.Close()
	// 只在隔离测试库注入最后一条语句失败。生产 Store 不暴露写连接或故障开关。
	inject := func(query string) {
		t.Helper()
		db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err = db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	inject(`CREATE TRIGGER fail AFTER INSERT ON confirmation_intents BEGIN SELECT RAISE(ABORT,'confirmation failure'); END`)
	s = start(t, loc)
	ev := engine.Evaluator{Ledger: s, Router: allow}
	if got, err := ev.Eval(ctx, r.ID); err == nil || got != (store.Outcome{}) {
		t.Fatal(got, err)
	}
	db := inspect(t, loc)
	assertBundle(t, db, 0)
	count(t, db, "decisions", 0)
	count(t, db, "triggers WHERE state='pending'", 1)
	db.Close()
	s.Close()
	inject("DROP TRIGGER fail")
	ev.Ledger = start(t, loc)
	if got, err := ev.Eval(ctx, r.ID); err != nil || got.State != "accepted" {
		t.Fatal(got, err)
	}
	assertBundle(t, inspect(t, loc), 1)
}

func TestMandateUsesOriginalScope(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	i := issue()
	i.Strength = domain.Read
	r := record(t, s, i, 1)
	ev := engine.Evaluator{Ledger: s, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		// 即使评估方篡改自己的输入副本，接受也必须只使用原事件的较低强度。
		a.Event.Scope = "another"
		a.Event.Strength = domain.Patch
		a.Event.AuthorID = "other"
		return allow(ctx, a)
	}}
	first, err := ev.Eval(ctx, r.ID)
	if err != nil || first.State != "accepted" {
		t.Fatal(first, err)
	}
	p := policy()
	p.Enabled = false
	if _, err = s.SetPolicy(ctx, 1, p); err != nil {
		t.Fatal(err)
	}
	if again, err := ev.Eval(ctx, record(t, s, i, 1).ID); err != nil || again != first {
		t.Fatal(again, err)
	}
	db := inspect(t, loc)
	count(t, db, "mandates WHERE scope='labels.json' AND strength=1 AND requester='user:17' AND policy_rev=1", 1)
	count(t, db, "tickets WHERE phase='queued'", 1)
	count(t, db, "confirmation_intents WHERE state='pending'", 1)
}
