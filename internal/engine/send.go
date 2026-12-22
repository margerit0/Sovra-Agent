package engine

import (
	"context"

	"sovra/internal/runner"
	"sovra/internal/store"
)

func Send(ctx context.Context, s *store.Store, d store.Dispatch, exit *runner.ModelExit) (store.SendResult, error) {
	if s == nil || exit == nil {
		return store.SendResult{}, store.ErrUsageDenied
	}
	return exit.Deliver(ctx, s, d)
}
