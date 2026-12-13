// Package engine 协调已持久化的请求与评估，外部评估不占用写事务。
package engine

import (
	"context"
	"errors"
	"time"

	"sovra/internal/store"
)

type Evaluator struct {
	Ledger *store.Store
	Router func(context.Context, store.Assessment) (store.Proposal, error)
}

// Eval 按原 Trigger 处理。重复请求只读原事实，不派工、不推送、不外发确认。
func (e Evaluator) Eval(ctx context.Context, id int64) (store.Outcome, error) {
	a, o, err := e.Ledger.BeginEval(ctx, id)
	if err != nil || a == nil {
		return o, err
	}
	var p store.Proposal
	if e.Router == nil {
		err = errors.New("未配置评估路径")
	} else {
		p, err = e.Router(ctx, *a)
		if err != nil {
			err = errors.New("评估不可用")
		} else if p.Ref != a.Ref {
			err = store.ErrStale
		}
	}
	if err == nil {
		o, err = e.Ledger.FinishEval(ctx, p)
		if err == nil {
			return o, nil
		}
	}
	// 即使调用方取消，也尝试按原尝试退回待办；提交结果不明时不重做已落账的决定。
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if failure := e.Ledger.AbandonEval(cleanup, a.Ref); failure != nil && !errors.Is(failure, store.ErrStale) {
		err = errors.Join(err, failure)
	}
	return store.Outcome{}, err
}
