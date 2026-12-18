package runner

import (
	"context"
	"os"

	"sovra/internal/provider"
	"sovra/internal/store"
)

// ModelExit 只支持固定隔离接收方。没有客户端、代理、后台任务或重发入口。
// inspect 在意图提交后由受信接入端提供本轮过滤后的正文和独立观测。
type ModelExit struct {
	receiver *store.SyntheticReceiver
	inspect  func() (store.Preparation, string)
}

func NewSyntheticModelExit(route provider.Route, inspect func() (store.Preparation, string)) *ModelExit {
	return &ModelExit{store.NewSyntheticReceiver(route), inspect}
}

func (e *ModelExit) Last() provider.UsageTarget { return e.receiver.Last() }

func (e *ModelExit) Count() int64 { return e.receiver.Count() }

func (e *ModelExit) ConnectSyntheticPipe(input, output *os.File) error {
	if e == nil || e.receiver == nil {
		return store.ErrUsageDenied
	}
	return e.receiver.ConnectSyntheticPipe(input, output)
}

func (e *ModelExit) Deliver(ctx context.Context, s *store.Store, d store.Dispatch) (store.SendResult, error) {
	if e == nil || e.receiver == nil || e.inspect == nil {
		return store.SendResult{}, store.ErrUsageDenied
	}
	return s.SendModel(ctx, d.Target, d.PreparationID, e.receiver, e.inspect)
}
