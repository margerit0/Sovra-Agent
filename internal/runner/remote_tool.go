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
	device     string
	generation int64
}

func NewRemoteTool(s *store.Store, b *Workspace, device string, generation int64) (*RemoteTool, error) {
	if s == nil || b == nil || device == "" || generation <= 0 {
		return nil, protocol.ErrDenied
	}
	return &RemoteTool{ledger: s, workspace: b, device: device, generation: generation}, nil
}

func (r *RemoteTool) WorkspaceRef() protocol.Workspace { return r.workspace.Ref() }
func (r *RemoteTool) Matches(s *store.Store, device string) bool {
	return r != nil && r.ledger == s && r.device == device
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
	b, err := r.bind(ctx, c.Assignment)
	if err != nil {
		return protocol.Receipt{}, err
	}
	if !strings.HasSuffix(b.writer.binding.ContentRef, "."+c.Operation.Expected) {
		return protocol.Receipt{}, ErrChanged
	}
	return Record(ctx, r.ledger, message, c)
}

type remoteExecutor struct{ ledger *store.Store }

func (r remoteExecutor) Execute(ctx context.Context, ack protocol.Receipt, effect func() (string, error)) error {
	return r.ledger.DispatchLocal(ctx, ack, effect)
}

func (r *RemoteTool) Run(ctx context.Context, ack protocol.Receipt, value string) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b, err := r.bind(ctx, ack.Call.Assignment)
	if err != nil {
		return Result{}, err
	}
	return b.Run(ctx, remoteExecutor{r.ledger}, ack, value)
}

func (r *RemoteTool) CheckVersion(ctx context.Context, a protocol.Assignment, version string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if a.Workspace != r.workspace.Ref() {
		return protocol.ErrDenied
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
