package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/provider"
	"sovra/internal/store"
)

func launchUnit(t *testing.T) (LaunchSpec, SessionLaunch, ProcessEvidence) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "approved-image")
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{RunnerID: "device", Client: "codex", Role: "router", ClientVersion: provider.CodexProtocolVersion, ProfileID: "profile", ProfileRevision: 1, IsolationRevision: 2, ImagePath: path, ImageDigest: Digest([]byte("image")), ConfigDigest: Digest([]byte("config")), EvidenceRef: "original-handle"}
	in := SessionLaunch{Identity: SessionIdentity{RunnerID: spec.RunnerID, Client: spec.Client, Role: spec.Role, ClientVersion: spec.ClientVersion, ProfileID: spec.ProfileID, ProfileRevision: spec.ProfileRevision}, Directory: t.TempDir(), Environment: []string{"PATH="}, Arguments: []string{"app-server"}}
	spec.Purpose, spec.IdentityRoute = LaunchBusiness, provider.Route{Service: "synthetic", AccountRef: "account", Billing: "subscription"}
	in.Routes = []provider.Route{spec.IdentityRoute}
	e := ProcessEvidence{Identity: in.Identity, PID: 10, HandleRef: "creation:1", ImageDigest: spec.ImageDigest, ConfigDigest: spec.ConfigDigest, Directory: in.Directory, EnvironmentDigest: launchDigest(in.Environment), ArgumentsDigest: launchDigest(in.Arguments), IsolationRevision: spec.IsolationRevision, Restricted: true, Running: true}
	spec.BridgeImagePath, spec.BridgeImageDigest, spec.BridgeArgumentsDigest, spec.BridgeRevision = path, spec.ImageDigest, Digest([]byte("bridge-args")), 1
	e.BridgeIdentity, e.BridgePID, e.BridgeRolePID = in.Identity, 20, 10
	e.BridgeHandleRef, e.BridgeRoleHandleRef, e.RolePipeRef, e.BridgePipeRef = "bridge:1", e.HandleRef, "role-pipe:1", "bridge-pipe:1"
	e.BridgeImageDigest, e.BridgeArgumentsDigest, e.BridgeRevision, e.BridgeRunning, e.BuiltinToolsDisabled = spec.BridgeImageDigest, spec.BridgeArgumentsDigest, spec.BridgeRevision, true, true
	e.Egress = RunEgressEvidence{Purpose: LaunchBusiness, HandleRef: e.HandleRef, Route: spec.IdentityRoute, IdentityReadOnly: true, IdentityConfirmed: true, ReceiverFixed: true, RetryControlled: true, FallbackControlled: true, ProxyControlled: true}
	return spec, in, e
}

