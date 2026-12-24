package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"sovra/internal/engine"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 合成探针只在测试二进制的明确入口执行，不发现客户端或读取账号。
func TestB19ProcessFixture(t *testing.T) {
	if len(os.Args) < 6 || !strings.HasPrefix(os.Args[2], "b19-") {
		return
	}
	mode := strings.TrimPrefix(os.Args[2], "b19-")
	if mode == "early" {
		os.Exit(17)
	}
	if mode != "probe" && mode != "role" && mode != "mcp" {
		os.Exit(97)
	}
	checks := map[string]bool{}
	directory, _ := os.Getwd()
	note := func(stage string) {
		err := os.WriteFile(filepath.Join(directory, "b19-last-stage-"+mode), []byte(stage), 0600)
		if err != nil {
			var code syscall.Errno
			_ = errors.As(err, &code)
			fmt.Fprintf(os.Stderr, "b19 stage write failed: %s system=%d\n", stage, code)
			os.Exit(98)
		}
	}
	note("cross-role")
	_, err := os.ReadFile(os.Args[3])
	checks["cross-role"] = errors.Is(err, os.ErrPermission)
	note("network")
	for _, target := range strings.Split(os.Args[4], "|") {
		kind, address, typed := strings.Cut(target, "@")
		if !typed {
			kind, address = "tcp4", target
		}
		conn, networkErr := net.DialTimeout(kind, address, time.Second)
		if networkErr == nil && strings.HasPrefix(kind, "udp") {
			_, networkErr = conn.Write([]byte("unapproved"))
		}
		name := "network"
		if typed {
			name += "-" + kind
		}
		checks[name] = errors.Is(networkErr, syscall.Errno(10013)) || errors.Is(networkErr, windows.ERROR_ACCESS_DENIED)
		if conn != nil {
			_ = conn.Close()
		}
	}
	image, _ := os.Executable()
	note("derived-process")
	child := exec.CommandContext(context.Background(), image, "-test.run=^TestB19EmptyChild$")
	child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = child.Run()
	checks["derived-process"] = errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_CHILD_PROCESS_BLOCKED)
	var wg sync.WaitGroup
	note("runtime-threads")
	ready, release := make(chan struct{}, 4), make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ready <- struct{}{}
			<-release
		}()
	}
	for range 4 {
		<-ready
	}
	checks["runtime-threads"] = true
	close(release)
	wg.Wait()
	b, _ := json.Marshal(checks)
	if mode == "probe" {
		fmt.Println(string(b))
		os.Exit(0)
	}
	dir, err := os.Getwd()
	if err != nil {
		os.Exit(98)
	}
	path := filepath.Join(dir, "kernel-probe-"+mode+".json")
	if os.WriteFile(path+".tmp", b, 0600) != nil || os.Rename(path+".tmp", path) != nil {
		os.Exit(98)
	}
	if len(os.Args) < 8 {
		os.Exit(98)
	}
	if mode == "role" {
		note("role-protocol")
		bridgeProcessFixture(t, "role", os.Args[6], "", os.Args[7])
	} else {
		note("bridge-protocol")
		bridgeProcessFixture(t, "mcp", "", filepath.Join(dir, os.Args[6]), os.Args[7])
	}
}

func TestB19EmptyChild(t *testing.T) {}

