package integration_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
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

func TestB15NoAutomaticSwitch(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			r := b14Work(t, client)
			route := b14Route(t, r)
			base, e := r.b.Baseline(t.Context())
			must(t, e)
			_, e = route.Tool(t.Context(), "receipt-only", protocol.Verify, strings.Split(base, ".")[2], "")
			must(t, e)
			b14Follow(t, r)
			_, e = r.x.s.TransferInput(t.Context(), r.a, 1, time.Now(), func(store.Input, bool) store.InputResult { return store.Received })
			must(t, e)
			var trigger int64
			must(t, r.x.db(t).QueryRow("SELECT trigger_id FROM worker_inputs WHERE ticket_id=? AND pos=1", r.a.TicketID).Scan(&trigger))
			must(t, r.x.s.CommitProgress(t.Context(), r.a, store.Progress{Position: 1, TriggerID: trigger, Ref: "next-turn"}))
			for range 3 {
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
				_, e = (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(t.Context(), r.connection, r.a.TicketID, r.journal)
				must(t, e)
			}
			count(t, r.x.db(t), "assignments WHERE state='active' AND runner_id='cloud'", 1)
			count(t, r.x.db(t), "assignments WHERE state='active' AND runner_id='runner'", 0)
			count(t, r.x.db(t), "tool_calls WHERE operation_id='receipt-only'", 1)
			b14Untouched(t, r)
		})
	}
}

type b15Session struct {
	syncs, rebuilds atomic.Int32
	stale           bool
	before          func(store.SwitchBackContext)
}

func (s *b15Session) Sync(_ context.Context, c store.SwitchBackContext) (store.SwitchBackReady, error) {
	s.syncs.Add(1)
	if s.before != nil {
		s.before(c)
	}
	ref := c.Ref()
	if s.stale {
		ref = protocol.Digest([]byte("old-context"))
	}
	return store.SwitchBackReady{Session: c.LocalSession, ContextRef: ref}, nil
}
func (s *b15Session) Rebuild(_ context.Context, c store.SwitchBackContext) (store.SwitchBackReady, error) {
	s.rebuilds.Add(1)
	return store.SwitchBackReady{Session: "rebuilt-local", ContextRef: c.Ref()}, nil
}

func b15Target(t *testing.T, r *b14Workspace) store.SwitchBackChange {
	t.Helper()
	b14Route(t, r)
	r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, []string{"worker"})
	_, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(t.Context(), r.connection, r.a.TicketID, r.journal)
	must(t, e)
	must(t, r.x.s.SetControls(t.Context(), domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, 0, nil))
	return store.SwitchBackChange{OperationID: "manual", RoleKey: store.RoleKey{Ref: fmt.Sprintf("worker:%d", r.a.TicketID), Epoch: r.a.Epoch},
		Local: store.RoleSite{Device: "runner", Generation: r.generation, Slots: 1, Observation: r.x.in.Observation, Allowed: r.x.in.Allowed, Quota: "available"},
		At:    time.Now(), ClockTrusted: true}
}

func b15Input(t *testing.T, r *b14Workspace, id, body string) int64 {
	t.Helper()
	event := r.x.event
	event.Key.EventID, event.Kind, event.Body = id, domain.Comment, body
	pos, e := r.x.s.Cursor(t.Context(), event.Key.Source, event.Key.Repository)
	must(t, e)
	input, e := r.x.s.Record(t.Context(), event, pos+1)
	must(t, e)
	o, e := (engine.Evaluator{Ledger: r.x.s, Router: allow}).Eval(t.Context(), input.ID)
	must(t, e)
	if o.TicketID != r.a.TicketID || o.State != "follow_up" {
		t.Fatal(o)
	}
	return input.ID
}

func b15Sync(t *testing.T, r *b14Workspace) {
	t.Helper()
	_, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(t.Context(), r.connection, r.a.TicketID, r.journal)
	must(t, e)
}

