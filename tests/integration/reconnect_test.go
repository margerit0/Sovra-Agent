package integration_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestB14ReconnectNeedsSync(t *testing.T) {
	r := b14Work(t, "codex")
	ctx := t.Context()
	base, e := r.b.Baseline(ctx)
	must(t, e)
	device, e := runner.NewRemoteTool(r.x.s, r.b, "runner", r.generation)
	must(t, e)
	route, e := engine.NewToolRoute(ctx, r.x.s, r.a, device)
	must(t, e)
	_, e = route.Tool(ctx, "unsynced", protocol.Read, strings.Split(base, ".")[2], "")
	if !errors.Is(e, protocol.ErrUnknown) {
		t.Fatalf("新连接未同步控制与指令就启动了原工具：%v", e)
	}
}

func TestB14ReconnectCompletedFact(t *testing.T) {
	r := b14Work(t, "claude")
	ctx := t.Context()
	base, e := r.b.Baseline(ctx)
	must(t, e)
	result, e := b14Route(t, r).Tool(ctx, "original-test", protocol.Verify, strings.Split(base, ".")[2], "")
	must(t, e)
	for range 3 {
		if e = r.x.s.ReconcileCall(ctx, r.a.TicketID, result.Call.CallID, result.Fact()); e != nil {
			t.Fatalf("迟到的原终态应能重复核对而不重跑：%v", e)
		}
	}
}

