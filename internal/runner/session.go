package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/store"
)

const MaxSessionFrameBytes = 64 << 10
const MaxSessionQueue = 16
const MaxActiveSessions = 16

var (
	ErrSessionDisabled  = errors.New("原版客户端的进程隔离及准入尚未核准；角色启动保持禁用")
	ErrSessionDirectory = errors.New("会话必须使用独占、私有、非项目的本地目录")
	ErrSessionBusy      = errors.New("原角色进程或会话目录仍被占用")
	ErrSessionCapacity  = errors.New("活动及待启动角色进程已达上限")
	ErrSessionProtocol  = errors.New("角色流必须使用有界完整 UTF-8 JSONL 帧")
	ErrSessionUnknown   = errors.New("角色流或进程已中断；原输入及工具事实仍须独立核对")
)

// SessionRoot 是受信部署端明确登记的私有目录，不接受消息中的路径或配置发现。
type SessionRoot struct{ path, identity string }

func (SessionRoot) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.SessionRoot") }

func AllowSessionRoot(path string) (SessionRoot, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == filepath.Dir(path) || strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, "//") || !sessionLocalDisk(filepath.Dir(path)) {
		return SessionRoot{}, ErrSessionDirectory
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		name := strings.ToLower(filepath.Base(dir))
		if name == ".git" || strings.HasPrefix(name, "onedrive") || name == "dropbox" || name == "nextcloud" {
			return SessionRoot{}, ErrSessionDirectory
		}
		st, err := os.Lstat(dir)
		if err == nil {
			if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
				return SessionRoot{}, ErrSessionDirectory
			}
			for _, marker := range []string{".git", ".stfolder", ".dropbox"} {
				if _, err = os.Lstat(filepath.Join(dir, marker)); !errors.Is(err, os.ErrNotExist) {
					return SessionRoot{}, ErrSessionDirectory
				}
			}
		} else if dir != path || !errors.Is(err, os.ErrNotExist) {
			return SessionRoot{}, ErrSessionDirectory
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	resolved, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil || resolved != filepath.Dir(path) {
		return SessionRoot{}, ErrSessionDirectory
	}
	if err = sessionPrivateDir(path); err != nil {
		return SessionRoot{}, err
	}
	id, err := directoryID(path)
	if err != nil {
		return SessionRoot{}, ErrSessionDirectory
	}
	return SessionRoot{path, id}, nil
}

// SessionIdentity 来自所属进程的受信装配，客户端自报字段不作为身份。
type SessionIdentity struct {
	WorkID, Role, RunnerID, Client, ProfileID, SessionID, ClientVersion string
	BindingRevision, ProfileRevision                                    int64
	Assignment                                                          protocol.Assignment
}

func roleIdentity(r store.RoleSession) SessionIdentity {
	t := r.Request.Target
	return SessionIdentity{WorkID: t.WorkID, Role: t.Role, RunnerID: t.RunnerID, Client: t.Client,
		ProfileID: t.ProfileID, SessionID: r.SessionID, ClientVersion: r.ClientVersion,
		BindingRevision: t.BindingRevision, ProfileRevision: t.ProfileRevision, Assignment: r.Assignment}
}
func (i SessionIdentity) key() string {
	data, _ := json.Marshal([]any{i.WorkID, i.Role, i.BindingRevision, i.RunnerID, i.Client, i.ProfileID, i.ProfileRevision, i.SessionID, i.ClientVersion, i.Assignment})
	return Digest(data)
}
func (i SessionIdentity) clientKey() string {
	if i.SessionID == "" {
		return ""
	}
	data, _ := json.Marshal([]string{i.RunnerID, i.Client, i.SessionID})
	return Digest(data)
}

