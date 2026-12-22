package runner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"sovra/internal/provider"
	"sovra/internal/store"
)

// LaunchSpec 由受信宿主登记固定对象；构造器不发现客户端或读取账号配置。
// 原生实现须在进程运行前施加限制，并从原句柄取得 ProcessEvidence。
type LaunchSpec struct {
	Purpose                                                   LaunchPurpose
	IdentityRoute                                             provider.Route
	BridgeImagePath, BridgeImageDigest, BridgeArgumentsDigest string
	BridgeRevision                                            int64
	RunnerID, Client, Role, ClientVersion, ProfileID          string
	ProfileRevision, IsolationRevision                        int64
	ImagePath, ImageDigest, ConfigDigest, EvidenceRef         string
}

func (LaunchSpec) Format(s fmt.State, _ rune)  { _, _ = io.WriteString(s, "runner.LaunchSpec") }
func (*LaunchSpec) UnmarshalJSON([]byte) error { return ErrSessionDisabled }

// ProcessEvidence 是平台从原进程句柄取得的当次观测，不接受协议自报。
// HandleRef 必须包含原创建身份，不能仅用可复用的 PID。
type ProcessEvidence struct {
	Egress                                                                                                     RunEgressEvidence
	BridgeIdentity                                                                                             SessionIdentity
	BridgePID, BridgeRolePID                                                                                   int
	BridgeHandleRef, BridgeRoleHandleRef, RolePipeRef, BridgePipeRef, BridgeImageDigest, BridgeArgumentsDigest string
	BridgeRevision                                                                                             int64
	BridgeRunning, BuiltinToolsDisabled                                                                        bool
	Identity                                                                                                   SessionIdentity
	PID                                                                                                        int
	HandleRef, ImageDigest, ConfigDigest, Directory, EnvironmentDigest, ArgumentsDigest                        string
	IsolationRevision                                                                                          int64
	Restricted, Running                                                                                        bool
}

func (ProcessEvidence) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "runner.ProcessEvidence")
}
func (*ProcessEvidence) UnmarshalJSON([]byte) error { return ErrSessionDisabled }

type ProcessVerifier func(context.Context, SessionLaunch, SessionProcess) (ProcessEvidence, error)

type launchTrust struct {
	bridgeImage                        os.FileInfo
	bridgeHandle, rolePipe, bridgePipe string
	spec                               LaunchSpec
	launch                             SessionLaunch
	image                              os.FileInfo
	verify                             ProcessVerifier
	mu                                 sync.Mutex
	handle                             string
}

