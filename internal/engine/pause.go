package engine

import (
	"context"
	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Pause 接收可信入口分类后的明确请求。baseline 是最近已知工作版本，缺失不能延迟冻结。
// signal 仅发起协作退出，调用方从原调用查询实际结果。
func Pause(ctx context.Context, s *store.Store, c domain.Control, baseline string, signal func(string) bool) (store.Pause, error) {
	if s == nil || c.Action != "pause" {
		return store.Pause{}, protocol.ErrDenied
	}
	return s.Pause(ctx, c, baseline, signal)
}
