package engine

import (
	"context"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// BeginStop 仅接受原对话已核实、目标唯一的明确叫停。与接单共用 Eval 排队和切版。
// 评估期间不占写锁。返回的引用不能用来修改动作或授予控制权。
func (e Evaluator) BeginStop(ctx context.Context, id int64, c domain.Control) (*store.Assessment, store.Outcome, error) {
	if e.Ledger == nil {
		return nil, store.Outcome{}, protocol.ErrDenied
	}
	event, err := e.Ledger.ControlCandidate(ctx, id, c)
	if err != nil {
		return nil, store.Outcome{}, err
	}
	if controlMeaning(controlText(event.Body)) != "stop" {
		return nil, store.Outcome{}, protocol.ErrDenied
	}
	return e.Ledger.BeginStopEval(ctx, id, c)
}

func (e Evaluator) FinishStop(ctx context.Context, ref store.EvalRef, c domain.Control) (store.ControlDecision, error) {
	if e.Ledger == nil {
		return store.ControlDecision{}, protocol.ErrDenied
	}
	return e.Ledger.FinishStopEval(ctx, ref, c)
}