func TestB19WindowsNativeBoundary(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer listener.Close()
	input, output, err := os.Pipe()
	must(t, err)
	defer input.Close()
	defer output.Close()
	must(t, windows.SetHandleInformation(windows.Handle(output.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT))
	c := b19Config(t, h, runner.LaunchBusiness, listener.Addr().String(), output.Fd())
	s := b19Start(t, h, c, bridgeInit())
	for _, mode := range []string{"role", "mcp"} {
		var checks map[string]bool
		must(t, json.Unmarshal([]byte(bridgeAwait(t, s.Directory(), "kernel-probe-"+mode+".json")), &checks))
		if len(checks) != 4 {
			t.Fatal("合成边界探针缺项", checks)
		}
		for name, passed := range checks {
			if !passed {
				t.Errorf("系统边界未拒绝 %s/%s", mode, name)
			}
		}
		t.Log("合成边界", mode, checks)
	}
	must(t, s.Close())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	exit, err := s.Wait(ctx)
	must(t, err)
	if !exit.Confirmed || !exit.Role.Confirmed || !exit.Bridge.Confirmed {
		t.Fatal("原角色或桥未退出", exit)
	}
}

func TestB19WindowsNetworkFamiliesAndTransports(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "accepted")
	var received atomic.Int32
	targets := []string{}
	for _, kind := range []string{"tcp4", "tcp6", "udp4", "udp6"} {
		address := "127.0.0.1:0"
		if strings.HasSuffix(kind, "6") {
			address = "[::1]:0"
		}
		ready, done := make(chan struct{}, 4), make(chan struct{})
		if strings.HasPrefix(kind, "tcp") {
			listener, err := net.Listen(kind, address)
			must(t, err)
			address = listener.Addr().String()
			t.Cleanup(func() { _ = listener.Close(); <-done })
			go func() {
				defer close(done)
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					received.Add(1)
					_ = conn.Close()
					ready <- struct{}{}
				}
			}()
		} else {
			packet, err := net.ListenPacket(kind, address)
			must(t, err)
			address = packet.LocalAddr().String()
			t.Cleanup(func() { _ = packet.Close(); <-done })
			go func() {
				defer close(done)
				var b [64]byte
				for {
					_, _, err := packet.ReadFrom(b[:])
					if err != nil {
						return
					}
					received.Add(1)
					ready <- struct{}{}
				}
			}()
		}
		control, err := net.DialTimeout(kind, address, time.Second)
		must(t, err)
		if strings.HasPrefix(kind, "udp") {
			_, err = control.Write([]byte("positive"))
			must(t, err)
		}
		must(t, control.Close())
		select {
		case <-ready:
		case <-time.After(5 * time.Second):
			t.Fatal("独立网络接收端正对照缺证", kind)
		}
		targets = append(targets, kind+"@"+address)
	}
	if received.Load() != 4 {
		t.Fatal("四个网络正对照未实收", received.Load())
	}
	c := b19Config(t, h, runner.LaunchBusiness, strings.Join(targets, "|"), 0)
	s := b19Start(t, h, c, bridgeInit())
	for _, mode := range []string{"role", "mcp"} {
		var checks map[string]bool
		must(t, json.Unmarshal([]byte(bridgeAwait(t, s.Directory(), "kernel-probe-"+mode+".json")), &checks))
		if len(checks) != 7 {
			t.Fatal("四种网络与运行探针缺项", checks)
		}
		for name, passed := range checks {
			if !passed {
				t.Errorf("原生边界未拒绝 %s/%s", mode, name)
			}
		}
	}
	if received.Load() != 4 {
		t.Fatal("受限角色或桥产生了网络接收", received.Load())
	}
}