// ProcessLauncher 是显式 Go 能力，不能从生产配置或模型 JSON 选择可执行程序。
// 没有默认实现、测试模式或客户端发现；实际原版启动器待 T040 的隔离证据。
// 实现须遵循所给环境、目录和上下文，失败时返回已经创建的端点；Stop 快速且
// 幂等，Wait 只在所属角色与桥进程均已回收后返回。此契约不代替真实系统隔离。
type ProcessLauncher func(context.Context, SessionLaunch) (SessionProcess, error)
type SessionLaunch struct {
	Routes                 []provider.Route `json:"-"`
	Identity               SessionIdentity
	Directory              string     `json:"-"`
	Environment, Arguments []string   `json:"-"`
	Approved               LaunchSpec `json:"-"`
}

func (SessionLaunch) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.SessionLaunch") }

// 两套 stdio 端点必须属于该角色的受控进程组。桥与客户端协议分别分帧，
// 不将 Codex 动态工具或 Claude 控制消息伪装成 MCP。Stop 只操作所属角色进程。
type SessionProcess struct {
	BridgePID                   int
	ExitEvidence                func() (EndpointExit, EndpointExit) `json:"-"`
	Identity                    SessionIdentity
	PID                         int
	Input                       io.WriteCloser                             `json:"-"`
	Output, Errors, BridgeInput io.ReadCloser                              `json:"-"`
	BridgeOutput                io.WriteCloser                             `json:"-"`
	Wait                        func() (int, error)                        `json:"-"`
	Stop                        func() error                               `json:"-"`
	LookupExit                  func(context.Context) (ProcessExit, error) `json:"-"`
	trust                       *launchTrust
}

func (SessionProcess) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.SessionProcess") }

type SessionOptions struct {
	Role      store.RoleSession
	Worker    BridgeWorker
	Workspace *Workspace
}
type SessionSupervisor struct {
	ledger  *store.Store
	root    SessionRoot
	launch  ProcessLauncher
	mu      sync.Mutex
	active  map[string]*Session
	pids    map[int]bool
	clients map[string]bool
}

func (*SessionSupervisor) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "runner.SessionSupervisor")
}

func NewSessionSupervisor(ledger *store.Store, root SessionRoot, launch ProcessLauncher) (*SessionSupervisor, error) {
	if ledger == nil || root.path == "" || root.identity == "" {
		return nil, ErrSessionDirectory
	}
	return &SessionSupervisor{ledger: ledger, root: root, launch: launch, active: map[string]*Session{}, pids: map[int]bool{}, clients: map[string]bool{}}, nil
}

func (r SessionRoot) check() error {
	resolved, err := filepath.EvalSymlinks(r.path)
	id, idErr := directoryID(r.path)
	if err != nil || idErr != nil || resolved != r.path || id != r.identity || sessionPrivateDir(r.path) != nil {
		return ErrSessionDirectory
	}
	return nil
}

func (r SessionRoot) exclusive(key string) (*os.File, error) {
	if err := r.check(); err != nil {
		return nil, err
	}
	path := filepath.Join(r.path, key+".lock")
	if _, err := os.Lstat(path); err == nil && !sessionPrivateFile(path) || err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, ErrSessionDirectory
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, ErrSessionDirectory
	}
	if !sessionPrivateFile(path) || lockSession(f) != nil {
		_ = f.Close()
		return nil, ErrSessionBusy
	}
	opened, err := f.Stat()
	current, currentErr := os.Lstat(path)
	if err != nil || currentErr != nil || !os.SameFile(opened, current) || r.check() != nil {
		_ = f.Close()
		return nil, ErrSessionDirectory
	}
	return f, nil
}

func (r SessionRoot) directory(key, owner string) (string, *os.File, error) {
	lock, err := r.exclusive("role-" + Digest([]byte(owner)))
	if err != nil {
		return "", nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = lock.Close()
		}
	}()
	dir := filepath.Join(r.path, "role-"+key)
	if err = sessionPrivateDir(dir); err != nil {
		return "", nil, err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err != nil || resolved != dir {
		return "", nil, ErrSessionDirectory
	}
	for _, name := range []string{"home", "tmp", "config", "appdata"} {
		if err = sessionPrivateDir(filepath.Join(dir, name)); err != nil {
			return "", nil, err
		}
	}
	ok = true
	return dir, lock, nil
}

