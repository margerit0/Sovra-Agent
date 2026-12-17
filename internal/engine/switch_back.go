package engine

import (
	"context"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// 同步只准备指定会话。无法证明旧上下文一致时，从权威记录准备一个独立会话。
// 宿主不得在这两个回调中执行模型轮次、项目工具或交付。
type SwitchBackSession interface {
	Sync(context.Context, store.SwitchBackContext) (store.SwitchBackReady, error)
	Rebuild(context.Context, store.SwitchBackContext) (store.SwitchBackReady, error)
}

func (d Deployment) SwitchBack(ctx context.Context, in store.SwitchBackChange, local SwitchBackSession) (store.SwitchBackResult, error) {
	if !d.Cloud || d.Ledger == nil || local == nil {
		return store.SwitchBackResult{}, protocol.ErrDenied
	}
	return d.Ledger.SwitchBack(ctx, in, func(facts store.SwitchBackContext) (store.SwitchBackReady, error) {
		ready, err := local.Sync(ctx, facts.Clone())
		if err == nil && ready.ContextRef == facts.Ref() && ready.Session == facts.LocalSession {
			ready.Mode = "synced"
			return ready, nil
		}
		ready, err = local.Rebuild(ctx, facts.Clone())
		ready.Mode = "rebuilt"
		return ready, err
	})
}
