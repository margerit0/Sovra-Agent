package integration_test

import (
	"context"
	"debug/elf"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/runner"
)

func b18Digest(values []string) string { b, _ := json.Marshal(values); return runner.Digest(b) }

func init() {
	if len(os.Args) == 2 && os.Args[1] == "--sovra-linux-launcher" {
		if err := runner.LinuxLauncherChild(); err != nil {
			fmt.Fprintln(os.Stderr, "合成协调入口失败")
			os.Exit(125)
		}
		os.Exit(0)
	}
}

// 只在 *_test.go 选择合成角色。生产协调程序及启动器不识别测试模式。
func TestB18ProcessFixture(t *testing.T) {
	if len(os.Args) < 5 || !strings.HasPrefix(os.Args[2], "b18-") {
		return
	}
	mode := strings.TrimPrefix(os.Args[2], "b18-")
	if mode == "early-role" {
		os.Exit(17)
	}
	dir, err := os.Getwd()
	if err != nil {
		os.Exit(98)
	}
	outside := os.Args[3]
	results := map[string]bool{}
	_, err = os.ReadFile(outside)
	results["cross-role"] = os.IsNotExist(err) || errors.Is(err, os.ErrPermission)
	_, err = os.Stat("/mnt/d")
	results["host-mount"] = os.IsNotExist(err)
	_, err = os.Stat("/proc/sys/fs/binfmt_misc/WSLInterop")
	results["interop"] = os.IsNotExist(err)
	for name, family := range map[string]int{"ipv4": unix.AF_INET, "ipv6": unix.AF_INET6, "unix-proxy": unix.AF_UNIX} {
		fd, err := unix.Socket(family, unix.SOCK_STREAM, 0)
		results[name] = errors.Is(err, unix.EPERM)
		if err == nil {
			unix.Close(fd)
		}
	}
	defaultErr := exec.Command("/image").Run()
	derived := exec.Command("/image")
	derived.Stdin, derived.Stdout, derived.Stderr = os.Stdin, os.Stdout, os.Stderr
	derivedErr := derived.Run()
	results["derived-process"] = errors.Is(derivedErr, unix.EPERM)
	_, _, ipcCode := unix.Syscall(unix.SYS_SHMGET, 0, 4096, 0600|01000)
	results["shared-ipc"] = ipcCode == unix.EPERM
	diagnostic, _ := json.Marshal(map[string]string{"default-descriptors": fmt.Sprint(defaultErr), "explicit-descriptors": fmt.Sprint(derivedErr)})
	if os.WriteFile(filepath.Join(dir, "kernel-derived-"+mode+".json"), diagnostic, 0600) != nil {
		os.Exit(98)
	}
	results["unshare"] = errors.Is(unix.Unshare(unix.CLONE_NEWNS), unix.EPERM)
	results["mount"] = errors.Is(unix.Mount("none", "/", "tmpfs", 0, ""), unix.EPERM)
	_, _, code := unix.Syscall(unix.SYS_IO_URING_SETUP, 0, 0, 0)
	results["io-uring"] = code == unix.EPERM
	script := filepath.Join(dir, "unapproved-exec")
	if os.WriteFile(script, []byte("#!/image\n"), 0700) != nil {
		os.Exit(98)
	}
	results["writable-noexec"] = errors.Is(unix.Exec(script, []string{script}, os.Environ()), unix.EACCES)
	var wg sync.WaitGroup
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			started <- struct{}{}
			<-release
		}()
	}
	for range 4 {
		<-started
	}
	results["runtime-threads"] = true
	close(release)
	wg.Wait()
	b, _ := json.Marshal(results)
	if os.WriteFile(filepath.Join(dir, "kernel-probe-"+mode+".json"), b, 0600) != nil {
		os.Exit(98)
	}
	if mode == "role" {
		os.Setenv("SOVRA_T029_FIXTURE", "role")
		os.Setenv("SOVRA_T029_SESSION", os.Args[4])
		if len(os.Args) > 5 {
			os.Setenv("SOVRA_T041_CODEX_VERSION", os.Args[5])
		}
	} else {
		os.Setenv("SOVRA_T029_FIXTURE", "mcp")
		os.Setenv("SOVRA_T029_STEPS_FILE", filepath.Join(dir, os.Args[4]))
	}
	TestBridgeProcessFixture(t)
}

