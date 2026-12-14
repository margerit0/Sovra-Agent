package engine

import (
	"context"
	"strings"
	"unicode/utf8"

	"sovra/internal/provider"
	"sovra/internal/store"
)

// Prepare 只接收受信控制面为本次用途筛过的正文。正文不进入账本，
// 指纹与实际客户端输入协议一致。此入口没有发送器。
func Prepare(ctx context.Context, s *store.Store, in store.Preparation, text string) (store.Dispatch, error) {
	if len(text) == 0 || len(text) > 32<<10 || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return store.Dispatch{}, provider.ErrUsageIdentity
	}
	var fingerprint string
	switch in.Target.Client {
	case "codex":
		fingerprint = provider.CodexInputFingerprint(text)
	case "claude":
		fingerprint = provider.ClaudeInputFingerprint(text)
	default:
		return store.Dispatch{}, provider.ErrUsageIdentity
	}
	return s.PrepareDispatch(ctx, in, fingerprint)
}
