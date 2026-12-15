package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 来源与两种进程只在测试 Go 宿主中注入，配置文件没有选择替身的入口。
type b09Source struct {
	mu     sync.Mutex
	inputs []local.Input
}

func (s *b09Source) next(context.Context) (local.Input, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.inputs) == 0 {
		return local.Input{}, io.EOF
	}
	i := s.inputs[0]
	s.inputs = s.inputs[1:]
	return i, nil
}
func (s *b09Source) push(i local.Input) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inputs = append(s.inputs, i)
}

type b09Inbox struct {
	mu                             sync.Mutex
	ledger                         *store.Store
	messages                       []engine.Message
	hidden, lose, absentPermission bool
	before                         func(context.Context, string) error
}

func (c *b09Inbox) Lookup(ctx context.Context, a engine.Address) (engine.Observation, error) {
	c.mu.Lock()
	second := len(c.messages) > 0 && c.messages[0].Address != a
	before := c.before
	c.mu.Unlock()
	if second && before != nil {
		if err := before(ctx, "channel-query"); err != nil {
			return engine.Observation{}, err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hidden {
		return engine.Observation{Address: a, Status: "not_visible", Allowed: true}, nil
	}
	for _, m := range c.messages {
		if m.Address == a {
			return engine.Observation{Address: a, Status: "received", ReceiptID: "received-" + a.Key}, nil
		}
	}
	return engine.Observation{Address: a, Status: "absent", Allowed: !c.absentPermission}, nil
}
func (c *b09Inbox) ReceiveInline(ctx context.Context, m engine.Message) (engine.Observation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !engine.TakeSubmission(ctx, c.ledger, m.Address) {
		return engine.Observation{}, protocol.ErrDenied
	}
	m.Patch = bytes.Clone(m.Patch)
	c.messages = append(c.messages, m) // 独立收件端不去重。
	if c.lose && m.Kind == "delivery" {
		return engine.Observation{}, context.DeadlineExceeded
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: "received-" + m.Address.Key}, nil
}
func (c *b09Inbox) received() []engine.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]engine.Message(nil), c.messages...)
}

type b09Capture struct {
	directory   string
	preparation string
	exit        *runner.ModelExit
	target      provider.UsageTarget
	tools       int
}
type b09Suite struct {
	config      local.Config
	host        local.Host
	app         *local.App
	source      *b09Source
	inbox       *b09Inbox
	client      control.Client
	clone, mode string
	before      func(context.Context, string) error
	mu          sync.Mutex
	captures    map[string]b09Capture
	launches    atomic.Int32
}

