package domain

import "testing"

func TestControlGate(t *testing.T) {
	p := Policy{RuleID: "rule", Enabled: true, Source: "source", AgentID: "agent", Requester: "alice", Repository: "repo", Scope: "file", MaxStrength: Patch}
	s := ControlScope{Policy: p, PolicyRev: 1, GrantRev: 2, Owner: "owner", Requester: "alice", Source: "source", Repository: "repo", Scope: "file", Thread: "topic", Strength: Patch, Active: true, PauseID: "p2", PausedBy: "alice", Grants: []ControlGrant{{"bob", 1, "pause"}, {"bob", 2, "stop"}}}
	for _, direct := range []bool{false, true} {
		s.Ticket = 1
		c := Control{Source: "source", EventID: "x", Actor: Principal{"alice", Human, true}, Ticket: 1, Explicit: true, Visible: true, Repository: "repo", Thread: "topic", Direct: direct, PolicyRev: 1, GrantRev: 2}
		if direct {
			c.Source = "ctl"
			c.Repository = ""
			c.Thread = ""
		}
		check := func(action string, want bool) {
			t.Helper()
			c.Action = action
			if got, reason := EvaluateControl(c, s); got != want {
				t.Fatalf("%+v => %v %s", c, got, reason)
			}
		}
		check("stop", false)
		check("pause", true)
		c.PauseID = "p2"
		check("resume", true)
		s.PausedBy = "owner"
		check("resume", false)
		s.PausedBy = "alice"
		c.PauseID = "p1"
		check("resume", false)
		c.PauseID = ""
		s.Policy.Requester = "other"
		check("pause", false)
		s.Policy = p
		c.Actor.ID = "bob"
		check("stop", false)
		check("pause", true)
		c.Ticket = 2
		check("stop", false)
		s.Ticket = 2
		check("pause", false)
		check("stop", true)
		c.GrantRev = 1
		check("stop", false)
		c.GrantRev = 2
		c.Actor.ID = "owner"
		check("stop", true)
		c.Explicit = false
		check("stop", false)
		c.Explicit = true
		c.Actor.Kind = Bot
		check("stop", false)
		c.Actor.Kind = Human
		c.Actor.Verified = false
		check("stop", false)
		c.Actor.Verified = true
		c.Visible = false
		check("stop", false)
		c.Visible = true
		c.CallID = "other"
		check("cancel", false)
		c.CallID = ""
		c.Thread = "wrong"
		check("stop", false)
	}
}
