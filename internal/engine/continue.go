package engine

import (
	"context"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Continue 只接收 Engine 核实的时钟及设备观测，不接受 Runner 自报的权限。
func (d Deployment) Continue(ctx context.Context, in store.HandoffRequest) (store.HandoffResult, error) {
	if !d.Cloud || d.Ledger == nil || !in.ClockTrusted || in.At.IsZero() {
		return store.HandoffResult{}, protocol.ErrDenied
	}
	return d.Ledger.ContinueRole(ctx, in)
}