func sessionEnvironment(dir string) []string {
	home, temp := filepath.Join(dir, "home"), filepath.Join(dir, "tmp")
	env := []string{"HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + filepath.Join(dir, "appdata"), "LOCALAPPDATA=" + filepath.Join(dir, "appdata"),
		"TEMP=" + temp, "TMP=" + temp, "TMPDIR=" + temp, "PATH=", "CODEX_HOME=" + filepath.Join(dir, "config"), "CLAUDE_CONFIG_DIR=" + filepath.Join(dir, "config")}
	// Windows 系统目录仅用于加载系统运行库，不继承用户 PATH、账号或客户端配置。
	if value := os.Getenv("SystemRoot"); value != "" {
		env = append(env, "SystemRoot="+value)
	}
	return env
}

func (v *SessionSupervisor) Start(ctx context.Context, options SessionOptions) (*Session, error) {
	if v.launch == nil {
		return nil, ErrSessionDisabled
	}
	role := options.Role.Clone()
	if err := v.ledger.CheckRoleSession(ctx, role, false); err != nil {
		return nil, err
	}
	if role.Request.Target.Role == "worker" {
		if options.Worker == nil || options.Worker.Assignment() != role.Assignment {
			return nil, store.ErrRoleSession
		}
		if tools, remote := options.Worker.(RoutedTools); remote {
			if options.Workspace != nil || tools.WorkspaceRef() != role.Assignment.Workspace {
				return nil, store.ErrRoleSession
			}
		} else if options.Workspace == nil || options.Workspace.Ref() != role.Assignment.Workspace {
			return nil, store.ErrRoleSession
		}
	} else if options.Worker != nil || options.Workspace != nil {
		return nil, store.ErrRoleSession
	}
	id := roleIdentity(role)
	key := id.WorkID + ":" + id.Role
	clientKey := id.clientKey()
	v.mu.Lock()
	if _, exists := v.active[key]; exists {
		v.mu.Unlock()
		return nil, ErrSessionBusy
	}
	if clientKey != "" && v.clients[clientKey] {
		v.mu.Unlock()
		return nil, ErrSessionBusy
	}
	if len(v.active) >= MaxActiveSessions {
		v.mu.Unlock()
		return nil, ErrSessionCapacity
	}
	v.active[key] = nil
	if clientKey != "" {
		v.clients[clientKey] = true
	}
	v.mu.Unlock()
	ok, retained := false, false
	defer func() {
		if !ok && !retained {
			v.mu.Lock()
			delete(v.active, key)
			delete(v.clients, clientKey)
			v.mu.Unlock()
		}
	}()
	dir, lock, err := v.root.directory(id.key(), key)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok && !retained {
			_ = lock.Close()
		}
	}()
	var clientLock *os.File
	if clientKey != "" {
		clientLock, err = v.root.exclusive("client-" + clientKey)
		if err != nil {
			return nil, err
		}
	}
	defer func() {
		if !ok && !retained && clientLock != nil {
			_ = clientLock.Close()
		}
	}()
	paths := map[string]string{}
	for _, path := range []string{dir, filepath.Join(dir, "home"), filepath.Join(dir, "tmp"), filepath.Join(dir, "config"), filepath.Join(dir, "appdata")} {
		pathID, err := directoryID(path)
		if err != nil {
			return nil, ErrSessionDirectory
		}
		paths[path] = pathID
	}
	args := []string{"app-server"}
	if id.Client == "claude" {
		args, err = (provider.ClaudeConnection{SessionID: id.SessionID, ClientVersion: id.ClientVersion, Resume: role.Resume}).Args()
	}
	if err != nil {
		return nil, err
	}
	childCtx, cancel := context.WithCancel(ctx)
	record := &launchRecord{}
	process, err := v.launch(childCtx, SessionLaunch{Identity: id, Directory: dir, Environment: sessionEnvironment(dir), Arguments: args, Routes: append([]provider.Route(nil), role.Request.Binding.Profile.Routes...)})
	pidOwned := false
	reject := func() {
		cancel()
		closeProcessIO(process)
		if process.Stop != nil {
			go func() { _ = process.Stop() }()
		}
		retained = process.Wait != nil || process.PID > 0
		record.mu.Lock()
		record.diagnostic.Cleanup = "not_created"
		if retained {
			record.diagnostic.Cleanup = "pending"
		}
		record.mu.Unlock()
		if process.Wait != nil {
			// Wait 的未知时长不能阻塞调用者；确认退出前保留独占和容量。
			go func() {
				code, waitErr := process.Wait()
				exit := sessionProcessExit(process, code, waitErr)
				record.mu.Lock()
				record.diagnostic.Exit = exit
				record.diagnostic.Cleanup = "unknown"
				if exit.Confirmed {
					record.diagnostic.Cleanup = "confirmed"
				}
				record.mu.Unlock()
				if !exit.Confirmed {
					return
				}
				_ = lock.Close()
				if clientLock != nil {
					_ = clientLock.Close()
				}
				v.mu.Lock()
				delete(v.active, key)
				delete(v.clients, clientKey)
				if pidOwned {
					delete(v.pids, process.PID)
					delete(v.pids, process.BridgePID)
				}
				v.mu.Unlock()
			}()
		}
	}
	if err != nil {
		failure := launchFailure("creation", err, record)
		reject()
		return nil, failure
	}
	valid := process.Identity == id && process.PID > 0 && process.Input != nil && process.Output != nil && process.Errors != nil && process.BridgeInput != nil && process.BridgeOutput != nil && process.Wait != nil && process.Stop != nil
	v.mu.Lock()
	valid = valid && process.BridgePID > 0 && process.BridgePID != process.PID && process.ExitEvidence != nil && !v.pids[process.PID] && !v.pids[process.BridgePID]
	if valid {
		v.pids[process.PID] = true
		v.pids[process.BridgePID] = true
		pidOwned = true
	}
	v.mu.Unlock()
	if !valid {
		failure := launchFailure("endpoints", store.ErrRoleSession, record)
		reject()
		return nil, failure
	}
	s := &Session{identity: id, directory: dir, process: process, cancel: cancel, lock: lock, clientLock: clientLock,
		clientKey: clientKey, owner: key, supervisor: v, paths: paths, done: make(chan struct{}), ctx: childCtx, record: record}
	if err := s.checkProcess(); err != nil {
		failure := launchFailure("before_input", err, record)
		reject()
		return nil, failure
	}
	if err := v.ledger.CheckRoleSession(ctx, role, false); err != nil {
		reject()
		return nil, err
	}
	s.stream = newSessionStream(childCtx, process.Input, process.Output, provider.ClaudeConnection{SessionID: role.SessionID, ClientVersion: role.ClientVersion, Resume: role.Resume}, s.checkInput, s.checkDirectory)
	s.stream.guard = s.checkInspectionFrame
	worker, workspace := options.Worker, options.Workspace
	if process.trust.spec.Purpose != LaunchBusiness {
		worker, workspace = nil, nil
	}
	s.bridge, err = newBridge(childCtx, v.ledger, role, worker, workspace, process.BridgeInput, process.BridgeOutput)
	if err != nil {
		reject()
		return nil, err
	}
	s.bridge.check = s.checkProcess
	s.bridge.boundary = s.checkBridgeBoundary
	v.mu.Lock()
	v.active[key] = s
	v.mu.Unlock()
	ok = true
	go s.bridge.serve()
	go func() {
		// stderr 仅读取并丢弃，不能进入协议、账本或诊断；总量仍有上限。
		n, _ := io.Copy(io.Discard, io.LimitReader(process.Errors, 1<<20+1))
		if n > 1<<20 {
			_ = s.Close()
		}
	}()
	go func() {
		code, waitErr := process.Wait()
		s.mu.Lock()
		s.exit = sessionProcessExit(process, code, waitErr)
		exit := s.exit
		s.mu.Unlock()
		if s.stream.written.Load() == 0 && childCtx.Err() == nil {
			record.fail("before_input_exit", ErrSessionUnknown)
		}
		record.mu.Lock()
		record.diagnostic.Exit = exit
		record.diagnostic.Cleanup = "unknown"
		if exit.Confirmed {
			record.diagnostic.Cleanup = "confirmed"
		}
		record.mu.Unlock()
		_ = s.Close()
		if exit.Confirmed {
			s.releaseOwnership()
		}
		close(s.done)
	}()
	return s, nil
}

