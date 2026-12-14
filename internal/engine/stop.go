package engine

import (
	"context"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Stop 仅接收可信来源已分类的明确整单停止。绕过普通工作名额，
// 直接入口的身份绑定和原对话的语义识别由各自入口负责。
func Stop(ctx context.Context, s *store.Store, c domain.Control) (store.ControlDecision, error) {
	if s == nil || c.Action != "stop" {
		return store.ControlDecision{}, protocol.ErrDenied
	}
	d, err := s.Stop(ctx, c)
	if err == nil {
		switch d.State {
		case "stopped":
		case "conflict":
			err = protocol.ErrConflict
		default:
			err = protocol.ErrDenied
		}
	}
	return d, err
}