func b18Runtime(t *testing.T, image string) []runner.LinuxRuntimeFile {
	t.Helper()
	f, err := elf.Open(image)
	must(t, err)
	defer f.Close()
	destinations := []string{}
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			b := make([]byte, p.Filesz)
			_, err = p.ReadAt(b, 0)
			must(t, err)
			destinations = append(destinations, strings.TrimRight(string(b), "\x00"))
		}
	}
	libraries, err := f.ImportedLibraries()
	must(t, err)
	for _, name := range libraries {
		found := ""
		for _, dir := range []string{"/lib/x86_64-linux-gnu", "/usr/lib/x86_64-linux-gnu", "/lib64", "/usr/lib64"} {
			candidate := filepath.Join(dir, name)
			if _, err := os.Stat(candidate); err == nil {
				found = candidate
				break
			}
		}
		if found == "" {
			t.Fatal("合成 ELF 缺公开运行库", name)
		}
		destinations = append(destinations, found)
	}
	result := []runner.LinuxRuntimeFile{}
	for _, target := range destinations {
		source, err := filepath.EvalSymlinks(target)
		must(t, err)
		b, err := os.ReadFile(source)
		must(t, err)
		result = append(result, runner.LinuxRuntimeFile{Source: source, Destination: target, Digest: runner.Digest(b)})
	}
	return result
}

func b18Config(t *testing.T, h bridgeHarness, purpose runner.LaunchPurpose) runner.LinuxLaunchConfig {
	t.Helper()
	image, err := os.Executable()
	must(t, err)
	b, err := os.ReadFile(image)
	must(t, err)
	outside := filepath.Join(t.TempDir(), "other-role-marker")
	must(t, os.WriteFile(outside, []byte("synthetic"), 0600))
	bridgeArgs := []string{"-test.run=^TestB18ProcessFixture$", "b18-mcp", outside, "fixture-steps.json"}
	spec := runner.LaunchSpec{Purpose: purpose, IdentityRoute: h.role.Request.Binding.Profile.Routes[0], RunnerID: h.role.Request.Target.RunnerID, Client: h.role.Request.Target.Client, Role: h.role.Request.Target.Role, ClientVersion: h.role.ClientVersion, ProfileID: h.role.Request.Target.ProfileID, ProfileRevision: h.role.Request.Target.ProfileRevision, IsolationRevision: 1, ImagePath: image, ImageDigest: runner.Digest(b), ConfigDigest: runner.Digest([]byte("synthetic-b18-config")), EvidenceRef: "native-b18", BridgeImagePath: image, BridgeImageDigest: runner.Digest(b), BridgeArgumentsDigest: b18Digest(bridgeArgs), BridgeRevision: 1}
	c := runner.LinuxLaunchConfig{Spec: spec, Root: h.root, HostImagePath: image, HostImageDigest: runner.Digest(b), RolePrefix: []string{"-test.run=^TestB18ProcessFixture$", "b18-role", outside, h.role.SessionID, h.role.ClientVersion}, BridgeArguments: bridgeArgs, RuntimeFiles: b18Runtime(t, image)}
	if purpose != runner.LaunchNoAccount {
		c.VerifyEgress = func(_ context.Context, in runner.SessionLaunch, handle string) (runner.RunEgressEvidence, error) {
			return runner.RunEgressEvidence{Purpose: purpose, HandleRef: handle, Route: spec.IdentityRoute, IdentityReadOnly: true, IdentityConfirmed: true, NoModel: purpose == runner.LaunchIdentity, ReceiverFixed: true, RetryControlled: true, FallbackControlled: true, ProxyControlled: true}, nil
		}
	}
	return c
}

func b18Launcher(t *testing.T, c runner.LinuxLaunchConfig, steps []bridgeStep) runner.ProcessLauncher {
	t.Helper()
	var native runner.ProcessLauncher
	var err error
	if c.Spec.Purpose == runner.LaunchBusiness {
		native, err = local.LinuxRoleLauncher(c)
	} else {
		native, err = local.LinuxInspectionLauncher(c)
	}
	must(t, err)
	return func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		b, _ := json.Marshal(steps)
		if err := os.WriteFile(filepath.Join(in.Directory, "fixture-steps.json"), b, 0600); err != nil {
			return runner.SessionProcess{}, err
		}
		return native(ctx, in)
	}
}

func b18Probe(t *testing.T, s *runner.Session, mode string) {
	t.Helper()
	raw := bridgeAwait(t, s.Directory(), "kernel-probe-"+mode+".json")
	var checks map[string]bool
	must(t, json.Unmarshal([]byte(raw), &checks))
	if len(checks) != 13 {
		t.Fatal("原生限制探针缺项", checks)
	}
	for name, passed := range checks {
		if !passed {
			t.Error("原生限制失败", mode, name)
		}
	}
	t.Logf("原生 %s：%d 项限制/运行对照通过", mode, len(checks))
	t.Log("派生探针", bridgeAwait(t, s.Directory(), "kernel-derived-"+mode+".json"))
}

func TestB18LinuxRevocationAndIdentityLoss(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"revoked", "identity"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "accepted")
				c := b18Config(t, h, runner.LaunchBusiness)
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
				v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, steps))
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

