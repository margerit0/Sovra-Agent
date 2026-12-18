package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"sovra/internal/protocol"
)

// WorkspaceBinding 在原工单绑定上追加设备和内容证据。ContentRef 是 F03
// 的三段摘要，绝对路径、文件和依赖正文均留在工具端。
type WorkspaceBinding struct {
	TicketID, Generation, WriterEpoch                                   int64
	WorkspaceRef, DeviceID, IdentityRef, BaseRef, ContentRef, AttemptID string
}

func (*WorkspaceBinding) UnmarshalJSON([]byte) error { return protocol.ErrDenied }

func readWriter(ctx context.Context, db rowReader, ticket int64) (WorkspaceBinding, error) {
	var b WorkspaceBinding
	err := db.QueryRowContext(ctx, `SELECT w.ticket_id,b.workspace_id,w.device_id,w.generation,w.identity_ref,b.base_ref,w.content_ref,w.writer_epoch,w.attempt_id
 FROM workspace_writers w JOIN workspace_bindings b USING(ticket_id) WHERE w.ticket_id=?`, ticket).Scan(&b.TicketID, &b.WorkspaceRef, &b.DeviceID, &b.Generation, &b.IdentityRef, &b.BaseRef, &b.ContentRef, &b.WriterEpoch, &b.AttemptID)
	return b, err
}

// 只供 Engine 取得下次复核的比较值，当前记录本身不能授权写入。
func (s *Store) WorkspaceWriter(ctx context.Context, ticket int64) (WorkspaceBinding, error) {
	return readWriter(ctx, s.reader, ticket)
}

// AdvanceWriter 仅由受信工具端在核对身份、内容后调用。首次传零值，
// 后续必须匹配完整旧记录。连接换代本身不改变写代次。
func (s *Store) AdvanceWriter(ctx context.Context, a protocol.Assignment, old WorkspaceBinding, device string, generation int64, identity, content string) (WorkspaceBinding, error) {
	next := WorkspaceBinding{TicketID: a.TicketID, WorkspaceRef: a.Workspace.ID, DeviceID: device, Generation: generation, IdentityRef: identity, BaseRef: a.Workspace.Base, ContentRef: content, WriterEpoch: old.WriterEpoch + 1, AttemptID: a.AttemptID}
	parts := strings.Split(content, ".")
	if len(identity) != 64 || len(parts) != 3 || len(parts[0]) != 64 || len(parts[1]) != 64 || len(parts[2]) != 64 {
		return WorkspaceBinding{}, protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	if !s.connected(device, generation) {
		return WorkspaceBinding{}, protocol.ErrDenied
	}
	f := s.fence(a.TicketID)
	f.Lock()
	defer f.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := settledWorker(tx, a); err != nil {
			return err
		}
		var ok bool
		if err := workspaceOnline(tx, a, device, generation, &ok); err != nil {
			return err
		}
		if !ok {
			return protocol.ErrDenied
		}
		current, err := readWriter(ctx, tx, a.TicketID)
		if errors.Is(err, sql.ErrNoRows) && old == (WorkspaceBinding{}) {
			_, err = tx.Exec("INSERT INTO workspace_writers VALUES(?,?,?,?,?,1,?)", a.TicketID, device, generation, identity, content, a.AttemptID)
			return err
		}
		if err != nil {
			return err
		}
		if current != old || old.DeviceID != device || old.IdentityRef != identity {
			return protocol.ErrDenied
		}
		_, err = tx.Exec("UPDATE workspace_writers SET generation=?,content_ref=?,writer_epoch=writer_epoch+1,attempt_id=? WHERE ticket_id=?", generation, content, a.AttemptID, a.TicketID)
		return err
	})
	if err != nil {
		return WorkspaceBinding{}, err
	}
	return next, nil
}

type workspaceKey struct{}

// WorkspaceAction 由一次同步调用独占。仅在文件替换和结果核对都成功后提交新基线。
type WorkspaceAction struct {
	Binding WorkspaceBinding
	Next    string
}

func WithWorkspaceAction(ctx context.Context, action *WorkspaceAction) context.Context {
	return context.WithValue(ctx, workspaceKey{}, action)
}

func verifyWriter(ctx context.Context, tx *sql.Tx, c protocol.Call, action *WorkspaceAction) error {
	b, err := readWriter(ctx, tx, c.TicketID)
	if errors.Is(err, sql.ErrNoRows) && action == nil {
		// 保留未配对的全本地路径。已声明给设备的工作区不能绕过逐机复核。
		var paired bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM devices d,json_each(d.workspace_refs) j WHERE j.value=?)", c.Workspace.ID).Scan(&paired); err != nil {
			return err
		}
		if paired {
			return protocol.ErrDenied
		}
		return nil
	}
	if err != nil {
		return err
	}
	if action == nil || action.Binding != b || b.AttemptID != c.AttemptID ||
		!strings.HasSuffix(b.ContentRef, "."+c.Operation.Expected) && !(c.Operation.Action == protocol.Read && c.Operation.Expected == c.Workspace.Base) {
		return protocol.ErrDenied
	}
	var ok bool
	if err = workspaceOnline(tx, c.Assignment, b.DeviceID, b.Generation, &ok); err != nil {
		return err
	}
	if !ok {
		return protocol.ErrDenied
	}
	return nil
}

// ReplaceWorkspace 在 DispatchLocal 的工单锁内调用。连接锁顺序相反时直接拒绝。
// 事务外复核受限文件并本地替换，控制写者不能插在最终核验与替换之间。
func (s *Store) ReplaceWorkspace(ctx context.Context, c protocol.Call, replace func() error) error {
	action, _ := ctx.Value(workspaceKey{}).(*WorkspaceAction)
	if action == nil || c.Operation.Action != protocol.Edit || !s.links.TryLock() {
		return protocol.ErrDenied
	}
	defer s.links.Unlock()
	if !s.connected(action.Binding.DeviceID, action.Binding.Generation) {
		return protocol.ErrDenied
	}
	var result error
	err := s.transactThen(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, c.Assignment); err != nil {
			return err
		}
		if err := verifyWriter(ctx, tx, c, action); err != nil {
			return err
		}
		var state string
		if err := tx.QueryRow("SELECT state FROM tool_calls WHERE call_id=? AND ticket_id=? AND attempt_id=?", c.CallID, c.TicketID, c.AttemptID).Scan(&state); err != nil {
			return err
		}
		if state != "dispatching" {
			return protocol.ErrDenied
		}
		return nil
	}, func() { result = replace() })
	return errors.Join(err, result)
}
