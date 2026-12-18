package runner

import (
	"context"
	"errors"
	"strings"
	"sync"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

var ErrWaitingDevice = errors.New("waiting_device: 等待绑定的原设备")

// RoutedTools 让模型 stdio 桥只持有工作区引用。实际目录只存在于工具端。
type RoutedTools interface {
	BridgeWorker
	WorkspaceRef() protocol.Workspace
	RunTool(context.Context, protocol.Receipt, string) (Result, error)
}

// RemoteTool 是受信宿主绑定的有界工具端。传输与双机装配由后续任务接入；
// 这里复用当前注册身份和唯一 Engine 的最后执行点，不开放任意命令或地址。
type RemoteTool struct {
	mu         sync.Mutex
	ledger     *store.Store
	workspace  *Workspace
	journal    *LocalJournal
	device     string
	generation int64
}

func NewRemoteTool(s *store.Store, b *Workspace, device string, generation int64, journals ...*LocalJournal) (*RemoteTool, error) {
	if s == nil || b == nil || device == "" || generation <= 0 {
		return nil, protocol.ErrDenied
	}
	if len(journals) > 1 || len(journals) == 1 && (journals[0] == nil || journals[0].device != device) {
		return nil, protocol.ErrDenied
	}
	r := &RemoteTool{ledger: s, workspace: b, device: device, generation: generation}
	if len(journals) == 1 {
		r.journal = journals[0]
	}
	return r, nil
}

func (r *RemoteTool) WorkspaceRef() protocol.Workspace { return r.workspace.Ref() }
func (r *RemoteTool) Matches(s *store.Store, device string) bool {
	return r != nil && r.ledger == s && r.device == device
}

func (r *RemoteTool) authorized(ctx context.Context, a protocol.Assignment) (context.Context, error) {
	if r.journal == nil {
		return ctx, protocol.ErrUnknown
	}
	p, err := r.ledger.RemoteReady(ctx, r.device, r.generation, a.TicketID)
	if err != nil {
		return ctx, err
	}
	if err = r.journal.control(p); err != nil {
		return ctx, err
	}
	return store.WithRemoteAction(ctx, p), nil
}

func (r *RemoteTool) bind(ctx context.Context, a protocol.Assignment) (*Workspace, error) {
	if a.Workspace != r.workspace.Ref() {
		return nil, protocol.ErrDenied
	}
	old, err := r.ledger.WorkspaceWriter(ctx, a.TicketID)
	if err != nil || old.DeviceID != r.device {
		return nil, protocol.ErrDenied
	}
	online, err := r.ledger.WorkspaceAvailable(ctx, a, r.device, r.generation)
	if err != nil {
		return nil, err
	}
	if !online {
		return nil, ErrWaitingDevice
	}
	b, _, err := r.workspace.BindWriter(ctx, r.ledger, a, r.device, r.generation, old)
	return b, err
}

func (r *RemoteTool) Record(ctx context.Context, message string, c protocol.Call) (protocol.Receipt, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, err := r.authorized(ctx, c.Assignment)
	if err != nil {
		return protocol.Receipt{}, err
	}
	b, err := r.bind(ctx, c.Assignment)
	if err != nil {
		return protocol.Receipt{}, err
	}
	if !strings.HasSuffix(b.writer.binding.ContentRef, "."+c.Operation.Expected) && !(c.Operation.Action == protocol.Read && c.Operation.Expected == c.Workspace.Base) {
		return protocol.Receipt{}, ErrChanged
	}
	local, err := r.journal.Lookup(ctx, c)
	if err != nil {
		return protocol.Receipt{}, err
	}
	state, err := r.ledger.CallState(ctx, c.CallID)
	if err != nil {
		return protocol.Receipt{}, err
	}
	if local.State == "missing" && state != "planned" {
		return protocol.Receipt{}, protocol.ErrUnknown
	}
	if err = r.journal.Record(ctx, c); err != nil {
		return protocol.Receipt{}, err
	}
	return Record(ctx, r.ledger, message, c)
}

type remoteExecutor struct {
	ledger *store.Store
	called *bool
}

func (r remoteExecutor) Execute(ctx context.Context, ack protocol.Receipt, effect func() (string, error)) error {
	return r.ledger.DispatchLocal(ctx, ack, func() (string, error) { *r.called = true; return effect() })
}

func (r *RemoteTool) Run(ctx context.Context, ack protocol.Receipt, value string) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	ctx, err := r.authorized(ctx, ack.Call.Assignment)
	if err != nil {
		return Result{}, err
	}
	b, err := r.bind(ctx, ack.Call.Assignment)
	if err != nil {
		return Result{}, err
	}
	if err = r.journal.begin(ack.Call); err != nil {
		return Result{}, err
	}
	called := false
	result, err := b.Run(ctx, remoteExecutor{r.ledger, &called}, ack, value)
	return result, errors.Join(err, r.journal.finish(ack.Call, result.Fact(), called, err))
}

func (r *RemoteTool) CheckVersion(ctx context.Context, a protocol.Assignment, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.Workspace != r.workspace.Ref() {
		return protocol.ErrDenied
	}
	ctx, err := r.authorized(ctx, a)
	if err != nil {
		return err
	}
	online, err := r.ledger.WorkspaceAvailable(ctx, a, r.device, r.generation)
	if err != nil {
		return err
	}
	if !online {
		return ErrWaitingDevice
	}
	return r.workspace.CheckVersion(ctx, version)
}
