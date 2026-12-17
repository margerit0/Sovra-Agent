package runner

import (
	"context"
	"errors"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

var ErrMigration = errors.New("MVP 不支持迁移工作区，请等待原设备")

type workspaceWriter struct {
	ledger  *store.Store
	binding store.WorkspaceBinding
}

// BindWriter 只在原设备上复核已获准的 F01 目录。后续接续时必须同时
// 匹配原路径和物理身份。连接代次由已认证的宿主提供，禁止用会话位置替代。
func (w *Workspace) BindWriter(ctx context.Context, s *store.Store, a protocol.Assignment, device string, generation int64, prior store.WorkspaceBinding) (*Workspace, store.WorkspaceBinding, error) {
	var empty store.WorkspaceBinding
	if w == nil || s == nil || a.Workspace != w.ref {
		return nil, empty, protocol.ErrDenied
	}
	identity := Digest([]byte(w.ref.ID + "\x00" + w.dir))
	if prior != empty {
		if prior.DeviceID != device {
			return nil, empty, ErrMigration
		}
		if prior.TicketID != a.TicketID || prior.IdentityRef != identity || prior.WorkspaceRef != w.ref.ID || prior.BaseRef != w.ref.Base {
			return nil, empty, ErrChanged
		}
	}
	ok, err := s.WorkspaceAvailable(ctx, a, device, generation)
	if err != nil {
		return nil, empty, err
	}
	if !ok {
		return nil, empty, protocol.ErrDenied
	}
	var content string
	if prior == empty {
		content, err = w.Baseline(ctx)
		if err != nil {
			return nil, empty, err
		}
	} else {
		review := w.Review(ctx, a.AttemptID, prior.ContentRef, w.ref.Target, nil)
		switch review.Impact {
		case "independent":
			content = review.CurrentRef
		case "conflict":
			return nil, empty, protocol.ErrConflict
		default:
			return nil, empty, ErrChanged
		}
	}
	b, err := s.AdvanceWriter(ctx, a, prior, device, generation, identity, content)
	if err != nil {
		return nil, empty, err
	}
	copy := *w
	copy.writer = &workspaceWriter{s, b}
	return &copy, b, nil
}