func b09New(t *testing.T, router, worker, mode string) *b09Suite {
	t.Helper()
	x := &b09Suite{source: &b09Source{}, inbox: &b09Inbox{}, mode: mode, captures: map[string]b09Capture{}}
	dir := sampleRepo(t)
	x.clone = filepath.Join(t.TempDir(), "独立 副本")
	sampleGit(t, t.TempDir(), "clone", "-q", "--no-hardlinks", "--", dir, x.clone)
	root, err := runner.AllowSessionRoot(filepath.Join(t.TempDir(), "中文 角色目录"))
	must(t, err)
	server, person := ctlCert(t), ctlCert(t)
	bindings, err := control.NewBindings(map[control.Pin]domain.Principal{sha256.Sum256(person.Certificate.Leaf.Raw): {ID: "owner", Kind: domain.Human, Verified: true}})
	must(t, err)
	name := "b09-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if runtime.GOOS != "windows" {
		controlDir, err := os.MkdirTemp("", "b09-ctl-")
		must(t, err)
		t.Cleanup(func() { _ = os.Remove(controlDir) })
		name = filepath.Join(controlDir, "ctl")
	}
	x.client = control.Client{Name: name, Credentials: person, Engine: server.Certificate.Leaf}
	x.config = local.Config{Version: 1, LedgerRef: "ledger", SourceRef: "source", ProjectRef: "project", ControlRef: "control", Repository: "owner/demo", Scope: "labels.json", Slots: 1,
		Router: local.RoleConfig{Client: router, ConfigRef: "router-profile"}, Worker: local.RoleConfig{Client: worker, ConfigRef: "worker-profile"}}
	x.host = local.Host{LedgerRef: "ledger", SourceRef: "source", ProjectRef: "project", ControlRef: "control", Location: store.Location{Dir: filepath.Join(t.TempDir(), "受控 账本")},
		Project: engine.Project{Directory: dir, Repository: "owner/demo", Scope: "labels.json", Check: runner.Check{Key: "login", Want: "Sign in"}}, Policy: policy(),
		Maintainer: domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, RunnerID: "local-1", SessionRoot: root, Next: x.source.next, Channel: x.inbox, Isolated: true,
		Control: local.ControlSpec{Name: name, Credentials: server, Bindings: bindings, View: func(p domain.Principal, id int64) (bool, bool) {
			return p.Human() && (p.ID == "owner" || p.ID == "user:17") && id == 1, p.ID == "owner"
		}}}
	x.inbox.before = x.barrier
	for _, item := range []struct{ client, name string }{{router, "router"}, {worker, "worker"}} {
		choice, obs := roleChoice(item.client, item.name)
		spec := local.RoleSpec{Ref: item.name + "-profile", Choice: choice, Allowed: append([]provider.Route(nil), obs.PossibleRoutes...), Quota: "available", Handle: x.handle}
		spec.Observe = func(context.Context) (provider.Observation, error) {
			o := *obs
			o.ObservedAt = time.Now()
			return o, nil
		}
		if item.client == "claude" {
			spec.SessionID = claudeItSession
			if item.name == "worker" {
				spec.SessionID = "33333333-3333-4333-8333-333333333333"
			}
		}
		if item.name == "router" {
			x.host.Router = spec
		} else {
			x.host.Worker = spec
		}
	}
	base := sampleGit(t, dir, "rev-parse", "HEAD")
	x.host.Launch = func(ctx context.Context, launch runner.SessionLaunch) (runner.SessionProcess, error) {
		steps := bridgeInit()
		if launch.Identity.Role == "worker" {
			steps = b09Steps(base, x.value())
		}
		return bridgeLauncher(t, steps, false, &x.launches)(ctx, launch)
	}
	return x
}
func (x *b09Suite) open(t *testing.T) {
	t.Helper()
	a, err := local.Open(t.Context(), x.config, x.host)
	must(t, err)
	x.app, x.inbox.ledger = a, a.Ledger()
	t.Cleanup(func() { must(t, a.Close()) })
}
func (x *b09Suite) value() string {
	if x.mode == "failed" {
		return "Still wrong"
	}
	return "Sign in"
}
func (x *b09Suite) barrier(ctx context.Context, phase string) error {
	if x.before != nil {
		return x.before(ctx, phase)
	}
	return nil
}
func b09Steps(base, value string) []bridgeStep {
	old := runner.Digest([]byte(original))
	next := runner.Digest([]byte(strings.Replace(original, "Sing in", value, 1)))
	steps := append(bridgeInit(), bridgeStep{Gate: "dispatch-ready"})
	for i, op := range []struct {
		name            string
		action          protocol.Action
		expected, value string
	}{
		{"read", protocol.Read, base, ""}, {"baseline", protocol.Verify, old, ""}, {"edit", protocol.Edit, old, value}, {"verify", protocol.Verify, next, ""}, {"patch", protocol.Patch, next, ""}} {
		steps = append(steps, bridgeOperation(i+1, op.name, op.action, op.expected, op.value), bridgeStep{Gate: "tool-" + op.name})
	}
	return steps
}
func b09Await(ctx context.Context, dir, name string) (string, error) {
	limit := time.NewTimer(12 * time.Second)
	defer limit.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err == nil && len(b) > 0 {
			return string(b), nil
		}
		// Windows 重命名发布标记的短窗口可能返回共享冲突；只等这个
		// 明确的暂态和文件尚不存在，其他错误仍立即失败，原期限不延长。
		if err != nil && !os.IsNotExist(err) && !(runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(32))) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-limit.C:
			return "", fmt.Errorf("测试进程未发布阶段 %s", name)
		case <-tick.C:
		}
	}
}
func (x *b09Suite) handle(ctx context.Context, call local.RoleCall) (out local.RoleResult, err error) {
	name := call.Role.Request.Target.Role
	capture := b09Capture{directory: call.Session.Directory(), preparation: call.Dispatch.PreparationID, target: call.Dispatch.Target}
	defer func() { x.mu.Lock(); x.captures[name] = capture; x.mu.Unlock() }()
	if call.Ledger != x.app.Ledger() || call.Ledger != x.app.Scheduler().Ledger() {
		return out, errors.New("装配使用了第二个账本")
	}
	if x.mode == "router-fail" && name == "router" {
		return out, errors.New("测试 Router 不可用")
	}
	accept := !(x.mode == "unknown" && name == "worker")
	flag, _ := json.Marshal(map[string]bool{"fixture_accept": accept})
	if err = call.Session.Stream().Send(ctx, flag); err != nil {
		return out, err
	}
	role, err := runner.OpenSyntheticRole(ctx, call.Session, call.Preparation.Observation)
	if err != nil {
		return out, err
	}
	var exit *runner.ModelExit
	if !(x.mode == "worker-fail" && name == "worker") {
		exit = runner.NewSyntheticModelExit(call.Preparation.Allowed[0], func() (store.Preparation, string) {
			if err := x.barrier(ctx, name+"-send"); err != nil {
				return store.Preparation{}, ""
			}
			return call.Preparation, call.Text
		})
	}
	capture.exit = exit
	sent, err := role.Dispatch(ctx, call.Dispatch, exit)
	if err != nil || sent.State != "sent" {
		return out, errors.Join(err, store.ErrRoleUnknown)
	}
	if role.Receipt(ctx, call.Dispatch.Target) == nil {
		return out, errors.New("协议未读就确认收件")
	}
	if !accept {
		if _, err = b09Await(ctx, call.Session.Directory(), "input-count"); err != nil {
			return out, err
		}
		return out, store.ErrRoleUnknown
	}
	if _, err = role.Receive(ctx); err != nil {
		return out, err
	}
	if err = role.Receipt(ctx, call.Dispatch.Target); err != nil {
		return out, err
	}
	if x.mode == "no-business" && name == "worker" {
		return out, nil
	}
	_, err = role.Reconcile(ctx, call.Dispatch.Target, &provider.UsageEvidence{Target: call.Dispatch.Target, Trusted: true, Source: "audit", ID: "result-" + name, Ref: "proposal", Time: time.Now(), Kind: "result", Business: "completed"})
	if err != nil {
		return out, err
	}
	if name == "router" {
		out.Proposal = store.Proposal{Ref: call.Assessment.Ref, Action: store.Accept}
		return out, nil
	}
	out.Report.Assignment = call.Worker.Assignment()
	if x.mode == "unverified" {
		out.Report.Status = "ready"
		return out, nil
	}
	if err = os.WriteFile(filepath.Join(call.Session.Directory(), "dispatch-ready"), []byte("ready"), 0600); err != nil {
		return out, err
	}
	for index, name := range []string{"read", "baseline", "edit", "verify", "patch"} {
		id, e := b09Await(ctx, call.Session.Directory(), fmt.Sprintf("step-%d", 3+index*2))
		if e != nil {
			return out, e
		}
		if e = x.barrier(ctx, "worker-"+name); e != nil {
			return out, e
		}
		result, e := call.Session.Bridge().Execute(ctx, id)
		if e != nil {
			return out, e
		}
		capture.tools++
		switch name {
		case "baseline":
			out.Report.Before = result
		case "edit":
			out.Report.Edit = result
		case "verify":
			out.Report.Verification = result
		case "patch":
			out.Report.Patch = result
		}
		if name == "baseline" && result.Verdict != "failed" {
			return out, errors.New("未实测失败基线")
		}
		if err = os.WriteFile(filepath.Join(call.Session.Directory(), "tool-"+name), []byte("done"), 0600); err != nil {
			return out, err
		}
		if name == "verify" && result.Verdict != "passed" {
			out.Report.Status = "retry"
			return out, nil
		}
	}
	out.Report.Status = "ready"
	if x.mode == "mismatch" {
		out.Report.Verification.Version = runner.Digest([]byte("other-version"))
	}
	return out, nil
}

