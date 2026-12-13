package domain

// Policy 是 F01 单仓库、单请求人、单文件的显式准入表。修订号由账本分配。
type Policy struct {
	RuleID      string
	Enabled     bool
	Source      string
	AgentID     string
	Requester   string
	Repository  string
	Scope       string
	MaxStrength Strength
}

func (p Policy) Valid() bool {
	return validID(p.RuleID) && validID(p.Source) && validID(p.AgentID) && validID(p.Requester) &&
		p.AgentID != p.Requester && validID(p.Repository) && validScope(p.Scope) &&
		(p.MaxStrength == Read || p.MaxStrength == Patch)
}

// History 只由 Engine 从账本确定；指纹冲突不能被标记成重放。
type History struct {
	Processed bool
	Owned     bool // 同来源、仓库、对话和范围，已有工单承接
}

type Route string

const (
	Deny     Route = "denied"
	Replay   Route = "replay"
	FollowUp Route = "follow_up"
	Assess   Route = "assess"
)

type Admission struct {
	Route  Route
	Reason string // 仅稳定原因码，不带入正文、账号或文件名
}

// Gate 不发放授权。只有 Assess 可进入新工作评估；追问不能启动第二份工作。
func Gate(p Policy, e Event, h History) Admission {
	switch {
	case e.Validate() != nil:
		return Admission{Deny, "invalid_event"}
	case h.Processed:
		return Admission{Replay, "already_processed"}
	case !p.Valid():
		return Admission{Deny, "invalid_policy"}
	case !p.Enabled:
		return Admission{Deny, "source_disabled"}
	case e.Key.Source != p.Source:
		return Admission{Deny, "source_denied"}
	case e.AuthorID == p.AgentID:
		return Admission{Deny, "self_message"}
	case e.AuthorKind != Human:
		return Admission{Deny, "not_human"}
	case e.AuthorID != p.Requester:
		return Admission{Deny, "actor_denied"}
	case e.Key.Repository != p.Repository:
		return Admission{Deny, "repository_denied"}
	case e.Scope != p.Scope:
		return Admission{Deny, "scope_denied"}
	case e.Strength > p.MaxStrength:
		return Admission{Deny, "strength_denied"}
	case h.Owned:
		return Admission{FollowUp, "owned_thread"}
	case e.Kind == Comment:
		return Admission{FollowUp, "comment"}
	default:
		return Admission{Assess, "explicit_allowlist"}
	}
}
