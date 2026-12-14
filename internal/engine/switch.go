package engine

import (
	"context"
	"time"

	"sovra/internal/store"
)

// Switch 先持久冻结原角色，再在事务外检查目标，最后重读在途与当前授权。
// 检查端是受信、有界的配置观察能力，没有客户端启动或正文交付能力。
func Switch(ctx context.Context, s *store.Store, in store.SwitchChange, inspect func(context.Context) (store.SwitchCheck, error)) (store.SwitchResult, error) {
	if s == nil {
		return store.SwitchResult{}, store.ErrUsageDenied
	}
	r, fresh, err := s.BeginSwitch(ctx, in)
	if err != nil || !fresh {
		return r, err
	}
	var check store.SwitchCheck
	if inspect != nil {
		var problem error
		check, problem = inspect(ctx)
		if problem != nil {
			check = store.SwitchCheck{Failed: true}
		}
	}
	finish := ctx
	if ctx.Err() != nil {
		check = store.SwitchCheck{Failed: true}
		var cancel context.CancelFunc
		finish, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
	}
	r, err = s.FinishSwitch(finish, in.Target.OperationID, check)
	if err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		paused, pauseErr := s.PauseSwitch(cleanup, in.Target.OperationID)
		if pauseErr == nil {
			r = paused
		}
	}
	return r, err
}
