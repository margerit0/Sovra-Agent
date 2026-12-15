package engine

import (
	"context"
	"sync"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Activity string

const (
	Preparing  Activity = "preparing"
	Turn       Activity = "turn"
	Background Activity = "background"
	Offline    Activity = "offline"
	HandedOff  Activity = "handed_off"
	Idle       Activity = "idle"
)

type WakeReason string

const (
	FollowUp  WakeReason = "follow_up"
	Status    WakeReason = "status"
	Automatic WakeReason = "automatic"
)

type job struct {
	id            int64
	workspace     protocol.Workspace
	placement     domain.Placement
	worker        *Worker
	queued, human bool
}

// 每个活动 Engine 持有一个 Scheduler。排队不授予执行权，领取时才首派或复用。
type Scheduler struct {
	mu     sync.Mutex
	ledger *store.Store
	limit  int
	jobs   map[int64]*job
	queue  []*job
}

func NewScheduler(s *store.Store, n int) (*Scheduler, error) {
	if n < 1 || s == nil {
		return nil, protocol.ErrDenied
	}
	limit, err := s.ControlLimit(context.Background(), n)
	if err != nil {
		return nil, err
	}
	n = limit
	return &Scheduler{ledger: s, limit: n, jobs: make(map[int64]*job)}, nil
}

func (s *Scheduler) Enqueue(id int64, b protocol.Workspace, p domain.Placement) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id <= 0 || !p.Valid() || p.SessionRef == "" || p.Slot != "" {
		return protocol.ErrDenied
	}
	if j := s.jobs[id]; j != nil {
		if j.workspace != b || j.placement != p {
			return protocol.ErrConflict
		}
		return nil
	}
	j := &job{id: id, workspace: b, placement: p, queued: true}
	s.jobs[id] = j
	s.queue = append(s.queue, j)
	return nil
}

// Wake 返回非空时直接将输入交给原执行者。能由 Router 直接回答的查询无需排队。
func (s *Scheduler) Wake(id int64, reason WakeReason, answerable bool) (*Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[id]
	if j == nil || j.worker == nil || (reason != FollowUp && reason != Automatic && reason != Status) {
		return nil, protocol.ErrDenied
	}
	if reason == Status && answerable {
		return nil, nil
	}
	if j.worker.Assignment().Placement.Slot != "" {
		return j.worker, nil
	}
	human := reason != Automatic
	if j.queued && (!human || j.human) {
		return nil, nil
	}
	if j.queued {
		s.remove(j)
	}
	j.human = human
	j.queued = true
	s.queue = append(s.queue, j)
	return nil, nil
}

func (s *Scheduler) remove(j *job) {
	for i, v := range s.queue {
		if v == j {
			s.queue = append(s.queue[:i], s.queue[i+1:]...)
			break
		}
	}
	j.queued = false
}

func (s *Scheduler) Next(ctx context.Context) (*Worker, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ordinary := 0
	extra := false
	slots, err := s.ledger.ActiveSlots(ctx)
	if err != nil {
		return nil, err
	}
	for id, j := range s.jobs {
		if j.worker != nil {
			if _, ok := slots[j.worker.Assignment().AttemptID]; !ok {
				s.remove(j)
				delete(s.jobs, id)
			}
		}
	}
	for _, slot := range slots {
		switch slot {
		case "ordinary":
			ordinary++
		case "human":
			extra = true
		}
	}
	var next *job
	for _, j := range s.queue {
		if j.human {
			next = j
			break
		}
		if next == nil {
			next = j
		}
	}
	if next == nil {
		return nil, nil
	}
	slot := "ordinary"
	if ordinary >= s.limit {
		if extra || !next.human {
			return nil, nil
		}
		slot = "human"
	}
	if next.worker == nil {
		p := next.placement
		p.Slot = slot
		a, err := s.ledger.AssignAt(ctx, next.id, next.workspace, p)
		if err != nil {
			s.remove(next)
			delete(s.jobs, next.id)
			return nil, err
		}
		next.worker = &Worker{ledger: s.ledger, assignment: a, scheduled: true}
	} else if err := next.worker.setSlot(ctx, slot); err != nil {
		return nil, err
	}
	s.remove(next)
	return next.worker, nil
}

func (w *Worker) setSlot(ctx context.Context, slot string) error {
	w.change.Lock()
	defer w.change.Unlock()
	if err := w.ledger.SetSlot(ctx, w.Assignment(), slot); err != nil {
		return err
	}
	w.mu.Lock()
	w.assignment.Placement.Slot = slot
	w.mu.Unlock()
	return nil
}

// Activity 接收执行端汇总的当前状态。Offline 仅表示离线未领，仍运行的后台工作用 Background。
func (s *Scheduler) Activity(ctx context.Context, w *Worker, state Activity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w == nil {
		return protocol.ErrDenied
	}
	a := w.Assignment()
	j := s.jobs[a.TicketID]
	if j == nil || j.worker != w {
		return protocol.ErrDenied
	}
	switch state {
	case Preparing, Turn, Background:
		if a.Placement.Slot == "" {
			return protocol.ErrDenied
		}
		return nil
	case Offline, HandedOff, Idle:
		return w.setSlot(ctx, "")
	}
	return protocol.ErrDenied
}

// Configure 与领取名额共用调度锁。旧操作重放后只加载最新并发值。
func (s *Scheduler) Configure(ctx context.Context, by domain.Principal, id, action string, fp [32]byte, expected int64, in store.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ledger.Configure(ctx, by, id, action, fp, expected, in); err != nil {
		return err
	}
	n, err := s.ledger.ControlLimit(context.WithoutCancel(ctx), s.limit)
	if err == nil {
		s.limit = n
	}
	return err
}
func (s *Scheduler) Ledger() *store.Store { return s.ledger }
