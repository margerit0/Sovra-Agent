package engine

import (
	"context"
	"crypto/rand"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// ToolRoute 沿用云端角色的原尝试，只把受限工具意图交给绑定设备。
type ToolRoute struct {
	ledger     *store.Store
	assignment protocol.Assignment
	device     ToolDevice
}

// ToolDevice 由受信装配绑定原设备。传输包装不提供自由回调或第二份账本。
type ToolDevice interface {
	WorkspaceRef() protocol.Workspace
	Matches(*store.Store, string) bool
	Record(context.Context, string, protocol.Call) (protocol.Receipt, error)
	Run(context.Context, protocol.Receipt, string) (runner.Result, error)
	CheckVersion(context.Context, protocol.Assignment, string) error
}

func NewToolRoute(ctx context.Context, s *store.Store, a protocol.Assignment, device ToolDevice) (*ToolRoute, error) {
	if s == nil || device == nil {
		return nil, protocol.ErrDenied
	}
	b, err := s.WorkspaceWriter(ctx, a.TicketID)
	if err != nil || !device.Matches(s, b.DeviceID) || device.WorkspaceRef() != a.Workspace {
		return nil, protocol.ErrDenied
	}
	return &ToolRoute{ledger: s, assignment: a, device: device}, nil
}
func (r *ToolRoute) Assignment() protocol.Assignment  { return r.assignment }
func (r *ToolRoute) WorkspaceRef() protocol.Workspace { return r.assignment.Workspace }
func (r *ToolRoute) Plan(ctx context.Context, op protocol.Operation) (protocol.Call, error) {
	return r.ledger.PlanRemoteTool(ctx, r.assignment, op)
}
func (r *ToolRoute) Claim(ctx context.Context, message string, c protocol.Call) (protocol.Receipt, error) {
	if c.Assignment != r.assignment {
		return protocol.Receipt{}, protocol.ErrDenied
	}
	return r.device.Record(ctx, message, c)
}

// 自由回调不是远程工具。实际执行必须经过 RunTool 的固定动作校验。
func (*ToolRoute) Execute(context.Context, protocol.Receipt, func() (string, error)) error {
	return protocol.ErrDenied
}
func (r *ToolRoute) RunTool(ctx context.Context, ack protocol.Receipt, value string) (runner.Result, error) {
	if ack.Call.Assignment != r.assignment {
		return runner.Result{}, protocol.ErrDenied
	}
	return r.device.Run(ctx, ack, value)
}
func (r *ToolRoute) Tool(ctx context.Context, id string, action protocol.Action, expected, value string) (runner.Result, error) {
	op := protocol.Operation{ID: id, Action: action, Expected: expected}
	if value != "" {
		op.Parameter = protocol.Digest([]byte(value))
	}
	c, err := r.Plan(ctx, op)
	if err != nil {
		return runner.Result{}, err
	}
	ack, err := r.Claim(ctx, rand.Text(), c)
	if err != nil {
		return runner.Result{}, err
	}
	return r.RunTool(ctx, ack, value)
}

func (r Router) SubmitTool(ctx context.Context, tools *ToolRoute, in Report) error {
	if tools == nil || tools.ledger != r.Ledger || tools.assignment != in.Assignment {
		return protocol.ErrDenied
	}
	return r.submit(ctx, in, func(ctx context.Context, version string) error {
		return tools.device.CheckVersion(ctx, in.Assignment, version)
	})
}