func b14Await(t *testing.T, dir, name string) {
	t.Helper()
	begin := time.Now()
	for time.Since(begin) < 10*time.Second {
		if _, e := os.Stat(filepath.Join(dir, name)); e == nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("原设备进程未到达 %s", name)
}

// 本测试进程只读写传入的合成工作区和临时信号目录，无账号或客户端。
func TestB14OriginalProcess(t *testing.T) {
	mode := os.Getenv("SOVRA_B14_PROCESS")
	if mode == "" {
		return
	}
	if mode == "journal-crash" {
		data, e := os.ReadFile(os.Getenv("SOVRA_B14_CALL"))
		must(t, e)
		var c protocol.Call
		must(t, json.Unmarshal(data, &c))
		j, e := runner.OpenLocalJournal(os.Getenv("SOVRA_B14_JOURNAL"), "runner")
		must(t, e)
		must(t, j.MarkStarted(t.Context(), c))
		os.Exit(81)
	}
	dir, signals := os.Getenv("SOVRA_B14_DIR"), os.Getenv("SOVRA_B14_SIGNALS")
	file := filepath.Join(dir, "labels.json")
	data, e := os.ReadFile(file)
	must(t, e)
	if mode == "write" {
		f, e := os.OpenFile(file, os.O_WRONLY|os.O_TRUNC, 0600)
		must(t, e)
		_, e = f.Write([]byte(`{"login":"`))
		must(t, e)
		must(t, f.Sync())
		must(t, f.Close())
	} else if mode == "test" {
		var fields map[string]string
		must(t, json.Unmarshal(data, &fields))
		if fields["login"] != "Sing in" {
			t.Fatal("未复现原验证失败")
		}
		must(t, os.WriteFile(filepath.Join(signals, "checked"), []byte("failed"), 0600))
	} else {
		t.Fatal(mode)
	}
	must(t, os.WriteFile(filepath.Join(signals, "started"), []byte("one"), 0600))
	b14Await(t, signals, "finish")
	if mode == "write" {
		must(t, os.WriteFile(file, []byte(strings.Replace(string(data), "Sing in", "Sign in", 1)), 0600))
	}
	must(t, os.WriteFile(filepath.Join(signals, "ended"), []byte("one"), 0600))
}

func b14Follow(t *testing.T, r *b14Workspace) {
	t.Helper()
	event := r.x.event
	event.Key.EventID = "new-goal"
	event.Kind = domain.Comment
	event.Body = "只验证登录，不重跑旧全量"
	input, e := r.x.s.Record(t.Context(), event, 2)
	must(t, e)
	o, e := (engine.Evaluator{Ledger: r.x.s, Router: allow}).Eval(t.Context(), input.ID)
	must(t, e)
	if o.State != "follow_up" || o.TicketID != r.a.TicketID {
		t.Fatal(o)
	}
}

func TestB14ReconnectOriginal(t *testing.T) {
	for _, mode := range []string{"write", "test"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := b14Work(t, "codex")
			route := b14Route(t, r)
			baseline, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(baseline, ".")[2]
			op := protocol.Operation{ID: "original-" + mode, Action: protocol.Verify, Expected: version}
			if mode == "write" {
				op.Action, op.Parameter = protocol.Edit, protocol.Digest([]byte("Sign in"))
			}
			c, e := route.Plan(ctx, op)
			must(t, e)
			ack, e := route.Claim(ctx, "original", c)
			must(t, e)
			signals := t.TempDir()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestB14OriginalProcess$")
			cmd.Env = []string{"SOVRA_B14_PROCESS=" + mode, "SOVRA_B14_DIR=" + r.dir, "SOVRA_B14_SIGNALS=" + signals, "SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "TMPDIR=" + os.TempDir()}
			var output bytes.Buffer
			cmd.Stdout = &output
			cmd.Stderr = &output
			t.Cleanup(func() {
				if cmd.Process != nil && cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			binding, e := r.x.s.WorkspaceWriter(ctx, r.a.TicketID)
			must(t, e)
			control, e := r.x.s.RemoteReady(ctx, "runner", r.generation, r.a.TicketID)
			must(t, e)
			actionCtx := store.WithWorkspaceAction(store.WithRemoteAction(ctx, control), &store.WorkspaceAction{Binding: binding})
			e = r.x.s.DispatchLocal(actionCtx, ack, func() (string, error) {
				must(t, r.journal.MarkStarted(ctx, c))
				must(t, cmd.Start())
				return "", protocol.ErrUnknown
			})
			if !errors.Is(e, protocol.ErrUnknown) {
				t.Fatal(e)
			}
			b14Await(t, signals, "started")
			fact := protocol.Fact{Call: c, Version: version, DataDigest: protocol.Digest(nil), Verdict: "failed"}
			finish := func() {
				must(t, os.WriteFile(filepath.Join(signals, "finish"), []byte("go"), 0600))
				if e = cmd.Wait(); e != nil {
					t.Fatalf("原命令：%v %s", e, output.String())
				}
				b14Await(t, signals, "ended")
				if mode == "write" {
					base, e := r.b.Baseline(ctx)
					must(t, e)
					fact.Version, fact.Verdict = strings.Split(base, ".")[2], ""
				}
				must(t, r.journal.MarkFinished(ctx, fact))
			}
			if mode == "test" {
				b14Await(t, signals, "checked")
				finish()
			}
			r.x.s.CloseControl(r.connection)
			b14Follow(t, r)
			d := engine.Deployment{Cloud: true, Ledger: r.x.s}
			for i := range 3 {
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
				out, e := d.Reconnect(ctx, r.connection, r.a.TicketID, r.journal)
				must(t, e)
				if out.Control.InstructionText != "只验证登录，不重跑旧全量" {
					t.Fatal("未先同步改令", out.Control)
				}
				want := "ready"
				if mode == "write" {
					want = "held"
				}
				if out.State != want {
					t.Fatal(i, out.State, out.Facts)
				}
				device, e := runner.NewRemoteTool(r.x.s, r.b, "runner", r.generation, r.journal)
				must(t, e)
				current, e := engine.NewToolRoute(ctx, r.x.s, r.a, device)
				must(t, e)
				if _, e = current.Tool(ctx, "conflict", protocol.Edit, version, "Sign in"); e == nil {
					t.Fatal("放行冲突写入")
				}
				cp, e := r.x.s.WorkerCheckpoint(ctx, r.a.TicketID)
				must(t, e)
				if cp.Cursor != 0 {
					t.Fatal("旧事实推进新输入")
				}
			}
			if mode == "write" {
				finish()
				for range 3 {
					r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
					out, e := d.Reconnect(ctx, r.connection, r.a.TicketID, r.journal)
					must(t, e)
					if out.State != "ready" {
						t.Fatal(out)
					}
				}
			}
			count(t, r.x.db(t), "tool_calls WHERE operation_id='original-"+mode+"' AND state='completed'", 1)
			count(t, r.x.db(t), "assignments WHERE state='active' AND runner_id='runner'", 0)
			b14Untouched(t, r)
		})
	}
}

func TestB14ReconnectMissingAndConflict(t *testing.T) {
	for _, mode := range []string{"missing", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := b14Work(t, "claude")
			route := b14Route(t, r)
			base, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(base, ".")[2]
			c, e := route.Plan(ctx, protocol.Operation{ID: "original", Action: protocol.Read, Expected: version})
			must(t, e)
			_, e = route.Claim(ctx, "one", c)
			must(t, e)
			if mode == "missing" {
				entries, e := os.ReadDir(r.journalDir)
				must(t, e)
				for _, item := range entries {
					if strings.HasPrefix(item.Name(), "receipt-") {
						must(t, os.Remove(filepath.Join(r.journalDir, item.Name())))
					}
				}
				for range 3 {
					r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
					out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(ctx, r.connection, r.a.TicketID, r.journal)
					must(t, e)
					if out.State != "held" {
						t.Fatal("丢记录被当作未执行", out)
					}
				}
				device, e := runner.NewRemoteTool(r.x.s, r.b, "runner", r.generation, r.journal)
				must(t, e)
				current, e := engine.NewToolRoute(ctx, r.x.s, r.a, device)
				must(t, e)
				if _, e = current.Tool(ctx, "original", protocol.Read, version, ""); !errors.Is(e, protocol.ErrUnknown) {
					t.Fatal(e)
				}
			} else {
				changed := c
				changed.Operation.Expected = protocol.Digest([]byte("other"))
				if e = r.journal.Record(ctx, changed); !errors.Is(e, protocol.ErrConflict) {
					t.Fatal("同键异文未隔离", e)
				}
				p, e := r.x.s.CaptureRemote(ctx, r.connection, r.a.TicketID)
				must(t, e)
				must(t, r.journal.SyncControl(ctx, p))
				must(t, r.x.s.MarkRemoteSynced(ctx, p))
				local, e := r.journal.Lookup(ctx, c)
				must(t, e)
				local.Call = changed
				if e = r.x.s.ReconcileRemote(ctx, p, local); !errors.Is(e, protocol.ErrConflict) {
					t.Fatal(e)
				}
				count(t, r.x.db(t), "operation_conflicts", 1)
			}
			b14Untouched(t, r)
			count(t, r.x.db(t), "tool_calls WHERE state='completed'", 0)
		})
	}
}