type ProcessExit struct {
	Role, Bridge EndpointExit
	Code         int
	Confirmed    bool
	Problem      string
}
type EndpointExit struct {
	Code      int
	Confirmed bool
	Problem   string
}
type Session struct {
	identity         SessionIdentity
	directory        string
	process          SessionProcess
	stream           *SessionStream
	bridge           *Bridge
	cancel           context.CancelFunc
	lock             *os.File
	clientLock       *os.File
	clientKey, owner string
	supervisor       *SessionSupervisor
	paths            map[string]string
	once             sync.Once
	mu               sync.Mutex
	exit             ProcessExit
	done             chan struct{}
	ctx              context.Context
	record           *launchRecord
	releaseOnce      sync.Once
}

func (*Session) Format(s fmt.State, _ rune)     { _, _ = io.WriteString(s, "runner.Session") }
func (s *Session) PID() int                     { return s.process.PID }
func (s *Session) Directory() string            { return s.directory } // 仅受信装配及本机诊断使用，不进入模型结果。
func (s *Session) Identity() SessionIdentity    { s.mu.Lock(); defer s.mu.Unlock(); return s.identity }
func (s *Session) Stream() *SessionStream       { return s.stream }
func (s *Session) Bridge() *Bridge              { return s.bridge }
func (s *Session) Diagnostic() LaunchDiagnostic { return s.record.snapshot() }
func (s *Session) releaseOwnership() {
	s.releaseOnce.Do(func() {
		v := s.supervisor
		v.mu.Lock()
		defer v.mu.Unlock()
		_ = s.lock.Close()
		if s.clientLock != nil {
			_ = s.clientLock.Close()
		}
		delete(v.active, s.owner)
		delete(v.clients, s.clientKey)
		delete(v.pids, s.process.PID)
		delete(v.pids, s.process.BridgePID)
	})
}

