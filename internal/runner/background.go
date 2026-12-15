package runner

import (
	"context"
	"sync"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// StartCheck 只接入固定的只读检查。由执行端持有实际任务，关闭结果通道且无结果表示失联。
// 收到 ctx.Done 时请求协作退出，完成或退出证据仍从原通道返回。
type StartCheck func(context.Context, protocol.Call, string) <-chan Result

type Background struct {
	ledger *store.Store
	start  StartCheck
	active sync.Map
}

func NewBackground(s *store.Store, start StartCheck) *Background {
	return &Background{ledger: s, start: start}
}

func (b *Background) Submit(ctx context.Context, a protocol.Assignment, op protocol.Operation, target string) (protocol.Call, error) {
	return b.ledger.QueueCheck(ctx, a, op, target)
}

// Claim 在有界交付后返回。长等待既不持有工单锁，也不依赖提交请求的存活期。
func (b *Background) Claim(ctx context.Context, c protocol.Call) (<-chan error, error) {
	if b.start == nil {
		return nil, protocol.ErrDenied
	}
	done := make(chan error, 1)
	err := b.ledger.ClaimCheck(ctx, c, func(target string) bool {
		task, cancel := context.WithCancel(context.WithoutCancel(ctx))
		results := b.start(task, c, target)
		if results == nil {
			cancel()
			return false
		}
		b.active.Store(c.CallID, cancel)
		go func() {
			defer close(done)
			defer cancel()
			defer b.active.Delete(c.CallID)
			r, ok := <-results
			if !ok || r.Call != c {
				r = Result{Call: c}
			}
			err := b.ledger.FinishCheck(context.WithoutCancel(ctx), r.Fact())
			if err == nil && (r.Version != c.Operation.Expected || (r.Verdict != "passed" && r.Verdict != "failed" && r.Verdict != "terminated")) {
				err = protocol.ErrUnknown
			}
			done <- err
		}()
		return true
	})
	if err != nil {
		return nil, err
	}
	return done, nil
}

func (b *Background) signal(id string) bool {
	cancel, ok := b.active.LoadAndDelete(id)
	if ok {
		cancel.(context.CancelFunc)()
	}
	return ok
}

// PauseSignal 只向同一账本的原只读检查请求协作退出。
func (b *Background) PauseSignal(s *store.Store) func(string) bool {
	return func(id string) bool { return s != nil && b.ledger == s && b.signal(id) }
}

func (b *Background) Cancel(ctx context.Context, a protocol.Assignment, id string) error {
	return b.ledger.CancelCheck(ctx, a, id, func() bool { return b.signal(id) })
}

// 同账本的原设备才可转交退出请求，不向 Worker 暴露任务句柄。
func (b *Background) Redirect(ctx context.Context, s *store.Store, a protocol.Assignment, p store.Progress, id string) (protocol.Call, error) {
	if s != b.ledger {
		return protocol.Call{}, protocol.ErrDenied
	}
	return s.Redirect(ctx, a, p, id, func() bool { return b.signal(id) })
}
