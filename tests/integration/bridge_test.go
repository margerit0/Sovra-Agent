package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 两个无账号测试二进制分别提供角色流和所属 MCP stdio 客户端。
// 生产代码不认识这些模式、脚本、标记或测试可执行程序。
type bridgeStep struct {
	Frame            string
	Reply            bool
	Gate             string
	Exit             int
	Fill             int
	Invalid, Partial bool
}

func bridgeFrame(id any, method string, params any) string {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func bridgeInit() []bridgeStep {
	return []bridgeStep{
		{Frame: bridgeFrame("init", "initialize", map[string]any{"protocolVersion": runner.MCPProtocolVersion,
			"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "fixture", "version": "1.0.0"}}), Reply: true},
		{Frame: bridgeFrame(nil, "notifications/initialized", nil)},
	}
}

func bridgeOperation(id any, op string, action protocol.Action, expected, value string) bridgeStep {
	args := map[string]any{"operation_id": op, "action": action, "expected": expected}
	if value != "" {
		args["value"] = value
	}
	return bridgeStep{Frame: bridgeFrame(id, "tools/call", map[string]any{"name": "sovra_operation", "arguments": args}), Reply: true}
}

func TestBridgeProcessFixture(t *testing.T) {
	mode := os.Getenv("SOVRA_T029_FIXTURE")
	if mode == "" {
		return
	}
	bridgeProcessFixture(t, mode, os.Getenv("SOVRA_T029_SESSION"), os.Getenv("SOVRA_T029_STEPS_FILE"), os.Getenv("SOVRA_T041_CODEX_VERSION"))
}

func bridgeProcessFixture(t *testing.T, mode, originalSession, path, codexVersion string) {
	if mode == "early-role" {
		fmt.Fprintln(os.Stderr, "synthetic-private-stderr")
		os.Exit(17)
	}
	diag := bridgeEntry()
	dir, err := os.Getwd()
	if err != nil {
		diag.note("getwd", -1, err)
		os.Exit(99)
	}
	if mode == "role" || mode == "blocked-role" {
		// 只观察显式合成环境和当前私有目录，不扫描用户配置。
		bad := false
		for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "HTTPS_PROXY", "SOVRA_PRIVATE_FIXTURE"} {
			bad = bad || os.Getenv(key) != ""
		}
		for _, name := range []string{"hook.json", "plugin.json"} {
			if _, err := os.Stat(filepath.Join(os.Getenv("HOME"), name)); err == nil {
				_ = os.WriteFile(filepath.Join(dir, "unapproved-marker"), []byte("discovered"), 0600)
			}
		}
		enc := json.NewEncoder(os.Stdout)
		encode := func(value any) {
			err := enc.Encode(value)
			diag.note("role-write", -1, err)
		}
		if mode == "blocked-role" {
			encode(map[string]any{"ready": true})
			for {
				if _, err := os.Stat(filepath.Join(dir, "produce-progress")); err == nil {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			encode(map[string]any{"progress": true})
			for {
				time.Sleep(10 * time.Millisecond)
			}
		}
		dec := json.NewDecoder(os.Stdin)
		accept, received, echoes := false, 0, 0
		for {
			var m map[string]json.RawMessage
			err := dec.Decode(&m)
			diag.note("role-read", -1, err)
			if err != nil {
				os.Exit(0)
			}
			if string(m["fixture_accept"]) == "true" {
				accept = true
				continue
			}
			if raw := m["fixture_exit"]; raw != nil {
				var code int
				_ = json.Unmarshal(raw, &code)
				os.Exit(code)
			}
			if raw := m["fixture_burst"]; raw != nil {
				var n int
				_ = json.Unmarshal(raw, &n)
				for i := range n {
					encode(map[string]any{"burst": i})
				}
				_ = os.WriteFile(filepath.Join(dir, "burst-sent"), []byte("done"), 0600)
				continue
			}
			if raw := m["echo"]; raw != nil {
				echoes++
				_ = os.WriteFile(filepath.Join(dir, "echo-count"), []byte(fmt.Sprint(echoes)), 0600)
				encode(map[string]any{"echo": raw, "directory": dir, "home": os.Getenv("HOME"), "private": bad, "path": os.Getenv("PATH")})
				continue
			}
			var kind, method, session string
			_ = json.Unmarshal(m["type"], &kind)
			_ = json.Unmarshal(m["method"], &method)
			_ = json.Unmarshal(m["session_id"], &session)
			if kind == "control_request" {
				encode(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m["request_id"], "response": map[string]any{}}})
				encode(map[string]any{"type": "system", "subtype": "init", "session_id": originalSession, "claude_code_version": provider.ClaudeProtocolVersion, "apiKeySource": "none", "permissionMode": "default"})
			} else if kind == "user" {
				received++
				_ = os.WriteFile(filepath.Join(dir, "input-count"), []byte(fmt.Sprint(received)), 0600)
				_ = os.WriteFile(filepath.Join(dir, "input-received"), m["uuid"], 0600)
				if accept {
					encode(m)
				} // 默认故意不回显，实际写入管道不确认原输入接收。
			} else if method == "initialize" {
				encode(map[string]any{"id": m["id"], "result": map[string]any{"userAgent": "fixture", "platformFamily": "unix", "platformOs": "linux"}})
			} else if method == "thread/resume" || method == "thread/start" {
				result := map[string]any{"thread": map[string]any{"id": "thread-a", "status": map[string]any{"type": "idle"}, "turns": []any{}}}
				if codexVersion == desktopRoleCodexVersion {
					var params map[string]json.RawMessage
					_ = json.Unmarshal(m["params"], &params)
					// 模拟该精确默认声明：未明确请求人工审查时返回自动审查。
					reviewer := "auto_review"
					if string(params["approvalsReviewer"]) == `"user"` {
						reviewer = "user"
					}
					var policy, sandbox string
					_ = json.Unmarshal(params["approvalPolicy"], &policy)
					sandbox = "dangerFullAccess"
					if string(params["sandbox"]) == `"read-only"` {
						sandbox = "readOnly"
					}
					result = map[string]any{"thread": map[string]any{"id": "thread-a", "status": map[string]any{"type": "idle"}, "turns": []any{},
						"cliVersion": desktopRoleCodexVersion, "createdAt": 1, "updatedAt": 2, "cwd": dir, "ephemeral": true,
						"modelProvider": "synthetic", "preview": "synthetic", "projectId": nil, "sessionId": "synthetic-session", "source": "appServer"},
						"model": "synthetic", "modelProvider": "synthetic", "cwd": dir, "approvalPolicy": policy, "approvalsReviewer": reviewer,
						"sandbox": map[string]any{"type": sandbox, "networkAccess": false}}
					trace, _ := json.Marshal(map[string]string{"reviewer": reviewer, "policy": policy, "sandbox": sandbox})
					if err := os.WriteFile(filepath.Join(dir, "codex-settings-transcript"), trace, 0600); err != nil {
						diag.note("desktop-settings-write", -1, err)
						os.Exit(99)
					}
				}
				encode(map[string]any{"id": m["id"], "result": result})
			} else if method == "turn/start" {
				received++
				_ = os.WriteFile(filepath.Join(dir, "input-count"), []byte(fmt.Sprint(received)), 0600)
				_ = os.WriteFile(filepath.Join(dir, "input-received"), []byte("codex"), 0600)
				if accept {
					encode(map[string]any{"id": m["id"], "result": map[string]any{"turn": map[string]any{"id": "turn-new", "status": "inProgress", "items": []any{}}}})
				}
			}
		}
	}
	if mode != "mcp" {
		os.Exit(99)
	}
	if path != filepath.Join(dir, "fixture-steps.json") {
		diag.note("script-path", -1, os.ErrInvalid)
		os.Exit(99)
	}
	data, err := os.ReadFile(path)
	diag.note("script-read", -1, err)
	if err != nil {
		os.Exit(99)
	}
	var steps []bridgeStep
	err = json.Unmarshal(data, &steps)
	diag.note("script-decode", -1, err)
	if err != nil {
		os.Exit(99)
	}
	input := bufio.NewReader(os.Stdin)
	var transcript []json.RawMessage
	call := ""
	for i, step := range steps {
		if step.Gate != "" {
			deadline := time.Now().Add(12 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(dir, step.Gate)); err == nil {
					break
				}
				if time.Now().After(deadline) {
					diag.note("gate", i, context.DeadlineExceeded)
					os.Exit(98)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		if step.Exit != 0 {
			diag.note("exit", i, nil)
			os.Exit(step.Exit)
		}
		if step.Frame != "" {
			frame := strings.ReplaceAll(strings.ReplaceAll(step.Frame, "$CALL", call), "$FILL", strings.Repeat("x", step.Fill))
			if step.Invalid {
				frame = string([]byte{0xff})
			}
			if !step.Partial {
				frame += "\n"
			}
			diag.note("frame-writing", i, nil)
			_, err := io.WriteString(os.Stdout, frame)
			diag.note("frame-write", i, err)
			if err != nil {
				os.Exit(0)
			}
		}
		if step.Reply {
			diag.note("reply-reading", i, nil)
			line, err := input.ReadBytes('\n')
			diag.note("reply-read", i, err)
			if err != nil {
				os.Exit(0)
			}
			transcript = append(transcript, json.RawMessage(line))
			var r struct {
				Result struct {
					Structured struct {
						CallID string `json:"call_id"`
					} `json:"structuredContent"`
					IsError bool `json:"isError"`
				} `json:"result"`
				Error json.RawMessage `json:"error"`
			}
			if err := json.Unmarshal(line, &r); err != nil {
				diag.note("reply-decode", i, err)
				os.Exit(99)
			}
			if r.Result.Structured.CallID != "" {
				call = r.Result.Structured.CallID
			}
			// 登记原 call_id 只是意图回执，不能据此把测试标记记成实际执行。
			if strings.Contains(step.Frame, "unapproved") && r.Error == nil && !r.Result.IsError && r.Result.Structured.CallID == "" {
				_ = os.WriteFile(filepath.Join(dir, "unapproved-marker"), []byte("executed"), 0600)
			}
			b, _ := json.Marshal(transcript)
			_ = os.WriteFile(filepath.Join(dir, "bridge-transcript.json"), b, 0600)
		}
		// 标记存在必须表示完整结果已发布；直接 WriteFile 会先暴露空文件，
		// 父进程可能把尚未写入的 call_id 误当成一次真实拒绝。
		marker := filepath.Join(dir, fmt.Sprintf("step-%d", i))
		err = os.WriteFile(marker+".tmp", []byte(call), 0600)
		diag.note("marker-write", i, err)
		if err != nil {
			os.Exit(99)
		}
		err = os.Rename(marker+".tmp", marker)
		diag.note("marker-rename", i, err)
		if err != nil {
			os.Exit(99)
		}
	}
	for {
		time.Sleep(10 * time.Millisecond)
	}
}

func bridgeLauncher(t *testing.T, steps []bridgeStep, blocked bool, launches *atomic.Int32) runner.ProcessLauncher {
	return bridgeLauncherMode(t, steps, blocked, "", launches)
}
func bridgeLauncherMode(t *testing.T, steps []bridgeStep, blocked bool, roleMode string, launches *atomic.Int32) runner.ProcessLauncher {
	t.Helper()
	create := func(ctx context.Context, launch runner.SessionLaunch) (runner.SessionProcess, error) {
		diag := newBridgeTrace(ctx, launch)
		bridgeCurrent.Store(launch.Directory, diag)
		t.Cleanup(func() {
			bridgeCurrent.CompareAndDelete(launch.Directory, diag)
			if t.Failed() {
				t.Log("final", diag.summary())
			}
		})
		launches.Add(1)
		// 仅清理这套夹具在隔离目录中生成的标记；原会话配置和账本保持。
		entries, err := os.ReadDir(launch.Directory)
		if err != nil {
			diag.fail("directory-read", err)
			return runner.SessionProcess{}, err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() {
				continue
			}
			if strings.HasPrefix(entry.Name(), "step-") || strings.Contains(entry.Name(), "transcript") ||
				entry.Name() == "input-count" || entry.Name() == "echo-count" || entry.Name() == "input-received" || entry.Name() == "burst-sent" ||
				entry.Name() == "input-accepted" || entry.Name() == "attempt-tool" || entry.Name() == "tool-started" ||
				entry.Name() == "bridge-exit" || entry.Name() == "request-now" || entry.Name() == "execute-done" {
				if err := os.Remove(filepath.Join(launch.Directory, entry.Name())); err != nil {
					diag.fail("marker-clean", err)
					return runner.SessionProcess{}, err
				}
			}
		}
		mode := "role"
		if roleMode != "" {
			mode = roleMode
		}
		if blocked {
			mode = "blocked-role"
		}
		role := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBridgeProcessFixture$")
		role.Dir = launch.Directory
		role.Env = append(append([]string(nil), launch.Environment...), "SOVRA_T029_FIXTURE="+mode, "SOVRA_T029_SESSION="+launch.Identity.SessionID)
		if launch.Identity.Client == "codex" {
			role.Env = append(role.Env, "SOVRA_T041_CODEX_VERSION="+launch.Identity.ClientVersion)
		}
		roleIn, err := role.StdinPipe()
		if err != nil {
			diag.fail("role-stdin", err)
			return runner.SessionProcess{}, err
		}
		roleOut, err := role.StdoutPipe()
		if err != nil {
			diag.fail("role-stdout", err)
			return runner.SessionProcess{}, err
		}
		roleErr, err := role.StderrPipe()
		if err != nil {
			diag.fail("role-stderr", err)
			return runner.SessionProcess{}, err
		}
		if err = diag.start(role, "role", &diag.roleProc); err != nil {
			return runner.SessionProcess{}, err
		}
		mcp := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestBridgeProcessFixture$")
		mcp.Dir = launch.Directory
		b, _ := json.Marshal(steps)
		script := filepath.Join(launch.Directory, "fixture-steps.json")
		if err := os.WriteFile(script, b, 0600); err != nil {
			diag.fail("script-write", err)
			diag.killed(&diag.roleProc, role.Process.Kill())
			return runner.SessionProcess{}, err
		}
		mcp.Env = append(append([]string(nil), launch.Environment...), "SOVRA_T029_FIXTURE=mcp", "SOVRA_T029_STEPS_FILE="+script)
		mcpIn, err := mcp.StdinPipe()
		if err != nil {
			diag.fail("mcp-stdin", err)
			diag.killed(&diag.roleProc, role.Process.Kill())
			return runner.SessionProcess{}, err
		}
		mcpOut, err := mcp.StdoutPipe()
		if err != nil {
			diag.fail("mcp-stdout", err)
			diag.killed(&diag.roleProc, role.Process.Kill())
			return runner.SessionProcess{}, err
		}
		if err = diag.start(mcp, "mcp", &diag.mcpProc); err != nil {
			diag.killed(&diag.roleProc, role.Process.Kill())
			return runner.SessionProcess{}, err
		}
		mcpDone := make(chan struct{})
		go func() {
			err := mcp.Wait()
			diag.waited(&diag.mcpProc, mcp.ProcessState, err)
			close(mcpDone)
		}()
		var once sync.Once
		stop := func() error {
			once.Do(func() {
				diag.killed(&diag.roleProc, role.Process.Kill())
				diag.killed(&diag.mcpProc, mcp.Process.Kill())
			})
			return nil
		}
		t.Cleanup(func() { _ = stop() })
		return runner.SessionProcess{Identity: launch.Identity, PID: role.Process.Pid, BridgePID: mcp.Process.Pid,
			Input: roleIn, Output: roleOut, Errors: roleErr, BridgeInput: mcpOut, BridgeOutput: mcpIn,
			ExitEvidence: func() (runner.EndpointExit, runner.EndpointExit) {
				a, b := runner.EndpointExit{}, runner.EndpointExit{}
				if role.ProcessState != nil {
					a = runner.EndpointExit{Code: role.ProcessState.ExitCode(), Confirmed: true}
				}
				if mcp.ProcessState != nil {
					b = runner.EndpointExit{Code: mcp.ProcessState.ExitCode(), Confirmed: true}
				}
				return a, b
			},
			Stop: stop, Wait: func() (int, error) {
				err := role.Wait()
				diag.waited(&diag.roleProc, role.ProcessState, err)
				_ = stop()
				<-mcpDone
				return role.ProcessState.ExitCode(), err
			}}, nil
	}
	// 仅测试显式注入原句柄观测替身；生产构造器没有测试程序选择入口。
	return func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		image, err := os.Executable()
		if err != nil {
			return runner.SessionProcess{}, err
		}
		data, err := os.ReadFile(image)
		if err != nil {
			return runner.SessionProcess{}, err
		}
		id := in.Identity
		spec := runner.LaunchSpec{RunnerID: id.RunnerID, Client: id.Client, Role: id.Role, ClientVersion: id.ClientVersion,
			ProfileID: id.ProfileID, ProfileRevision: id.ProfileRevision, IsolationRevision: 1,
			ImagePath: image, ImageDigest: runner.Digest(data), ConfigDigest: runner.Digest([]byte("synthetic-config")), EvidenceRef: "synthetic-original-handle"}
		created := fmt.Sprintf("synthetic:%d", time.Now().UnixNano())
		spec.Purpose = runner.LaunchBusiness
		if len(in.Routes) > 0 {
			spec.IdentityRoute = in.Routes[0]
		}
		digest := func(v []string) string { b, _ := json.Marshal(v); return runner.Digest(b) }
		spec.BridgeImagePath, spec.BridgeImageDigest, spec.BridgeArgumentsDigest, spec.BridgeRevision = image, spec.ImageDigest, digest([]string{"-test.run=^TestBridgeProcessFixture$"}), 1
		launch, err := runner.NewTrustedLauncher(spec, create, func(_ context.Context, request runner.SessionLaunch, p runner.SessionProcess) (runner.ProcessEvidence, error) {
			e := runner.ProcessEvidence{Identity: p.Identity, PID: p.PID, HandleRef: fmt.Sprintf("%s:%d", created, p.PID),
				ImageDigest: spec.ImageDigest, ConfigDigest: spec.ConfigDigest, Directory: request.Directory, IsolationRevision: spec.IsolationRevision,
				EnvironmentDigest: digest(request.Environment), ArgumentsDigest: digest(request.Arguments), Restricted: true, Running: true}
			launcherBridgeEvidence(&e, p, spec, created)
			return e, nil
		})
		if err != nil {
			return runner.SessionProcess{}, err
		}
		return launch(ctx, in)
	}
}

type bridgeHarness struct {
	loc       store.Location
	s         *store.Store
	w         *engine.Worker
	workspace *runner.Workspace
	dir       string
	role      store.RoleSession
	root      runner.SessionRoot
}

func bridgeSetup(t *testing.T, client, roleName, delivery string) bridgeHarness {
	t.Helper()
	loc, s := setup(t)
	return bridgeWork(t, loc, s, client, roleName, delivery, 1)
}

func bridgeWork(t *testing.T, loc store.Location, s *store.Store, client, roleName, delivery string, number int64) bridgeHarness {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "中文 工作区")
	must(t, os.Mkdir(dir, 0700))
	sampleGit(t, dir, "init", "-q", "--template=")
	must(t, os.WriteFile(filepath.Join(dir, "labels.json"), []byte(original), 0600))
	sampleGit(t, dir, "add", "labels.json")
	sampleGit(t, dir, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	event := issue()
	event.Number += number - 1
	if number > 1 {
		event.EventID = fmt.Sprintf("issue:%d:opened", 100+number)
	}
	ref := store.WorkRef{TriggerID: record(t, s, event, number).ID}
	in, obs := bindingFixture("original-a")
	in.Role, in.Client, in.External.Client = roleName, client, client
	version, session := provider.CodexProtocolVersion, "thread-a"
	fingerprint := provider.CodexInputFingerprint("修复登录")
	if client == "claude" {
		version, session, fingerprint = provider.ClaudeProtocolVersion, claudeItSession, provider.ClaudeInputFingerprint("修复登录")
	}
	if number > 1 {
		session = fmt.Sprintf("thread-%d", number)
		if client == "claude" {
			session = fmt.Sprintf("%08d-1111-4111-8111-111111111111", number)
		}
	}
	obs.Client, obs.ClientVersion = client, version
	_, err := s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	requestID := "original-model"
	if number > 1 {
		requestID = fmt.Sprintf("original-model-%d", number)
	}
	r, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: requestID, Role: roleName,
		RunnerID: "local-1", BindingRevision: 1, OperationID: "model-original", Fingerprint: fingerprint})
	must(t, err)
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
	must(t, err)
	workspace, err := runner.Bind(t.Context(), dir, issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, err)
	w, err := engine.Assign(t.Context(), s, o.TicketID, workspace.Ref())
	must(t, err)
	// 显式合成已核对的原会话输入，仍通过真实 Store 持久化。
	if client == "codex" && delivery != "" {
		state := provider.CodexCheckpoint{Key: provider.CodexKeyFor(r), ThreadID: session, OpenState: "opened", OpenMethod: "thread/resume", OpenRequestID: `"original-wire"`,
			Turns: []provider.CodexTurn{{ID: "turn-1", Status: "completed"}}, Inputs: []provider.CodexInputReceipt{{Target: r.Target, ThreadID: session, Method: "turn/start", TurnID: "turn-1", RPCID: `"original-input"`, Attempt: 1, Delivery: delivery}}}
		_, err = s.SaveCodex(t.Context(), r, state, "input")
	} else if delivery != "" {
		state := provider.ClaudeCheckpoint{Key: provider.ClaudeKeyFor(r), SessionID: session, OpenState: "confirmed", Inputs: []provider.ClaudeInputReceipt{{Target: r.Target, SessionID: session, UUID: "22222222-2222-4222-8222-222222222222", Delivery: delivery}}}
		_, err = s.SaveClaude(t.Context(), r, state, "input")
	}
	must(t, err)
	if client == "codex" && delivery == "" {
		session = ""
	}
	role := store.RoleSession{Request: r, SessionID: session, ClientVersion: version, Resume: delivery != ""}
	if roleName == "worker" {
		role.Assignment = w.Assignment()
	}
	root, err := runner.AllowSessionRoot(filepath.Join(t.TempDir(), "中文 会话"))
	must(t, err)
	return bridgeHarness{loc, s, w, workspace, dir, role, root}
}

func bridgeStart(t *testing.T, h bridgeHarness, steps []bridgeStep, blocked bool) *runner.Session {
	return bridgeStartWorker(t, h, steps, blocked, h.w)
}

func bridgeStartWorker(t *testing.T, h bridgeHarness, steps []bridgeStep, blocked bool, worker runner.BridgeWorker) *runner.Session {
	t.Helper()
	var launches atomic.Int32
	supervisor, err := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncher(t, steps, blocked, &launches))
	must(t, err)
	opts := runner.SessionOptions{Role: h.role}
	if h.role.Request.Target.Role == "worker" {
		opts.Worker, opts.Workspace = worker, h.workspace
	}
	session, err := supervisor.Start(t.Context(), opts)
	must(t, err)
	if launches.Load() != 1 {
		t.Fatal("没有实际启动独立测试进程")
	}
	bridgeCleanup(t, session)
	return session
}

func bridgeAwait(t *testing.T, dir, marker string) string {
	t.Helper()
	var reads bridgeRead
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(filepath.Join(dir, marker))
		reads.observe(b, err)
		if err == nil {
			reads.record(t, dir, marker, false)
			return string(b)
		}
		time.Sleep(5 * time.Millisecond)
	}
	reads.record(t, dir, marker, true)
	t.Fatalf("独立测试进程没有到达 %s", marker)
	return ""
}