// 原工作区和其他角色均保留；原已处理输入与已送达输入不重复投递。
func TestB15ManualSwitch(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			r := b14Work(t, client)
			in := b15Target(t, r)
			id := b15Input(t, r, "processed", "只检查登录")
			_, e := r.x.s.TransferInput(t.Context(), r.a, 1, time.Now(), func(store.Input, bool) store.InputResult { return store.Received })
			must(t, e)
			must(t, r.x.s.CommitProgress(t.Context(), r.a, store.Progress{Position: 1, TriggerID: id, Ref: "cloud-progress", Pending: "original-test"}))
			b15Input(t, r, "delivered", "保留云端改动，补齐最新要求")
			_, e = r.x.s.TransferInput(t.Context(), r.a, 2, time.Now(), func(store.Input, bool) store.InputResult { return store.Received })
			must(t, e)
			b15Sync(t, r)
			writer, e := r.x.s.WorkspaceWriter(t.Context(), r.a.TicketID)
			must(t, e)
			session := new(b15Session)
			d := engine.Deployment{Cloud: true, Ledger: r.x.s}
			out, e := d.SwitchBack(exitManager(t), in, session)
			must(t, e)
			if out.Assignment.Placement.RunnerID != "runner" || out.State != "switched" || out.Mode != "synced" || out.Assignment.Workspace != r.a.Workspace ||
				out.Context.Cursor != 1 || out.Context.Progress != "cloud-progress" || out.Context.Latest != "保留云端改动，补齐最新要求" || len(out.Context.Inputs) != 2 {
				t.Fatal(out)
			}
			for range 3 {
				again, e := d.SwitchBack(exitManager(t), in, session)
				must(t, e)
				if !again.Reused || again.Assignment.AttemptID != "" || again.RoleKey != out.RoleKey {
					t.Fatal(again)
				}
			}
			if session.syncs.Load() != 1 || session.rebuilds.Load() != 0 {
				t.Fatal("重复请求重新同步")
			}
			nextWriter, e := r.x.s.WorkspaceWriter(t.Context(), r.a.TicketID)
			must(t, e)
			if nextWriter != writer {
				t.Fatal("迁移了工作区或工具写权")
			}
			calls := 0
			_, e = r.x.s.TransferInput(t.Context(), out.Assignment, 2, time.Now(), func(store.Input, bool) store.InputResult { calls++; return store.Received })
			must(t, e)
			if calls != 0 {
				t.Fatal("重投已送达输入")
			}
			if e = r.x.s.CommitProgress(t.Context(), r.a, store.Progress{Position: 2, TriggerID: out.Context.Inputs[1].Trigger, Ref: "late"}); e == nil {
				t.Fatal("旧尝试仍推进")
			}
			must(t, r.x.s.CommitProgress(t.Context(), out.Assignment, store.Progress{Position: 2, TriggerID: out.Context.Inputs[1].Trigger, Ref: "local-progress"}))
			count(t, r.x.db(t), "assignments WHERE state='active'", 1)
			count(t, r.x.db(t), "session_switches", 1)
			count(t, r.x.db(t), "tool_calls", 0)
			count(t, r.x.db(t), "outbox", 1)
			b14Untouched(t, r)
		})
	}
}

func TestB15SwitchRebuildAndConcurrency(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprint(same), func(t *testing.T) {
			r := b14Work(t, "claude")
			in := b15Target(t, r)
			session := &b15Session{stale: true}
			var wg sync.WaitGroup
			results := make(chan store.SwitchBackResult, 3)
			for i := range 3 {
				wg.Go(func() {
					request := in
					if !same {
						request.OperationID = fmt.Sprintf("switch-%d", i)
					}
					out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).SwitchBack(exitManager(t), request, session)
					if e != nil && !errors.Is(e, store.ErrStale) {
						t.Error(e)
					}
					results <- out
				})
			}
			wg.Wait()
			close(results)
			starts := 0
			for r := range results {
				if r.Assignment.AttemptID != "" {
					starts++
					if r.Mode != "rebuilt" || r.Assignment.Placement.SessionRef == "original" {
						t.Error(r)
					}
				}
			}
			if starts != 1 {
				t.Fatal(starts)
			}
			count(t, r.x.db(t), "assignments WHERE state='active'", 1)
			count(t, r.x.db(t), "session_switches", 1)
		})
	}
}

