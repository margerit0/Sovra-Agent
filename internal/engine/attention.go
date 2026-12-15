package engine

import (
	"context"
	"fmt"
	"strings"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Attention struct{ Router Router }
type WorkIntent = store.WorkIntent

// Receive 仅确认新的人工工作请求，后续执行仍走原工单的输入与权限路径。
func (a Attention) Receive(ctx context.Context, trigger int64, intent WorkIntent) (store.Reply, error) {
	if a.Router.Ledger == nil {
		return store.Reply{}, protocol.ErrDenied
	}
	return a.Router.Ledger.Attend(ctx, trigger, intent, false)
}

func (a Attention) Query(ctx context.Context, trigger int64) (store.Reply, error) {
	if a.Router.Ledger == nil {
		return store.Reply{}, protocol.ErrDenied
	}
	return a.Router.Ledger.Attend(ctx, trigger, WorkIntent{}, true)
}
func (a Attention) Ask(ctx context.Context, request store.QuestionRequest) (store.Question, error) {
	if a.Router.Ledger == nil {
		return store.Question{}, protocol.ErrDenied
	}
	return a.Router.Ledger.AskQuestion(ctx, request)
}

func (a Attention) Fault(ctx context.Context, assignment protocol.Assignment, key, kind, output string, now time.Time) (store.Fault, error) {
	if a.Router.Ledger == nil {
		return store.Fault{}, protocol.ErrDenied
	}
	return a.Router.Ledger.RecordFault(ctx, assignment, key, kind, output, now)
}
func (a Attention) Retry(ctx context.Context, assignment protocol.Assignment, key string, now time.Time, attempt func() store.RetryOutcome) (store.Fault, error) {
	if a.Router.Ledger == nil {
		return store.Fault{}, protocol.ErrDenied
	}
	return a.Router.Ledger.RetryFault(ctx, assignment, key, now, attempt)
}

func (a Attention) Block(ctx context.Context, assignment protocol.Assignment, resource string, failed bool) error {
	if a.Router.Ledger == nil {
		return protocol.ErrDenied
	}
	return a.Router.Ledger.BlockAttention(ctx, assignment, resource, failed)
}

func (s *Scheduler) AdvanceAttention(ctx context.Context, r store.WakeRequest) (*Worker, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, state, err := s.ledger.AdvanceAttention(ctx, r, s.limit)
	if err != nil || a.AttemptID == "" {
		return nil, state, err
	}
	if old := s.jobs[a.TicketID]; old != nil && old.worker != nil && old.worker.Assignment() == a {
		return old.worker, state, nil
	}
	return s.adopt(a), state, nil
}

func attentionText(prefix, scope string, c store.AttentionContent) (string, error) {
	if c.QuestionID != "" {
		var question string
		switch c.Kind {
		case "permission":
			question = "缺少必要权限，请维护者为这一步核对最小权限，可以处理吗？"
		case "resource":
			question = "缺少必要资料，可以提供这一步所需的获准资料引用吗？"
		case "workspace":
			question = "当前工作区或依赖与待办存在分歧，应该按哪个目标继续？"
		case "verification":
			question = "缺少当前版本的验证证据，可以确认所需验证条件吗？"
		case "target":
			question = "这次请求指的是哪一张工单？"
		case "stop_scope":
			question = fmt.Sprintf("已暂停这张工单的新操作，仍有 %d 项在途操作待核对。接下来希望如何处理？可选：%s。", c.Awaiting, strings.Join(c.Options, "、"))
		default:
			return "", protocol.ErrDenied
		}
		return prefix + question, nil
	}
	if c.Kind == "policy_change" {
		return fmt.Sprintf("%s接单规则第 %s 版已变更，原请求不再满足接单条件。本单保留原授权，每次操作仍须核权。", prefix, c.Resource), nil
	}
	if c.Phase != "" {
		phases := map[string]string{"queued": "排队", "running": "执行中", "reconciling": "等待核对", "waiting": "等待条件", "review": "待审查", "blocked": "受阻", "failed": "失败", "closed": "正常结束", "paused": "已暂停"}
		phase, ok := phases[c.Phase]
		if !ok {
			return "", protocol.ErrDenied
		}
		verification := "尚无当前要求的通过证据"
		if c.Verified {
			verification = "当前要求已有通过证据"
		}
		return prefix + fmt.Sprintf("截至本次查询：%s；已保存 %d 条后续要求，已处理 %d 条；%s。", phase, c.Received, c.Consumed, verification), nil
	}
	if !safeScope.MatchString(c.Target) {
		return "", protocol.ErrDenied
	}
	switch c.Action {
	case "edit":
		return prefix + fmt.Sprintf("已收到修改 `%s` 的 `%s` 要求，尚待执行与验证。", scope, c.Target), nil
	case "verify":
		return prefix + fmt.Sprintf("已收到只验证 `%s` 的 `%s` 要求，尚待执行与验证。", scope, c.Target), nil
	}
	return "", protocol.ErrDenied
}
