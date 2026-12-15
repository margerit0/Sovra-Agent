package engine

import (
	"context"
	"fmt"
	"regexp"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Router struct{ Ledger *store.Store }

func (r Router) Sync(ctx context.Context) error {
	for {
		advanced, err := r.Ledger.RouteNext(ctx)
		if err != nil || !advanced {
			return err
		}
	}
}

var safeScope = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]{0,150}$`)

const githubHeader = "Sovra 自动化 Agent\n"

// Preview 不发消息；只按原目标受众渲染可公开的结构化事实，不回显 Issue 或日志。
func (r Router) Preview(ctx context.Context, key string, d store.Destination) (string, error) {
	m, err := r.Ledger.VisibleReply(ctx, key, d)
	if err != nil {
		return "", err
	}
	if !safeScope.MatchString(m.Scope) {
		return "", protocol.ErrDenied
	}
	prefix := fmt.Sprintf("%s工单 #%d：", githubHeader, m.TicketID)
	switch m.Kind {
	case "request_confirmation", "status_answer", "question":
		c, err := r.Ledger.AttentionContent(ctx, key, d)
		if err != nil {
			return "", err
		}
		if m.TicketID == 0 {
			prefix = githubHeader
		}
		return attentionText(prefix, m.Scope, c)
	case "confirmation":
		if m.Strength == domain.Read {
			return prefix + fmt.Sprintf("将只读检查 `%s`，不改动文件。", m.Scope), nil
		}
		return prefix + fmt.Sprintf("将修正 `%s` 的配置并验证，交付补丁，不推送。", m.Scope), nil
	case "delivery":
		if _, err := r.Ledger.Patch(ctx, key, d); err != nil {
			return "", err
		}
		return prefix + fmt.Sprintf("已修改 `%s`，目标检查由失败变为通过。补丁 SHA-256：%s。", m.Scope, m.Version), nil
	case "failure":
		return prefix + fmt.Sprintf("`%s` 的目标检查未通过，无法继续，未交付补丁。", m.Scope), nil
	default:
		return "", protocol.ErrDenied
	}
}