func TestB14ReconnectControls(t *testing.T) {
	for _, mode := range []string{"cancel", "pause", "stop"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := b14Work(t, "codex")
			route := b14Route(t, r)
			base, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(base, ".")[2]
			c, e := route.Plan(ctx, protocol.Operation{ID: "pending", Action: protocol.Verify, Expected: version})
			must(t, e)
			r.x.s.CloseControl(r.connection)
			request := stopRequest(r.a.TicketID)
			request.EventID = "offline-" + mode
			request.Action = mode
			if mode == "cancel" {
				request.CallID = c.CallID
			}
			must(t, r.x.s.SetControls(ctx, request.Actor, 0, nil))
			switch mode {
			case "cancel":
				must(t, r.x.s.CancelControl(ctx, request, nil))
			case "pause":
				_, e = engine.Pause(ctx, r.x.s, request, base, nil)
				must(t, e)
			case "stop":
				_, e = engine.Stop(ctx, r.x.s, request)
				must(t, e)
			}
			for i := range 3 {
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
				out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(ctx, r.connection, r.a.TicketID, r.journal)
				must(t, e)
				if mode == "pause" && out.Control.Pause == "" || mode == "stop" && out.Control.Mandate == "valid" {
					t.Fatal(i, out.Control)
				}
				device, e := runner.NewRemoteTool(r.x.s, r.b, "runner", r.generation, r.journal)
				must(t, e)
				current, e := engine.NewToolRoute(ctx, r.x.s, r.a, device)
				must(t, e)
				if _, e = current.Tool(ctx, "pending", protocol.Verify, version, ""); e == nil {
					t.Fatal("离线控制复活请求")
				}
			}
			count(t, r.x.db(t), "tool_calls WHERE state='completed'", 0)
			b14Untouched(t, r)
		})
	}
}

func TestB14ReconnectSnapshotChanges(t *testing.T) {
	for _, mode := range []string{"instruction", "pause", "generation"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := b14Work(t, "claude")
			_ = b14Route(t, r)
			p, e := r.x.s.CaptureRemote(ctx, r.connection, r.a.TicketID)
			must(t, e)
			must(t, r.journal.SyncControl(ctx, p))
			switch mode {
			case "instruction":
				b14Follow(t, r)
			case "pause":
				request := stopRequest(r.a.TicketID)
				request.Action = "pause"
				must(t, r.x.s.SetControls(ctx, request.Actor, 0, nil))
				_, e = engine.Pause(ctx, r.x.s, request, "", nil)
				must(t, e)
			case "generation":
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
			}
			if e = r.x.s.MarkRemoteSynced(ctx, p); e == nil {
				t.Fatal("旧快照放行")
			}
			count(t, r.x.db(t), "tool_calls", 0)
		})
	}
}

func TestB14JournalProcessRestart(t *testing.T) {
	ctx := t.Context()
	r := b14Work(t, "codex")
	route := b14Route(t, r)
	base, e := r.b.Baseline(ctx)
	must(t, e)
	version := strings.Split(base, ".")[2]
	c, e := route.Plan(ctx, protocol.Operation{ID: "crash", Action: protocol.Read, Expected: version})
	must(t, e)
	_, e = route.Claim(ctx, "original", c)
	must(t, e)
	must(t, r.journal.Close())
	callfile := filepath.Join(t.TempDir(), "call.json")
	data, e := json.Marshal(c)
	must(t, e)
	must(t, os.WriteFile(callfile, data, 0600))
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestB14OriginalProcess$")
	cmd.Env = []string{"SOVRA_B14_PROCESS=journal-crash", "SOVRA_B14_CALL=" + callfile, "SOVRA_B14_JOURNAL=" + r.journalDir, "SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "TMPDIR=" + os.TempDir()}
	output, e := cmd.CombinedOutput()
	if e == nil || cmd.ProcessState.ExitCode() != 81 {
		t.Fatalf("未到原断点 %v %s", e, output)
	}
	r.journal, e = runner.OpenLocalJournal(r.journalDir, "runner")
	must(t, e)
	local, e := r.journal.Lookup(ctx, c)
	must(t, e)
	if local.State != "unknown" {
		t.Fatal("原进程已消失仍断言在运行", local)
	}
	for range 3 {
		r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
		out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(ctx, r.connection, r.a.TicketID, r.journal)
		must(t, e)
		if out.State != "held" {
			t.Fatal(out)
		}
	}
	b14Untouched(t, r)
}