// 未知只查原句柄的退出，不再次调用 Wait、启动或投递输入。
func (s *Session) ReconcileExit(ctx context.Context) (ProcessExit, error) {
	select {
	case <-s.done:
	default:
		return ProcessExit{}, ErrSessionUnknown
	}
	if s.process.LookupExit == nil {
		return ProcessExit{}, ErrSessionUnknown
	}
	exit, err := s.process.LookupExit(ctx)
	if err != nil || !exit.Confirmed || !exit.Role.Confirmed || !exit.Bridge.Confirmed {
		return ProcessExit{}, ErrSessionUnknown
	}
	s.mu.Lock()
	s.exit = exit
	s.mu.Unlock()
	s.record.mu.Lock()
	s.record.diagnostic.Exit = exit
	s.record.diagnostic.Cleanup = "confirmed"
	s.record.mu.Unlock()
	s.releaseOwnership()
	return exit, nil
}
func (s *Session) checkInput() error {
	err := s.checkProcess()
	if err != nil {
		s.record.fail("input", err)
	}
	return err
}

func (s *Session) checkProcess() error {
	select {
	case <-s.done:
		return ErrSessionUnknown
	default:
	}
	if s.ctx.Err() != nil {
		return ErrSessionUnknown
	}
	if err := s.checkDirectory(); err != nil {
		return err
	}
	if err := s.process.trust.check(s.ctx, s.process); err != nil {
		return err
	}
	return nil
}
func (s *Session) checkBridgeBoundary() error {
	select {
	case <-s.done:
		return ErrSessionUnknown
	default:
	}
	if s.ctx.Err() != nil || s.checkDirectory() != nil {
		return ErrSessionUnknown
	}
	return s.process.trust.checkBound(s.ctx, s.process, true)
}
func closeProcessIO(p SessionProcess) {
	for _, c := range []io.Closer{p.Input, p.Output, p.Errors, p.BridgeInput, p.BridgeOutput} {
		if c != nil {
			_ = c.Close()
		}
	}
}
func (s *Session) checkDirectory() error {
	if err := s.supervisor.root.check(); err != nil {
		return err
	}
	for path, want := range s.paths {
		got, err := directoryID(path)
		resolved, resolveErr := filepath.EvalSymlinks(path)
		if err != nil || resolveErr != nil || got != want || resolved != path || sessionPrivateDir(path) != nil {
			return ErrSessionDirectory
		}
	}
	return nil
}