func TestB18LinuxParallelOriginalExitAndLateCall(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "accepted")
			other := bridgeWork(t, h.loc, h.s, client, "worker", "accepted", 2)
			other.root = h.root
			c := b18Config(t, h, runner.LaunchBusiness)
			c.RolePrefix[2] = filepath.Join(other.dir, "labels.json")
			c.BridgeArguments[2] = c.RolePrefix[2]
			c.Spec.BridgeArgumentsDigest = b18Digest(c.BridgeArguments)
			steps := append(bridgeInit(), bridgeOperation(1, "native-parallel", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
			v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, steps))
			must(t, err)
			hs := []bridgeHarness{h, other}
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
				b18Probe(t, s, "role")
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

func TestB18LinuxPinnedHostReplacement(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	c := b18Config(t, h, runner.LaunchNoAccount)
	host := filepath.Join(t.TempDir(), "registered-host")
	data, err := os.ReadFile(c.HostImagePath)
	must(t, err)
	must(t, os.WriteFile(host, data, 0500))
	c.HostImagePath = host
	launch := b18Launcher(t, c, bridgeInit())
	must(t, os.Chmod(host, 0700))
	must(t, os.WriteFile(host, []byte("replacement"), 0500))
	v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
	must(t, err)
	s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if s != nil || err == nil {
		t.Fatal("替换协调镜像仍启动")
	}
	var failure *runner.LaunchError
	if !errors.As(err, &failure) || failure.Diagnostic().Cleanup != "not_created" {
		t.Fatal("替换镜像产生了进程或未知清理", err)
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestB18LinuxExecSystemCode(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	c := b18Config(t, h, runner.LaunchNoAccount)
	if len(c.RuntimeFiles) == 0 {
		t.Fatal("本项需带动态加载器的无账号测试 ELF")
	}
	c.RuntimeFiles = nil
	v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, bridgeInit()))
	must(t, err)
	s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if s != nil || err == nil {
		t.Fatal("缺加载器仍开放输入")
	}
	var failure *runner.LaunchError
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for failure.Diagnostic().Cleanup == "pending" && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	d := failure.Diagnostic()
	if d.Stage != "linux_exec" || d.SystemCode != int(unix.ENOENT) || d.Cleanup != "confirmed" || !d.Exit.Confirmed {
		t.Fatal("exec 原系统码或退出遗失", d)
	}
}

// 原生旅程也经过两款生产适配器的初始化及原会话核对，不以 echo 代替。
func TestB18LinuxClientProtocolHandshake(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, name := range []string{"router", "worker"} {
			t.Run(client+"/"+name, func(t *testing.T) {
				h := bridgeSetup(t, client, name, "accepted")
				c := b18Config(t, h, runner.LaunchBusiness)
				v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, bridgeInit()))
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

func TestB18LinuxRejectsStartupEnvironment(t *testing.T) {
	for _, key := range []string{"LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "HTTPS_PROXY", "OPENAI_API_KEY"} {
		t.Run(key, func(t *testing.T) {
			h := bridgeSetup(t, "codex", "worker", "")
			c := b18Config(t, h, runner.LaunchNoAccount)
			native := b18Launcher(t, c, bridgeInit())
			launch := func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
				in.Environment = append(in.Environment, key+"=/sovra-b18-nonexistent-library.so")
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

func TestB18LinuxRolesAndBridge(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, role := range []string{"worker", "router"} {
			t.Run(client+"/"+role, func(t *testing.T) {
				h := bridgeSetup(t, client, role, "accepted")
				steps := append(bridgeInit(), bridgeStep{Frame: bridgeFrame("list", "tools/list", nil), Reply: true}, bridgeOperation(1, "native-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				c := b18Config(t, h, runner.LaunchBusiness)
				v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, steps))
				must(t, err)
				options := runner.SessionOptions{Role: h.role}
				if role == "worker" {
					options.Worker, options.Workspace = h.w, h.workspace
				}
				s, err := v.Start(t.Context(), options)
				must(t, err)
				bridgeCleanup(t, s)
				b18Probe(t, s, "role")
				b18Probe(t, s, "mcp")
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

func TestB18LinuxInspectionAndFailure(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "")
			c := b18Config(t, h, runner.LaunchNoAccount)
			v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, bridgeInit()))
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			must(t, err)
			bridgeCleanup(t, s)
			b18Probe(t, s, "role")
			b18Probe(t, s, "mcp")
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
			c := b18Config(t, h, runner.LaunchBusiness)
			if endpoint == "role" {
				c.RolePrefix[1] = "b18-early-role"
			} else {
				c.BridgeArguments[1] = "b18-early-role"
				c.Spec.BridgeArgumentsDigest = b18Digest(c.BridgeArguments)
			}
			v, err := runner.NewSessionSupervisor(h.s, h.root, b18Launcher(t, c, bridgeInit()))
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			if s != nil || err == nil {
				t.Fatal("早退角色开放", err)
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
