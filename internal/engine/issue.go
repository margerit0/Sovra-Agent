package engine

import (
	"context"
	"crypto/rand"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// Project 只能由受信环境选择。Issue 不提供本机路径、实际命令或验证预期。
type Project struct {
	Directory, Repository, Scope string
	Check                        runner.Check
}

// IssueFlow 是受控单仓库旅程，不装配真实客户端或渠道。Suggest 仅接收受限输入，
// 只允许有界的本机建议；付费或客户端发送仍需单独的出口仲裁。
type IssueFlow struct {
	Evaluator Evaluator
	Project   Project
	Suggest   func(context.Context, domain.Event) (string, error)
	Channel   Channel
}

func (f IssueFlow) delivery() Delivery {
	return Delivery{Router: Router{Ledger: f.Evaluator.Ledger}, Channel: f.Channel}
}

// Prepare 在接受后先处理确认，再独立派工，有效结果与待发回复一起提交。
// 重投只取回已有工作事实；非排队工单不能由这条路径重新取得执行权。
func (f IssueFlow) Prepare(ctx context.Context, event domain.Event, position int64, now time.Time) (store.Outcome, error) {
	s := f.Evaluator.Ledger
	if s == nil {
		return store.Outcome{}, protocol.ErrDenied
	}
	rec, err := s.Record(ctx, event, position)
	if err != nil {
		return store.Outcome{}, err
	}
	return f.PrepareRecorded(ctx, rec.ID, now)
}

// PrepareRecorded 从补收事务留下的原触发记录开始，重启后不要求适配器再投一次正文。
func (f IssueFlow) PrepareRecorded(ctx context.Context, id int64, now time.Time) (store.Outcome, error) {
	s := f.Evaluator.Ledger
	if s == nil {
		return store.Outcome{}, protocol.ErrDenied
	}
	o, err := f.Evaluator.Eval(ctx, id)
	if err != nil || o.State != "accepted" {
		return o, err
	}
	d := f.delivery()
	if err = d.Router.Sync(ctx); err != nil {
		return o, err
	}
	pending, err := s.AwaitingAssignment(ctx, o.TicketID)
	if err != nil || !pending {
		return o, err
	}
	replies, err := s.Replies(ctx, o.TicketID)
	if err != nil {
		return o, err
	}
	if len(replies) == 0 {
		return o, store.ErrThreadBusy
	}
	if _, err = d.Deliver(ctx, replies[0].Key, now); err != nil {
		return o, err
	}
	// 受信来源若还依赖平台身份和当前对话权限，确认投递的结果不能代替派工复核。
	if source, ok := f.Channel.(interface {
		CheckWork(context.Context, store.Reply) error
	}); ok {
		if err = source.CheckWork(ctx, replies[0]); err != nil {
			return o, err
		}
	}
	event, err := s.WorkInput(ctx, o.TicketID, id)
	if err != nil {
		return o, err
	}
	p := f.Project
	if f.Suggest == nil || event.Strength != domain.Patch || event.Key.Repository != p.Repository || event.Scope != p.Scope {
		return o, protocol.ErrDenied
	}
	b, err := runner.Bind(ctx, p.Directory, p.Repository, p.Scope, p.Check)
	if err != nil {
		return o, err
	}
	w, err := Assign(ctx, s, o.TicketID, b.Ref())
	if err != nil {
		return o, err
	}
	c, err := w.Plan(ctx, protocol.Operation{ID: "proposal", Action: protocol.Suggest, Expected: b.Ref().Base})
	if err != nil {
		return o, err
	}
	ack, err := w.Claim(ctx, rand.Text(), c)
	if err != nil {
		return o, err
	}
	var value string
	err = w.Execute(ctx, ack, func() (string, error) {
		var e error
		value, e = f.Suggest(ctx, event)
		if e != nil || value == "" {
			return "", protocol.ErrDenied
		}
		return protocol.Digest([]byte(value)), nil
	})
	if err != nil {
		return o, err
	}
	report, err := w.Repair(ctx, b, value)
	if err != nil {
		return o, err
	}
	return o, d.Router.Submit(ctx, b, report)
}

// Flush 不依赖工作区、模型或上次会话。未到期或收件未知的消息留在原队列。
func (f IssueFlow) Flush(ctx context.Context, ticket int64, now time.Time) error {
	d := f.delivery()
	if d.Router.Ledger == nil {
		return protocol.ErrDenied
	}
	replies, err := d.Router.Ledger.Replies(ctx, ticket)
	if err != nil {
		return err
	}
	for _, r := range replies {
		if _, err = d.Deliver(ctx, r.Key, now); err != nil {
			return err
		}
	}
	return nil
}