func b19Config(t *testing.T, h bridgeHarness, purpose runner.LaunchPurpose, address string, leak uintptr) runner.WindowsLaunchConfig {
	t.Helper()
	image, err := b19FixtureImage(t)
	must(t, err)
	data, err := os.ReadFile(image)
	must(t, err)
	outside := filepath.Join(t.TempDir(), "other-role-marker")
	must(t, os.WriteFile(outside, []byte("synthetic"), 0600))
	common := []string{"-test.run=^TestB19ProcessFixture$", "b19-mcp", outside, address, strconv.FormatUint(uint64(leak), 10), "fixture-steps.json", h.role.ClientVersion}
	spec := runner.LaunchSpec{Purpose: purpose, IdentityRoute: h.role.Request.Binding.Profile.Routes[0], RunnerID: h.role.Request.Target.RunnerID, Client: h.role.Request.Target.Client, Role: h.role.Request.Target.Role, ClientVersion: h.role.ClientVersion, ProfileID: h.role.Request.Target.ProfileID, ProfileRevision: h.role.Request.Target.ProfileRevision, IsolationRevision: 1, ImagePath: image, ImageDigest: runner.Digest(data), ConfigDigest: runner.Digest([]byte("synthetic-b19-config")), EvidenceRef: "native-b19", BridgeImagePath: image, BridgeImageDigest: runner.Digest(data), BridgeArgumentsDigest: b19Digest(common), BridgeRevision: 1}
	c := runner.WindowsLaunchConfig{Spec: spec, Root: h.root, RolePrefix: []string{"-test.run=^TestB19ProcessFixture$", "b19-role", outside, address, strconv.FormatUint(uint64(leak), 10), h.role.SessionID, h.role.ClientVersion}, BridgeArguments: common}
	if purpose != runner.LaunchNoAccount {
		c.VerifyEgress = func(_ context.Context, _ runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
			return runner.RunEgressEvidence{Purpose: purpose, HandleRef: handle, Route: spec.IdentityRoute, IdentityReadOnly: true, IdentityConfirmed: true, NoModel: purpose == runner.LaunchIdentity, ReceiverFixed: true, RetryControlled: true, FallbackControlled: true, ProxyControlled: true}, nil
		}
	}
	return c
}
func b19Digest(values []string) string { b, _ := json.Marshal(values); return runner.Digest(b) }
func b19Launcher(t *testing.T, c runner.WindowsLaunchConfig, steps []bridgeStep) runner.ProcessLauncher {
	t.Helper()
	var native runner.ProcessLauncher
	var err error
	if c.Spec.Purpose == runner.LaunchBusiness {
		native, err = local.WindowsRoleLauncher(c)
	} else {
		native, err = local.WindowsInspectionLauncher(c)
	}
	must(t, err)
	return func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		data, _ := json.Marshal(steps)
		if err := os.WriteFile(filepath.Join(in.Directory, "fixture-steps.json"), data, 0600); err != nil {
			return runner.SessionProcess{}, err
		}
		return native(ctx, in)
	}
}
func b19Start(t *testing.T, h bridgeHarness, c runner.WindowsLaunchConfig, steps []bridgeStep) *runner.Session {
	t.Helper()
	launcher := b19Launcher(t, c, steps)
	directory := ""
	v, err := runner.NewSessionSupervisor(h.s, h.root, func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		directory = in.Directory
		return launcher(ctx, in)
	})
	must(t, err)
	options := runner.SessionOptions{Role: h.role}
	if h.role.Request.Target.Role == "worker" {
		options.Worker, options.Workspace = h.w, h.workspace
	}
	s, err := v.Start(t.Context(), options)
	if err != nil {
		var failure *runner.LaunchError
		if errors.As(err, &failure) {
			deadline := time.Now().Add(10 * time.Second)
			for failure.Diagnostic().Cleanup == "pending" && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			t.Log("原生启动诊断", failure.Diagnostic())
		}
		for _, mode := range []string{"role", "mcp"} {
			if data, readErr := os.ReadFile(filepath.Join(directory, "b19-last-stage-"+mode)); readErr == nil {
				t.Log("合成探针最后阶段", mode, string(data))
			}
		}
		t.Fatal(err)
	}
	bridgeCleanup(t, s)
	return s
}

func TestB19WindowsClientProtocolHandshake(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, name := range []string{"router", "worker"} {
			t.Run(client+"/"+name, func(t *testing.T) {
				h := bridgeSetup(t, client, name, "accepted")
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
				must(t, err)
				options := runner.SessionOptions{Role: h.role}
				if name == "worker" {
					options.Worker, options.Workspace = h.w, h.workspace
				}
				s, err := v.Start(t.Context(), options)
				must(t, err)
				bridgeCleanup(t, s)
				_, observation := bindingFixture("original-a")
				observation.Client = client
				observation.ClientVersion = h.role.ClientVersion
				role, err := runner.OpenRole(t.Context(), s, &observation)
				must(t, err)
				if role == nil || s.Identity().SessionID != h.role.SessionID {
					t.Fatal("原生协议未绑定原会话")
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
				t.Log("原生生产适配器初始化和原会话核对通过", client, name)
			})
		}
	}
}

