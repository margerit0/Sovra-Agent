package engine

import (
	"context"
	"sync"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Worker 固定绑定一个已提交的执行尝试。模型不能指定目标目录或自行换单。
type Worker struct {
	change     sync.Mutex // 串行变更，等待账本期间允许接收端读取当前快照
	mu         sync.RWMutex
	scheduled  bool
	ledger     *store.Store
	assignment protocol.Assignment
}

func Assign(ctx context.Context, s *store.Store, ticket int64, b protocol.Workspace) (*Worker, error) {
	a, err := s.Assign(ctx, ticket, b)
	if err != nil {
		return nil, err
	}
	return &Worker{ledger: s, assignment: a}, nil
}

func (w *Worker) Assignment() protocol.Assignment {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.assignment
}

func (w *Worker) Plan(ctx context.Context, op protocol.Operation) (protocol.Call, error) {
	a := w.Assignment()
	if w.scheduled && a.Placement.Slot == "" {
		return protocol.Call{}, protocol.ErrDenied
	}
	return w.ledger.PlanCall(ctx, a, op)
}
