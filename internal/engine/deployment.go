package engine

import (
	"context"
	"fmt"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Deployment struct {
	Ledger *store.Store
	Cloud  bool
}

type WakeSource interface{ Poll(context.Context) error }

// Poll 自身按来源游标逐页提交。失败保留已提交页，唤醒不直接派工。
func (d Deployment) Wake(ctx context.Context, src WakeSource) error {
	if d.Cloud || src == nil {
		return protocol.ErrDenied
	}
	if err := src.Poll(ctx); err != nil {
		return fmt.Errorf("补收缺口，已保留上次确认位置: %w", err)
	}
	return nil
}

func (d Deployment) Presence(ctx context.Context, device string, generation int64, now time.Time, timeout time.Duration) (string, error) {
	if !d.Cloud || d.Ledger == nil || timeout <= 0 || generation <= 0 {
		return "", protocol.ErrDenied
	}
	return d.Ledger.ControlStatus(ctx, device, generation, now.Add(-timeout))
}