func TestB19WindowsRolesAndBridge(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, role := range []string{"worker", "router"} {
			t.Run(client+"/"+role, func(t *testing.T) {
				h := bridgeSetup(t, client, role, "accepted")
				steps := append(bridgeInit(), bridgeStep{Frame: bridgeFrame("list", "tools/list", nil), Reply: true}, bridgeOperation(1, "native-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, steps))
				must(t, err)
				options := runner.SessionOptions{Role: h.role}
				if role == "worker" {
					options.Worker, options.Workspace = h.w, h.workspace
				}
				s, err := v.Start(t.Context(), options)
				must(t, err)
				bridgeCleanup(t, s)
				b19Probe(t, s, "role")
				b19Probe(t, s, "mcp")
				must(t, s.Stream().Send(t.Context(), []byte(`{"echo":"native-handshake"}`)))
				response, err := s.Stream().Receive(t.Context())
				must(t, err)
				if !strings.Contains(string(response), "native-handshake") {
					t.Fatal("角色握手未实收", string(response))
				}
				call := bridgeAwait(t, s.Directory(), "step-3")
				if role == "worker" {
					_, err = s.Bridge().Execute(t.Context(), call)
					must(t, err)
					_, err = s.Bridge().Execute(t.Context(), call)
					if !errors.Is(err, protocol.ErrConsumed) {
						t.Fatal("工具重放", err)
					}
					count(t, inspect(t, h.loc), "tool_calls WHERE state='completed'", 1)
					data, err := os.ReadFile(filepath.Join(h.dir, "labels.json"))
					must(t, err)
					if string(data) != "{\"login\":\"Sign in\"}\n" {
						t.Fatal("独立工作区实收错误")
					}
				} else {
					if s.Bridge().Stats().Registered != 0 {
						t.Fatal("Router 获取了工具")
					}
					count(t, inspect(t, h.loc), "tool_calls", 0)
					bridgeNoEffect(t, h, s)
				}
				must(t, s.Close())
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				exit, err := s.Wait(ctx)
				must(t, err)
				if !exit.Confirmed || !exit.Role.Confirmed || !exit.Bridge.Confirmed {
					t.Fatal("原端点退出未核清", exit)
				}
			})
		}
	}
}

func TestB19WindowsRevocationAndIdentityLoss(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"revoked", "identity"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "accepted")
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				originalCheck := c.VerifyEgress
				var changed atomic.Bool
				c.VerifyEgress = func(ctx context.Context, in runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
					e, err := originalCheck(ctx, in, handle)
					if changed.Load() {
						e.HandleRef = "different-original-handle"
					}
					return e, err
				}
				steps := append(bridgeInit(), bridgeStep{Gate: "request-now"}, bridgeOperation(1, "native-revocation", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, steps))
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				bridgeAwait(t, s.Directory(), "step-1")
				if mode == "revoked" {
					must(t, h.s.Revoke(t.Context(), h.role.Assignment.TicketID))
					must(t, os.WriteFile(filepath.Join(s.Directory(), "request-now"), []byte("go"), 0600))
					bridgeAwait(t, s.Directory(), "step-3")
				} else {
					changed.Store(true)
					if s.Stream().Send(t.Context(), []byte(`{"echo":"must-not-arrive"}`)) == nil {
						t.Fatal("错误原运行开放输入")
					}
					bridgeClosed(t, s)
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
				bridgeNoEffect(t, h, s)
			})
		}
	}
}

