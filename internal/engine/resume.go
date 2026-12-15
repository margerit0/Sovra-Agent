package engine

import (
	"context"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// ResumePlan 由受信入口按最后一条已归属的人工要求装配。无追问时 Latest 为零。
type ResumePlan struct {
	Workspace  *runner.Workspace
	Intent     string
	Latest     int64
	VerifyOnly bool
	Proofs     []runner.Proof
}
type Resumption struct {
	Worker   *Worker
	Decision store.ControlDecision
	Review   runner.Review
	Question string
}

func (s *Scheduler) Resume(ctx context.Context, c domain.Control, p ResumePlan) (Resumption, error) {
	return s.resumeQuestion(ctx, c, p, "", 0, "", "", "")
}

func (s *Scheduler) resumeQuestion(ctx context.Context, c domain.Control, p ResumePlan, question string, trigger int64, kind, call, target string) (Resumption, error) {
	var r Resumption
	if c.Action != "resume" {
		return r, protocol.ErrDenied
	}
	var ref protocol.Workspace
	if p.Workspace != nil {
		ref = p.Workspace.Ref()
	}
	pause, err := s.ledger.ReviewPermit(ctx, c, ref)
	if err != nil {
		return r, err
	}
	if pause.ID != "" && p.Workspace != nil {
		r.Review = p.Workspace.Review(ctx, pause.ID, pause.BaselineRef, p.Intent, p.Proofs)
	}
	v := r.Review
	review := store.ResumeCheck{Pause: pause, Workspace: ref, Latest: p.Latest, VerifyOnly: p.VerifyOnly, Current: v.CurrentRef, Intent: v.IntentRef, Impact: v.Impact, Version: v.Version, Proofs: v.ProofRefs, QuestionID: question, AnswerTrigger: trigger, AnswerKind: kind, AnswerCallID: call, AnswerCallTarget: target}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, a, ask, err := s.ledger.Resume(ctx, c, review, s.limit)
	if err != nil {
		return Resumption{}, err
	}
	r.Decision = d
	if ask {
		r.Question = "当前工作区或依赖与待办的关系不明确，应该按哪个目标继续？"
		if v.Impact == "conflict" {
			r.Question = "人工修改或依赖规则与原目标冲突，要保留当前版本并调整原目标吗？"
		}
	}
	if a.AttemptID != "" {
		r.Worker = s.adopt(a)
	}
	return r, nil
}

// 调用方持有调度锁。旧对象仍绑定旧代次，不能通过替换对象取得新执行权。
func (s *Scheduler) adopt(a protocol.Assignment) *Worker {
	if old := s.jobs[a.TicketID]; old != nil {
		s.remove(old)
	}
	w := &Worker{ledger: s.ledger, assignment: a, scheduled: a.Placement.SessionRef != ""}
	p := a.Placement
	p.Slot = ""
	s.jobs[a.TicketID] = &job{id: a.TicketID, workspace: a.Workspace, placement: p, worker: w}
	return w
}