// AttachOriginal 只供受信适配器在首次 Codex thread 已落原检查点后调用。
// 不接收任何目标参数，不移动目录或重建输入；MCP 消息没有此入口。
func (s *Session) AttachOriginal(ctx context.Context) error {
	if err := s.checkDirectory(); err != nil {
		return err
	}
	role, err := s.supervisor.ledger.ResolveRoleSession(ctx, s.bridge.roleSnapshot())
	if err != nil {
		return err
	}
	id := roleIdentity(role)
	key := id.clientKey()
	v := s.supervisor
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.active[s.owner] != s {
		return ErrBridgeClosed
	}
	if key != s.clientKey {
		if s.clientKey != "" || key == "" {
			return store.ErrRoleSession
		}
		if v.clients[key] {
			return ErrSessionBusy
		}
		lock, err := v.root.exclusive("client-" + key)
		if err != nil {
			return err
		}
		s.clientKey, s.clientLock, v.clients[key] = key, lock, true
	}
	s.bridge.mu.Lock()
	defer s.bridge.mu.Unlock()
	if s.bridge.phase == "closed" {
		return ErrBridgeClosed
	}
	s.bridge.role = role.Clone()
	s.mu.Lock()
	s.identity = id
	s.mu.Unlock()
	return nil
}
func (s *Session) Close() error {
	s.once.Do(func() {
		s.cancel()
		if s.bridge != nil {
			s.bridge.fail(ErrSessionUnknown)
		}
		if s.stream != nil {
			s.stream.fail(ErrSessionUnknown)
		}
		closeProcessIO(s.process)
		go func() { _ = s.process.Stop() }()
	})
	return nil // 关闭角色进程绝不修改 Mandate、模型轮次或原工具终态。
}
func (s *Session) Wait(ctx context.Context) (ProcessExit, error) {
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.exit.Confirmed {
			return s.exit, ErrSessionUnknown
		}
		return s.exit, nil
	case <-ctx.Done():
		return ProcessExit{}, ctx.Err()
	}
}

func readJSONL(reader *bufio.Reader) ([]byte, error) {
	var frame []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(frame)+len(part) > MaxSessionFrameBytes+1 {
			return nil, ErrSessionProtocol
		}
		frame = append(frame, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if len(frame) != 0 {
				return nil, ErrSessionProtocol
			}
			return nil, err
		}
		frame = frame[:len(frame)-1]
		if len(frame) == 0 || !utf8.Valid(frame) || !json.Valid(frame) {
			return nil, ErrSessionProtocol
		}
		return frame, nil
	}
}

type sessionWrite struct {
	ctx   context.Context
	frame []byte
	done  chan error
}

// SessionStream 将实际 pipe 读写解耦。队列满或不完整帧关闭路径，不能丢帧后
// 沿最近输入继续；Send 成功只说明完整写入，不证明消费、模型发送或工具完成。
type SessionStream struct {
	guard     func([]byte) error
	input     io.WriteCloser
	output    io.ReadCloser
	conn      provider.ClaudeConnection
	reads     chan []byte
	writes    chan sessionWrite
	done      chan struct{}
	once      sync.Once
	check     func() error
	readCheck func() error
	written   atomic.Int64
}