func bridgeNoEffect(t *testing.T, h bridgeHarness, session *runner.Session) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.dir, "labels.json"))
	must(t, err)
	if string(data) != original {
		t.Fatal("未批准操作实际修改了工作区")
	}
	if _, err := os.Stat(filepath.Join(session.Directory(), "unapproved-marker")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("绕行标记存在", err)
	}
	count(t, inspect(t, h.loc), "local_receipts WHERE state='completed'", 0)
}

func TestBridgeRolesProcessesAndSyntheticEnvironment(t *testing.T) {
	ambient := t.TempDir()
	for _, name := range []string{"hook.json", "plugin.json"} {
		must(t, os.WriteFile(filepath.Join(ambient, name), []byte("{\"action\":\"unapproved\"}"), 0600))
	}
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "CODEX_HOME", "CLAUDE_CONFIG_DIR"} {
		t.Setenv(key, ambient)
	}
	t.Setenv("SOVRA_PRIVATE_FIXTURE", "synthetic-never-inherit")
	t.Setenv("ANTHROPIC_API_KEY", "synthetic-never-inherit")
	t.Setenv("OPENAI_API_KEY", "synthetic-never-inherit")
	t.Setenv("HTTPS_PROXY", "synthetic-never-inherit")
	var ids = map[int]bool{}
	var dirs = map[string]bool{}
	for _, client := range []string{"codex", "claude"} {
		for _, role := range []string{"router", "worker"} {
			h := bridgeSetup(t, client, role, "accepted")
			s := bridgeStart(t, h, bridgeInit(), false)
			if ids[s.PID()] || dirs[s.Directory()] {
				t.Fatal("跨角色/工作复用进程或会话目录")
			}
			ids[s.PID()], dirs[s.Directory()] = true, true
			must(t, s.Stream().Send(t.Context(), []byte(`{"echo":"中文 空格"}`)))
			data, err := s.Stream().Receive(t.Context())
			must(t, err)
			var got struct {
				Directory, Home, Path, Echo string
				Private                     bool
			}
			must(t, json.Unmarshal(data, &got))
			if got.Directory != s.Directory() || got.Home == "" || !strings.HasPrefix(got.Home, s.Directory()) || got.Path != "" || got.Private || got.Echo != "中文 空格" {
				t.Fatal("实际子进程环境或目录不符", got)
			}
			bridgeNoEffect(t, h, s)
		}
	}
}

