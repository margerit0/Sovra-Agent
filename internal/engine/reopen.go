package engine

import (
	"context"
	"strings"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Reopen 先由原 Eval 路径按已保存的人工消息复核，只有本条接续成功才核对原工作区。
// 重开评审、撤权后改由新单承接、已处理输入均不能借此唤醒旧执行者。
func (q *Scheduler) Reopen(ctx context.Context, trigger int64, plan RecoveryPlan) (Recovery, error) {
	out, err := q.ledger.Outcome(ctx, trigger)
	if err != nil {
		return Recovery{}, err
	}

	if out.Reason != "owned_thread" || out.TicketID == 0 {
		return Recovery{Reason: out.Reason}, nil
	}
	id, epoch, err := q.ledger.ReopenedTicket(ctx, trigger)
	if err != nil {
		return Recovery{}, err
	}
	return q.recoverAt(ctx, id, plan, epoch)
}

// StopAndReplace 对可信入口标记的混合输入先独立提交停止决定。
// 原事件键在控制和接单账本各用一次，乙被拒或评估失败不回滚甲。
func (e Evaluator) StopAndReplace(ctx context.Context, id int64, c domain.Control) (store.ControlDecision, store.Outcome, error) {
	if e.Ledger == nil {
		return store.ControlDecision{}, store.Outcome{}, protocol.ErrDenied
	}
	event, err := e.Ledger.ControlCandidate(ctx, id, c)
	if err != nil {
		return store.ControlDecision{}, store.Outcome{}, err
	}
	next, ok := strings.CutPrefix(controlText(event.Body), "停止这张工单，改做")
	if !ok || strings.TrimSpace(next) == "" || event.Kind != domain.Replacement || !c.Actor.Human() || !c.Visible || c.Ticket <= 0 {
		return store.ControlDecision{}, store.Outcome{}, protocol.ErrDenied
	}
	c.Action = "stop"
	c.Explicit = true
	req := store.IntentRequest{TriggerID: id, Control: c, Kind: "replace"}
	d, err := e.Ledger.StopIntent(ctx, req)
	if err != nil {
		return d, store.Outcome{}, err
	}
	if d.State == "conflict" {
		return d, store.Outcome{}, protocol.ErrConflict
	}
	o, err := e.Eval(ctx, id)
	return d, o, err
}
