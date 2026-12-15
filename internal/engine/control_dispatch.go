package engine

import (
	"context"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Direct 只接收由同机通道绑定主体的明确请求。两个入口都在 Store 的
// 同单锁或写连接内与 DispatchLocal、SendModel 和 ResolveDelivery 排序。
// 入口不缓存许可，也不依赖普通执行名额或模型来确认停止。
func (i Intent) Direct(ctx context.Context, r Intervention) error {
	c := r.Control
	if i.Ledger == nil || !c.Direct || !c.Actor.Human() || c.Source != "ctl" || !c.Visible || !c.Explicit || c.Ticket <= 0 {
		return protocol.ErrDenied
	}
	switch c.Action {
	case "stop":
		_, err := Stop(ctx, i.Ledger, c)
		return err
	case "pause":
		_, err := Pause(ctx, i.Ledger, c, r.Baseline, i.Signal)
		return err
	case "cancel":
		return i.Ledger.CancelControl(ctx, c, i.Signal)
	case "resume":
		if i.Scheduler == nil || i.Scheduler.ledger != i.Ledger {
			return protocol.ErrDenied
		}
		_, err := i.Scheduler.Resume(ctx, c, r.Plan)
		return err
	}
	return protocol.ErrDenied
}

// Gate 已据原事件核对来源与范围。明确叫停由 Eval 固定输入、目标和修订。
// 评估已被领取时只查原决定，绝不把 pending 当成成功或另发直接停止。
func (i Intent) conversationStop(ctx context.Context, r store.IntentRequest) (store.ControlDecision, error) {
	ev := Evaluator{Ledger: i.Ledger}
	a, _, err := ev.BeginStop(ctx, r.TriggerID, r.Control)
	if err != nil {
		return store.ControlDecision{}, err
	}
	if a == nil {
		prior, replay, err := i.Ledger.IntentReceipt(ctx, r)
		if err != nil || replay {
			return prior.Decision, err
		}
		return store.ControlDecision{}, protocol.ErrUnknown
	}
	d, err := i.Ledger.FinishStopIntent(ctx, a.Ref, r)
	if d.State == "stale" && err == nil {
		err = i.Ledger.AbandonEval(context.WithoutCancel(ctx), a.Ref)
	}
	return d, err
}
