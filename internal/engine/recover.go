package engine

import (
	"context"
	"errors"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type RecoveryPlan struct {
	Workspace *runner.Workspace
	Session   InputSession
	Now       time.Time
	Lookup    func(string) (protocol.Fact, bool)
	Channel   Channel
}

type Recovery struct {
	Worker     *Worker
	Reason     string
	Checkpoint store.Checkpoint
	Replies    []store.Reply
}

// Recover 逐单接续。原回复独立对账，无需唤醒 Worker。设备查询不持有调度锁、
// 工单锁或写事务，返回后以原代次和当前控制状态决定能否创建下一次尝试。
func (q *Scheduler) Recover(ctx context.Context, id int64, p RecoveryPlan) (Recovery, error) {
	return q.recoverAt(ctx, id, p, 0)
}

func (q *Scheduler) recoverAt(ctx context.Context, id int64, p RecoveryPlan, expected int64) (Recovery, error) {
	var result Recovery
	s := q.ledger
	r, err := s.Restart(ctx, id)
	if err != nil {
		return result, err
	}
	if expected != 0 && expected != r.Epoch {
		return result, protocol.ErrConsumed
	}
	result.Reason = r.Phase
	result.Checkpoint, err = s.WorkerCheckpoint(ctx, id)
	if err != nil {
		return result, err
	}
	result.Replies, err = s.Replies(ctx, id)
	if err != nil {
		return result, err
	}
	switch r.Phase {
	case "paused", "stopped", "global":
		return result, nil
	}
	if p.Channel != nil {
		d := Delivery{Router: Router{Ledger: s}, Channel: p.Channel}
		for i, reply := range result.Replies {
			if reply.State == "sent" || reply.State == "permanent" || reply.State == "cancelled" {
				continue
			}
			state, err := d.Deliver(ctx, reply.Key, p.Now)
			if err != nil {
				return result, err
			}
			result.Replies[i] = state.Reply
		}
	}
	if r.Phase != "reconciling" {
		return result, nil
	}
	for _, key := range r.Calls {
		if p.Lookup == nil {
			continue
		}
		if fact, ok := p.Lookup(key); ok {
			if err = s.ReconcileCall(ctx, id, key, fact); err != nil && !errors.Is(err, protocol.ErrConsumed) {
				return result, err
			}
		}
	}
	for _, input := range r.Inputs {
		if p.Session == nil {
			result.Reason = "input_unknown"
			return result, nil
		}
		if err = s.ReconcileInput(ctx, input, p.Session.Lookup(input), p.Now); errors.Is(err, protocol.ErrUnknown) {
			result.Reason = "input_unknown"
			return result, nil
		}
		if err != nil {
			return result, err
		}
	}
	if p.Workspace == nil || p.Workspace.Ref() != r.Workspace {
		result.Reason = "workspace_mismatch"
		return result, nil
	}
	if _, err = p.Workspace.Baseline(ctx); err != nil {
		result.Reason = "workspace_unknown"
		return result, nil
	}
	result.Checkpoint, err = s.WorkerCheckpoint(ctx, id)
	if err != nil {
		return result, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	a, reason, err := s.RestartAttempt(ctx, r, q.limit)
	if err != nil {
		return result, err
	}
	result.Reason = reason
	if a.AttemptID != "" {
		result.Worker = q.adopt(a)
		result.Reason = "engine_restarted"
		result.Checkpoint.Calls = nil
	}
	return result, err
}