func (*SessionStream) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.SessionStream") }
func newSessionStream(ctx context.Context, input io.WriteCloser, output io.ReadCloser, conn provider.ClaudeConnection, checks ...func() error) *SessionStream {
	s := &SessionStream{input: input, output: output, conn: conn, reads: make(chan []byte, MaxSessionQueue), writes: make(chan sessionWrite, MaxSessionQueue), done: make(chan struct{})}
	if len(checks) > 0 {
		s.check = checks[0]
	}
	if len(checks) > 1 {
		s.readCheck = checks[1]
	} else {
		s.readCheck = s.check
	}
	stop := context.AfterFunc(ctx, func() { s.fail(ErrSessionUnknown) })
	go func() {
		defer stop()
		reader := bufio.NewReader(output)
		for {
			frame, err := readJSONL(reader)
			if err != nil {
				s.fail(err)
				return
			}
			select {
			case s.reads <- frame:
			case <-s.done:
				return
			default:
				s.fail(ErrSessionUnknown)
				return
			}
		}
	}()
	go func() {
		for {
			select {
			case request := <-s.writes:
				if s.guard != nil {
					if err := s.guard(request.frame); err != nil {
						request.done <- err
						continue
					}
				}
				if s.check != nil {
					if err := s.check(); err != nil {
						s.fail(err)
						request.done <- err
						return
					}
				}
				if request.ctx.Err() != nil {
					s.fail(ErrSessionUnknown)
					request.done <- ErrSessionUnknown
					return
				}
				cancel := context.AfterFunc(request.ctx, func() { s.fail(ErrSessionUnknown) })
				timer := time.AfterFunc(2*time.Second, func() { s.fail(ErrSessionUnknown) })
				frame := append(request.frame, '\n')
				n, err := input.Write(frame)
				timer.Stop()
				cancel()
				if err != nil || n != len(frame) {
					s.fail(ErrSessionUnknown)
					request.done <- ErrSessionUnknown
					return
				}
				s.written.Add(1)
				request.done <- nil
			case <-s.done:
				return
			}
		}
	}()
	return s
}
func (s *SessionStream) fail(_ error) {
	s.once.Do(func() { close(s.done); _ = s.input.Close(); _ = s.output.Close() })
}
func (s *SessionStream) Connection() provider.ClaudeConnection { return s.conn }
func (s *SessionStream) Send(ctx context.Context, frame []byte) error {
	if s.guard != nil {
		if err := s.guard(frame); err != nil {
			return err
		}
	}
	if s.check != nil {
		if err := s.check(); err != nil {
			s.fail(err)
			return err
		}
	}
	if len(frame) == 0 || len(frame) > MaxSessionFrameBytes || !utf8.Valid(frame) || bytes.ContainsAny(frame, "\r\n") || !json.Valid(frame) {
		return ErrSessionProtocol
	}
	if ctx.Err() != nil {
		return ErrSessionUnknown
	}
	request := sessionWrite{ctx, bytes.Clone(frame), make(chan error, 1)}
	select {
	case <-s.done:
		return ErrSessionUnknown
	default:
	}
	select {
	case s.writes <- request:
	case <-s.done:
		return ErrSessionUnknown
	default:
		s.fail(ErrSessionUnknown)
		return ErrSessionUnknown
	}
	select {
	case err := <-request.done:
		return err
	case <-ctx.Done():
		s.fail(ErrSessionUnknown)
		return ErrSessionUnknown
	case <-s.done:
		return ErrSessionUnknown
	}
}
func (s *SessionStream) Receive(ctx context.Context) ([]byte, error) {
	if s.readCheck != nil {
		if err := s.readCheck(); err != nil {
			s.fail(err)
			return nil, err
		}
	}
	select {
	case frame := <-s.reads:
		return frame, nil
	default:
	}
	select {
	case frame := <-s.reads:
		return frame, nil
	case <-s.done:
		return nil, ErrSessionUnknown
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