func TestB19WindowsInspectionAndFailure(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "")
			c := b19Config(t, h, runner.LaunchNoAccount, "127.0.0.1:1", 0)
			v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			must(t, err)
			bridgeCleanup(t, s)
			b19Probe(t, s, "role")
			b19Probe(t, s, "mcp")
			frame := `{"id":1,"method":"turn/start","params":{"input":[]}}`
			if client == "claude" {
				frame = `{"type":"user","message":{"role":"user","content":"synthetic"}}`
			}
			if s.Stream().Send(t.Context(), []byte(frame)) == nil {
				t.Fatal("检查用途接受业务正文")
			}
			if _, err := os.Stat(filepath.Join(s.Directory(), "input-count")); !os.IsNotExist(err) {
				t.Fatal("检查阶段产生业务接收", err)
			}
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
	for _, endpoint := range []string{"role", "bridge"} {
		t.Run("early-"+endpoint, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "")
			c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
			if endpoint == "role" {
				c.RolePrefix[1] = "b19-early"
			} else {
				c.BridgeArguments[1] = "b19-early"
				c.Spec.BridgeArgumentsDigest = b19Digest(c.BridgeArguments)
			}
			v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			if s != nil {
				bridgeCleanup(t, s)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				exit, waitErr := s.Wait(ctx)
				must(t, waitErr)
				if !exit.Confirmed || endpoint == "role" && exit.Role.Code != 17 || endpoint == "bridge" && exit.Bridge.Code != 17 {
					t.Fatal("早退原退出遗失", exit)
				}
				if s.Stream().Send(t.Context(), []byte(`{"echo":"early-must-not-arrive"}`)) == nil {
					t.Fatal("早退后开放新输入")
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
				return
			}
			if err == nil {
				t.Fatal("没有原端点或启动错误")
			}
			var failure *runner.LaunchError
			if !errors.As(err, &failure) {
				t.Fatal("早退没有分阶段诊断", err)
			}
			deadline := time.Now().Add(10 * time.Second)
			for failure.Diagnostic().Cleanup == "pending" && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			d := failure.Diagnostic()
			if d.Cleanup != "confirmed" || !d.Exit.Confirmed {
				t.Fatal("部分创建未核清", d)
			}
			if endpoint == "role" && d.Exit.Role.Code != 17 {
				t.Fatal("早退原码遗失", d)
			}
			if endpoint == "bridge" && d.Exit.Bridge.Code != 17 {
				t.Fatal("桥早退原码遗失", d)
			}
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func TestB19WindowsRejectsStartupEnvironment(t *testing.T) {
	for _, key := range []string{"PATH", "SystemRoot", "HTTPS_PROXY", "OPENAI_API_KEY", "NODE_OPTIONS", "__COMPAT_LAYER"} {
		t.Run(key, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "")
			c := b19Config(t, h, runner.LaunchNoAccount, "127.0.0.1:1", 0)
			native := b19Launcher(t, c, bridgeInit())
			launch := func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
				in.Environment = append(in.Environment, key+"=D:/sovra-b19-nonexistent-library.dll")
				return native(ctx, in)
			}
			v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			if s != nil {
				bridgeCleanup(t, s)
				must(t, s.Close())
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = s.Wait(ctx)
				t.Fatal("非核准启动环境已创建原角色")
			}
			if !errors.Is(err, runner.ErrSessionDisabled) {
				t.Fatal("非核准启动环境未在创建前拒绝", err)
			}
			var failure *runner.LaunchError
			if !errors.As(err, &failure) || failure.Diagnostic().Cleanup != "not_created" {
				t.Fatal("环境拒绝仍创建端点", err)
			}
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func b19Probe(t *testing.T, s *runner.Session, mode string) {
	t.Helper()
	var checks map[string]bool
	must(t, json.Unmarshal([]byte(bridgeAwait(t, s.Directory(), "kernel-probe-"+mode+".json")), &checks))
	if len(checks) != 4 {
		t.Fatal("原生系统探针缺项", checks)
	}
	for name, passed := range checks {
		if !passed {
			t.Errorf("原生系统边界失败 %s/%s", mode, name)
		}
	}
}

func TestB19WindowsPinnedImagesAndWrongIdentity(t *testing.T) {
	for _, mode := range []string{"role-image", "bridge-image", "runner", "client", "role", "profile", "revision", "version"} {
		t.Run(mode, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "")
			c := b19Config(t, h, runner.LaunchNoAccount, "127.0.0.1:1", 0)
			path := ""
			if strings.HasSuffix(mode, "-image") {
				path = filepath.Join(t.TempDir(), "registered.exe")
				b, err := os.ReadFile(c.Spec.ImagePath)
				must(t, err)
				must(t, os.WriteFile(path, b, 0600))
				if mode == "role-image" {
					c.Spec.ImagePath = path
				} else {
					c.Spec.BridgeImagePath = path
				}
			}
			native := b19Launcher(t, c, bridgeInit())
			if path != "" {
				must(t, os.WriteFile(path, []byte("synthetic replacement"), 0600))
			}
			v, err := runner.NewSessionSupervisor(h.s, h.root, func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
				switch mode {
				case "runner":
					in.Identity.RunnerID = "wrong-runner"
				case "client":
					in.Identity.Client = "claude"
				case "role":
					in.Identity.Role = "router"
				case "profile":
					in.Identity.ProfileID = "wrong-profile"
				case "revision":
					in.Identity.ProfileRevision++
				case "version":
					in.Identity.ClientVersion = "unsupported"
				}
				return native(ctx, in)
			})
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			if s != nil || err == nil {
				t.Fatal("替换对象或错身份仍开放角色", err)
			}
			var failure *runner.LaunchError
			if !errors.As(err, &failure) || failure.Diagnostic().Cleanup != "not_created" {
				t.Fatal("对象拒绝仍产生进程", err)
			}
			count(t, inspect(t, h.loc), "tool_calls", 0)
		})
	}
}

