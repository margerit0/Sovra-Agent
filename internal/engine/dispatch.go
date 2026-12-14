package engine

import (
	"context"
	"crypto/rand"

	"sovra/internal/protocol"
	"sovra/internal/runner"
)

func (w *Worker) Claim(ctx context.Context, message string, c protocol.Call) (protocol.Receipt, error) {
	if w.Assignment() != c.Assignment {
		return protocol.Receipt{}, protocol.ErrDenied
	}
	return runner.Record(ctx, w.ledger, message, c)
}

// Execute 仅供受信本机工具桥交付一个有界动作。登记不调用工具。
func (w *Worker) Execute(ctx context.Context, r protocol.Receipt, effect func() (string, error)) error {
	if r.Call.Assignment != w.Assignment() || effect == nil {
		return protocol.ErrDenied
	}
	return w.ledger.DispatchLocal(ctx, r, effect)
}

// Tool 的动作来自受限工具桥；调用者不能传入命令、目录或验证结论。
func (w *Worker) Tool(ctx context.Context, b *runner.Workspace, id string, action protocol.Action, expected, value string) (runner.Result, error) {
	if b == nil || b.Ref() != w.Assignment().Workspace {
		return runner.Result{}, protocol.ErrDenied
	}
	op := protocol.Operation{ID: id, Action: action, Expected: expected}
	if value != "" {
		op.Parameter = runner.Digest([]byte(value))
	}
	c, err := w.Plan(ctx, op)
	if err != nil {
		return runner.Result{}, err
	}
	ack, err := w.Claim(ctx, rand.Text(), c)
	if err != nil {
		return runner.Result{}, err
	}
	return b.Run(ctx, w, ack, value)
}