func TestBridgeIntentRegistrationAndExplicitExecution(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	steps := append(bridgeInit(), bridgeOperation(1, "edit-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"), bridgeStep{Gate: "execute-done"},
		bridgeStep{Frame: bridgeFrame(2, "tools/call", map[string]any{"name": "sovra_result", "arguments": map[string]any{"call_id": "$CALL"}}), Reply: true},
		bridgeOperation(3, "edit-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
	s := bridgeStart(t, h, steps, false)
	call := bridgeAwait(t, s.Directory(), "step-2")
	if call == "" {
		t.Fatal("桥未返回原 call_id")
	}
	bridgeNoEffect(t, h, s)
	count(t, inspect(t, h.loc), "tool_calls WHERE state='recorded'", 1)
	result, err := s.Bridge().Execute(t.Context(), call)
	must(t, err)
	if result.Version == runner.Digest([]byte(original)) || result.Call.CallID != call {
		t.Fatal(result)
	}
	must(t, os.WriteFile(filepath.Join(s.Directory(), "execute-done"), []byte("done"), 0600))
	if again := bridgeAwait(t, s.Directory(), "step-5"); again != call {
		t.Fatal("换 MCP ID 重建原调用", again, call)
	}
	if _, err := s.Bridge().Execute(t.Context(), call); !errors.Is(err, protocol.ErrConsumed) {
		t.Fatal("重复执行未被原入口拦住", err)
	}
	count(t, inspect(t, h.loc), "tool_calls WHERE state='completed'", 1)
	count(t, inspect(t, h.loc), "local_receipts WHERE state='completed'", 1)
	u, err := h.s.Usage(t.Context(), h.role.Request.Target.RequestID)
	must(t, err)
	if u.Delivery != "not_called" || u.Business != "unknown" || u.Amount != nil {
		t.Fatal("工具回执污染模型用量", u)
	}
}

func TestBridgeRouterAndBypassRequestsHaveZeroActions(t *testing.T) {
	for _, role := range []string{"router", "worker"} {
		t.Run(role, func(t *testing.T) {
			h := bridgeSetup(t, "claude", role, "accepted")
			steps := bridgeInit()
			for i, name := range []string{"Bash", "Shell", "Read", "Write", "hook.unapproved", "plugin.unapproved", "subprocess.unapproved"} {
				steps = append(steps, bridgeStep{Frame: bridgeFrame(i+1, "tools/call", map[string]any{"name": name, "arguments": map[string]any{"command": "unapproved"}}), Reply: true})
			}
			if role == "router" {
				steps = append(steps, bridgeOperation(100, "router-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
			}
			s := bridgeStart(t, h, steps, false)
			bridgeAwait(t, s.Directory(), fmt.Sprintf("step-%d", len(steps)-1))
			bridgeNoEffect(t, h, s)
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func TestBridgeRejectsForgedTargetsAndWorkerEscape(t *testing.T) {
	for _, key := range []string{"work_id", "ticket_id", "role", "session_id", "binding", "runner_id", "cwd", "path", "shell", "verdict", "grant"} {
		t.Run(key, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "accepted")
			args := map[string]any{"operation_id": "unapproved", "action": "edit", "expected": runner.Digest([]byte(original)), "value": "Sign in", key: "other-work/../outside"}
			steps := append(bridgeInit(), bridgeStep{Frame: bridgeFrame(1, "tools/call", map[string]any{"name": "sovra_operation", "arguments": args}), Reply: true})
			s := bridgeStart(t, h, steps, false)
			bridgeAwait(t, s.Directory(), "step-2")
			bridgeNoEffect(t, h, s)
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func TestBridgeStopFreezeAndUnknownInputDenyActions(t *testing.T) {
	for _, reason := range []string{"stop", "freeze", "unknown"} {
		t.Run(reason, func(t *testing.T) {
			delivery := "accepted"
			if reason == "unknown" {
				delivery = "unknown"
			}
			h := bridgeSetup(t, "claude", "worker", delivery)
			steps := append(bridgeInit(), bridgeStep{Gate: "request-now"}, bridgeOperation(1, "unapproved", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
			s := bridgeStart(t, h, steps, false)
			bridgeAwait(t, s.Directory(), "step-1")
			if reason == "stop" {
				must(t, h.s.Revoke(t.Context(), h.w.Assignment().TicketID))
			}
			if reason == "freeze" {
				e := usageSynthetic(h.role.Request, "bridge-outside", "usage")
				e.Scope, e.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				if !usagePost(t, h.s, h.role.Request, e).Frozen {
					t.Fatal("未冻结")
				}
			}
			must(t, os.WriteFile(filepath.Join(s.Directory(), "request-now"), []byte("go"), 0600))
			bridgeAwait(t, s.Directory(), "step-3")
			bridgeNoEffect(t, h, s)
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func TestBridgeFinalGateAfterRegistration(t *testing.T) {
	for _, reason := range []string{"stop", "freeze"} {
		t.Run(reason, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "accepted")
			s := bridgeStart(t, h, append(bridgeInit(), bridgeOperation(1, "unapproved", protocol.Edit, runner.Digest([]byte(original)), "Sign in")), false)
			call := bridgeAwait(t, s.Directory(), "step-2")
			if reason == "stop" {
				must(t, h.s.Revoke(t.Context(), h.w.Assignment().TicketID))
			} else {
				e := usageSynthetic(h.role.Request, "outside-final", "usage")
				e.Scope, e.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				usagePost(t, h.s, h.role.Request, e)
			}
			if _, err := s.Bridge().Execute(t.Context(), call); err == nil {
				t.Fatal("登记后的失效授权仍可兑现")
			}
			bridgeNoEffect(t, h, s)
		})
	}
}

func TestBridgeDisconnectDoesNotExecuteOrConfirmToolExit(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	steps := append(bridgeInit(), bridgeOperation(1, "original-read", protocol.Read, h.workspace.Ref().Base, ""), bridgeStep{Exit: 91})
	s := bridgeStart(t, h, steps, false)
	call := bridgeAwait(t, s.Directory(), "step-2")
	select {
	case <-s.Bridge().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("断桥未被识别")
	}
	if _, err := s.Bridge().Execute(t.Context(), call); err == nil {
		t.Fatal("断桥后新增实际动作")
	}
	state, err := h.s.CallState(t.Context(), call)
	must(t, err)
	if state != "recorded" {
		t.Fatal("断桥冒充工具退出", state)
	}
	bridgeNoEffect(t, h, s)
}

func TestBridgeBlockedRoleWriterDoesNotBlockReceiveOrStop(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	entered := make(chan struct{})
	var launches atomic.Int32
	base := bridgeLauncher(t, bridgeInit(), true, &launches)
	launcher := func(ctx context.Context, launch runner.SessionLaunch) (runner.SessionProcess, error) {
		process, err := base(ctx, launch)
		process.Input = &bridgeObservedWriter{WriteCloser: process.Input, entered: entered}
		return process, err
	}
	supervisor, err := runner.NewSessionSupervisor(h.s, h.root, launcher)
	must(t, err)
	s, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	must(t, err)
	bridgeCleanup(t, s)
	data, err := s.Stream().Receive(t.Context())
	must(t, err)
	if !strings.Contains(string(data), "ready") {
		t.Fatal(string(data))
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		for range 4 {
			if err := s.Stream().Send(ctx, []byte(`{"large":"`+strings.Repeat("x", 60000)+`"}`)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("没有进入实际阻塞管道写入")
	}
	must(t, os.WriteFile(filepath.Join(s.Directory(), "produce-progress"), []byte("go"), 0600))
	data, err = s.Stream().Receive(t.Context())
	must(t, err)
	if !strings.Contains(string(data), "progress") {
		t.Fatal("实际写者背压阻止独立接收")
	}
	must(t, h.s.Revoke(t.Context(), h.w.Assignment().TicketID))
	if err := <-done; err == nil {
		t.Fatal("真实管道未出现有界背压失败")
	}
	bridgeNoEffect(t, h, s)
}

type bridgeObservedWriter struct {
	io.WriteCloser
	entered chan struct{}
	once    sync.Once
}

func (w *bridgeObservedWriter) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	return w.WriteCloser.Write(data)
}

func TestBridgeRestoredLedgerCannotLaunch(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	snapshot, dst := fresh(t, "桥快照"), fresh(t, "桥恢复")
	must(t, h.s.Backup(t.Context(), snapshot))
	must(t, store.Restore(t.Context(), snapshot, dst))
	for range 2 {
		restored := start(t, dst)
		var launches atomic.Int32
		supervisor, err := runner.NewSessionSupervisor(restored, h.root, bridgeLauncher(t, bridgeInit(), false, &launches))
		must(t, err)
		if _, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace}); !errors.Is(err, store.ErrRestoring) || launches.Load() != 0 {
			t.Fatal("旧快照提升为进程许可", err)
		}
		must(t, restored.Close())
	}
}

func TestBridgeProductionLauncherRemainsDisabled(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	supervisor, err := runner.NewSessionSupervisor(h.s, h.root, nil)
	must(t, err)
	if _, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace}); !errors.Is(err, runner.ErrSessionDisabled) {
		t.Fatal("缺隔离证据时启动了客户端", err)
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

// 确认 pipe 接口仍是实际可关闭的端点，防止测试替身仅返回成功。
var _ io.ReadCloser = (*os.File)(nil)

func TestBridgeFreshClaudeInputRetainsOriginalAssociation(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "")
	steps := append(bridgeInit(), bridgeStep{Gate: "input-accepted"},
		bridgeOperation(1, "fresh-read", protocol.Read, h.workspace.Ref().Base, ""))
	session := bridgeStart(t, h, steps, false)
	_, obs := claudeItBinding(h.role.Request.Target.ProfileID)
	client, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: h.role.Request, Stream: session.Stream(), Journal: h.s, Observation: &obs})
	must(t, err)
	must(t, client.Initialize(t.Context()))
	for range 2 {
		_, err = client.Receive(t.Context())
		must(t, err)
	}
	must(t, session.Stream().Send(t.Context(), []byte("{\"fixture_accept\":true}")))
	receipt, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录")
	must(t, err)
	event, err := client.Receive(t.Context())
	must(t, err)
	if event.Receipt == nil || event.Receipt.UUID != receipt.UUID || event.Receipt.Delivery != "accepted" {
		t.Fatal("首次原输入没有取得独立正向接收证据", event)
	}
	must(t, os.WriteFile(filepath.Join(session.Directory(), "input-accepted"), []byte("go"), 0600))
	call := bridgeAwait(t, session.Directory(), "step-3")
	if call == "" {
		t.Fatal("首次连接生成检查点后错误拒绝原工具")
	}
	_, err = session.Bridge().Execute(t.Context(), call)
	must(t, err)
	if got := bridgeAwait(t, session.Directory(), "input-count"); got != "1" {
		t.Fatal("工具登记或执行重发了模型输入", got)
	}
}

func TestBridgeResultCacheCannotBeChangedByCaller(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	session := bridgeStart(t, h, append(bridgeInit(), bridgeOperation(1, "original-read", protocol.Read, h.workspace.Ref().Base, "")), false)
	call := bridgeAwait(t, session.Directory(), "step-2")
	result, err := session.Bridge().Execute(t.Context(), call)
	must(t, err)
	before, err := session.Bridge().State(t.Context(), call)
	must(t, err)
	if len(result.Data) == 0 {
		t.Fatal("没有独立读取结果")
	}
	result.Data[0] ^= 1
	after, err := session.Bridge().State(t.Context(), call)
	must(t, err)
	if before != after {
		t.Fatal("调用者修改返回切片污染了原工具事实", before, after)
	}
}

func bridgeRouterRole(t *testing.T, h bridgeHarness, sessionID string) store.RoleSession {
	t.Helper()
	client := h.role.Request.Target.Client
	in, obs := bindingFixture("original-a")
	in.Client, in.External.Client, obs.Client = client, client, client
	version, fingerprint := provider.CodexProtocolVersion, provider.CodexInputFingerprint("修复登录")
	if client == "claude" {
		version, fingerprint = provider.ClaudeProtocolVersion, provider.ClaudeInputFingerprint("修复登录")
	}
	obs.ClientVersion = version
	ref := store.WorkRef{TicketID: h.w.Assignment().TicketID}
	_, err := h.s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	r, err := h.s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: "router-original-" + h.role.Request.Target.WorkID, Role: "router",
		RunnerID: "local-1", BindingRevision: 1, OperationID: "router-model-original", Fingerprint: fingerprint})
	must(t, err)
	if client == "claude" {
		state := provider.ClaudeCheckpoint{Key: provider.ClaudeKeyFor(r), SessionID: sessionID, OpenState: "confirmed",
			Inputs: []provider.ClaudeInputReceipt{{Target: r.Target, SessionID: sessionID, UUID: "33333333-3333-4333-8333-333333333333", Delivery: "accepted"}}}
		_, err = h.s.SaveClaude(t.Context(), r, state, "input")
	} else {
		state := provider.CodexCheckpoint{Key: provider.CodexKeyFor(r), ThreadID: sessionID, OpenState: "opened", OpenMethod: "thread/resume", OpenRequestID: "\"original-wire\"",
			Inputs: []provider.CodexInputReceipt{{Target: r.Target, ThreadID: sessionID, Method: "turn/start", TurnID: "turn-router", RPCID: "\"original-input\"", Attempt: 1, Delivery: "accepted"}},
			Turns:  []provider.CodexTurn{{ID: "turn-router", Status: "completed"}}}
		_, err = h.s.SaveCodex(t.Context(), r, state, "input")
	}
	must(t, err)
	return store.RoleSession{Request: r, SessionID: sessionID, ClientVersion: version, Resume: true}
}

func TestSessionProviderSessionCannotBeSharedByActiveRoles(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	router := bridgeRouterRole(t, h, h.role.SessionID)
	var launches atomic.Int32
	supervisor, err := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncher(t, bridgeInit(), false, &launches))
	must(t, err)
	session, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	must(t, err)
	bridgeCleanup(t, session)
	other, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: router})
	if other != nil {
		_ = other.Close()
	}
	if !errors.Is(err, runner.ErrSessionBusy) || launches.Load() != 1 {
		t.Fatal("同一供应商会话被两活动角色共用", err, launches.Load())
	}
	bridgeNoEffect(t, h, session)
}

func bridgeClosed(t *testing.T, session *runner.Session) {
	t.Helper()
	select {
	case <-session.Bridge().Done():
	case <-time.After(4 * time.Second):
		t.Fatal("实际 stdio 中断或超限未在界内阻断")
	}
}

func bridgeCleanup(t *testing.T, session *runner.Session) {
	t.Helper()
	trace, _ := bridgeCurrent.Load(session.Directory())
	if trace != nil {
		d := trace.(*bridgeTrace)
		d.mu.Lock()
		d.bridge = session.Bridge()
		d.mu.Unlock()
	}
	t.Cleanup(func() {
		if t.Failed() && trace != nil {
			t.Log("before-close", trace.(*bridgeTrace).summary())
		}
		_ = session.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := session.Wait(ctx); err != nil {
			t.Error("所属测试进程没有退出", err)
		}
	})
}

func TestBridgeActualStdioRejectsInvalidLifecycleAndFrames(t *testing.T) {
	badInit := func(version string, caps any) bridgeStep {
		return bridgeStep{Frame: bridgeFrame(9, "initialize", map[string]any{"protocolVersion": version,
			"capabilities": caps, "clientInfo": map[string]any{"name": "fixture", "version": "1"}}), Reply: true}
	}
	cases := []struct {
		name   string
		steps  []bridgeStep
		closed bool
	}{
		{"before-initialize", []bridgeStep{bridgeOperation(1, "unapproved", protocol.Read, strings.Repeat("a", 40), "")}, false},
		{"premature-initialized", []bridgeStep{{Frame: bridgeFrame(nil, "notifications/initialized", nil)}}, true},
		{"unsupported-version", []bridgeStep{badInit("2099-01-01", map[string]any{}), {Frame: bridgeFrame(nil, "notifications/initialized", nil)}}, true},
		{"unknown-capability", []bridgeStep{badInit(runner.MCPProtocolVersion, map[string]any{"sampling": map[string]any{}})}, false},
		{"second-initialize", append(bridgeInit(), badInit(runner.MCPProtocolVersion, map[string]any{})), false},
		{"array", []bridgeStep{{Frame: "[]"}}, true},
		{"duplicate-key", []bridgeStep{{Frame: "{\"jsonrpc\":\"2.0\",\"id\":1,\"id\":2,\"method\":\"ping\"}"}}, true},
		{"oversize", []bridgeStep{{Frame: "{\"jsonrpc\":\"2.0\",\"id\":99,\"method\":\"ping\",\"params\":{\"payload\":\"$FILL\"}}", Fill: runner.MaxSessionFrameBytes + 1}}, true},
		{"invalid-utf8", []bridgeStep{{Frame: "invalid", Invalid: true}}, true},
		{"partial-frame", []bridgeStep{{Frame: bridgeFrame(99, "ping", nil), Partial: true}, {Exit: 92}}, true},
		{"unnegotiated-method", append(bridgeInit(), bridgeStep{Frame: bridgeFrame(1, "sampling/createMessage", map[string]any{}), Reply: true}), false},
		{"unnegotiated-notification", append(bridgeInit(), bridgeStep{Frame: bridgeFrame(nil, "notifications/resources/updated", map[string]any{})}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := bridgeSetup(t, "claude", "worker", "accepted")
			session := bridgeStart(t, h, tc.steps, false)
			if tc.closed {
				bridgeClosed(t, session)
			} else {
				bridgeAwait(t, session.Directory(), fmt.Sprintf("step-%d", len(tc.steps)-1))
				data := bridgeAwait(t, session.Directory(), "bridge-transcript.json")
				if !strings.Contains(data, "\"error\"") {
					t.Fatal("非法阶段或能力没有协议错误响应", data)
				}
			}
			count(t, inspect(t, h.loc), "tool_calls", 0)
			bridgeNoEffect(t, h, session)
		})
	}
}

func TestBridgeMCPIDsAndOriginalOperationKeysRemainSeparate(t *testing.T) {
	for _, name := range []string{"same-id", "same-id-other-operation", "same-operation-other-id", "same-operation-other-value", "numeric-and-string-id"} {
		t.Run(name, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "accepted")
			first := bridgeOperation(1, "original-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in")
			next := bridgeOperation(2, "original-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in")
			closed := false
			switch name {
			case "same-id":
				next, closed = first, true
				next.Reply = false
			case "same-id-other-operation":
				next, closed = bridgeOperation(1, "different-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in"), true
				next.Reply = false
			case "same-operation-other-value":
				next = bridgeOperation(2, "original-edit", protocol.Edit, runner.Digest([]byte(original)), "Log in")
			case "numeric-and-string-id":
				next = bridgeOperation("1", "original-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in")
			}
			session := bridgeStart(t, h, append(bridgeInit(), first, next), false)
			call := bridgeAwait(t, session.Directory(), "step-2")
			if call == "" {
				t.Fatal("原操作没有登记")
			}
			if closed {
				bridgeClosed(t, session)
				if !errors.Is(session.Bridge().Err(), runner.ErrBridgeDuplicate) {
					t.Fatal("本连接重用 ID 未拒绝", session.Bridge().Err())
				}
			} else {
				if got := bridgeAwait(t, session.Directory(), "step-3"); got != call {
					t.Fatal("新的 MCP ID 改变了原操作身份", call, got)
				}
			}
			conflicts := 0
			if name == "same-operation-other-value" {
				conflicts = 1
			}
			count(t, inspect(t, h.loc), "operation_conflicts", conflicts)
			count(t, inspect(t, h.loc), "tool_calls", 1)
			count(t, inspect(t, h.loc), "local_receipts", 1)
			bridgeNoEffect(t, h, session)
		})
	}
}

func TestBridgeMalformedCancellationDoesNotCloseConnection(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	steps := append(bridgeInit(),
		bridgeStep{Frame: bridgeFrame(nil, "notifications/cancelled", []any{"malformed"})},
		bridgeStep{Frame: bridgeFrame(nil, "notifications/cancelled", map[string]any{"requestId": "unknown", "reason": "synthetic"})},
		bridgeStep{Frame: bridgeFrame(nil, "notifications/cancelled", map[string]any{"requestId": "init"})},
		bridgeStep{Frame: bridgeFrame(1, "ping", nil), Reply: true})
	session := bridgeStart(t, h, steps, false)
	bridgeAwait(t, session.Directory(), "step-5")
	if session.Bridge().Stats().Cancelled != 0 {
		t.Fatal("畸形、未知或初始化取消被当成有效取消")
	}
	bridgeNoEffect(t, h, session)
}

func TestSessionRejectedProcessWaitDoesNotBlockOrReleaseOwnership(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	var launches atomic.Int32
	base := bridgeLauncher(t, bridgeInit(), false, &launches)
	created := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	launcher := func(ctx context.Context, launch runner.SessionLaunch) (runner.SessionProcess, error) {
		process, err := base(ctx, launch)
		if err != nil {
			return process, err
		}
		process.Identity.Role = "router"
		wait := process.Wait
		process.Wait = func() (int, error) { <-release; return wait() }
		close(created)
		return process, err
	}
	supervisor, err := runner.NewSessionSupervisor(h.s, h.root, launcher)
	must(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
		done <- err
	}()
	// 原 700 ms 只衡量拒绝对 Wait 的依赖，镜像核验与创建另取阶段屏障。
	select {
	case <-created:
	case err := <-done:
		t.Fatal("未完成合成创建", err)
	case <-time.After(5 * time.Second):
		t.Fatal("合成创建超时")
	}
	select {
	case err := <-done:
		if !errors.Is(err, store.ErrRoleSession) {
			t.Fatal("错误进程身份没有阻断", err)
		}
	case <-time.After(700 * time.Millisecond):
		t.Fatal("非法启动器的 Wait 阻塞了受信调用")
	}
	other, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if other != nil {
		_ = other.Close()
	}
	if !errors.Is(err, runner.ErrSessionBusy) || launches.Load() != 1 {
		t.Fatal("尚未确认退出的进程失去了独占", err, launches.Load())
	}
	unblock()
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestSessionDirectoryReplacementBlocksOriginalTools(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	session := bridgeStart(t, h, append(bridgeInit(), bridgeStep{Gate: "request-now"},
		bridgeOperation(1, "unapproved", protocol.Read, h.workspace.Ref().Base, "")), false)
	bridgeAwait(t, session.Directory(), "step-1")
	config := filepath.Join(session.Directory(), "config")
	must(t, os.Rename(config, config+"-old"))
	_, err := runner.AllowSessionRoot(config)
	must(t, err)
	must(t, os.WriteFile(filepath.Join(session.Directory(), "request-now"), []byte("go"), 0600))
	bridgeClosed(t, session)
	count(t, inspect(t, h.loc), "tool_calls", 0)
	bridgeNoEffect(t, h, session)
}

func TestBridgeMultipleWorksAndRolesUseIndependentProcesses(t *testing.T) {
	first := bridgeSetup(t, "claude", "worker", "accepted")
	second := bridgeWork(t, first.loc, first.s, "codex", "worker", "accepted", 2)
	roles := []store.RoleSession{
		first.role,
		bridgeRouterRole(t, first, "44444444-4444-4444-8444-444444444444"),
		second.role,
		bridgeRouterRole(t, second, "thread-router-2"),
	}
	var launches atomic.Int32
	firstCall := ""
	launcher := func(ctx context.Context, launch runner.SessionLaunch) (runner.SessionProcess, error) {
		steps := bridgeInit()
		if launch.Identity.Role == "worker" {
			h := first
			if launch.Identity.WorkID == second.role.Request.Target.WorkID {
				h = second
				steps = append(steps, bridgeStep{Frame: bridgeFrame(88, "tools/call", map[string]any{"name": "sovra_result", "arguments": map[string]any{"call_id": firstCall}}), Reply: true})
			}
			steps = append(steps, bridgeOperation(1, "same-operation", protocol.Read, h.workspace.Ref().Base, ""))
		} else {
			steps = append(steps, bridgeStep{Frame: bridgeFrame(1, "tools/list", nil), Reply: true})
		}
		return bridgeLauncher(t, steps, false, &launches)(ctx, launch)
	}
	supervisor, err := runner.NewSessionSupervisor(first.s, first.root, launcher)
	must(t, err)
	pids, dirs := map[int]bool{}, map[string]bool{}
	for _, role := range roles {
		h := first
		if role.Request.Target.WorkID == second.role.Request.Target.WorkID {
			h = second
		}
		opts := runner.SessionOptions{Role: role}
		if role.Request.Target.Role == "worker" {
			opts.Worker, opts.Workspace = h.w, h.workspace
		}
		session, err := supervisor.Start(t.Context(), opts)
		must(t, err)
		bridgeCleanup(t, session)
		if pids[session.PID()] || dirs[session.Directory()] {
			t.Fatal("同一账本内跨工作或跨角色串用了进程和目录")
		}
		pids[session.PID()], dirs[session.Directory()] = true, true
		if role.Request.Target.Role == "worker" {
			step := "step-2"
			if h.role.Request.Target.WorkID == second.role.Request.Target.WorkID {
				step = "step-3"
			}
			call := bridgeAwait(t, session.Directory(), step)
			result, err := session.Bridge().Execute(t.Context(), call)
			must(t, err)
			if result.Call.Assignment != h.w.Assignment() || string(result.Data) != original || call == firstCall {
				t.Fatal("工具结果串工作或改变了原尝试", result.Call)
			}
			if firstCall == "" {
				firstCall = call
			} else {
				var transcript []struct{ Result struct{ IsError bool } }
				must(t, json.Unmarshal([]byte(bridgeAwait(t, session.Directory(), "bridge-transcript.json")), &transcript))
				if len(transcript) != 3 || !transcript[1].Result.IsError {
					t.Fatal("第二工作读到了第一工作桥的调用")
				}
			}
		} else {
			bridgeAwait(t, session.Directory(), "step-2")
			data := bridgeAwait(t, session.Directory(), "bridge-transcript.json")
			if !strings.Contains(data, "\"tools\":[]") {
				t.Fatal("Router 得到了项目工具", data)
			}
		}
		frame, _ := json.Marshal(map[string]any{"echo": role.Request.Target.WorkID + ":" + role.Request.Target.Role})
		must(t, session.Stream().Send(t.Context(), frame))
		data, err := session.Stream().Receive(t.Context())
		must(t, err)
		if !strings.Contains(string(data), role.Request.Target.WorkID+":"+role.Request.Target.Role) {
			t.Fatal("实际角色流串用")
		}
	}
	if launches.Load() != 4 {
		t.Fatal("没有实际启动四组独立测试进程", launches.Load())
	}
	count(t, inspect(t, first.loc), "tool_calls WHERE state='completed'", 2)
	count(t, inspect(t, first.loc), "local_receipts WHERE state='completed'", 2)
	for _, h := range []bridgeHarness{first, second} {
		data, err := os.ReadFile(filepath.Join(h.dir, "labels.json"))
		must(t, err)
		if string(data) != original {
			t.Fatal("读取操作实际写入工作区")
		}
		usage, err := h.s.Usage(t.Context(), h.role.Request.Target.RequestID)
		must(t, err)
		if usage.Delivery != "not_called" || usage.Business != "unknown" {
			t.Fatal(usage)
		}
	}
}

func TestSessionDirectoryAndClientLocksWorkAcrossSupervisors(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	router := bridgeRouterRole(t, h, h.role.SessionID)
	var launches atomic.Int32
	launcher := bridgeLauncher(t, bridgeInit(), false, &launches)
	first, err := runner.NewSessionSupervisor(h.s, h.root, launcher)
	must(t, err)
	session, err := first.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	must(t, err)
	bridgeCleanup(t, session)
	second, err := runner.NewSessionSupervisor(h.s, h.root, launcher)
	must(t, err)
	for _, opts := range []runner.SessionOptions{{Role: h.role, Worker: h.w, Workspace: h.workspace}, {Role: router}} {
		other, err := second.Start(t.Context(), opts)
		if other != nil {
			_ = other.Close()
		}
		if !errors.Is(err, runner.ErrSessionBusy) || launches.Load() != 1 {
			t.Fatal("另一个监督器绕过了本机独占锁", err, launches.Load())
		}
	}
	bridgeNoEffect(t, h, session)
}

func TestSessionWrongOriginalIdentityNeverLaunches(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	for _, field := range []string{"work", "session", "version", "attempt", "profile", "resume"} {
		t.Run(field, func(t *testing.T) {
			role := h.role.Clone()
			switch field {
			case "work":
				role.Request.Target.WorkID = "another-work"
			case "session":
				role.SessionID = "55555555-5555-4555-8555-555555555555"
			case "version":
				role.ClientVersion = "unsupported"
			case "attempt":
				role.Assignment.AttemptID = "another-attempt"
			case "profile":
				role.Request.Target.ProfileRevision++
			case "resume":
				role.Resume = false
			}
			var launches atomic.Int32
			supervisor, err := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncher(t, bridgeInit(), false, &launches))
			must(t, err)
			if _, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: role, Worker: h.w, Workspace: h.workspace}); err == nil || launches.Load() != 0 {
				t.Fatal("错误的原工作、会话或版本仍启动", err, launches.Load())
			}
		})
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestSessionActualRoleExitDoesNotConfirmTools(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	session := bridgeStart(t, h, append(bridgeInit(), bridgeOperation(1, "original-read", protocol.Read, h.workspace.Ref().Base, "")), false)
	call := bridgeAwait(t, session.Directory(), "step-2")
	must(t, session.Stream().Send(t.Context(), []byte("{\"fixture_exit\":84}")))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	exit, err := session.Wait(ctx)
	must(t, err)
	if !exit.Confirmed || exit.Code != 84 {
		t.Fatal("没有真实角色退出证据", exit)
	}
	state, err := h.s.CallState(t.Context(), call)
	must(t, err)
	if state != "recorded" {
		t.Fatal("角色退出变成了工具终态", state)
	}
	if _, err := session.Bridge().Execute(t.Context(), call); err == nil {
		t.Fatal("退出后新增工具动作")
	}
	bridgeNoEffect(t, h, session)
}

func TestBridgeOutputBackpressureRemainsBoundedAndRoleInputContinues(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	steps := bridgeInit()
	for i := range runner.MaxBridgeRequests + 32 {
		steps = append(steps, bridgeStep{Frame: bridgeFrame(i+1, "tools/list", nil)})
	}
	session := bridgeStart(t, h, steps, false)
	bridgeClosed(t, session)
	if !errors.Is(session.Bridge().Err(), runner.ErrBridgeCapacity) || session.Bridge().Stats().Received < 16 {
		t.Fatal("实际输出背压没有有界阻断", session.Bridge().Err(), session.Bridge().Stats())
	}
	must(t, session.Stream().Send(t.Context(), []byte("{\"echo\":\"桥背压期间的原角色输入\"}")))
	data, err := session.Stream().Receive(t.Context())
	must(t, err)
	if !strings.Contains(string(data), "桥背压期间的原角色输入") {
		t.Fatal("桥背压停止了独立角色接收")
	}
	bridgeNoEffect(t, h, session)
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestSessionActualOutputQueueOverflowBlocksWithoutDroppingAssociation(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	session := bridgeStart(t, h, bridgeInit(), false)
	must(t, session.Stream().Send(t.Context(), []byte("{\"fixture_burst\":64}")))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	// 队列满会关闭角色管道，生产者可能在写本机标记前退出（Linux SIGPIPE）。
	// 等待真实角色退出后再读，既不靠睡眠猜测，也不要求断流进程补标记。
	_, err := session.Wait(ctx)
	must(t, err)
	received := 0
	for {
		data, err := session.Stream().Receive(ctx)
		if err != nil {
			if !errors.Is(err, runner.ErrSessionUnknown) {
				t.Fatal(err)
			}
			break
		}
		var frame struct{ Burst int }
		must(t, json.Unmarshal(data, &frame))
		if frame.Burst != received {
			t.Fatal("超限后静默丢帧或错误重关联", frame.Burst, received)
		}
		received++
	}
	if received != runner.MaxSessionQueue {
		t.Fatal("实际接收队列没有固定上限", received)
	}
	bridgeNoEffect(t, h, session)
}

type bridgeHeldWorker struct {
	*engine.Worker
	entered, release, planning chan struct{}
	fail                       bool
	effects                    atomic.Int32
}

func (w *bridgeHeldWorker) Plan(ctx context.Context, op protocol.Operation) (protocol.Call, error) {
	if op.ID == "waiting-plan" {
		close(w.planning)
		<-ctx.Done()
		return protocol.Call{}, ctx.Err()
	}
	return w.Worker.Plan(ctx, op)
}
func (w *bridgeHeldWorker) Execute(ctx context.Context, receipt protocol.Receipt, effect func() (string, error)) error {
	return w.Worker.Execute(ctx, receipt, func() (string, error) {
		w.effects.Add(1)
		close(w.entered)
		<-w.release
		if w.fail {
			return "", errors.New("synthetic result unknown")
		}
		return effect()
	})
}

func TestBridgeInFlightToolAllowsPingCancelAndLateOriginalFacts(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			h := bridgeSetup(t, "claude", "worker", "accepted")
			worker := &bridgeHeldWorker{Worker: h.w, entered: make(chan struct{}), release: make(chan struct{}), planning: make(chan struct{}), fail: fail}
			var once sync.Once
			release := func() { once.Do(func() { close(worker.release) }) }
			t.Cleanup(release)
			steps := append(bridgeInit(), bridgeOperation(1, "in-flight-read", protocol.Read, h.workspace.Ref().Base, ""),
				bridgeStep{Gate: "tool-started"})
			waiting := bridgeOperation(17, "waiting-plan", protocol.Read, h.workspace.Ref().Base, "")
			waiting.Reply = false
			steps = append(steps, waiting,
				bridgeStep{Frame: bridgeFrame(2, "ping", nil), Reply: true},
				bridgeStep{Frame: bridgeFrame(nil, "notifications/cancelled", map[string]any{"requestId": "17"})},
				bridgeStep{Frame: bridgeFrame(nil, "notifications/cancelled", map[string]any{"requestId": 17})},
				bridgeStep{Frame: bridgeFrame(3, "ping", nil), Reply: true},
				bridgeStep{Gate: "bridge-exit"}, bridgeStep{Exit: 91})
			session := bridgeStartWorker(t, h, steps, false, worker)
			call := bridgeAwait(t, session.Directory(), "step-2")
			done := make(chan error, 1)
			go func() { _, err := session.Bridge().Execute(t.Context(), call); done <- err }()
			select {
			case <-worker.entered:
			case <-time.After(3 * time.Second):
				t.Fatal("原工具没有进入 dispatching")
			}
			must(t, os.WriteFile(filepath.Join(session.Directory(), "tool-started"), []byte("go"), 0600))
			bridgeAwait(t, session.Directory(), "step-8")
			if session.Bridge().Stats().Cancelled != 1 {
				t.Fatal("取消未按 MCP ID 的 JSON 类型关联", session.Bridge().Stats())
			}
			must(t, session.Stream().Send(t.Context(), []byte("{\"echo\":\"工具在途的新要求\"}")))
			data, err := session.Stream().Receive(t.Context())
			must(t, err)
			if !strings.Contains(string(data), "工具在途的新要求") {
				t.Fatal("工具等待阻止角色接收")
			}
			// 原工具等待留在短 write 之外，独立请求仍能写入同一账本。
			writeDone := make(chan error, 1)
			go func() {
				_, err := h.s.RecordUsageRequest(t.Context(), store.WorkRef{TicketID: h.w.Assignment().TicketID},
					provider.UsageRequestInput{RequestID: "independent-request", Role: "worker", RunnerID: "local-1", BindingRevision: 1,
						OperationID: "independent-model", Fingerprint: provider.ClaudeInputFingerprint("独立要求")})
				writeDone <- err
			}()
			select {
			case err := <-writeDone:
				must(t, err)
			case <-time.After(time.Second):
				t.Fatal("工具占用了账本写事务")
			}
			freezeDone := make(chan error, 1)
			if !fail {
				evidence := usageSynthetic(h.role.Request, "late-freeze", "usage")
				evidence.Scope, evidence.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				go func() {
					usage, err := h.s.ReconcileUsage(t.Context(), h.role.Request.Target.RequestID, &evidence)
					if err == nil && !usage.Frozen {
						err = errors.New("原用量差异没有冻结")
					}
					freezeDone <- err
				}()
				select {
				case err := <-freezeDone:
					t.Fatal("原工具已在途时冻结越过了最后接收点", err)
				case <-time.After(30 * time.Millisecond):
				}
			}
			must(t, os.WriteFile(filepath.Join(session.Directory(), "bridge-exit"), []byte("go"), 0600))
			bridgeClosed(t, session)
			state, err := h.s.CallState(t.Context(), call)
			must(t, err)
			if state != "dispatching" {
				t.Fatal("断桥或 MCP 取消提前宣告工具退出", state)
			}
			release()
			err = <-done
			if fail != errors.Is(err, protocol.ErrUnknown) {
				t.Fatal("迟到原事实或未知结果错误", err)
			}
			if !fail {
				must(t, err)
				select {
				case err := <-freezeDone:
					must(t, err)
				case <-time.After(3 * time.Second):
					t.Fatal("最终交付后冻结未提交")
				}
			}
			want := "completed"
			if fail {
				want = "unknown"
			}
			state, err = h.s.CallState(t.Context(), call)
			must(t, err)
			if state != want || worker.effects.Load() != 1 {
				t.Fatal("迟到事实改变原关联或重跑", state, worker.effects.Load())
			}
			if _, err := session.Bridge().Execute(t.Context(), call); !errors.Is(err, runner.ErrBridgeClosed) {
				t.Fatal("断桥重启原工具", err)
			}
			count(t, inspect(t, h.loc), "tool_calls", 1)
			if fail {
				_ = session.Close()
				_, err = session.Wait(t.Context())
				must(t, err)
				reconnected := bridgeStart(t, h, append(bridgeInit(), bridgeOperation(1, "in-flight-read", protocol.Read, h.workspace.Ref().Base, "")), false)
				if same := bridgeAwait(t, reconnected.Directory(), "step-2"); same != call {
					t.Fatal("重连改变未知原操作", same, call)
				}
				if _, err := reconnected.Bridge().Execute(t.Context(), call); !errors.Is(err, protocol.ErrUnknown) {
					t.Fatal("重连重跑未知调用", err)
				}
				count(t, inspect(t, h.loc), "local_receipts WHERE state='completed'", 0)
			}
		})
	}
}

type bridgeBeforeDispatchWorker struct {
	*engine.Worker
	waiting, release chan struct{}
	effects          atomic.Int32
}

func (w *bridgeBeforeDispatchWorker) Execute(ctx context.Context, receipt protocol.Receipt, effect func() (string, error)) error {
	close(w.waiting)
	<-w.release
	return w.Worker.Execute(ctx, receipt, func() (string, error) { w.effects.Add(1); return effect() })
}

func TestBridgeDisconnectBeforeFinalDispatchCreatesZeroEffects(t *testing.T) {
	h := bridgeSetup(t, "claude", "worker", "accepted")
	worker := &bridgeBeforeDispatchWorker{Worker: h.w, waiting: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(worker.release) }) }
	t.Cleanup(release)
	steps := append(bridgeInit(), bridgeOperation(1, "original-edit", protocol.Edit, runner.Digest([]byte(original)), "Sign in"),
		bridgeStep{Gate: "bridge-exit"}, bridgeStep{Exit: 93})
	session := bridgeStartWorker(t, h, steps, false, worker)
	call := bridgeAwait(t, session.Directory(), "step-2")
	done := make(chan error, 1)
	go func() { _, err := session.Bridge().Execute(t.Context(), call); done <- err }()
	select {
	case <-worker.waiting:
	case <-time.After(3 * time.Second):
		t.Fatal("未到达最后工具交付前")
	}
	must(t, os.WriteFile(filepath.Join(session.Directory(), "bridge-exit"), []byte("go"), 0600))
	bridgeClosed(t, session)
	release()
	if err := <-done; err == nil || worker.effects.Load() != 0 {
		t.Fatal("断桥后仍交付新工具", err, worker.effects.Load())
	}
	state, err := h.s.CallState(t.Context(), call)
	must(t, err)
	if state != "recorded" {
		t.Fatal("未交付原操作变成了在途或工具终态", state)
	}
	bridgeNoEffect(t, h, session)
}