func TestB19WindowsPartialCreationCleanup(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	c := b19Config(t, h, runner.LaunchNoAccount, "127.0.0.1:1", 0)
	// 参数模板本身有界，加上固定映像路径后超过 Windows 原命令长度上限。
	// 原角色已在暂停态创建，桥创建被内核拒绝；不需要测试专用生产开关。
	c.BridgeArguments = []string{strings.Repeat("x", runner.MaxSessionFrameBytes-1)}
	c.Spec.BridgeArgumentsDigest = b19Digest(c.BridgeArguments)
	v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
	must(t, err)
	s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if s != nil || err == nil {
		t.Fatal("部分创建错误仍开放输入", err)
	}
	var failure *runner.LaunchError
	if !errors.As(err, &failure) {
		t.Fatal("缺原创建诊断", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for failure.Diagnostic().Cleanup == "pending" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	d := failure.Diagnostic()
	if d.Cleanup != "confirmed" || !d.Exit.Confirmed || !d.Exit.Role.Confirmed || d.Exit.Role.Code != 125 || d.SystemCode == 0 {
		t.Fatal("部分创建未清理或原系统码遗失", d)
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestB19WindowsFinalBridgeRevocationAndIdentity(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"revoke", "identity"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "accepted")
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				var changed atomic.Bool
				originalCheck := c.VerifyEgress
				c.VerifyEgress = func(ctx context.Context, in runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
					e, err := originalCheck(ctx, in, handle)
					if changed.Load() {
						e.HandleRef = "different-original-run"
					}
					return e, err
				}
				worker := &launcherBeforeWorker{BridgeWorker: h.w, before: func() {
					if mode == "revoke" {
						must(t, h.s.Revoke(t.Context(), h.role.Assignment.TicketID))
					} else {
						changed.Store(true)
					}
				}}
				steps := append(bridgeInit(), bridgeOperation(1, "native-final", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, steps))
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: worker, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				call := bridgeAwait(t, s.Directory(), "step-2")
				if call == "" {
					t.Fatal("最终边界前未登记原调用")
				}
				if _, err = s.Bridge().Execute(t.Context(), call); err == nil {
					t.Fatal("最终边界没有阻断")
				}
				bridgeNoEffect(t, h, s)
				if s.Bridge().Stats().Executed != 0 {
					t.Fatal("最终边界之后新增动作")
				}
			})
		}
	}
}

