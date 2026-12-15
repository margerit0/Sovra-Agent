package integration_test

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func bound(t *testing.T, dir string) *runner.Workspace {
	b, e := runner.Bind(t.Context(), dir, issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, e)
	return b
}
func TestResume(t *testing.T) {
	for _, mode := range []string{"once", "stale", "denied", "revoked", "unknown", "stopped", "global", "conflict", "changed", "latest", "wrong_tree"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			dir := sampleRepo(t)
			b := bound(t, dir)
			q, w := scheduled(t, s, b)
			a := w.Assignment()
			owner := stopRequest(a.TicketID)
			must(t, s.SetControls(ctx, owner.Actor, 0, []domain.ControlGrant{{Actor: "delegate", Action: "resume", Ticket: a.TicketID}}))
			if mode == "unknown" {
				c, e := w.Plan(ctx, protocol.Operation{ID: "write", Action: protocol.Edit, Expected: "base", Parameter: "x"})
				must(t, e)
				r, e := w.Claim(ctx, "m", c)
				must(t, e)
				if e = w.Execute(ctx, r, func() (string, error) { return "", protocol.ErrUnknown }); e == nil {
					t.Fatal("写入失联未阻断")
				}
			}
			base, e := b.Baseline(ctx)
			must(t, e)
			pause := owner
			pause.EventID = "freeze"
			pause.Action = "pause"
			pause.Actor.ID = issue().Author.ID
			if mode == "denied" {
				pause.Actor = owner.Actor
			}
			p, e := engine.Pause(ctx, s, pause, base, nil)
			must(t, e)
			c := pause
			c.PauseID = p.ID
			c.EventID = "resume"
			c.Action = "resume"
			c.Actor.ID = issue().Author.ID
			plan := engine.ResumePlan{Workspace: b, Intent: b.Ref().Target}
			file := filepath.Join(dir, issue().Scope)
			switch mode {
			case "stale":
				c.PauseID = "older"
			case "revoked":
				c.Actor.ID = "delegate"
				must(t, s.SetControls(ctx, owner.Actor, 1, nil))
			case "stopped":
				_, e = engine.Stop(ctx, s, owner)
				must(t, e)
			case "global":
				must(t, s.SetGlobalPaused(ctx, true))
			case "conflict":
				must(t, os.WriteFile(file, []byte(`{"login":"custom"}`), 0600))
			case "wrong_tree":
				plan.Workspace = bound(t, sampleRepo(t))
			case "changed":
				change(t, s)
			case "latest":
				plan.Latest = change(t, s).TriggerID
				plan.VerifyOnly = true
			case "once":
				must(t, os.WriteFile(file, []byte(`{"login":"Sing in","log":"manual"}`+"\r\n"), 0600))
			}
			results := make(chan engine.Resumption, 3)
			var group sync.WaitGroup
			for range 3 {
				group.Go(func() {
					r, err := q.Resume(ctx, c, plan)
					if err != nil {
						t.Error(err)
					}
					results <- r
				})
			}
			group.Wait()
			close(results)
			var active *engine.Worker
			asked := 0
			var version string
			for r := range results {
				if r.Worker != nil {
					if active != nil {
						t.Fatal("重复接续")
					}
					active = r.Worker
					version = r.Review.Version
				}
				if r.Question != "" {
					asked++
				}
				if mode == "stale" && r.Decision.State != "stale" {
					t.Error(r.Decision)
				}
				if mode == "unknown" && r.Decision.Reason != "operation_unknown" {
					t.Error(r.Decision)
				}
				if mode == "changed" && r.Decision.Reason != "instruction_changed" {
					t.Error(r.Decision)
				}
				if r.Decision.State == "" {
					t.Error("缺少决定")
				}
			}
			if (mode == "conflict" && asked != 1) || (mode != "conflict" && asked != 0) {
				t.Error("提问次数", asked)
			}
			db := inspect(t, loc)
			if mode != "once" && mode != "latest" {
				if active != nil {
					t.Fatal("错误恢复")
				}
				exitCount(t, db, "SELECT count(*) FROM assignments WHERE state='active'", 0)
				if mode == "global" {
					exitCount(t, db, "SELECT count(*) FROM global_hold", 1)
				}
				if mode != "stopped" {
					_, e = s.CurrentPause(ctx, c.Ticket)
					must(t, e)
				}
				return
			}
			if active == nil || active.Assignment().AttemptID == a.AttemptID || active.Assignment().Workspace != a.Workspace || active.Assignment().Placement != a.Placement {
				t.Fatal("没有接续原工作区和会话")
			}
			exitCount(t, db, "SELECT count(*) FROM assignments WHERE state='active'", 1)
			if mode == "latest" {
				session := &originalSession{}
				input, e := active.DeliverInput(ctx, 1, time.Now(), session)
				must(t, e)
				must(t, active.Progress(ctx, store.Progress{Position: 1, TriggerID: input.TriggerID, Ref: "login"}))
				if _, e = s.QueueCheck(ctx, active.Assignment(), protocol.Operation{ID: "full", Action: protocol.Verify, Expected: version}, "full"); e == nil {
					t.Fatal("重放旧全量")
				}
				_, e = active.Tool(ctx, b, "login", protocol.Verify, version, "")
				must(t, e)
			} else {
				_, e = active.Tool(ctx, b, "repair", protocol.Edit, version, "Sign in")
				must(t, e)
				data, e := os.ReadFile(file)
				must(t, e)
				if string(data) != `{"login":"Sign in","log":"manual"}`+"\r\n" {
					t.Fatal(string(data))
				}
			}
			second := owner
			second.Action = "pause"
			second.EventID = "second"
			p2, e := engine.Pause(ctx, s, second, base, nil)
			must(t, e)
			replay, e := q.Resume(ctx, c, plan)
			must(t, e)
			saved, e := s.CurrentPause(ctx, a.TicketID)
			must(t, e)
			if saved != p2 || p2.ID == p.ID || replay.Worker != nil {
				t.Fatal("旧恢复解除新暂停")
			}
		})
	}
}

