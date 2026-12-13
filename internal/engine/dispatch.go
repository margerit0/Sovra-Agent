package engine

import (
	"context"
	"sovra/internal/protocol"
	"sovra/internal/runner"
)

func (w *Worker) Claim(ctx context.Context, message string, c protocol.Call) (protocol.Receipt, error) {
	if w.assignment != c.Assignment {
		return protocol.Receipt{}, protocol.ErrDenied
	}
	return runner.Record(ctx, w.ledger, message, c)
}

// Execute 仅供受信本机工具桥交付一个有界动作。登记不调用工具。
func (w *Worker) Execute(ctx context.Context, r protocol.Receipt, effect func() (string, error)) error {
	if r.Call.Assignment != w.assignment || effect == nil {
		return protocol.ErrDenied
	}
	return w.ledger.DispatchLocal(ctx, r, effect)
}
