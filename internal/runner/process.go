package runner

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// ProcessCommand 只由受信执行宿主提供。Safe 不接受工具消息或进程自报。
// Executable 必须实现 ProcessChild 的启动协议；不提供客户端或账号发现。
type ProcessCommand struct {
	Executable  string
	Args, Env   []string
	Safe        bool
	Descendants []ProcessCommand
}

// ProcessEvent 是固定自建进程协议的观察；exit 另由原生 Wait 产生。
type ProcessEvent struct {
	Kind, Request, Detail                      string
	PID, ExitCode                              int
	WallNS, MonoNS, ObservedNS, ObservedMonoNS int64
}

type ProcessStats struct {
	PID, Normal, Force, ExitCode int
	Waited, Isolated             bool
	WaitError                    string
	Events                       []ProcessEvent
	ChildExitCodes               []int
}

// ProcessTrees 持有本轮独占的操作系统边界，不以 PID 名称查找或接管进程。
// 宿主退出或关闭观察句柄均不授权杀进程。临时目录须由宿主另外清理。
type ProcessTrees struct {
	mu    sync.Mutex
	root  string
	trees map[store.TreeTarget]*Process
}

type Process struct {
	mu             sync.Mutex
	target         store.TreeTarget
	generation     string
	native         *nativeTree
	input          *os.File
	safe, isolated bool
	normal, force  int
	normalReceived bool
	forceReceived  bool
	waited         bool
	waitErr        error
	exitCode       int
	events         []ProcessEvent
	changed        chan struct{}
	streamDone     chan struct{}
	waitDone       chan struct{}
	streamErr      error
	born           time.Time
}

func NewProcessTrees(root string) (*ProcessTrees, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return nil, protocol.ErrDenied
	}
	if err := os.Mkdir(root, 0700); err != nil {
		return nil, err
	}
	if err := ProtectDirectory(root); err != nil {
		return nil, err
	}
	actual, err := filepath.EvalSymlinks(root)
	if err != nil || actual != root {
		return nil, protocol.ErrDenied
	}
	return &ProcessTrees{root: root, trees: map[store.TreeTarget]*Process{}}, nil
}

