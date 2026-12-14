package engine

import (
	"context"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// Redirect 由原 Worker 在推理步边界提交结构化改令。输入回显不会自动进入此路径。
// 返回非空调用且退出待核对时已更新指令，须等原验证终态才能执行。
func (w *Worker) Redirect(ctx context.Context, b *runner.Background, input store.Input, fullID string) (protocol.Call, error) {
	w.change.Lock()
	defer w.change.Unlock()
	a := w.Assignment()
	if b == nil || a.Placement.Slot == "" || input.TicketID != a.TicketID || input.Session != a.Placement.SessionRef || input.Runner != a.Placement.RunnerID {
		return protocol.Call{}, protocol.ErrDenied
	}
	p := store.Progress{Position: input.Position, TriggerID: input.TriggerID, Ref: "target-verification"}
	next, err := b.Redirect(ctx, w.ledger, a, p, fullID)
	if next.CallID != "" {
		w.mu.Lock()
		w.assignment = next.Assignment
		w.mu.Unlock()
	}
	return next, err
}

// VerifyRedirect 只运行原绑定工作区中的受信目标，不接收脚本或模型给出的通过结论。
func (w *Worker) VerifyRedirect(ctx context.Context, b *runner.Workspace, c protocol.Call) (runner.Result, error) {
	if b == nil || c.Assignment != w.Assignment() || c.Workspace != b.Ref() || c.Operation.Action != protocol.Verify {
		return runner.Result{}, protocol.ErrDenied
	}
	r, err := w.Claim(ctx, "verify-"+c.CallID, c)
	if err != nil {
		return runner.Result{}, err
	}
	return b.Run(ctx, w, r, "")
}
