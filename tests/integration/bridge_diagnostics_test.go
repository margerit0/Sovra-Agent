package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"sovra/internal/runner"
)

func TestBridgeDiagnostics(t *testing.T) {
	if os.Getenv("SOVRA_EMPTY_BRIDGE_AWAIT") == "1" {
		bridgeAwait(t, ".", "step-2")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBridgeDiagnostics$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"SOVRA_EMPTY_BRIDGE_AWAIT=1"}
	start := time.Now()
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || time.Since(start) < 8*time.Second || !strings.Contains(string(out), "独立测试进程没有到达 step-2") {
		t.Fatal("未命中原 step-2 超时")
	}
	if !strings.Contains(string(out), "stage=parent-read") || !strings.Contains(string(out), "class=not-exist") {
		t.Fatal("已命中原 step-2 超时（至少 8 秒，退出 1），缺少父读阶段或文件不存在类别")
	}
}

// 每次启动独占一对诊断文件。目录只用于定位当前启动，不进入输出。
// 同目录重连时，旧清理仍持有原记录，不能删掉新记录。
var bridgeSerial atomic.Uint64
var bridgeCurrent sync.Map // directory -> *bridgeTrace

type bridgeTrace struct {
	id                uint64
	dir, client, role string
	ctx               context.Context
	bridge            *runner.Bridge
	mu                sync.Mutex
	first             string
	read              string
	roleProc, mcpProc bridgeProc
}

type bridgeProc struct {
	start, kill, wait string
	pid               int
}

func bridgeLabel(s string) string {
	switch s {
	case "codex", "claude", "worker", "router":
		return s
	}
	return "unknown"
}

func newBridgeTrace(ctx context.Context, launch runner.SessionLaunch) *bridgeTrace {
	return &bridgeTrace{id: bridgeSerial.Add(1), dir: launch.Directory, ctx: ctx,
		client: bridgeLabel(launch.Identity.Client), role: bridgeLabel(launch.Identity.Role)}
}

// 不把 error、Cmd、文件名或协议内容交给格式化器。
func bridgeClass(err error) string {
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, os.ErrNotExist):
		return "not-exist"
	case errors.Is(err, os.ErrPermission):
		return "permission"
	case errors.Is(err, io.EOF):
		return "eof"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, os.ErrProcessDone):
		return "done"
	case errors.Is(err, io.ErrClosedPipe), errors.Is(err, os.ErrClosed):
		return "closed"
	}
	return "other"
}

func bridgeStatus(err error) string {
	var code syscall.Errno
	if errors.As(err, &code) {
		return fmt.Sprintf("class=%s errno=%d", bridgeClass(err), uint64(code))
	}
	return "class=" + bridgeClass(err) + " errno=unknown"
}

func (d *bridgeTrace) file(kind string) string {
	return filepath.Join(d.dir, fmt.Sprintf(".diag-%d-%s", d.id, kind))
}

func (d *bridgeTrace) fail(stage string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.first == "" {
		d.first = "stage=" + stage + " " + bridgeStatus(err) + " ctx=" + bridgeClass(d.ctx.Err())
	}
}

