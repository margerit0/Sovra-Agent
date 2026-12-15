package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type crashRecord struct {
	Assignment protocol.Assignment
	Input      store.Input
	Call       protocol.Call
}

func crashWorker(t *testing.T, step string) {
	ctx := t.Context()
	s := start(t, store.Location{Dir: os.Getenv("B04_LEDGER")})
	b := bound(t, os.Getenv("B04_DIR"))
	_, w := scheduled(t, s, b)
	x := crashRecord{Assignment: w.Assignment()}
	change(t, s)
	save := func() {
		data, e := json.Marshal(x)
		must(t, e)
		f, e := os.OpenFile(os.Getenv("B04_RECEIVED"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		must(t, e)
		_, e = f.Write(data)
		must(t, e)
		must(t, f.Close())
	}
	_, e := s.TransferInput(ctx, x.Assignment, 1, time.Now(), func(i store.Input, _ bool) store.InputResult {
		x.Input = i
		if step == "delivered" {
			save()
			os.Exit(81)
		}
		return store.Received
	})
	must(t, e)
	must(t, w.Progress(ctx, store.Progress{Position: 1, TriggerID: x.Input.TriggerID, Ref: "progress", Pending: "login"}))
	if step == "progress" {
		save()
		os.Exit(82)
	}
	x.Call, e = s.QueueCheck(ctx, x.Assignment, protocol.Operation{ID: "test", Action: protocol.Verify, Expected: protocol.Digest([]byte(original))}, "independent")
	must(t, e)
	must(t, s.ClaimCheck(ctx, x.Call, func(string) bool { save(); os.Exit(83); return true }))
	t.Fatal("未中断")
}

type historySession struct {
	x                   crashRecord
	lookups, deliveries int
	known               bool
}

func (h *historySession) Deliver(store.Input) store.InputResult {
	h.deliveries++
	return store.Received
}
func (h *historySession) Lookup(i store.Input) store.InputResult {
	h.lookups++
	if h.known && i.TicketID == h.x.Input.TicketID && i.TriggerID == h.x.Input.TriggerID && i.Position == 1 && i.Session == h.x.Input.Session && i.Runner == h.x.Input.Runner {
		return store.Received
	}
	return store.Uncertain
}
func TestRecovery(t *testing.T) {
	if step := os.Getenv("B04_STEP"); step != "" {
		crashWorker(t, step)
		return
	}
	for i, step := range []string{"delivered", "progress", "tool"} {
		t.Run(step, func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			must(t, s.Close())
			dir := sampleRepo(t)
			file := filepath.Join(t.TempDir(), "received")
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecovery$")
			cmd.Env = []string{"B04_STEP=" + step, "B04_LEDGER=" + loc.Dir, "B04_DIR=" + dir, "B04_RECEIVED=" + file, "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "TMPDIR=" + os.TempDir(), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir()}
			out, e := cmd.CombinedOutput()
			if e == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 81+i {
				t.Fatalf("%v %s", e, out)
			}
			data, e := os.ReadFile(file)
			must(t, e)
			var x crashRecord
			must(t, json.Unmarshal(data, &x))
			id := x.Assignment.TicketID
			s = start(t, loc)
			q, e := engine.NewScheduler(s, 1)
			must(t, e)
			h := &historySession{x: x}
			plan := engine.RecoveryPlan{Workspace: bound(t, dir), Session: h, Now: time.Now()}
			if step != "progress" {
				r, e := q.Recover(ctx, id, plan)
				must(t, e)
				if r.Worker != nil || r.Reason == "" {
					t.Fatal("未知已放行", r)
				}
				if _, e = s.PlanCall(ctx, x.Assignment, protocol.Operation{ID: "late", Action: protocol.Edit, Expected: "base", Parameter: "x"}); e == nil {
					t.Fatal("旧写入放行")
				}
			}
			h.known = true
			queries := 0
			plan.Lookup = func(call string) (protocol.Fact, bool) {
				queries++
				if call != x.Call.CallID || step != "tool" {
					t.Fatal(call)
				}
				return protocol.Fact{Call: x.Call, Version: x.Call.Operation.Expected, Verdict: "passed", DataDigest: protocol.Digest(nil)}, true
			}
			r, e := q.Recover(ctx, id, plan)
			must(t, e)
			if r.Worker == nil || r.Worker.Assignment().AttemptID == x.Assignment.AttemptID || r.Worker.Assignment().Workspace != x.Assignment.Workspace {
				t.Fatal("没有新尝试", r)
			}
			progress := store.Progress{Position: 1, TriggerID: x.Input.TriggerID, Ref: "new"}
			if e = s.CommitProgress(ctx, x.Assignment, progress); e == nil {
				t.Fatal("旧进展覆盖")
			}
			if step == "delivered" {
				if _, e = r.Worker.Plan(ctx, protocol.Operation{ID: "stale", Action: protocol.Edit, Expected: "base", Parameter: "x"}); e == nil {
					t.Error("恢复后未消费追问便计划写入")
				}
				if r.Checkpoint.Cursor != 0 || h.lookups != 2 {
					t.Fatal(r, h)
				}
				_, e = r.Worker.DeliverInput(ctx, 1, time.Now(), h)
				must(t, e)
				must(t, r.Worker.Progress(ctx, progress))
			} else if r.Checkpoint.Cursor != 1 || r.Checkpoint.Progress != "progress" || r.Checkpoint.Pending != "login" {
				t.Fatal(r.Checkpoint)
			}
			if h.deliveries != 0 || r.Worker.Progress(ctx, progress) == nil {
				t.Fatal("输入重复", h)
			}
			if step == "tool" {
				state, e := s.BackgroundState(ctx, id, x.Call.CallID)
				must(t, e)
				if queries != 1 || state.Execution != "completed" || state.Verdict != "passed" {
					t.Fatal(queries, state)
				}
				if _, e = s.QueueCheck(ctx, r.Worker.Assignment(), x.Call.Operation, "independent"); e == nil {
					t.Fatal("工具重放")
				}
			}
			again, e := q.Recover(ctx, id, plan)
			must(t, e)
			if again.Worker != nil {
				t.Fatal("重复制发尝试")
			}
			db := inspect(t, loc)
			exitCount(t, db, "SELECT count(*) FROM assignments WHERE state='active'", 1)
			exitCount(t, db, "SELECT count(*) FROM worker_inputs WHERE consumed_by IS NOT NULL", 1)
		})
	}
}

type inbox struct {
	box     mailbox
	t       *testing.T
	offline bool
}

func (b *inbox) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	return b.box.answer(b.t, exchange{Action: "lookup", Address: a}, b.offline), nil
}
func (b *inbox) ReceiveInline(_ context.Context, m engine.Message) (engine.Observation, error) {
	return b.box.answer(b.t, exchange{Action: "send", Message: m}, false), nil
}
func TestRecoveryChannel(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	s.Close()
	ch := &inbox{t: t, offline: true}
	ch.box.run(t, loc, sampleRepo(t), "received", 72)
	if len(ch.box.messages) != 2 {
		t.Fatal(ch.box)
	}
	m := ch.box.messages[1]
	s = start(t, loc)
	q, e := engine.NewScheduler(s, 1)
	must(t, e)
	n := len(ch.box.queries)
	for i := range 2 {
		r, e := q.Recover(ctx, m.TicketID, engine.RecoveryPlan{Channel: ch, Now: time.Unix(1100+int64(i)*60, 0)})
		must(t, e)
		if r.Worker != nil || len(ch.box.messages) != 2 || len(ch.box.queries) != n+i+1 || ch.box.queries[n+i] != m.Address {
			t.Fatal("未核对原渠道", r)
		}
		ch.offline = false
	}
	exitCount(t, inspect(t, loc), "SELECT count(*) FROM outbox WHERE state='sent'", 2)
}

func TestRecoveryDormant(t *testing.T) {
	for _, phase := range []string{"waiting", "review", "failed", "blocked", "paused", "global"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			b := bound(t, sampleRepo(t))
			_, w := scheduled(t, s, b)
			id := w.Assignment().TicketID
			switch phase {
			case "paused":
				c := stopRequest(id)
				c.Action = "pause"
				must(t, s.SetControls(ctx, c.Actor, 0, nil))
				_, e := engine.Pause(ctx, s, c, "base", nil)
				must(t, e)
			case "global":
				must(t, s.SetGlobalPaused(ctx, true))
			default:
				db, e := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
				must(t, e)
				_, e = db.Exec("UPDATE tickets SET phase=?,epoch=epoch+1 WHERE id=?", phase, id)
				must(t, e)
				must(t, db.Close())
			}
			ci := issue()
			ci.Kind = domain.Comment
			ci.EventID = "ci"
			ci.Author.Kind = domain.Bot
			ci.Author.ID = "bot"
			_, _, e := s.BeginEval(ctx, record(t, s, ci, 2).ID)
			must(t, e)
			must(t, s.Close())
			s = start(t, loc)
			q, e := engine.NewScheduler(s, 1)
			must(t, e)
			r, e := q.Recover(ctx, id, engine.RecoveryPlan{Workspace: b, Now: time.Now()})
			must(t, e)
			if r.Worker != nil || r.Reason != phase {
				t.Fatal(r)
			}
			exitCount(t, inspect(t, loc), "SELECT count(*) FROM assignments WHERE state='active'", 0)
		})
	}
}

