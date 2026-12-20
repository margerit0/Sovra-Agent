package runner

import (
	"context"
	"errors"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// TreeProof 由受控执行端按原调用返回。Live 是整个边界内仍存活的成员数。
type TreeProof struct {
	Target                            store.TreeTarget
	Kind, Generation                  string
	Online, Exclusive, Safe, Complete bool
	NoBreakaway, SurvivesClose        bool
	NoMigration, Descendants          bool
	Live                              int
	Verdict, ResultRef                string
}

// Request 必须在实际接收点原子比对所给快照，变化或失联则拒绝。
// 受信宿主可提供 ProcessTrees；替身只用于契约，不证明系统进程退出。
type Trees interface {
	Inspect(store.TreeTarget) TreeProof
	Request(TreeProof, bool) bool
}

type Terminator struct {
	Ledger *store.Store
	Trees  Trees
	Grace  time.Duration
	Clock  func() (time.Time, bool)
}

func (r Terminator) now() int64 {
	if r.Clock == nil {
		return 0
	}
	t, ok := r.Clock()
	n := t.UnixNano()
	if !ok || n <= 0 || !time.Unix(0, n).Equal(t) {
		return 0
	}
	return n
}

func (r Terminator) deadline(after int64) int64 {
	n := r.now()
	if r.Grace <= 0 || n == 0 || n < after || n+int64(r.Grace) <= n {
		return 0
	}
	return n + int64(r.Grace)
}

// Sweep 在撤权提交之后独立执行。每次只观察当前事实，不等待宽限期或退出。
func (r Terminator) Sweep(ctx context.Context, ticket int64) error {
	if r.Ledger == nil || r.Trees == nil || r.Grace <= 0 && r.Clock != nil {
		return protocol.ErrDenied
	}
	calls, err := r.Ledger.Terminations(ctx, ticket)
	if err != nil {
		return err
	}
	var problems error
	for _, c := range calls {
		var proof TreeProof
		var plan store.TerminationStep
		err = r.Ledger.StepTermination(ctx, c.TreeTarget, func(v store.Termination) store.TerminationStep {
			if v.Managed {
				proof = r.Trees.Inspect(v.TreeTarget)
			}
			plan = r.decide(v, proof)
			return plan
		}, func() (bool, int64) {
			if plan.Signal == "force" && r.now() < plan.ObservedNS {
				return false, 0
			}
			if !r.Trees.Request(proof, plan.Signal == "force") {
				return false, 0
			}
			if plan.Signal == "normal" {
				return true, r.deadline(plan.ObservedNS)
			}
			return true, 0
		})
		problems = errors.Join(problems, err)
	}
	return problems
}

func (r Terminator) decide(v store.Termination, p TreeProof) store.TerminationStep {
	step := store.TerminationStep{Boundary: v.Boundary, Risk: "unknown", Reason: "owner_unknown", ObservedNS: v.ObservedNS, DeadlineNS: v.DeadlineNS}
	switch {
	case !v.Managed:
		step.Reason = "unmanaged"
		return step
	case !p.Online:
		step.Reason = "offline"
		return step
	case p.Target != v.TreeTarget || p.Generation == "" || !p.Complete || p.Live < 0:
		return step
	case !p.Exclusive:
		step.Reason = "shared"
		return step
	case p.Kind != "cooperative" && !contained(p):
		return step
	}
	boundary := p.Kind + ":" + p.Generation
	if v.Boundary != "" && v.Boundary != boundary {
		step.Reason = "owner_changed"
		return step
	}
	step.Boundary = boundary
	if p.Live == 0 {
		step.Reason = "exit_unconfirmed"
		if p.ResultRef != "" && (p.Verdict == "passed" || p.Verdict == "failed" || p.Verdict == "terminated") {
			step.Verdict, step.ResultRef = p.Verdict, p.ResultRef
		}
		return step
	}
	if !p.Safe {
		step.Risk = "high"
		step.Reason = "unsafe_to_interrupt"
		return step
	}
	step.Risk = "safe"
	n := r.now()
	if n > step.ObservedNS {
		step.ObservedNS = n
	}
	switch {
	case v.Normal == "unknown" || v.Forced == "unknown":
		step.Reason = "signal_unknown"
	case v.Forced == "received" || p.Kind == "cooperative" && v.Normal == "received":
		step.Reason = "exit_unconfirmed"
	case v.Normal == "none":
		step.Signal = "normal"
		step.Reason = "signal_unknown"
	case n == 0 || n < v.ObservedNS:
		step.Reason = "clock_untrusted"
	case v.DeadlineNS == 0:
		// 定向取消的正常退出已获确认，只从本次永久停止后的可信时刻开始计时。
		step.DeadlineNS = r.deadline(n)
		step.Reason = "exit_unconfirmed"
	case n < v.DeadlineNS:
		step.Reason = "grace"
	default:
		step.Signal = "force"
		step.Reason = "signal_unknown"
	}
	return step
}

// 原 Background 只持有单个受控检查的协作取消句柄，不具备强停能力。
type cooperativeChecks struct{ *Background }

func (b *Background) StopChecks(ctx context.Context, ticket int64) error {
	return (Terminator{Ledger: b.ledger, Trees: cooperativeChecks{b}}).Sweep(ctx, ticket)
}

func (b cooperativeChecks) Inspect(t store.TreeTarget) TreeProof {
	_, ok := b.active.Load(t.Call)
	return TreeProof{Target: t, Kind: "cooperative", Generation: t.Call, Online: ok, Exclusive: ok, Safe: ok, Complete: ok, Live: 1}
}
func (b cooperativeChecks) Request(p TreeProof, force bool) bool {
	return !force && p == b.Inspect(p.Target) && b.signal(p.Target.Call)
}