func (d *bridgeTrace) start(cmd *exec.Cmd, kind string, p *bridgeProc) error {
	cmd.Env = append(cmd.Env, "SOVRA_T029_DIAG="+filepath.Base(d.file(kind)))
	err := cmd.Start()
	if err != nil {
		d.fail(kind+"-start", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	p.start = bridgeStatus(err) + " ctx=" + bridgeClass(d.ctx.Err())
	if err == nil {
		p.pid = cmd.Process.Pid
	}
	return err
}

func (d *bridgeTrace) killed(p *bridgeProc, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	p.kill = bridgeStatus(err) + " ctx=" + bridgeClass(d.ctx.Err())
}

func (d *bridgeTrace) waited(p *bridgeProc, state *os.ProcessState, err error) {
	ctx := bridgeClass(d.ctx.Err())
	d.mu.Lock()
	defer d.mu.Unlock()
	p.wait = bridgeStatus(err) + " ctx=" + ctx + " exit=unknown"
	if state != nil {
		p.wait = fmt.Sprintf("%s ctx=%s exit=%d user_us=%d system_us=%d", bridgeStatus(err), ctx, state.ExitCode(), state.UserTime().Microseconds(), state.SystemTime().Microseconds())
	}
}

func bridgeKnown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func (p bridgeProc) summary() string {
	pid := "unknown"
	if p.pid > 0 {
		pid = strconv.Itoa(p.pid)
	}
	return fmt.Sprintf("pid=%s start=[%s] wait=[%s] kill=[%s]", pid, bridgeKnown(p.start), bridgeKnown(p.wait), bridgeKnown(p.kill))
}

func (d *bridgeTrace) summary() string {
	d.mu.Lock()
	first, role, mcp, bridge, read := d.first, d.roleProc, d.mcpProc, d.bridge, d.read
	d.mu.Unlock()
	stats := "unknown"
	if bridge != nil {
		stats = fmt.Sprintf("%+v", bridge.Stats())
	}
	return fmt.Sprintf("bridge=%s goroutines=%d launch=%d client=%s role=%s ctx=%s first=[%s] read=[%s] role-process={%s %s} mcp-process={%s %s}",
		stats, runtime.NumGoroutine(), d.id, d.client, d.role, bridgeClass(d.ctx.Err()), bridgeKnown(first), bridgeKnown(read), role.summary(), bridgeChildSummary(d.file("role")), mcp.summary(), bridgeChildSummary(d.file("mcp")))
}

// 子进程独写，父进程只在失败时读。只接受完整的白名单行，截断和
// 记录缺失均不推断为未启动。首错后不再写，成功记录也有固定上限。
type bridgeRecorder struct {
	file  *os.File
	count int
}

func bridgeEntry() *bridgeRecorder {
	path := os.Getenv("SOVRA_T029_DIAG")
	if !filepath.IsLocal(path) || filepath.Base(path) != path || !strings.HasPrefix(path, ".diag-") {
		return &bridgeRecorder{}
	}
	f, _ := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	r := &bridgeRecorder{file: f}
	r.note("entry", -1, nil)
	return r
}

func (r *bridgeRecorder) note(stage string, step int, err error) {
	if r.file == nil {
		return
	}
	r.count++
	if r.count == 512 {
		stage = "limit"
	}
	_, writeErr := fmt.Fprintf(r.file, "stage=%s step=%d %s\n", stage, step, bridgeStatus(err))
	if err != nil || writeErr != nil || stage == "limit" {
		_ = r.file.Close()
		r.file = nil
	}
}

var bridgeLine = regexp.MustCompile("^stage=(entry|getwd|role-read|role-write|script-path|script-read|script-decode|gate|frame-writing|frame-write|reply-reading|reply-read|reply-decode|marker-write|marker-rename|exit|limit) step=(-1|[0-9]{1,9}) class=(ok|not-exist|permission|eof|cancelled|deadline|done|closed|other) errno=(unknown|[0-9]{1,20})$")

func bridgeChildSummary(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return "entry=unknown diagnostic=" + bridgeClass(err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(b) > 65536 {
		return "entry=unknown diagnostic=incomplete"
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 2 || lines[0] != "stage=entry step=-1 class=ok errno=unknown" {
		return "entry=unknown diagnostic=incomplete"
	}
	last, published := "", "unknown"
	for _, line := range lines[:len(lines)-1] {
		fields := bridgeLine.FindStringSubmatch(line)
		if fields == nil {
			return "entry=yes diagnostic=incomplete"
		}
		last = line
		if fields[1] == "marker-rename" && fields[3] == "ok" {
			published = fields[2]
		}
		if fields[3] != "ok" {
			break
		}
	}
	return fmt.Sprintf("entry=yes published=%s last=[%s] partial=%t", published, last, lines[len(lines)-1] != "")
}

type bridgeRead struct {
	count       int
	first, last string
}

func (r *bridgeRead) observe(b []byte, err error) {
	r.count++
	exists := "unknown"
	if err == nil {
		exists = "yes"
	} else if errors.Is(err, os.ErrNotExist) {
		exists = "no"
	}
	r.last = fmt.Sprintf("%s exists=%s bytes=%d", bridgeStatus(err), exists, len(b))
	if r.count == 1 {
		r.first = r.last
	}
}

func (r bridgeRead) record(t *testing.T, dir, marker string, timeout bool) {
	step := "unknown"
	if i, err := strconv.Atoi(strings.TrimPrefix(marker, "step-")); err == nil && i >= 0 {
		step = strconv.Itoa(i)
	}
	summary := fmt.Sprintf("stage=parent-read step=%s count=%d first=[%s] last=[%s]", step, r.count, r.first, r.last)
	if v, ok := bridgeCurrent.Load(dir); ok {
		d := v.(*bridgeTrace)
		d.mu.Lock()
		d.read = summary
		d.mu.Unlock()
		if timeout {
			t.Log("timeout", d.summary())
		}
	} else if timeout {
		t.Log("launch=unknown", summary)
	}
}

func TestBridgeDiagnosticsStart(t *testing.T) {
	for _, kind := range []string{"role", "mcp"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			d := newBridgeTrace(t.Context(), runner.SessionLaunch{Directory: dir, Identity: runner.SessionIdentity{Client: "codex", Role: "worker"}})
			cmd := exec.Command(filepath.Join(dir, "private-sentinel.exe"))
			cmd.Env = []string{"PRIVATE=private-sentinel"}
			p := &d.roleProc
			if kind == "mcp" {
				p = &d.mcpProc
			}
			err := d.start(cmd, kind, p)
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("未触发缺少可执行文件")
			}
			got := d.summary()
			for _, want := range []string{"client=codex role=worker", "first=[stage=" + kind + "-start class=not-exist errno=", kind + "-process={pid=unknown start=[class=not-exist", "entry=unknown", "wait=[unknown]"} {
				if !strings.Contains(got, want) {
					t.Fatal("启动记录缺项", want)
				}
			}
			if strings.Contains(got, dir) || strings.Contains(got, "private-sentinel") || strings.Contains(got, err.Error()) || strings.Contains(p.start, "errno=unknown") {
				t.Fatal("未脱敏或丢失系统错误码")
			}
		})
	}
}

func TestBridgeDiagnosticsChild(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		exit       int
	}{
		{"no-entry", "entry=unknown", 0},
		{"script", "stage=script-read step=-1 class=not-exist", 99},
		{"pipe", "stage=reply-read step=2 class=eof", 0},
		{"write", "stage=marker-write step=2", 99},
		{"rename", "stage=marker-rename step=2", 99},
		{"no-trace", "entry=unknown", 99},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			d := newBridgeTrace(t.Context(), runner.SessionLaunch{Directory: dir})
			script := filepath.Join(dir, "fixture-steps.json")
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBridgeProcessFixture$")
			cmd.Dir = dir
			cmd.Env = []string{"SOVRA_T029_FIXTURE=mcp", "SOVRA_T029_STEPS_FILE=" + script}
			switch tc.name {
			case "no-entry":
				cmd.Env = []string{}
			case "no-trace":
				must(t, os.Mkdir(d.file("mcp"), 0700))
			case "write", "rename", "pipe":
				if tc.name == "write" {
					must(t, os.Mkdir(filepath.Join(dir, "step-2.tmp"), 0700))
				}
				if tc.name == "rename" {
					must(t, os.Mkdir(filepath.Join(dir, "step-2"), 0700))
				}
				steps := []bridgeStep{{Reply: true}, {}, {Frame: "private-sentinel", Reply: tc.name == "pipe"}, {Exit: 98}}
				b, err := json.Marshal(steps)
				must(t, err)
				must(t, os.WriteFile(script, b, 0600))
				cmd.Stdin = strings.NewReader("{\"result\":{\"structuredContent\":{\"call_id\":\"marker-sentinel\"}}}\n")
			}
			must(t, d.start(cmd, "mcp", &d.mcpProc))
			err := cmd.Wait()
			d.waited(&d.mcpProc, cmd.ProcessState, err)
			got := d.summary()
			child := bridgeChildSummary(d.file("mcp"))
			if cmd.ProcessState.ExitCode() != tc.exit || !strings.Contains(got, "exit="+strconv.Itoa(tc.exit)+" ") || !strings.Contains(child, tc.want) {
				t.Fatal("子进程原退出或阶段不符", tc.name, cmd.ProcessState.ExitCode(), child)
			}
			if strings.Contains(tc.want, "step=2") && (!strings.Contains(child, "published=1 ") || strings.Contains(child, "class=ok")) {
				t.Fatal("握手标记误作 step-2")
			}
			if strings.Contains(got, dir) || strings.Contains(got, "sentinel") || strings.Contains(got, "structuredContent") {
				t.Fatal("子进程诊断回显原文")
			}
		})
	}
}

