package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"sovra/internal/runner"
)

func launcherOriginal(t *testing.T, h bridgeHarness, create runner.ProcessLauncher, change func(*runner.ProcessEvidence)) runner.ProcessLauncher {
	return launcherPurpose(t, h, create, runner.LaunchBusiness, change)
}
func launcherPurpose(t *testing.T, h bridgeHarness, create runner.ProcessLauncher, purpose runner.LaunchPurpose, change func(*runner.ProcessEvidence)) runner.ProcessLauncher {
	t.Helper()
	image, err := os.Executable()
	must(t, err)
	data, err := os.ReadFile(image)
	must(t, err)
	id := h.role.Request.Target
	spec := runner.LaunchSpec{RunnerID: id.RunnerID, Client: id.Client, Role: id.Role, ClientVersion: h.role.ClientVersion,
		ProfileID: id.ProfileID, ProfileRevision: id.ProfileRevision, IsolationRevision: 1, ImagePath: image, ImageDigest: runner.Digest(data), ConfigDigest: runner.Digest([]byte("synthetic-config")), EvidenceRef: "synthetic-original"}
	digest := func(v []string) string { b, _ := json.Marshal(v); return runner.Digest(b) }
	spec.Purpose = purpose
	if purpose != runner.LaunchNoAccount {
		spec.IdentityRoute = h.role.Request.Binding.Profile.Routes[0]
	}
	spec.BridgeImagePath, spec.BridgeImageDigest, spec.BridgeArgumentsDigest, spec.BridgeRevision = image, spec.ImageDigest, digest([]string{"-test.run=^TestBridgeProcessFixture$"}), 1
	created := fmt.Sprintf("original:%d", time.Now().UnixNano())
	launch, err := runner.NewTrustedLauncher(spec, create, func(_ context.Context, in runner.SessionLaunch, p runner.SessionProcess) (runner.ProcessEvidence, error) {
		e := runner.ProcessEvidence{Identity: p.Identity, PID: p.PID, HandleRef: fmt.Sprintf("%s:%d", created, p.PID), ImageDigest: spec.ImageDigest, ConfigDigest: spec.ConfigDigest, Directory: in.Directory, EnvironmentDigest: digest(in.Environment), ArgumentsDigest: digest(in.Arguments), IsolationRevision: 1, Restricted: true, Running: true}
		launcherBridgeEvidence(&e, p, spec, created)
		if change != nil {
			change(&e)
		}
		return e, nil
	})
	must(t, err)
	return launch
}
func launcherBridgeEvidence(e *runner.ProcessEvidence, p runner.SessionProcess, spec runner.LaunchSpec, created string) {
	e.BridgeIdentity, e.BridgePID, e.BridgeRolePID = p.Identity, p.BridgePID, p.PID
	e.BridgeHandleRef, e.BridgeRoleHandleRef = fmt.Sprintf("bridge:%s:%d", created, p.BridgePID), e.HandleRef
	e.RolePipeRef, e.BridgePipeRef = fmt.Sprintf("role-pipe:%s", created), fmt.Sprintf("bridge-pipe:%s", created)
	e.BridgeImageDigest, e.BridgeArgumentsDigest, e.BridgeRevision = spec.BridgeImageDigest, spec.BridgeArgumentsDigest, spec.BridgeRevision
	e.BridgeRunning, e.BuiltinToolsDisabled = true, true
	e.Egress = runner.RunEgressEvidence{Purpose: spec.Purpose, HandleRef: e.HandleRef, Route: spec.IdentityRoute, IdentityReadOnly: true, IdentityConfirmed: spec.Purpose != runner.LaunchNoAccount, NoModel: spec.Purpose != runner.LaunchBusiness, NetworkDisabled: spec.Purpose == runner.LaunchNoAccount, ReceiverFixed: true, RetryControlled: true, FallbackControlled: true, ProxyControlled: true}
}

func TestLauncherTrustedHandshakeAndChangedIdentity(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"valid", "handle", "config", "early-exit"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				var launches atomic.Int32
				var changed atomic.Bool
				launch := launcherOriginal(t, h, bridgeLauncher(t, bridgeInit(), false, &launches), func(e *runner.ProcessEvidence) {
					if !changed.Load() {
						return
					}
					switch mode {
					case "handle":
						e.HandleRef = "other:creation"
					case "config":
						e.ConfigDigest = runner.Digest([]byte("other"))
					case "early-exit":
						e.Running = false
					}
				})
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				changed.Store(true)
				err = s.Stream().Send(t.Context(), []byte(`{"echo":"trusted-handshake"}`))
				if mode == "valid" {
					must(t, err)
					frame, err := s.Stream().Receive(t.Context())
					must(t, err)
					if !strings.Contains(string(frame), "trusted-handshake") || bridgeAwait(t, s.Directory(), "echo-count") != "1" {
						t.Fatal("正常握手未实收一次", string(frame))
					}
				} else {
					if err == nil {
						t.Fatal("替换后收到首个输入")
					}
					if _, err := os.Stat(filepath.Join(s.Directory(), "echo-count")); !os.IsNotExist(err) {
						t.Fatal("错误对象实收握手", err)
					}
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
			})
		}
	}
}

