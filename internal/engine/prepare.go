package engine

import (
	"context"

	"sovra/internal/provider"
	"sovra/internal/store"
)

// Prepare 只接收受信控制面为本次用途筛过的正文。正文不进入账本，
// 指纹与实际客户端输入协议一致。此入口没有发送器。
func Prepare(ctx context.Context, s *store.Store, in store.Preparation, text string) (store.Dispatch, error) {
	fingerprint, err := provider.InputFingerprint(in.Target.Client, text)
	if err != nil {
		return store.Dispatch{}, err
	}
	return s.PrepareDispatch(ctx, in, fingerprint)
}