func TestB15SwitchDeniedAndLastCheck(t *testing.T) {
	for _, mode := range []string{"identity", "paused", "stopped", "global", "device", "version", "quota", "input-unknown", "unknown", "last-stop", "last-input", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			r := b14Work(t, "codex")
			in := b15Target(t, r)
			session := new(b15Session)
			ctx := exitManager(t)
			switch mode {
			case "identity":
				ctx = t.Context()
			case "paused":
				c := domain.Control{Source: "ctl", EventID: "pause", Ticket: r.a.TicketID, Action: "pause", Actor: domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, Direct: true, Visible: true, Explicit: true}
				must(t, r.x.s.ControlVersions(t.Context(), &c))
				_, e := r.x.s.Pause(t.Context(), c, "baseline", nil)
				must(t, e)
				b15Sync(t, r)
			case "stopped":
				must(t, r.x.s.Revoke(t.Context(), r.a.TicketID))
				b15Sync(t, r)
			case "global":
				must(t, r.x.s.SetGlobalPaused(t.Context(), true))
				b15Sync(t, r)
			case "device":
				must(t, r.x.s.RevokeDevice(t.Context(), "runner", 1))
			case "version":
				o := *in.Local.Observation
				o.ProfileRevision++
				in.Local.Observation = &o
			case "quota":
				in.Local.Quota = "exhausted"
			case "input-unknown":
				b15Input(t, r, "unknown-input", "送达未明")
				_, e := r.x.s.TransferInput(t.Context(), r.a, 1, time.Now(), func(store.Input, bool) store.InputResult { return store.Uncertain })
				if !errors.Is(e, protocol.ErrUnknown) {
					t.Fatal(e)
				}
				b15Sync(t, r)
			case "unknown":
				route := b14Route(t, r)
				base, e := r.b.Baseline(t.Context())
				must(t, e)
				c, e := route.Plan(t.Context(), protocol.Operation{ID: "missing", Action: protocol.Read, Expected: strings.Split(base, ".")[2]})
				must(t, e)
				_, e = route.Claim(t.Context(), "one", c)
				must(t, e)
				entries, e := os.ReadDir(r.journalDir)
				must(t, e)
				removed := 0
				for _, entry := range entries {
					if strings.HasPrefix(entry.Name(), "receipt-") {
						must(t, os.Remove(filepath.Join(r.journalDir, entry.Name())))
						removed++
					}
				}
				if removed != 1 {
					t.Fatal("未删除唯一原记录", removed)
				}
				b15Sync(t, r)
			case "last-stop":
				session.before = func(store.SwitchBackContext) { must(t, r.x.s.Revoke(t.Context(), r.a.TicketID)) }
			case "last-input":
				session.before = func(store.SwitchBackContext) { b15Input(t, r, "raced", "新的指令") }
			case "rollback":
				_, e := r.x.db(t).Exec("CREATE TRIGGER fail_switch BEFORE INSERT ON session_switches BEGIN SELECT RAISE(ABORT,'inject');END")
				must(t, e)
			}
			if out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).SwitchBack(ctx, in, session); e == nil || out.Assignment.AttemptID != "" {
				t.Fatal(mode, out, e)
			}
			count(t, r.x.db(t), "session_switches", 0)
			count(t, r.x.db(t), "assignments WHERE state='active' AND runner_id='runner'", 0)
			b14Untouched(t, r)
		})
	}
}

