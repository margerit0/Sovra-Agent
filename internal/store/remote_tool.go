package store

import (
	"context"

	"sovra/internal/protocol"
)

// PlanRemoteTool 保存原设备的意图。连接不可用时仍可留待办，不能取得执行权。
func (s *Store) PlanRemoteTool(ctx context.Context, a protocol.Assignment, op protocol.Operation) (protocol.Call, error) {
	b, err := s.WorkspaceWriter(ctx, a.TicketID)
	if err != nil || b.WorkspaceRef != a.Workspace.ID || b.BaseRef != a.Workspace.Base {
		return protocol.Call{}, protocol.ErrDenied
	}
	var continued bool
	if err = s.reader.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM role_dispatch WHERE attempt_id=?)", a.AttemptID).Scan(&continued); err != nil {
		return protocol.Call{}, err
	}
	return s.planCall(ctx, a, op, "", continued)
}