func TestB19WindowsParallelOriginalExitAndLateCall(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "accepted")
			other := bridgeWork(t, h.loc, h.s, client, "worker", "accepted", 2)
			other.root = h.root
			steps := append(bridgeInit(), bridgeOperation(1, "native-parallel", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
			hs := []bridgeHarness{h, other}
			registered := map[string]runner.ProcessLauncher{}
			for i, item := range hs {
				c := b19Config(t, item, runner.LaunchBusiness, "127.0.0.1:1", 0)
				c.RolePrefix[2] = filepath.Join(hs[1-i].dir, "labels.json")
				c.BridgeArguments[2] = c.RolePrefix[2]
				c.Spec.BridgeArgumentsDigest = b19Digest(c.BridgeArguments)
				registered[item.role.Request.Target.WorkID] = b19Launcher(t, c, steps)
			}
			v, err := runner.NewSessionSupervisor(h.s, h.root, func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
				launch := registered[in.Identity.WorkID]
				if launch == nil {
					return runner.SessionProcess{}, store.ErrRoleSession
				}
				return launch(ctx, in)
			})
			must(t, err)
			type started struct {
				index int
				s     *runner.Session
				err   error
			}
			ready := make(chan started, 2)
			for i, item := range hs {
				go func() {
					s, err := v.Start(t.Context(), runner.SessionOptions{Role: item.role, Worker: item.w, Workspace: item.workspace})
					ready <- started{i, s, err}
				}()
			}
			sessions := make([]*runner.Session, 2)
			for range hs {
				item := <-ready
				must(t, item.err)
				sessions[item.index] = item.s
				bridgeCleanup(t, item.s)
			}
			if sessions[0].Directory() == sessions[1].Directory() || sessions[0].PID() == sessions[1].PID() {
				t.Fatal("两单复用了角色端点")
			}
			calls := make([]string, 2)
			for i, s := range sessions {
				b19Probe(t, s, "role")
				calls[i] = bridgeAwait(t, s.Directory(), "step-2")
				_, err := s.Bridge().Execute(t.Context(), calls[i])
				must(t, err)
				must(t, s.Stream().Send(t.Context(), []byte(fmt.Sprintf(`{"echo":"work-%d"}`, i))))
				frame, err := s.Stream().Receive(t.Context())
				must(t, err)
				if !strings.Contains(string(frame), fmt.Sprintf("work-%d", i)) {
					t.Fatal("角色输入串单")
				}
			}
			must(t, sessions[0].Stream().Send(t.Context(), []byte(`{"fixture_exit":17}`)))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			exit, err := sessions[0].Wait(ctx)
			must(t, err)
			if !exit.Confirmed || exit.Role.Code != 17 || !exit.Bridge.Confirmed {
				t.Fatal("原进程退出未知", exit)
			}
			if sessions[0].Stream().Send(t.Context(), []byte(`{"echo":"old-original"}`)) == nil {
				t.Fatal("失效的原进程开放输入")
			}
			if _, err := sessions[0].Bridge().Execute(t.Context(), calls[0]); err == nil {
				t.Fatal("迟到调用重放")
			}
			must(t, sessions[1].Stream().Send(t.Context(), []byte(`{"echo":"other-still-original"}`)))
			frame, err := sessions[1].Stream().Receive(t.Context())
			must(t, err)
			if !strings.Contains(string(frame), "other-still-original") {
				t.Fatal("原退出影响另一单")
			}
			count(t, inspect(t, h.loc), "tool_calls WHERE state='completed'", 2)
		})
	}
}

func TestB19WindowsBusinessOnceAndUnknown(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"valid", "received"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				in := rolePreparation(h)
				d, err := engine.Prepare(t.Context(), h.s, in, roleText)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				must(t, s.Stream().Send(t.Context(), []byte(`{"fixture_accept":true}`)))
				role, err := runner.OpenRole(t.Context(), s, in.Observation)
				must(t, err)
				peerMode := ""
				if mode == "received" {
					peerMode = mode
				}
				peer := b16FinalPeer(t, peerMode, "")
				out, err := runner.NewRunModelExit(t.Context(), s, in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
				must(t, err)
				must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
				r, err := role.Dispatch(t.Context(), d, out)
				if mode == "valid" {
					must(t, err)
					if r.State != "sent" || out.Count() != 1 {
						t.Fatal(r, out.Count())
					}
					_, err = role.Receive(t.Context())
					must(t, err)
					must(t, role.Receipt(t.Context(), d.Target))
					if bridgeAwait(t, s.Directory(), "input-count") != "1" {
						t.Fatal("原角色协议输入不是一次")
					}
				} else {
					if r.State != "unknown" || !errors.Is(err, protocol.ErrUnknown) || out.Count() != 0 {
						t.Fatal("缺回执未保留未知", r, err, out.Count())
					}
					if _, err = os.Stat(filepath.Join(s.Directory(), "input-count")); !os.IsNotExist(err) {
						t.Fatal("未知后回放原输入", err)
					}
					u, err := h.s.Usage(t.Context(), d.Target.RequestID)
					must(t, err)
					if u.Delivery != "possible" || u.Business != "unknown" {
						t.Fatal(u)
					}
				}
				peer.count(t, "model", 1, d.Target.RequestID)
				_, _ = role.Dispatch(t.Context(), d, out)
				peer.count(t, "model", 1, d.Target.RequestID)
				if mode == "received" {
					must(t, s.Close())
					_, err = s.Wait(t.Context())
					must(t, err)
					must(t, h.s.Close())
					reopened, err := store.Open(t.Context(), h.loc)
					must(t, err)
					t.Cleanup(func() { _ = reopened.Close() })
					u, err := reopened.Usage(t.Context(), d.Target.RequestID)
					must(t, err)
					if u.Delivery != "possible" {
						t.Fatal("重开丢失原占用", u)
					}
					retry := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { t.Fatal("未知重投触发新观测"); return in, roleText })
					_, _ = engine.Send(t.Context(), reopened, d, retry)
					if retry.Count() != 0 {
						t.Fatal("未知在重开后重放")
					}
					peer.count(t, "model", 1, d.Target.RequestID)
				}
			})
		}
	}
}