func TestBridgeDiagnosticsCleanup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	launch := runner.SessionLaunch{Directory: t.TempDir(), Identity: runner.SessionIdentity{Client: "private-sentinel", Role: "private-sentinel"}}
	a, b := newBridgeTrace(ctx, launch), newBridgeTrace(ctx, launch)
	a.roleProc.pid, b.roleProc.pid = 123, 123
	a.fail("script-write", &os.PathError{Path: "private-sentinel", Err: os.ErrPermission})
	b.fail("role-stdin", io.EOF)
	cancel()
	var wg sync.WaitGroup
	wg.Go(func() { a.killed(&a.roleProc, os.ErrProcessDone) })
	wg.Go(func() { a.waited(&a.roleProc, nil, context.Canceled) })
	wg.Go(func() { a.fail("later", io.EOF); _ = a.summary() })
	wg.Wait()
	got := a.summary()
	if a.id == b.id || a.file("role") == b.file("role") || !strings.Contains(got, "first=[stage=script-write class=permission errno=unknown ctx=ok]") || !strings.Contains(got, "kill=[class=done") || !strings.Contains(got, "wait=[class=cancelled") || strings.Contains(got, "private-sentinel") || !strings.Contains(b.summary(), "first=[stage=role-stdin class=eof") {
		t.Fatal("并发清理覆盖首错或串用启动")
	}
	var reads bridgeRead
	reads.observe(nil, os.ErrNotExist)
	reads.observe([]byte("private-sentinel"), nil)
	if reads.count != 2 || !strings.Contains(reads.first, "exists=no") || !strings.Contains(reads.last, "exists=yes bytes=16") || strings.Contains(reads.last, "sentinel") {
		t.Fatal("读取摘要有误")
	}
}
