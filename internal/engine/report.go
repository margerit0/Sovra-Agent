package engine

import (
	"context"
	"errors"
	"regexp"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type Report struct {
	Assignment                        protocol.Assignment
	Status, QuestionRef               string
	Before, Edit, Verification, Patch runner.Result
}

// Repair 只消费一个显式的字段值建议，不以建议代替验证。不生成新的重试操作号。
func (w *Worker) Repair(ctx context.Context, b *runner.Workspace, value string) (Report, error) {
	if b == nil || value == "" {
		return Report{}, protocol.ErrDenied
	}
	read, err := w.Tool(ctx, b, "read", protocol.Read, b.Ref().Base, "")
	if err != nil {
		return Report{}, err
	}
	r := Report{Assignment: w.Assignment()}
	r.Before, err = w.Tool(ctx, b, "baseline", protocol.Verify, read.Version, "")
	if err != nil {
		return Report{}, err
	}
	if r.Before.Verdict != "failed" {
		return Report{}, errors.New("未复现目标错误，不能自动修改")
	}
	r.Edit, err = w.Tool(ctx, b, "edit", protocol.Edit, read.Version, value)
	if err != nil {
		return Report{}, err
	}
	r.Verification, err = w.Tool(ctx, b, "verify", protocol.Verify, r.Edit.Version, "")
	if err != nil {
		return Report{}, err
	}
	if r.Verification.Verdict != "passed" {
		r.Status = "retry"
		return r, nil
	}
	r.Patch, err = w.Tool(ctx, b, "patch", protocol.Patch, r.Edit.Version, "")
	if err != nil {
		return Report{}, err
	}
	r.Status = "ready"
	return r, nil
}

var questionID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,80}$`)

// Submit 不接收回复文案，Worker 只能提交结构化事实。最终判定仍依赖两端原记录。
func (r Router) Submit(ctx context.Context, b *runner.Workspace, in Report) error {
	if b == nil || b.Ref() != in.Assignment.Workspace {
		return protocol.ErrDenied
	}
	return r.submit(ctx, in, b.CheckVersion)
}

func (r Router) submit(ctx context.Context, in Report, check func(context.Context, string) error) error {
	if in.QuestionRef != "" && (in.Status != "waiting" || !questionID.MatchString(in.QuestionRef)) {
		return protocol.ErrDenied
	}
	report := store.Report{Assignment: in.Assignment, Status: in.Status, QuestionRef: in.QuestionRef,
		Before: in.Before.Fact(), Edit: in.Edit.Fact(), Verification: in.Verification.Fact(), Patch: in.Patch.Fact()}
	if err := r.Sync(ctx); err != nil {
		return err
	}
	return r.Ledger.CommitReport(ctx, report, in.Patch.Data, check)
}