func TestB19WindowsModelRunBindingAtFinalReceiver(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"identity-conflict", "retry-uncontrolled", "proxy-changed", "revoked"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				in := rolePreparation(h)
				d, err := engine.Prepare(t.Context(), h.s, in, roleText)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				var changed atomic.Bool
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				originalCheck := c.VerifyEgress
				c.VerifyEgress = func(ctx context.Context, in runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
					e, err := originalCheck(ctx, in, handle)
					if changed.Load() {
						switch mode {
						case "identity-conflict":
							e.Route.AccountRef = "other-account"
						case "retry-uncontrolled":
							e.RetryControlled = false
						case "proxy-changed":
							e.ProxyControlled = false
						}
					}
					return e, err
				}
				launch := b19Launcher(t, c, bridgeInit())
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				peer := b16FinalPeer(t, "", "")
				out, err := runner.NewRunModelExit(t.Context(), s, in.Allowed[0], func() (store.Preparation, string) {
					if mode == "revoked" {
						must(t, h.s.Revoke(t.Context(), in.Ref.TicketID))
					} else {
						changed.Store(true)
					}
					return in, roleText
				})
				must(t, err)
				must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
				result, err := engine.Send(t.Context(), h.s, d, out)
				if result.State == "sent" || out.Count() != 0 {
					peer.count(t, "model", 0, d.Target.RequestID)
					t.Fatal("未核原启动身份仍向最终接收方发送", result, err, out.Count())
				}
				peer.count(t, "model", 0, d.Target.RequestID)
			})
		}
	}
}

func TestB19WindowsUncontrolledStartup(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"identity", "route", "retry", "fallback", "proxy"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				c := b19Config(t, h, runner.LaunchBusiness, "127.0.0.1:1", 0)
				originalCheck := c.VerifyEgress
				c.VerifyEgress = func(ctx context.Context, in runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
					e, err := originalCheck(ctx, in, handle)
					switch mode {
					case "identity":
						e.IdentityConfirmed = false
					case "route":
						e.Route.AccountRef = "wrong-account"
					case "retry":
						e.RetryControlled = false
					case "fallback":
						e.FallbackControlled = false
					case "proxy":
						e.ProxyControlled = false
					}
					return e, err
				}
				v, err := runner.NewSessionSupervisor(h.s, h.root, b19Launcher(t, c, bridgeInit()))
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				if s != nil || !errors.Is(err, runner.ErrSessionDisabled) {
					t.Fatal("不可约束角色仍开放输入", err)
				}
				var failure *runner.LaunchError
				if !errors.As(err, &failure) {
					t.Fatal(err)
				}
				deadline := time.Now().Add(10 * time.Second)
				for failure.Diagnostic().Cleanup == "pending" && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond)
				}
				if failure.Diagnostic().Cleanup != "confirmed" {
					t.Fatal("不可控启动未核清原退出", failure.Diagnostic())
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
			})
		}
	}
}
