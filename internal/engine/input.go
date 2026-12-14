package engine

import (
	"context"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// InputSession 按工单和原输入位置查证。接收回执无权推进已读位置。
type InputSession interface {
	Deliver(store.Input) store.InputResult
	Lookup(store.Input) store.InputResult
}

func (w *Worker) DeliverInput(ctx context.Context, pos int64, now time.Time, session InputSession) (store.Input, error) {
	a := w.Assignment()
	if session == nil || (w.scheduled && a.Placement.Slot == "") {
		return store.Input{}, protocol.ErrDenied
	}
	return w.ledger.TransferInput(ctx, a, pos, now, func(i store.Input, lookup bool) store.InputResult {
		if lookup {
			return session.Lookup(i)
		}
		return session.Deliver(i)
	})
}

func (w *Worker) Progress(ctx context.Context, p store.Progress) error {
	return w.ledger.CommitProgress(ctx, w.Assignment(), p)
}

// RouteInput 只从已提交的追问归属选人。原执行者空闲时入人工队列，领取后再投递。
func (s *Scheduler) RouteInput(ctx context.Context, trigger int64, now time.Time, session InputSession) (*Worker, store.Input, error) {
	id, pos, err := s.ledger.InputOwner(ctx, trigger)
	if err != nil {
		return nil, store.Input{}, err
	}
	w, err := s.Wake(id, FollowUp, false)
	if err != nil || w == nil {
		return nil, store.Input{}, err
	}
	input, err := w.DeliverInput(ctx, pos, now, session)
	return w, input, err
}
