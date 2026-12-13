package engine

import (
	"context"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Worker 固定绑定一个已提交的执行尝试。模型不能指定目标目录或自行换单。
type Worker struct {
	ledger     *store.Store
	assignment protocol.Assignment
}

func Assign(ctx context.Context, s *store.Store, ticket int64, b protocol.Workspace) (*Worker, error) {
	a, err := s.Assign(ctx, ticket, b)
	if err != nil {
		return nil, err
	}
	return &Worker{s, a}, nil
}
func (w *Worker) Assignment() protocol.Assignment { return w.assignment }
func (w *Worker) Plan(ctx context.Context, op protocol.Operation) (protocol.Call, error) {
	return w.ledger.PlanCall(ctx, w.assignment, op)
}