func launchDigest(values []string) string { b, _ := json.Marshal(values); return Digest(b) }
func cloneLaunch(in SessionLaunch) SessionLaunch {
	in.Routes = append([]provider.Route(nil), in.Routes...)
	in.Environment = append([]string(nil), in.Environment...)
	in.Arguments = append([]string(nil), in.Arguments...)
	return in
}
func digestValid(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func launchAlias(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, c := range s {
		if c < 33 || c > 126 || strings.ContainsRune("/\\@", c) {
			return false
		}
	}
	return true
}

func launchImage(path string, digest string, pinned os.FileInfo) (os.FileInfo, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !digestValid(digest) {
		return nil, ErrSessionDisabled
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, ErrSessionDisabled
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	current, ce := os.Lstat(path)
	if err != nil || ce != nil || !st.Mode().IsRegular() || st.Size() > 256<<20 || !os.SameFile(st, current) || pinned != nil && !os.SameFile(st, pinned) {
		return nil, store.ErrRoleSession
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, 256<<20+1))
	if err != nil {
		return nil, err
	}
	if n > 256<<20 {
		return nil, store.ErrRoleSession
	}
	after, err := f.Stat()
	if err != nil || !os.SameFile(st, after) || st.Size() != after.Size() || !st.ModTime().Equal(after.ModTime()) || hex.EncodeToString(h.Sum(nil)) != digest {
		return nil, store.ErrRoleSession
	}
	return st, nil
}

// NewTrustedLauncher 封装共用检查；没有默认 create/verify、放行布尔开关或
// 合成分支。测试只能在 *_test.go 显式提供进程和原句柄观测替身。
func NewTrustedLauncher(spec LaunchSpec, create ProcessLauncher, verify ProcessVerifier) (ProcessLauncher, error) {
	if spec.Purpose != LaunchNoAccount && spec.Purpose != LaunchIdentity && spec.Purpose != LaunchBusiness || spec.Purpose != LaunchNoAccount && !runRoute(spec.IdentityRoute) {
		return nil, ErrSessionDisabled
	}
	if create == nil || verify == nil || !launchAlias(spec.RunnerID) || !launchAlias(spec.ProfileID) || !launchAlias(spec.EvidenceRef) || spec.ProfileRevision < 1 || spec.IsolationRevision < 1 || !digestValid(spec.ConfigDigest) || spec.Role != "router" && spec.Role != "worker" || spec.Client != "codex" && spec.Client != "claude" || spec.Client == "codex" && !provider.CodexVersionSupported(spec.ClientVersion) || spec.Client == "claude" && spec.ClientVersion != provider.ClaudeProtocolVersion {
		return nil, ErrSessionDisabled
	}
	if spec.BridgeRevision < 1 || !digestValid(spec.BridgeArgumentsDigest) {
		return nil, ErrSessionDisabled
	}
	bridgeImage, err := launchImage(spec.BridgeImagePath, spec.BridgeImageDigest, nil)
	if err != nil {
		return nil, launchFailure("bridge_registration", err, nil)
	}
	image, err := launchImage(spec.ImagePath, spec.ImageDigest, nil)
	if err != nil {
		return nil, launchFailure("registration", err, nil)
	}
	return func(ctx context.Context, in SessionLaunch) (SessionProcess, error) {
		id := in.Identity
		if spec.Purpose != LaunchNoAccount {
			found := false
			for _, r := range in.Routes {
				if r == spec.IdentityRoute {
					found = true
				}
			}
			if !found {
				return SessionProcess{}, launchFailure("identity_route", store.ErrRoleSession, nil)
			}
		}
		if id.RunnerID != spec.RunnerID || id.Client != spec.Client || id.Role != spec.Role || id.ClientVersion != spec.ClientVersion || id.ProfileID != spec.ProfileID || id.ProfileRevision != spec.ProfileRevision {
			return SessionProcess{}, launchFailure("object", store.ErrRoleSession, nil)
		}
		if _, err := launchImage(spec.ImagePath, spec.ImageDigest, image); err != nil {
			return SessionProcess{}, launchFailure("image", err, nil)
		}
		if ctx.Err() != nil {
			return SessionProcess{}, launchFailure("creation", ctx.Err(), nil)
		}
		in.Approved = spec
		if _, err := launchImage(spec.BridgeImagePath, spec.BridgeImageDigest, bridgeImage); err != nil {
			return SessionProcess{}, launchFailure("bridge_image", err, nil)
		}
		in.Environment = append([]string(nil), in.Environment...)
		in.Arguments = append([]string(nil), in.Arguments...)
		trust := &launchTrust{spec: spec, launch: cloneLaunch(in), image: image, bridgeImage: bridgeImage, verify: verify}
		p, err := create(ctx, cloneLaunch(in))
		p.trust = trust
		return p, err
	}, nil
}

func (t *launchTrust) check(ctx context.Context, p SessionProcess) error {
	return t.checkBound(ctx, p, false)
}

// 最终账本入口只读有界本机原句柄观测；平台核验禁止网络、正文或账本 I/O。
func (t *launchTrust) checkBound(ctx context.Context, p SessionProcess, boundary bool) error {
	if t == nil {
		return ErrSessionDisabled
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !boundary {
		if _, err := launchImage(t.spec.ImagePath, t.spec.ImageDigest, t.image); err != nil {
			return err
		}
		if _, err := launchImage(t.spec.BridgeImagePath, t.spec.BridgeImageDigest, t.bridgeImage); err != nil {
			return err
		}
	}
	e, err := t.verify(ctx, cloneLaunch(t.launch), p)
	if err != nil {
		return err
	}
	if e.Identity != t.launch.Identity || e.PID != p.PID || !launchAlias(e.HandleRef) || e.ImageDigest != t.spec.ImageDigest || e.ConfigDigest != t.spec.ConfigDigest || e.Directory != t.launch.Directory || e.IsolationRevision != t.spec.IsolationRevision || !e.Restricted || !e.Running || e.EnvironmentDigest != launchDigest(t.launch.Environment) || e.ArgumentsDigest != launchDigest(t.launch.Arguments) || t.handle != "" && e.HandleRef != t.handle {
		return store.ErrRoleSession
	}
	t.handle = e.HandleRef
	if e.BridgeIdentity != t.launch.Identity || e.BridgePID != p.BridgePID || e.BridgePID < 1 || e.BridgePID == p.PID || e.BridgeRolePID != p.PID || e.BridgeRoleHandleRef != e.HandleRef || !launchAlias(e.BridgeHandleRef) || e.BridgeHandleRef == e.HandleRef || !launchAlias(e.RolePipeRef) || !launchAlias(e.BridgePipeRef) || e.RolePipeRef == e.BridgePipeRef || e.BridgeImageDigest != t.spec.BridgeImageDigest || e.BridgeArgumentsDigest != t.spec.BridgeArgumentsDigest || e.BridgeRevision != t.spec.BridgeRevision || !e.BridgeRunning || !e.BuiltinToolsDisabled || t.bridgeHandle != "" && e.BridgeHandleRef != t.bridgeHandle || t.rolePipe != "" && e.RolePipeRef != t.rolePipe || t.bridgePipe != "" && e.BridgePipeRef != t.bridgePipe {
		return store.ErrRoleSession
	}
	t.bridgeHandle, t.rolePipe, t.bridgePipe = e.BridgeHandleRef, e.RolePipeRef, e.BridgePipeRef
	if err := checkRunEgress(t.spec, e.Egress, e.HandleRef); err != nil {
		return err
	}
	return nil
}

// 诊断只保存离散类别与系统码；原 stderr、路径、环境及错误文本不进入结果。
type LaunchDiagnostic struct {
	Stage, Problem string
	SystemCode     int
	Exit           ProcessExit
	Cleanup        string
}
type launchRecord struct {
	mu         sync.Mutex
	diagnostic LaunchDiagnostic
}

func (r *launchRecord) snapshot() LaunchDiagnostic {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.diagnostic
}
func (r *launchRecord) fail(stage string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.diagnostic.Problem == "" {
		r.diagnostic.Stage = stage
		r.diagnostic.Problem, r.diagnostic.SystemCode = launchProblem(err)
	}
}

type LaunchError struct {
	record *launchRecord
	cause  error
}

func (e *LaunchError) Error() string {
	d := e.Diagnostic()
	return fmt.Sprintf("角色启动 %s/%s (system=%d)", d.Stage, d.Problem, d.SystemCode)
}
func (e *LaunchError) Unwrap() error                { return e.cause }
func (e *LaunchError) Diagnostic() LaunchDiagnostic { return e.record.snapshot() }
func launchFailure(stage string, err error, record *launchRecord) *LaunchError {
	if record == nil {
		record = &launchRecord{}
	}
	var prior *LaunchError
	if errors.As(err, &prior) {
		d := prior.Diagnostic()
		record.fail(d.Stage, err)
		record.mu.Lock()
		record.diagnostic.Stage, record.diagnostic.Problem, record.diagnostic.SystemCode = d.Stage, d.Problem, d.SystemCode
		record.mu.Unlock()
	} else {
		record.fail(stage, err)
	}
	cause := ErrSessionUnknown
	for _, sentinel := range []error{ErrSessionDisabled, store.ErrRoleSession, ErrSessionDirectory, ErrSessionBusy} {
		if errors.Is(err, sentinel) {
			cause = sentinel
			break
		}
	}
	return &LaunchError{record, cause}
}
func launchProblem(err error) (string, int) {
	var code syscall.Errno
	_ = errors.As(err, &code)
	switch {
	case errors.Is(err, os.ErrPermission):
		return "permission_denied", int(code)
	case errors.Is(err, os.ErrNotExist):
		return "object_missing", int(code)
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline", int(code)
	case errors.Is(err, context.Canceled):
		return "cancelled", int(code)
	case errors.Is(err, ErrSessionDisabled):
		return "not_admitted", int(code)
	case errors.Is(err, store.ErrRoleSession):
		return "object_mismatch", int(code)
	case errors.Is(err, ErrSessionDirectory):
		return "directory_changed", int(code)
	default:
		return "outcome_unknown", int(code)
	}
}
func processExit(code int, err error) ProcessExit {
	var ended *exec.ExitError
	confirmed := code >= 0 || errors.As(err, &ended) && ended.ProcessState != nil
	e := ProcessExit{Code: code, Confirmed: confirmed}
	if !confirmed {
		e.Problem = "exit_unknown"
	} else if err != nil {
		e.Problem = "process_exited"
	}
	return e
}
func sessionProcessExit(p SessionProcess, code int, err error) ProcessExit {
	e := processExit(code, err)
	if p.ExitEvidence != nil {
		e.Role, e.Bridge = p.ExitEvidence()
	}
	if !e.Role.Confirmed || !e.Bridge.Confirmed {
		e.Confirmed, e.Problem = false, "exit_unknown"
	}
	return e
}