func TestRecoveryJourney(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	dir := sampleRepo(t)
	b := bound(t, dir)
	_, w := scheduled(t, s, b)
	id := w.Assignment().TicketID
	c := stopRequest(id)
	c.Action = "pause"
	c.EventID = "freeze"
	must(t, s.SetControls(ctx, c.Actor, 0, nil))
	base, e := b.Baseline(ctx)
	must(t, e)
	started := 0
	call, e := s.QueueCheck(ctx, w.Assignment(), protocol.Operation{ID: "full", Action: protocol.Verify, Expected: protocol.Digest([]byte(original))}, "full")
	must(t, e)
	must(t, s.ClaimCheck(ctx, call, func(string) bool { started++; return true }))
	normal := 0
	p, e := engine.Pause(ctx, s, c, base, func(key string) bool {
		if key != call.CallID {
			t.Fatal(key)
		}
		normal++
		return true
	})
	must(t, e)
	f := change(t, s)
	manual := []byte(`{"login":"Sing in","log":"human"}` + "\r\n")
	path := filepath.Join(dir, issue().Scope)
	must(t, os.WriteFile(path, manual, 0600))
	must(t, s.Close())
	s = start(t, loc)
	q, e := engine.NewScheduler(s, 1)
	must(t, e)
	b = bound(t, dir)
	r, e := q.Recover(ctx, id, engine.RecoveryPlan{Workspace: b})
	must(t, e)
	if r.Reason != "paused" || r.Worker != nil || len(r.Checkpoint.Calls) != 1 {
		t.Fatal(r)
	}
	c.Action = "resume"
	c.PauseID = p.ID
	c.EventID = "before_exit"
	plan := engine.ResumePlan{Workspace: b, Intent: b.Ref().Target, Latest: f.TriggerID, VerifyOnly: true}
	held, e := q.Resume(ctx, c, plan)
	must(t, e)
	if held.Decision.Reason != "operation_unknown" || held.Worker != nil {
		t.Fatal(held)
	}
	must(t, s.FinishCheck(ctx, protocol.Fact{Call: call, Version: call.Operation.Expected, Verdict: "passed"}))
	c.EventID = "after_exit"
	live, e := q.Resume(ctx, c, plan)
	must(t, e)
	if live.Worker == nil || live.Review.Version != protocol.Digest(manual) {
		t.Fatal(live)
	}
	session := &originalSession{}
	input, e := live.Worker.DeliverInput(ctx, 1, time.Now(), session)
	must(t, e)
	must(t, live.Worker.Progress(ctx, store.Progress{Position: 1, TriggerID: input.TriggerID, Ref: "current"}))
	result, e := live.Worker.Tool(ctx, b, "login", protocol.Verify, live.Review.Version, "")
	must(t, e)
	if result.Verdict != "failed" || normal != 1 || started != 1 || session.reads != 1 {
		t.Fatal(result, normal, started, session.reads)
	}
	must(t, s.Close())
	s = start(t, loc)
	q, e = engine.NewScheduler(s, 1)
	must(t, e)
	next, e := q.Recover(ctx, id, engine.RecoveryPlan{Workspace: b})
	must(t, e)
	if next.Worker == nil || next.Checkpoint.Cursor != 1 {
		t.Fatal(next)
	}
	if _, e = next.Worker.Tool(ctx, b, "login", protocol.Verify, live.Review.Version, ""); e == nil {
		t.Fatal("重放已完成的定向测试")
	}
	data, e := os.ReadFile(path)
	must(t, e)
	if string(data) != string(manual) {
		t.Fatal(string(data))
	}
	exitCount(t, inspect(t, loc), "SELECT count(*) FROM tool_calls WHERE state='completed'", 2)
}