func b09Pairs() []struct{ router, worker string } {
	return []struct{ router, worker string }{{"codex", "codex"}, {"codex", "claude"}, {"claude", "codex"}, {"claude", "claude"}}
}
func (x *b09Suite) actual(t *testing.T, router, worker, tools, messages int) {
	t.Helper()
	x.mu.Lock()
	defer x.mu.Unlock()
	for _, item := range []struct {
		name string
		want int
	}{{"router", router}, {"worker", worker}} {
		c := x.captures[item.name]
		got := int64(0)
		if c.exit != nil {
			got = c.exit.Count()
			if got > 0 && c.exit.Last() != c.target {
				t.Fatal("实际接收目标不符")
			}
		}
		wire := 0
		if c.directory != "" {
			b, err := os.ReadFile(filepath.Join(c.directory, "input-count"))
			if err == nil {
				wire, err = strconv.Atoi(string(b))
				must(t, err)
			} else if !os.IsNotExist(err) {
				must(t, err)
			}
		}
		if got != int64(item.want) || wire != item.want {
			t.Fatalf("%s 固定接收 %d，进程实收 %d，预期 %d", item.name, got, wire, item.want)
		}
	}
	if x.captures["worker"].tools != tools || len(x.inbox.received()) != messages {
		t.Fatalf("工具实收 %d（预期 %d），原对话 %d（预期 %d）", x.captures["worker"].tools, tools, len(x.inbox.received()), messages)
	}
	t.Logf("Router %d、Worker %d、原工具 %d、原对话 %d", router, worker, tools, messages)
}