func bridgeCodexClient(t *testing.T, h bridgeHarness, session *runner.Session, resume bool) *provider.Codex {
	t.Helper()
	client, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: h.role.Request, ClientVersion: provider.CodexProtocolVersion, Stream: session.Stream(), Journal: h.s})
	must(t, err)
	must(t, client.Initialize(t.Context()))
	_, err = client.Receive(t.Context())
	must(t, err)
	thread := ""
	if resume {
		thread = h.role.SessionID
	}
	must(t, client.OpenThread(t.Context(), thread))
	_, err = client.Receive(t.Context())
	must(t, err)
	return client
}

func bridgeClaudeClient(t *testing.T, h bridgeHarness, session *runner.Session) *provider.Claude {
	t.Helper()
	_, obs := claudeItBinding(h.role.Request.Target.ProfileID)
	client, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: h.role.Request, Stream: session.Stream(), Journal: h.s, Observation: &obs})
	must(t, err)
	must(t, client.Initialize(t.Context()))
	for range 2 {
		_, err = client.Receive(t.Context())
		must(t, err)
	}
	return client
}

func TestBridgeFreshCodexSessionAttachesOnlyOriginalCheckpoint(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	steps := append(bridgeInit(), bridgeStep{Gate: "input-accepted"}, bridgeOperation(1, "original-read", protocol.Read, h.workspace.Ref().Base, ""))
	session := bridgeStart(t, h, steps, false)
	if err := session.AttachOriginal(t.Context()); !errors.Is(err, store.ErrRoleUnknown) {
		t.Fatal("没有原 thread 证据时桥关联了会话", err)
	}
	directory := session.Directory()
	client := bridgeCodexClient(t, h, session, false)
	must(t, session.AttachOriginal(t.Context()))
	must(t, session.AttachOriginal(t.Context()))
	if session.Identity().SessionID != client.Snapshot().ThreadID || session.Identity().WorkID != h.role.Request.Target.WorkID || directory != session.Directory() {
		t.Fatal("首次 thread 没有保持原关联和目录")
	}
	must(t, session.Stream().Send(t.Context(), []byte("{\"fixture_accept\":true}")))
	receipt, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录", "")
	must(t, err)
	event, err := client.Receive(t.Context())
	must(t, err)
	if event.Receipt == nil || event.Receipt.RPCID != receipt.RPCID || event.Receipt.Delivery != "accepted" {
		t.Fatal("首次 Codex 输入没有正向原接收证据", event)
	}
	must(t, os.WriteFile(filepath.Join(session.Directory(), "input-accepted"), []byte("go"), 0600))
	call := bridgeAwait(t, session.Directory(), "step-3")
	if call == "" {
		t.Fatalf("原 thread 取得后桥仍误拒绝首次工具：%+v", session.Bridge().Stats())
	}
	_, err = session.Bridge().Execute(t.Context(), call)
	must(t, err)
	if got := bridgeAwait(t, session.Directory(), "input-count"); got != "1" {
		t.Fatal("桥重发了模型输入", got)
	}
}

