package domain

import "errors"

// Principal 由可信接入端建立。ID 是核实后的主体引用，不能采用正文或昵称。
type Principal struct {
	ID       string
	Kind     AuthorKind
	Verified bool
}

func (*Principal) UnmarshalJSON([]byte) error {
	return errors.New("身份仅可由可信接入端提供")
}

func (p Principal) Human() bool { return p.Verified && p.Kind == Human && validID(p.ID) }

type ControlGrant struct {
	Actor  string
	Ticket int64
	Action string
}

func (g ControlGrant) Valid() bool {
	return validID(g.Actor) && g.Ticket > 0 && (g.Action == "pause" || g.Action == "resume" || g.Action == "stop" || g.Action == "cancel")
}

// Control 是经来源核验和意图分类的单项建议。Visible 只代表本次目标可见。
type Control struct {
	Source, EventID           string
	Actor                     Principal
	Ticket                    int64
	Action, CallID, PauseID   string
	Repository, Thread        string
	Direct, Visible, Explicit bool
	PolicyRev, GrantRev       int64
}

func (c Control) KeyValid() bool { return validID(c.Source) && validID(c.EventID) }

type ControlScope struct {
	Ticket                                       int64
	Policy                                       Policy
	PolicyRev, GrantRev                          int64
	Owner                                        string
	Source, Repository, Thread, Scope, Requester string
	Strength                                     Strength
	PauseID, PausedBy                            string
	CallOwned, Active                            bool
	Grants                                       []ControlGrant
}

// EvaluateControl 不签发执行权。接单 Gate 的 follow_up 也不能用来证明有控制权。
func EvaluateControl(c Control, s ControlScope) (bool, string) {
	p := s.Policy
	g := ControlGrant{c.Actor.ID, c.Ticket, c.Action}
	switch {
	case !c.KeyValid() || !c.Visible || !c.Actor.Human() || !c.Explicit || !g.Valid() || c.Ticket != s.Ticket || !s.Active || !p.Valid() || c.Actor.ID == p.AgentID:
		return false, "not_authorized"
	case s.PolicyRev <= 0 || c.PolicyRev != s.PolicyRev || s.GrantRev <= 0 || c.GrantRev != s.GrantRev:
		return false, "policy_changed"
	case c.Direct:
		if c.Source != "ctl" || c.Thread != "" || c.Repository != "" {
			return false, "source_denied"
		}
	default:
		if c.Source == "ctl" || !p.Watches(c.Thread) || c.Source != p.Source || c.Source != s.Source || c.Repository != p.Repository || c.Repository != s.Repository || c.Thread != s.Thread || !validID(c.Thread) || p.Scope != s.Scope {
			return false, "source_denied"
		}
	}
	if c.Action == "cancel" {
		if !validID(c.CallID) || !s.CallOwned {
			return false, "target_unknown"
		}
	} else if c.CallID != "" {
		return false, "target_unknown"
	}
	if c.Action == "resume" {
		if !validID(c.PauseID) || c.PauseID != s.PauseID {
			return false, "stale_pause"
		}
	} else if c.PauseID != "" {
		return false, "stale_pause"
	}
	if c.Actor.ID == s.Owner {
		return true, "maintainer"
	}
	if c.Actor.ID == s.Requester && (c.Action == "pause" || c.Action == "resume" && s.PausedBy == c.Actor.ID) {
		original := Event{Key: EventKey{s.Source, s.Repository, c.EventID}, Thread: s.Thread, Kind: Comment, AuthorID: s.Requester, AuthorKind: Human, Scope: s.Scope, Strength: s.Strength, Body: "control"}
		if Gate(p, original, History{Owned: true}).Route == FollowUp {
			return true, "original_requester"
		}
	}
	for _, grant := range s.Grants {
		if grant == g {
			return true, "explicit_grant"
		}
	}
	return false, "not_authorized"
}