func TestResumeInterleaving(t *testing.T) {
	ctx := t.Context()
	_, s := setup(t)
	b := bound(t, sampleRepo(t))
	_, w := scheduled(t, s, b)
	id := w.Assignment().TicketID
	owner := stopRequest(id)
	must(t, s.SetControls(ctx, owner.Actor, 0, []domain.ControlGrant{{Actor: "delegate", Action: "resume", Ticket: id}}))
	base, e := b.Baseline(ctx)
	must(t, e)
	c := owner
	c.EventID = "freeze"
	c.Action = "pause"
	p, e := engine.Pause(ctx, s, c, base, nil)
	must(t, e)
	c.Action = "resume"
	c.PauseID = p.ID
	c.Actor.ID = "delegate"
	c.EventID = "resume"
	permit, e := s.ReviewPermit(ctx, c, b.Ref())
	must(t, e)
	if permit != p {
		t.Fatal(permit)
	}
	v := b.Review(ctx, p.ID, base, b.Ref().Target, nil)
	must(t, s.SetControls(ctx, owner.Actor, 1, nil))
	d, next, ask, e := s.Resume(ctx, c, store.ResumeCheck{Pause: p, Workspace: b.Ref(), Current: v.CurrentRef, Intent: v.IntentRef, Impact: v.Impact, Version: v.Version}, 1)
	must(t, e)
	if d.Reason != "policy_changed" || next.AttemptID != "" || ask {
		t.Fatal(d, next, ask)
	}
	saved, e := s.CurrentPause(ctx, id)
	must(t, e)
	if saved != p {
		t.Fatal(saved)
	}
}

func TestResumeWaiting(t *testing.T) {
	for _, phase := range []string{"waiting", "queued"} {
		t.Run(phase, func(t *testing.T) {
			ctx := t.Context()
			loc, s := setup(t)
			var id int64
			var base string
			var plan engine.ResumePlan
			if phase == "queued" {
				id, _ = queued(t, s)
			} else {
				b := bound(t, sampleRepo(t))
				_, w := scheduled(t, s, b)
				id = w.Assignment().TicketID
				empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
				must(t, s.CommitReport(ctx, store.Report{Assignment: w.Assignment(), Status: "waiting", QuestionRef: "permission", Before: empty, Edit: empty, Verification: empty, Patch: empty}, nil, nil))
				var e error
				base, e = b.Baseline(ctx)
				must(t, e)
				plan = engine.ResumePlan{Workspace: b, Intent: b.Ref().Target}
			}
			c := stopRequest(id)
			c.Action = "pause"
			c.EventID = "freeze"
			must(t, s.SetControls(ctx, c.Actor, 0, nil))
			p, e := engine.Pause(ctx, s, c, base, nil)
			must(t, e)
			db := inspect(t, loc)
			var epoch int
			must(t, db.QueryRow("SELECT epoch FROM tickets WHERE id=?", id).Scan(&epoch))
			must(t, s.Close())
			s = start(t, loc)
			q, e := engine.NewScheduler(s, 1)
			must(t, e)
			c.PauseID = p.ID
			c.EventID = "release"
			c.Action = "resume"
			r, e := q.Resume(ctx, c, plan)
			must(t, e)
			if r.Worker != nil || r.Decision.State != "resumed" {
				t.Fatal(r)
			}
			var after int
			var got string
			must(t, db.QueryRow("SELECT phase,epoch FROM tickets WHERE id=?", id).Scan(&got, &after))
			if after != epoch+1 || got != phase {
				t.Fatalf("解除暂停前 %s/%d，解除后 %s/%d", phase, epoch, got, after)
			}
			if phase == "queued" {
				_, e = s.Assign(ctx, id, stopWorkspace("queue"))
				must(t, e)
			}
		})
	}
}