func TestLauncherActualEarlyExitBeforeInput(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	var launches atomic.Int32
	v, err := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncherMode(t, bridgeInit(), false, "early-role", &launches))
	must(t, err)
	s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	must(t, err)
	bridgeCleanup(t, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exit, err := s.Wait(ctx)
	must(t, err)
	d := s.Diagnostic()
	if !exit.Confirmed || exit.Code != 17 || d.Stage != "before_input_exit" || d.Cleanup != "confirmed" || strings.Contains(fmt.Sprint(d), "synthetic-private") {
		t.Fatal("实际早退缺有限诊断", exit, d)
	}
	if err := s.Stream().Send(ctx, []byte(`{"echo":"after-early-exit"}`)); err == nil {
		t.Fatal("实际早退后开放首个输入")
	}
	if _, err := os.Stat(filepath.Join(s.Directory(), "echo-count")); !os.IsNotExist(err) {
		t.Fatal("早退后收到输入", err)
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestLauncherEarlyFailureDiagnostic(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	var launches atomic.Int32
	base := bridgeLauncher(t, bridgeInit(), false, &launches)
	launch := func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		p, err := base(ctx, in)
		must(t, err)
		return p, &os.PathError{Op: "start", Path: "synthetic-secret-path", Err: syscall.EACCES}
	}
	v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
	must(t, err)
	_, err = v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if err == nil || !strings.Contains(fmt.Sprint(err), "permission_denied") || strings.Contains(fmt.Sprint(err), "synthetic-secret") {
		t.Fatalf("早退未保留脱敏错误类别：%v", err)
	}
	var failure *runner.LaunchError
	if !errors.As(err, &failure) {
		t.Fatal("缺少独立诊断", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for failure.Diagnostic().Cleanup != "confirmed" && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	d := failure.Diagnostic()
	if d.Problem != "permission_denied" || !d.Exit.Confirmed || d.Cleanup != "confirmed" {
		t.Fatal("部分启动没有取原退出与清理", d)
	}
	count(t, inspect(t, h.loc), "tool_calls", 0)
}

func TestLauncherUnknownWaitRetainsOwnership(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	var launches atomic.Int32
	base := bridgeLauncher(t, bridgeInit(), false, &launches)
	launch := func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		p, err := base(ctx, in)
		must(t, err)
		wait := p.Wait
		var original runner.ProcessExit
		p.Wait = func() (int, error) {
			code, _ := wait()
			original = runner.ProcessExit{Code: code, Confirmed: true}
			original.Role, original.Bridge = p.ExitEvidence()
			return -1, errors.New("synthetic wait unknown")
		}
		p.LookupExit = func(context.Context) (runner.ProcessExit, error) { return original, nil }
		return p, nil
	}
	v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
	must(t, err)
	opts := runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace}
	s, err := v.Start(t.Context(), opts)
	must(t, err)
	must(t, s.Close())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exit, err := s.Wait(ctx)
	if exit.Confirmed || !errors.Is(err, runner.ErrSessionUnknown) {
		t.Fatalf("未知等待被当成退出证明：%+v %v", exit, err)
	}
	other, err := v.Start(t.Context(), opts)
	if other != nil {
		_ = other.Close()
	}
	if !errors.Is(err, runner.ErrSessionBusy) || launches.Load() != 1 {
		t.Fatal("未知退出释放独占", err, launches.Load())
	}
	_, err = s.ReconcileExit(ctx)
	must(t, err)
}

func TestLauncherImageReplacementBeforeInput(t *testing.T) {
	h := bridgeSetup(t, "codex", "worker", "")
	image := filepath.Join(t.TempDir(), "synthetic-image")
	must(t, os.WriteFile(image, []byte("approved-image"), 0600))
	var launches atomic.Int32
	base := bridgeLauncher(t, bridgeInit(), false, &launches)
	create := func(ctx context.Context, in runner.SessionLaunch) (runner.SessionProcess, error) {
		must(t, os.WriteFile(image, []byte("replaced-image"), 0600))
		return base(ctx, in)
	}
	id := h.role.Request.Target
	launch, err := runner.NewTrustedLauncher(runner.LaunchSpec{Purpose: runner.LaunchNoAccount, BridgeImagePath: image, BridgeImageDigest: runner.Digest([]byte("approved-image")), BridgeArgumentsDigest: runner.Digest([]byte("bridge-args")), BridgeRevision: 1, RunnerID: id.RunnerID, Client: id.Client, Role: id.Role, ClientVersion: h.role.ClientVersion,
		ProfileID: id.ProfileID, ProfileRevision: id.ProfileRevision, IsolationRevision: 1, ImagePath: image, ImageDigest: runner.Digest([]byte("approved-image")), ConfigDigest: runner.Digest([]byte("config")), EvidenceRef: "synthetic-image"}, create,
		func(context.Context, runner.SessionLaunch, runner.SessionProcess) (runner.ProcessEvidence, error) {
			return runner.ProcessEvidence{}, nil
		})
	must(t, err)
	v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
	must(t, err)
	s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
	if s != nil {
		bridgeCleanup(t, s)
	}
	if err == nil {
		t.Fatal("镜像替换后仍开放原角色输入")
	}
}