func TestLauncherFixedObjectBeforeCreation(t *testing.T) {
	for _, name := range []string{"role", "device", "version", "profile", "revision", "image", "replace"} {
		t.Run(name, func(t *testing.T) {
			spec, in, e := launchUnit(t)
			created := 0
			launch, err := NewTrustedLauncher(spec, func(context.Context, SessionLaunch) (SessionProcess, error) { created++; return SessionProcess{}, nil }, func(context.Context, SessionLaunch, SessionProcess) (ProcessEvidence, error) { return e, nil })
			if err != nil {
				t.Fatal(err)
			}
			switch name {
			case "role":
				in.Identity.Role = "worker"
			case "device":
				in.Identity.RunnerID = "other"
			case "version":
				in.Identity.ClientVersion = "unknown"
			case "profile":
				in.Identity.ProfileID = "other"
			case "revision":
				in.Identity.ProfileRevision++
			case "image":
				if err := os.WriteFile(spec.ImagePath, []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			case "replace":
				if err := os.Rename(spec.ImagePath, spec.ImagePath+"-old"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(spec.ImagePath, []byte("image"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := launch(t.Context(), in); err == nil || created != 0 {
				t.Fatal("错对象产生启动", err, created)
			}
		})
	}
}

func TestLauncherBeforeInputUsesOriginalHandleAndConstraints(t *testing.T) {
	for _, name := range []string{"valid", "handle", "config", "image", "directory", "environment", "arguments", "isolation", "restricted", "early-exit"} {
		t.Run(name, func(t *testing.T) {
			spec, in, evidence := launchUnit(t)
			launch, err := NewTrustedLauncher(spec, func(context.Context, SessionLaunch) (SessionProcess, error) {
				return SessionProcess{Identity: in.Identity, PID: 10, BridgePID: 20}, nil
			}, func(context.Context, SessionLaunch, SessionProcess) (ProcessEvidence, error) { return evidence, nil })
			if err != nil {
				t.Fatal(err)
			}
			p, err := launch(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if err := p.trust.check(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "handle":
				evidence.HandleRef = "creation:2"
			case "config":
				evidence.ConfigDigest = Digest([]byte("other"))
			case "image":
				evidence.ImageDigest = Digest([]byte("other"))
			case "directory":
				evidence.Directory += "-other"
			case "environment":
				evidence.EnvironmentDigest = Digest([]byte("other"))
			case "arguments":
				evidence.ArgumentsDigest = Digest([]byte("other"))
			case "isolation":
				evidence.IsolationRevision++
			case "restricted":
				evidence.Restricted = false
			case "early-exit":
				evidence.Running = false
			}
			err = p.trust.check(t.Context(), p)
			if name == "valid" && err != nil || name != "valid" && !errors.Is(err, store.ErrRoleSession) {
				t.Fatal(name, err)
			}
		})
	}
}

func TestLauncherBridgeEvidenceCannotChangeOrBypass(t *testing.T) {
	for _, name := range []string{"identity", "role-parent", "pid", "handle", "pipe", "joined-pipes", "image", "arguments", "revision", "builtin", "disconnected"} {
		t.Run(name, func(t *testing.T) {
			spec, in, evidence := launchUnit(t)
			launch, err := NewTrustedLauncher(spec, func(context.Context, SessionLaunch) (SessionProcess, error) {
				return SessionProcess{Identity: in.Identity, PID: 10, BridgePID: 20}, nil
			}, func(context.Context, SessionLaunch, SessionProcess) (ProcessEvidence, error) { return evidence, nil })
			if err != nil {
				t.Fatal(err)
			}
			p, err := launch(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			if err = p.trust.check(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "identity":
				evidence.BridgeIdentity.Role = "worker"
			case "role-parent":
				evidence.BridgeRoleHandleRef = "other:role"
			case "pid":
				evidence.BridgePID = 30
			case "handle":
				evidence.BridgeHandleRef = "other:bridge"
			case "pipe":
				evidence.BridgePipeRef = "other:pipe"
			case "joined-pipes":
				evidence.BridgePipeRef = evidence.RolePipeRef
			case "image":
				evidence.BridgeImageDigest = Digest([]byte("other"))
			case "arguments":
				evidence.BridgeArgumentsDigest = Digest([]byte("other"))
			case "revision":
				evidence.BridgeRevision++
			case "builtin":
				evidence.BuiltinToolsDisabled = false
			case "disconnected":
				evidence.BridgeRunning = false
			}
			if err = p.trust.checkBound(t.Context(), p, true); !errors.Is(err, store.ErrRoleSession) {
				t.Fatal("最终原桥边界被绕过", name, err)
			}
		})
	}
}

func TestLauncherRunRouteUsesOriginalBillingClasses(t *testing.T) {
	for _, billing := range []string{"subscription", "extra_paid", "metered", "unknown", "paid", ""} {
		got := runRoute(provider.Route{Service: "service", AccountRef: "account", Billing: billing})
		want := billing == "subscription" || billing == "extra_paid" || billing == "metered"
		if got != want {
			t.Fatal("计费类别与原契约不符", billing, got)
		}
	}
}

func TestLauncherInspectionRejectsHiddenBusinessAndRefresh(t *testing.T) {
	s := &Session{identity: SessionIdentity{Client: "codex"}, process: SessionProcess{trust: &launchTrust{spec: LaunchSpec{Purpose: LaunchIdentity}}}}
	for _, frame := range []string{`{"id":1,"method":"turn/start","params":{}}`, `{"id":1,"method":"account/read","params":{"refreshToken":true}}`, `{"id":1,"method":"account/read","params":{"text":"synthetic-business"}}`, `{"id":1,"method":"initialize","params":{"input":"synthetic-business"}}`, `{"id":1,"method":"account/read","Method":"turn/start"}`, `{"id":1,"method":"account/read","params":{},"params":{"input":"synthetic-business"}}`} {
		if err := s.checkInspectionFrame([]byte(frame)); err == nil {
			t.Fatal("检查流夹带业务或刷新", frame)
		}
	}
	if err := s.checkInspectionFrame([]byte(`{"id":1,"method":"account/read","params":{"refreshToken":false}}`)); err != nil {
		t.Fatal(err)
	}
	s.process.trust.spec.Purpose = LaunchNoAccount
	if err := s.checkInspectionFrame([]byte(`{"id":1,"method":"account/read","params":{}}`)); err == nil {
		t.Fatal("无账号读取身份")
	}
	s.identity.Client = "claude"
	s.process.trust.spec.Purpose = LaunchIdentity
	if err := s.checkInspectionFrame([]byte(`{"type":"control_request","request_id":"check","request":{"subtype":"initialize","input":"synthetic-business"}}`)); err == nil {
		t.Fatal("Claude 检查夹带业务")
	}
}

func TestLauncherMissingImplementationAndJSONStayDisabled(t *testing.T) {
	spec, _, _ := launchUnit(t)
	if _, err := NewTrustedLauncher(spec, nil, nil); !errors.Is(err, ErrSessionDisabled) {
		t.Fatal(err)
	}
	for _, target := range []any{&LaunchSpec{}, &ProcessEvidence{}} {
		if err := json.Unmarshal([]byte(`{}`), target); !errors.Is(err, ErrSessionDisabled) {
			t.Fatal("JSON 构造了启动能力", err)
		}
	}
}

func TestLauncherMutationCannotRewritePinnedInput(t *testing.T) {
	spec, in, evidence := launchUnit(t)
	launch, err := NewTrustedLauncher(spec, func(_ context.Context, request SessionLaunch) (SessionProcess, error) {
		request.Environment[0] = "OPENAI_API_KEY=synthetic"
		return SessionProcess{Identity: in.Identity, PID: 10, BridgePID: 20}, nil
	}, func(_ context.Context, request SessionLaunch, _ SessionProcess) (ProcessEvidence, error) {
		if request.Environment[0] != "PATH=" {
			t.Fatal("创建端改写核验基线")
		}
		return evidence, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := launch(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	in.Environment[0] = "changed"
	if err := p.trust.check(t.Context(), p); err != nil {
		t.Fatal(err)
	}
}

type launcherZeroReader struct{}

func (launcherZeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestLauncherImageGrowthExceedsReadLimit(t *testing.T) {
	const limit = 256 << 20
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "synthetic-image")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Truncate(limit); err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	if _, err = io.Copy(h, io.LimitReader(launcherZeroReader{}, limit)); err != nil {
		t.Fatal(err)
	}
	grown := make(chan error, 1)
	go func() {
		time.Sleep(20 * time.Millisecond)
		grown <- os.Truncate(path, limit+1)
	}()
	info, checkErr := launchImage(path, hex.EncodeToString(h.Sum(nil)), pinned)
	if err = <-grown; err != nil {
		t.Fatal(err)
	}
	if checkErr == nil {
		t.Fatalf("镜像在读取期间超过 256 MiB，仍返回成功: info=%v err=%v", info, checkErr)
	}
}
