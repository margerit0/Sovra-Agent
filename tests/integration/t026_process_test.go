package integration_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
	"sovra/tests/processfixture"
)

func TestMain(m *testing.M) {
	processfixture.Main()
	b16FinalReceiverMain()
	t026CrashMain()
	t026RegisterFaults()
	os.Exit(m.Run())
}

func t026Trees(t *testing.T) *runner.ProcessTrees {
	t.Helper()
	root, err := os.MkdirTemp("", "sovra-t026-case-")
	must(t, err)
	h, err := runner.NewProcessTrees(filepath.Join(root, "trees"))
	must(t, err)
	t.Logf("本例独占进程证据根: %s", root)
	t.Cleanup(func() {
		if err := h.Close(); err != nil {
			t.Errorf("原边界尚未退出，保留本例现场 %s: %v", root, err)
		}
	})
	return h
}

func t026Process(t *testing.T, h *runner.ProcessTrees, target store.TreeTarget, mode string, extra ...string) *runner.Process {
	t.Helper()
	executable, err := os.Executable()
	must(t, err)
	command := runner.ProcessCommand{Executable: executable, Safe: true,
		Env: append([]string{"SOVRA_T026_PROCESS_MODE=" + mode, "PATH=", "SystemRoot=" + os.Getenv("SystemRoot")}, extra...)}
	if mode == "parent-exit" && runtime.GOOS == "windows" {
		command.Env[0] = "SOVRA_T026_PROCESS_MODE=parent"
		command.Descendants = []runner.ProcessCommand{{Executable: executable, Safe: true, Env: []string{"SOVRA_T026_PROCESS_MODE=orphan", "PATH=", "SystemRoot=" + os.Getenv("SystemRoot")}}}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p, err := h.Start(ctx, target, command)
	must(t, err)
	ready := "ready"
	if mode == "parent-exit" {
		ready = "ready-parent"
	}
	_, err = p.Event(ctx, ready)
	if err != nil {
		// 等原 Wait 取退出码，EOF 本身仍不作退出证明。
		limit := time.Now().Add(time.Second)
		for !p.Stats().Waited && time.Now().Before(limit) {
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("固定进程未到 ready: %v 原记录: %+v", err, p.Stats())
	}
	return p
}

func t026Empty(t *testing.T, h *runner.ProcessTrees, target store.TreeTarget) runner.TreeProof {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p, err := h.WaitEmpty(ctx, target)
	must(t, err)
	return p
}

func t026Stop(t *testing.T, j *controlJourney, entry string) {
	t.Helper()
	if entry == "ctl" {
		runTicket(t, j.api, "owner", "stop 1", true, false)
	} else {
		r, err := (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), j.message(t, "永久停止这张工单"))
		must(t, err)
		if r.Decision.State != "stopped" {
			t.Fatal(r.Decision)
		}
	}
}

func TestF03T026ProcessExit(t *testing.T) {
	for _, entry := range []string{"ctl", "conversation"} {
		t.Run(entry, func(t *testing.T) {
			j := newControlJourney(t)
			h := t026Trees(t)
			var targets []store.TreeTarget
			var processes []*runner.Process
			for _, mode := range []string{"graceful", "stubborn"} {
				call, err := j.x.s.QueueCheck(t.Context(), j.worker.Assignment(), protocol.Operation{ID: mode, Action: protocol.Verify, Expected: "base"}, "full")
				must(t, err)
				target := store.TreeTarget{Ticket: call.Assignment.TicketID, Attempt: call.Assignment.AttemptID, Runner: call.Assignment.Placement.RunnerID, Call: call.CallID}
				must(t, j.x.s.ClaimCheck(t.Context(), call, func(string) bool {
					processes = append(processes, t026Process(t, h, target, mode))
					return true
				}))
				targets = append(targets, target)
			}
			controlTarget := store.TreeTarget{Ticket: 2, Attempt: "control", Call: "unrelated"}
			t026Process(t, h, controlTarget, "graceful")
			t026Stop(t, j, entry)
			clockEvidence, err := processfixture.NewProcessClock()
			must(t, err)
			clock := clockEvidence.Now
			r := runner.Terminator{Ledger: j.x.s, Trees: h, Grace: 3 * time.Second, Clock: clock}
			must(t, r.Sweep(t.Context(), 1))
			t026Empty(t, h, targets[0])
			calls, err := j.x.s.Terminations(t.Context(), 1)
			must(t, err)
			if len(calls) != 2 {
				t.Fatal("停止清单须含两项已启动的原测试", calls)
			}
			deadline := int64(0)
			for _, call := range calls {
				if call.Call == targets[1].Call {
					deadline = call.DeadlineNS
				}
			}
			if deadline == 0 || processes[0].Stats().Normal != 1 || processes[1].Stats().Normal != 1 {
				t.Fatal("正常通知未独立确认", calls, processes[0].Stats(), processes[1].Stats())
			}
			must(t, r.Sweep(t.Context(), 1))
			if processes[1].Stats().Force != 0 || h.Inspect(controlTarget).Live < 1 {
				t.Fatal("宽限内强停或影响无关进程")
			}
			r.Clock = func() (time.Time, bool) { now, _ := clock(); return now, false }
			must(t, r.Sweep(t.Context(), 1))
			if processes[1].Stats().Force != 0 {
				t.Fatal("不可信时钟仍强停")
			}
			r.Clock = clock
			now, trusted := clock()
			if !trusted {
				t.Fatal("本例单调计数校验失败", clockEvidence.Samples())
			}
			remaining := time.Duration(deadline - now.UnixNano())
			if remaining > 0 {
				time.Sleep(remaining)
			}
			until := time.Now().Add(5 * time.Second)
			for processes[1].Stats().Force == 0 {
				must(t, r.Sweep(t.Context(), 1))
				_, trusted = clock()
				if !trusted || time.Now().After(until) {
					actual, _ := j.x.s.Terminations(t.Context(), 1)
					t.Fatalf("原到期判据未通过：trusted=%v calls=%+v stats=%+v", trusted, actual, processes[1].Stats())
				}
				if processes[1].Stats().Force == 0 {
					time.Sleep(10 * time.Millisecond)
				}
			}
			proof := t026Empty(t, h, targets[1])
			must(t, r.Sweep(t.Context(), 1))
			stats := processes[1].Stats()
			t.Logf("原生/Go 单调期限与墙钟诊断: %+v", clockEvidence.Samples())
			wantExit := -1
			if runtime.GOOS == "windows" {
				wantExit = 124
			}
			if !trusted || proof.Verdict != "terminated" || !stats.Waited || stats.ExitCode != wantExit || stats.Force != 1 || h.Inspect(controlTarget).Live < 1 {
				t.Fatal(proof, stats, trusted)
			}
			var receivedMono, forcedMono int64
			for _, event := range stats.Events {
				if event.Kind == "normal-received" {
					receivedMono = event.ObservedMonoNS
				}
				if event.Kind == "force-sent" {
					forcedMono = event.MonoNS
				}
			}
			if receivedMono <= 0 || forcedMono-receivedMono < int64(3*time.Second) {
				t.Fatal("实际进程观察未证明 ACK 后三秒宽限", stats)
			}
			if runtime.GOOS == "linux" {
				found := false
				for _, event := range stats.Events {
					if event.Kind == "exit" && strings.Contains(event.Detail, "signaled=true signal=9") {
						found = true
					}
				}
				if !found {
					t.Fatal("Linux 原 waitpid 缺少 SIGKILL 状态", stats)
				}
			}
			if !h.Request(h.Inspect(controlTarget), false) {
				t.Fatal("无关进程清理未收到正常退出")
			}
			t026Empty(t, h, controlTarget)
			raw, _ := json.Marshal(processes[0].Stats())
			t.Logf("正常原 Wait 与通知: %s", raw)
			raw, _ = json.Marshal(stats)
			t.Logf("强停原 Wait 与通知: %s", raw)
			j.check(t, 0)
		})
	}
}

func TestF03T026ExitSafety(t *testing.T) {
	t.Run("nonzero-exit", func(t *testing.T) {
		h := t026Trees(t)
		target := store.TreeTarget{Ticket: 1, Attempt: "attempt", Call: "failed-check"}
		p := t026Process(t, h, target, "nonzero")
		if !h.Request(h.Inspect(target), false) {
			t.Fatal("原失败测试未收到正常退出请求")
		}
		proof := t026Empty(t, h, target)
		stats := p.Stats()
		if !stats.Waited || stats.WaitError != "" || stats.ExitCode != 91 || stats.Force != 0 || proof.Verdict != "failed" || proof.ResultRef == "" {
			t.Fatal("已取证的非零退出被冒充成功或观察失败", proof, stats)
		}
		t.Logf("原非零退出证据: %+v %+v", proof, stats)
	})
	t.Run("parent-exit", func(t *testing.T) {
		h := t026Trees(t)
		target := store.TreeTarget{Ticket: 1, Attempt: "attempt", Call: "tree"}
		p := t026Process(t, h, target, "parent-exit")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		kind := "descendant"
		if runtime.GOOS == "windows" {
			kind = "ready"
		}
		_, err := p.Event(ctx, kind)
		must(t, err)
		initial := h.Inspect(target)
		if initial.Live < 2 || !initial.Complete || !initial.NoMigration || !initial.NoBreakaway || !p.Stats().Isolated {
			t.Fatal(initial, p.Stats())
		}
		if !h.Request(initial, false) {
			t.Fatal("原父进程未确认通知")
		}
		parentKind := "parent-exit"
		if runtime.GOOS == "windows" {
			parentKind = "native-parent-exit"
		}
		exit, err := p.Event(ctx, parentKind)
		must(t, err)
		if exit.ExitCode != 0 || exit.PID < 2 || !strings.Contains(exit.Detail, "exit=0") || runtime.GOOS == "windows" && exit.PID != p.Stats().PID {
			t.Fatal("业务父进程缺少原生 Wait 退出 0", exit)
		}
		t.Logf("原业务父 Wait: %+v", exit)
		proof := h.Inspect(target)
		for proof.Live <= 0 || proof.Live >= initial.Live {
			if ctx.Err() != nil {
				t.Fatal("正常通知未导致原父实际退出", initial, proof, p.Stats())
			}
			time.Sleep(10 * time.Millisecond)
			proof = h.Inspect(target)
		}
		if proof.Live < 1 || proof.ResultRef != "" {
			t.Fatal("父退出被冒充整个边界退出", proof)
		}
		if err := h.Close(); err == nil || h.Inspect(target).Live < 1 {
			t.Fatal("关闭观察隐式终止")
		}
		time.Sleep(3 * time.Second)
		if !h.Request(h.Inspect(target), true) {
			t.Fatal("独占后代边界未接受终止")
		}
		proof = t026Empty(t, h, target)
		stats := p.Stats()
		if runtime.GOOS == "windows" && (stats.ExitCode != 0 || len(stats.ChildExitCodes) != 1 || stats.ChildExitCodes[0] != 124) {
			t.Fatal("原父子 Wait 退出码不符", stats)
		}
		t.Logf("原父子边界: %+v 原 Wait: %+v", proof, p.Stats())
	})
	t.Run("stale-target-and-proof", func(t *testing.T) {
		h := t026Trees(t)
		target := store.TreeTarget{Ticket: 1, Attempt: "original", Call: "original"}
		p := t026Process(t, h, target, "graceful")
		proof := h.Inspect(target)
		stale := proof
		stale.Generation = "reused-pid"
		if h.Request(stale, true) {
			t.Fatal("旧边界可发信号")
		}
		stale = proof
		stale.Target.Attempt = "another"
		if h.Request(stale, false) || p.Stats().Normal != 0 || p.Stats().Force != 0 {
			t.Fatal("跨尝试可发信号", p.Stats())
		}
		if !h.Request(proof, false) {
			t.Fatal("清理未获正常确认")
		}
		t026Empty(t, h, target)
	})
	// 共享、高风险、离线、成员不完整、时钟不可信和信号未知的事务反例
	// 继续由既有 TestTerminateSafety/ClockAndLoss 检查，实际进程不充当危险目标。
	t.Run("risk-changed", func(t *testing.T) {
		h := t026Trees(t)
		target := store.TreeTarget{Ticket: 1, Attempt: "original", Call: "risk"}
		p := t026Process(t, h, target, "graceful")
		old := h.Inspect(target)
		must(t, h.ReviewRisk(target, false))
		if h.Request(old, false) || h.Request(h.Inspect(target), true) || p.Stats().Normal != 0 || p.Stats().Force != 0 {
			t.Fatal("风险变化后仍发信号", p.Stats())
		}
		must(t, h.ReviewRisk(target, true))
		if !h.Request(h.Inspect(target), false) {
			t.Fatal("明确恢复本例安全分类后未收到协作退出")
		}
		t026Empty(t, h, target)
	})
}
