package engine

import (
	"context"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

func (d Deployment) Detect(ctx context.Context, device string, generation int64, now time.Time, timeout time.Duration, graceSeconds *int64, roles ...store.RoleKey) (store.Loss, error) {
	if !d.Cloud || d.Ledger == nil {
		return store.Loss{}, protocol.ErrDenied
	}
	grace := int64(30)
	if graceSeconds != nil {
		grace = *graceSeconds
	}
	return d.Ledger.DetectLoss(ctx, device, generation, now, timeout, grace, roles)
}