func TestB15SwitchRunningOriginal(t *testing.T) {
	ctx := t.Context()
	r := b14Work(t, "codex")
	in := b15Target(t, r)
	route := b14Route(t, r)
	baseline, e := r.b.Baseline(ctx)
	must(t, e)
	version := strings.Split(baseline, ".")[2]
	c, e := route.Plan(ctx, protocol.Operation{ID: "original-test", Action: protocol.Verify, Expected: version})
	must(t, e)
	ack, e := route.Claim(ctx, "original", c)
	must(t, e)
	signals := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestB14OriginalProcess$")
	cmd.Env = []string{"SOVRA_B14_PROCESS=test", "SOVRA_B14_DIR=" + r.dir, "SOVRA_B14_SIGNALS=" + signals, "SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "TMPDIR=" + os.TempDir()}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	t.Cleanup(func() {
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	writer, e := r.x.s.WorkspaceWriter(ctx, r.a.TicketID)
	must(t, e)
	control, e := r.x.s.RemoteReady(ctx, "runner", r.generation, r.a.TicketID)
	must(t, e)
	action := store.WithWorkspaceAction(store.WithRemoteAction(ctx, control), &store.WorkspaceAction{Binding: writer})
	e = r.x.s.DispatchLocal(action, ack, func() (string, error) {
		must(t, r.journal.MarkStarted(ctx, c))
		must(t, cmd.Start())
		return "", protocol.ErrUnknown
	})
	if !errors.Is(e, protocol.ErrUnknown) {
		t.Fatal(e)
	}
	b14Await(t, signals, "started")
	b15Sync(t, r)
	out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).SwitchBack(exitManager(t), in, new(b15Session))
	must(t, e)
	if len(out.Context.Calls) != 1 || out.Context.Calls[0].State != "running" || out.Context.Calls[0].Call != c {
		t.Fatal(out.Context.Calls)
	}
	if _, e = os.Stat(filepath.Join(signals, "ended")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("切回使原测试提前退出")
	}
	must(t, os.WriteFile(filepath.Join(signals, "finish"), []byte("go"), 0600))
	if e = cmd.Wait(); e != nil {
		t.Fatal(e, output.String())
	}
	must(t, r.journal.MarkFinished(ctx, protocol.Fact{Call: c, Version: version, DataDigest: protocol.Digest(nil), Verdict: "failed"}))
	for range 3 {
		b15Sync(t, r)
	}
	count(t, r.x.db(t), "tool_calls WHERE operation_id='original-test'", 1)
	count(t, r.x.db(t), "tool_calls WHERE operation_id='original-test' AND state='completed'", 1)
	count(t, r.x.db(t), "session_switches", 1)
	count(t, r.x.db(t), "assignments WHERE state='active'", 1)
	b14Untouched(t, r)
}

func TestB15SwitchRouter(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			x, in := lostRole(t, "router", client)
			out := handoff(t, x, in)
			if out.Assessment == nil {
				t.Fatal(out)
			}
			registeredRunner(t, x.s)
			must(t, x.s.SetControls(t.Context(), domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, 0, nil))
			request := store.SwitchBackChange{OperationID: "router-manual", RoleKey: store.RoleKey{Ref: "router", Epoch: out.Next}, Local: store.RoleSite{Device: "runner", Generation: 2, Slots: 1, Observation: x.in.Observation, Allowed: x.in.Allowed, Quota: "available"}, At: in.At, ClockTrusted: true}
			r, e := (engine.Deployment{Cloud: true, Ledger: x.s}).SwitchBack(exitManager(t), request, new(b15Session))
			must(t, e)
			if r.Assessment == nil || r.Assessment.Ref.AttemptID == out.Assessment.Ref.AttemptID {
				t.Fatal(r)
			}
			if _, e = x.s.FinishEval(t.Context(), store.Proposal{Ref: out.Assessment.Ref, Action: store.Accept}); e == nil {
				t.Fatal("旧云端评估仍生效")
			}
			count(t, x.db(t), "evals WHERE status='running'", 1)
			count(t, x.db(t), "tickets", 0)
			count(t, x.db(t), "session_switches", 1)
		})
	}
}