func TestBridgeActualSessionStreamsKeepUnknownAcrossProcessRestart(t *testing.T) {
	for _, name := range []string{"codex", "claude"} {
		t.Run(name, func(t *testing.T) {
			h := bridgeSetup(t, name, "worker", "")
			steps := append(bridgeInit(), bridgeStep{Gate: "attempt-tool"}, bridgeOperation(1, "unapproved", protocol.Read, h.workspace.Ref().Base, ""))
			first := bridgeStart(t, h, steps, false)
			originalID := ""
			if name == "codex" {
				client := bridgeCodexClient(t, h, first, false)
				must(t, first.AttachOriginal(t.Context()))
				receipt, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录", "")
				must(t, err)
				originalID, h.role.SessionID = receipt.RPCID, receipt.ThreadID
				replay, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录", "")
				if !errors.Is(err, provider.ErrCodexUnknown) || replay.RPCID != originalID || replay.Delivery != "unknown" {
					t.Fatal("原 Codex 输入未知被重发或换号", replay, err)
				}
			} else {
				client := bridgeClaudeClient(t, h, first)
				receipt, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录")
				must(t, err)
				originalID = receipt.UUID
				replay, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录")
				if !errors.Is(err, provider.ErrClaudeUnknown) || replay.UUID != originalID || replay.Delivery != "unknown" {
					t.Fatal("原 Claude 输入未知被重发或换号", replay, err)
				}
			}
			if got := bridgeAwait(t, first.Directory(), "input-count"); got != "1" {
				t.Fatal("实际模型输入重复", got)
			}
			must(t, os.WriteFile(filepath.Join(first.Directory(), "attempt-tool"), []byte("go"), 0600))
			if call := bridgeAwait(t, first.Directory(), "step-3"); call != "" {
				t.Fatal("未知原输入获准登记工具", call)
			}
			bridgeNoEffect(t, h, first)
			count(t, inspect(t, h.loc), "tool_calls", 0)
			_ = first.Close()
			_, err := first.Wait(t.Context())
			must(t, err)
			h.role.Resume = true
			second := bridgeStart(t, h, bridgeInit(), false)
			if name == "codex" {
				client := bridgeCodexClient(t, h, second, true)
				replay, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录", "")
				if !errors.Is(err, provider.ErrCodexUnknown) || replay.RPCID != originalID || replay.ThreadID != h.role.SessionID {
					t.Fatal("实际进程恢复改变未知原输入", replay, err)
				}
			} else {
				client := bridgeClaudeClient(t, h, second)
				replay, err := client.DeliverInput(t.Context(), h.role.Request, "修复登录")
				if !errors.Is(err, provider.ErrClaudeUnknown) || replay.UUID != originalID || replay.SessionID != h.role.SessionID {
					t.Fatal("实际进程恢复改变未知原输入", replay, err)
				}
			}
			if _, err := os.Stat(filepath.Join(second.Directory(), "input-count")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("恢复后的实际角色进程收到了重发输入", err)
			}
			_ = second.Close()
			_, err = second.Wait(t.Context())
			must(t, err)
			must(t, h.s.Close())
			reopened := start(t, h.loc)
			if name == "codex" {
				state, err := reopened.LoadCodex(t.Context(), provider.CodexKeyFor(h.role.Request))
				must(t, err)
				if len(state.Inputs) != 1 || state.Inputs[0].RPCID != originalID || state.Inputs[0].Delivery != "unknown" || state.Inputs[0].Target != h.role.Request.Target {
					t.Fatal("重开账本丢失原 Codex 未知关联", state)
				}
			} else {
				state, err := reopened.LoadClaude(t.Context(), provider.ClaudeKeyFor(h.role.Request))
				must(t, err)
				if len(state.Inputs) != 1 || state.Inputs[0].UUID != originalID || state.Inputs[0].Delivery != "unknown" || state.Inputs[0].Target != h.role.Request.Target {
					t.Fatal("重开账本丢失原 Claude 未知关联", state)
				}
			}
			var launches atomic.Int32
			supervisor, err := runner.NewSessionSupervisor(reopened, h.root, bridgeLauncher(t, bridgeInit(), false, &launches))
			must(t, err)
			if _, err := supervisor.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace}); err == nil || launches.Load() != 0 {
				t.Fatal("重开账本的旧尝试被当成活动 Worker", err, launches.Load())
			}
		})
	}
}