// Start 在任何业务指令执行前加入独占 Job/cgroup，并建立受限执行上下文。
// 没有平台能力时返回错误，不退回普通进程组、父 PID 或 Isolated 布尔值。
func (h *ProcessTrees) Start(ctx context.Context, target store.TreeTarget, command ProcessCommand) (*Process, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if target.Ticket < 1 || target.Call == "" || target.Attempt == "" || h.trees[target] != nil || ctx.Err() != nil {
		return nil, protocol.ErrDenied
	}
	info, err := os.Lstat(command.Executable)
	if err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(command.Executable) {
		return nil, protocol.ErrDenied
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	selfInfo, err := os.Stat(self)
	if err != nil || !os.SameFile(info, selfInfo) {
		return nil, protocol.ErrDenied
	}
	if len(command.Descendants) > 1 {
		return nil, protocol.ErrDenied
	}
	for _, child := range command.Descendants {
		if child.Executable != command.Executable || !child.Safe || len(child.Descendants) != 0 {
			return nil, protocol.ErrDenied
		}
	}
	id := rand.Text()
	root := filepath.Join(h.root, "tree-"+id)
	if err = os.Mkdir(root, 0700); err != nil {
		return nil, err
	}
	for _, name := range []string{"bin", "work", "proc"} {
		if err = os.Mkdir(filepath.Join(root, name), 0700); err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(command.Executable)
	if err != nil {
		return nil, err
	}
	executable := filepath.Join(root, "bin", executableName)
	if err = os.WriteFile(executable, data, 0700); err != nil {
		return nil, err
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer inR.Close()
	outR, outW, err := os.Pipe()
	if err != nil {
		inW.Close()
		return nil, err
	}
	defer outW.Close()
	native, err := startNative(root, executable, command, inR, outW)
	if err != nil {
		inW.Close()
		outR.Close()
		return nil, err
	}
	p := &Process{target: target, generation: id, native: native, input: inW, safe: command.Safe,
		changed: make(chan struct{}), streamDone: make(chan struct{}), waitDone: make(chan struct{}), born: time.Now()}
	h.trees[target] = p
	go p.read(outR)
	go p.wait()
	if err = native.verify(); err != nil {
		// 只关闭该边界的输入；失败不授权扩大终止范围。
		inW.Close()
		return p, err
	}
	p.mu.Lock()
	p.isolated = true
	p.mu.Unlock()
	return p, nil
}

func (p *Process) wait() {
	code, err := p.native.wait(func(code int, detail string) {
		p.mu.Lock()
		p.append(ProcessEvent{Kind: "native-parent-exit", PID: p.native.pid(), ExitCode: code, Detail: detail})
		p.mu.Unlock()
	})
	p.mu.Lock()
	p.waited, p.exitCode, p.waitErr = err == nil, code, err
	event := ProcessEvent{Kind: "exit", PID: p.native.pid(), ExitCode: code, WallNS: time.Now().UnixNano()}
	if err != nil {
		event.Kind, event.Detail = "wait-failed", err.Error()
	} else {
		event.Detail = p.native.waitDetail()
	}
	p.append(event)
	p.mu.Unlock()
	close(p.waitDone)
}

func (p *Process) append(e ProcessEvent) {
	if e.WallNS == 0 {
		e.WallNS = time.Now().UnixNano()
	}
	if e.ObservedNS == 0 {
		e.MonoNS = int64(time.Since(p.born))
	}
	p.events = append(p.events, e)
	close(p.changed)
	p.changed = make(chan struct{})
}

func (p *Process) read(out *os.File) {
	defer out.Close()
	defer close(p.streamDone)
	s := bufio.NewScanner(out)
	for s.Scan() {
		var e ProcessEvent
		if json.Unmarshal(s.Bytes(), &e) != nil || e.Kind == "" {
			e = ProcessEvent{Kind: "diagnostic", Detail: s.Text()}
		}
		e.ObservedNS, e.ObservedMonoNS = time.Now().UnixNano(), int64(time.Since(p.born))
		p.mu.Lock()
		if len(p.events) >= 512 {
			p.streamErr = protocol.ErrUnknown
			p.mu.Unlock()
			return
		}
		p.append(e)
		p.mu.Unlock()
	}
	p.mu.Lock()
	p.streamErr = s.Err()
	close(p.changed)
	p.changed = make(chan struct{})
	p.mu.Unlock()
}

func (p *Process) Event(ctx context.Context, kind string) (ProcessEvent, error) {
	return p.event(ctx, kind, "")
}

func (p *Process) event(ctx context.Context, kind, request string) (ProcessEvent, error) {
	for {
		p.mu.Lock()
		for _, e := range p.events {
			if e.Kind == kind && (request == "" || e.Request == request) {
				p.mu.Unlock()
				return e, nil
			}
		}
		changed := p.changed
		p.mu.Unlock()
		select {
		case <-ctx.Done():
			return ProcessEvent{}, ctx.Err()
		case <-changed:
		case <-p.streamDone:
			// EOF 可与最后一个 ACK 同时到达，必须先查已记录事实。
			p.mu.Lock()
			for _, e := range p.events {
				if e.Kind == kind && (request == "" || e.Request == request) {
					p.mu.Unlock()
					return e, nil
				}
			}
			p.mu.Unlock()
			return ProcessEvent{}, protocol.ErrUnknown
		}
	}
}

func (p *Process) Stats() ProcessStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	var children []int
	var waitError string
	if p.waitErr != nil {
		waitError = p.waitErr.Error()
	}
	if p.waited {
		children = p.native.childExitCodes()
	}
	return ProcessStats{PID: p.native.pid(), Normal: p.normal, Force: p.force, ExitCode: p.exitCode, ChildExitCodes: children,
		Waited: p.waited, WaitError: waitError, Isolated: p.isolated, Events: append([]ProcessEvent(nil), p.events...)}
}

func (h *ProcessTrees) process(target store.TreeTarget) *Process {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.trees[target]
}

func (h *ProcessTrees) Inspect(target store.TreeTarget) TreeProof {
	p := h.process(target)
	if p == nil {
		return TreeProof{Target: target}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inspect()
}

func (p *Process) inspect() TreeProof {
	proof := TreeProof{Target: p.target, Kind: TreeKind, Generation: p.generation,
		Exclusive: true, Safe: p.safe, Live: -1}
	if p.waitErr != nil {
		return proof
	}
	live, err := p.native.members()
	if err != nil || !p.isolated {
		return proof
	}
	proof.Online, proof.Complete, proof.Live = true, true, live
	proof.NoBreakaway, proof.SurvivesClose, proof.NoMigration, proof.Descendants = true, true, true, true
	if live == 0 && p.waited {
		proof.Verdict = "passed"
		if p.forceReceived {
			proof.Verdict = "terminated"
		} else if p.exitCode != 0 {
			proof.Verdict = "failed"
		}
		proof.ResultRef = fmt.Sprintf("wait:%s:%d:%d", p.generation, p.native.pid(), p.exitCode)
	}
	return proof
}

// Request 重新查询原句柄/目录及边界配置。正常请求须收到带新请求号的 ACK；
// 强停成功仅表示系统接受请求，原 Wait 和全成员归零仍由 Inspect 单独提供。
func (h *ProcessTrees) Request(proof TreeProof, force bool) bool {
	p := h.process(proof.Target)
	if p == nil {
		return false
	}
	p.mu.Lock()
	if current := p.inspect(); current != proof || !current.Online || !current.Complete ||
		!current.Exclusive || !current.Safe || current.Live < 1 || p.streamErr != nil {
		p.mu.Unlock()
		return false
	}
	if force {
		if p.force != 0 || !p.normalReceived {
			p.mu.Unlock()
			return false
		}
		p.force++
		err := p.native.kill()
		p.forceReceived = err == nil
		p.append(ProcessEvent{Kind: "force-sent", PID: p.native.pid(), WallNS: time.Now().UnixNano()})
		p.mu.Unlock()
		return err == nil
	}
	if p.normal != 0 {
		p.mu.Unlock()
		return false
	}
	p.normal++
	id := rand.Text()
	p.append(ProcessEvent{Kind: "normal-sent", Request: id, PID: p.native.pid(), WallNS: time.Now().UnixNano()})
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// Windows 的标准匿名管道不保证支持 SetWriteDeadline；到期关闭原管道。
	timer := time.AfterFunc(3*time.Second, func() { _ = p.input.Close() })
	defer timer.Stop()
	if json.NewEncoder(p.input).Encode(ProcessEvent{Kind: "normal", Request: id}) != nil {
		return false
	}
	_, err := p.event(ctx, "normal-received", id)
	p.mu.Lock()
	p.normalReceived = err == nil
	p.mu.Unlock()
	return err == nil
}

// ReviewRisk 由受信宿主更新原调用的中断风险。下一次观察与发送重新核对，
// 旧的安全快照不能在风险变化后继续使用。
func (h *ProcessTrees) ReviewRisk(target store.TreeTarget, safe bool) error {
	p := h.process(target)
	if p == nil {
		return protocol.ErrDenied
	}
	p.mu.Lock()
	p.safe = safe
	p.mu.Unlock()
	return nil
}

// WaitEmpty 等原 Wait 与全边界归零；超时不等于退出。
func (h *ProcessTrees) WaitEmpty(ctx context.Context, target store.TreeTarget) (TreeProof, error) {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		p := h.Inspect(target)
		if p.Online && p.Complete && p.Live == 0 && p.ResultRef != "" {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return p, ctx.Err()
		case <-ticker.C:
		}
	}
}

// Close 仅读取并释放已退出的原边界；仍运行/失联时保留现场，不隐式强停。
func (h *ProcessTrees) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var result error
	for _, p := range h.trees {
		p.mu.Lock()
		proof := p.inspect()
		if !proof.Online || proof.Live != 0 || !p.waited {
			result = errors.Join(result, protocol.ErrUnknown)
		} else {
			result = errors.Join(result, p.input.Close(), p.native.close())
		}
		p.mu.Unlock()
	}
	return result
}

// ProcessChild 必须由受信可执行文件在普通命令分发之前调用。
// Windows 在创建时受限；Linux 在新命名空间内先挂载私有 /proc 并 chroot。
func ProcessChild(args []string) (bool, error) { return processChild(args) }

// ProtectDirectory 只保护宿主明确创建的目录，不扫描账号或凭据。
// 必须在保存私有材料和启动执行进程之前调用。
func ProtectDirectory(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return protocol.ErrDenied
	}
	actual, err := filepath.EvalSymlinks(path)
	if err != nil || actual != path {
		return protocol.ErrDenied
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() {
		return protocol.ErrDenied
	}
	return protectDirectory(path)
}

var _ Trees = (*ProcessTrees)(nil)
var _ io.Closer = (*ProcessTrees)(nil)