func TestB15SwitchKeepsOtherRole(t *testing.T) {
	r := b14Work(t, "codex")
	in := b15Target(t, r)
	x := &exitCase{s: r.x.s, p: r.x.p, event: r.x.event}
	x.event.Key.EventID = "other-router"
	x.event.Thread = "43"
	pos, e := x.s.Cursor(t.Context(), x.event.Key.Source, x.event.Key.Repository)
	must(t, e)
	input, e := x.s.Record(t.Context(), x.event, pos+1)
	must(t, e)
	assessment, _, e := x.s.BeginEval(t.Context(), input.ID)
	must(t, e)
	x.in = store.Preparation{Ref: store.WorkRef{TriggerID: input.ID}, Eval: assessment.Ref}
	x.bind(t, "router", "subscription", "other-router-request", "claude")
	o := *x.in.Observation
	o.RunnerID = "cloud"
	d := engine.Deployment{Cloud: true, Ledger: r.x.s}
	other, e := d.Place(t.Context(), x.in, engine.Locations{PreferCloud: true, Cloud: store.RoleSite{Device: "cloud", Slots: 1, Observation: &o, Allowed: x.in.Allowed, Quota: "available"}, At: time.Now()})
	must(t, e)
	if other.Device != "cloud" {
		t.Fatal(other)
	}
	b15Sync(t, r)
	out, e := d.SwitchBack(exitManager(t), in, new(b15Session))
	must(t, e)
	var session, device, attempt string
	must(t, r.x.db(t).QueryRow("SELECT session_ref,device_id,attempt_id FROM role_sessions WHERE role_ref=? AND epoch=?", other.Key.Ref, other.Key.Epoch).Scan(&session, &device, &attempt))
	if session != other.Session || device != other.Device || attempt != assessment.Ref.AttemptID || out.Assignment.Workspace != r.a.Workspace {
		t.Fatal("切换了其他角色或工作区")
	}
	count(t, r.x.db(t), "evals WHERE status='running'", 1)
}

func TestB15SwitchReceiptAndBadProof(t *testing.T) {
	r := b14Work(t, "claude")
	in := b15Target(t, r)
	d := engine.Deployment{Cloud: true, Ledger: r.x.s}
	bad := in
	bad.ClockTrusted = false
	if _, e := d.SwitchBack(exitManager(t), bad, new(b15Session)); e == nil {
		t.Fatal("时钟不可信仍切回")
	}
	if _, e := r.x.s.SwitchBack(exitManager(t), in, func(c store.SwitchBackContext) (store.SwitchBackReady, error) {
		return store.SwitchBackReady{Session: "wrong", ContextRef: protocol.Digest([]byte("wrong")), Mode: "rebuilt"}, nil
	}); e == nil {
		t.Fatal("不匹配的上下文仍切回")
	}
	out, e := d.SwitchBack(exitManager(t), in, new(b15Session))
	must(t, e)
	conflict := in
	conflict.Epoch++
	if _, e = d.SwitchBack(exitManager(t), conflict, new(b15Session)); !errors.Is(e, protocol.ErrConflict) {
		t.Fatal("同号异义未拒绝", e)
	}
	must(t, r.x.s.Close())
	r.x.s = exitOpen(t, r.x.loc)
	d.Ledger = r.x.s
	if again, e := d.SwitchBack(exitManager(t), in, new(b15Session)); e != nil || !again.Reused || again.Assignment.AttemptID != "" || again.RoleKey != out.RoleKey {
		t.Fatal("重启重放切回", again, e)
	}
	count(t, r.x.db(t), "session_switches", 1)
	count(t, r.x.db(t), "assignments WHERE state='active'", 0)
}
