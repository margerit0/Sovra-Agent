package integration_test

import (
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func TestB11WaitDevice(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			ctx := t.Context()
			log := "expected signed_in, got denied"
			var fact protocol.Fact
			x, in := lostRole(t, "worker", client, func(x *exitCase) {
				c, err := x.s.QueueCheck(ctx, x.in.Assignment, protocol.Operation{ID: "previous", Action: protocol.Verify, Expected: "v1"}, "independent")
				must(t, err)
				must(t, x.s.ClaimCheck(ctx, c, func(string) bool { return true }))
				fact = protocol.Fact{Call: c, Version: "v1", Verdict: "failed", DataDigest: protocol.Digest([]byte(log))}
				must(t, x.s.FinishCheck(ctx, fact))
			})
			s := x.s
			d := engine.Deployment{Cloud: true, Ledger: s}
			a := handoff(t, x, in).Assignment
			c, err := d.WaitDevice(ctx, a, protocol.Operation{ID: "login", Action: protocol.Verify, Expected: "v2"})
			must(t, err)
			step, err := s.DeviceStep(ctx, a.TicketID, c.CallID)
			must(t, err)
			if step.Operation != "login" || step.Device != "runner" || step.Reason != "waiting_device" || step.Version != "v2" || step.Verdict != "" {
				t.Fatal(step)
			}
			// 尚有独立追问可处理，甲保留本轮名额。
			db := x.db(t)
			count(t, db, "assignments WHERE state='active' AND slot='ordinary'", 1)
			comment := x.event
			comment.Key.EventID = "follow"
			comment.Body = "登录为什么失败"
			comment.Kind = domain.Comment
			eval := engine.Evaluator{Ledger: s, Router: allow}
			r, err := s.Record(ctx, comment, 2)
			must(t, err)
			o, err := eval.Eval(ctx, r.ID)
			must(t, err)
			if o.TicketID != a.TicketID || o.State != "follow_up" {
				t.Fatal(o)
			}
			_, err = s.TransferInput(ctx, a, 1, time.Now(), func(i store.Input, _ bool) store.InputResult {
				if i.TicketID != a.TicketID || i.Event.Body != comment.Body {
					t.Fatal(i)
				}
				return store.Received
			})
			must(t, err)
			if _, err = d.ParkDevice(ctx, c); err == nil {
				t.Fatal("独立追问尚未处理")
			}
			catalog := engine.NewHandoffCatalog()
			admin := exitManager(t)
			b, err := s.Binding(ctx, x.in.Ref, "worker")
			must(t, err)
			target := store.HandoffTargetFor(b.Binding)
			target.RunnerID = "cloud"
			access := []engine.HandoffAccess{{Target: target, Routes: in.Allowed}}
			m := engine.HandoffMaterial{Ref: "login", WorkID: target.WorkID, Kind: "result", Origin: "call:" + fact.Call.CallID, ProofRef: fact.Ref(), Proof: engine.HandoffProofFor(fact),
				Summary: []engine.HandoffPart{{Text: "if valid { return denied }"}}, Content: []engine.HandoffPart{{Text: log}}}
			must(t, catalog.Put(admin, m))
			if _, err = d.ExplainFailure(ctx, a, catalog, m.Ref); err == nil {
				t.Fatal("默认披露")
			}
			must(t, catalog.SetAccess(admin, m.Ref, access))
			answer, err := d.ExplainFailure(ctx, a, catalog, m.Ref)
			must(t, err)
			if answer.Version != "v1" || answer.Ticket != a.TicketID || answer.Failure != log || !strings.Contains(answer.Excerpt, "denied") || !strings.Contains(answer.Explanation, "待原设备") {
				t.Fatal(answer)
			}
			must(t, catalog.SetAccess(admin, m.Ref, nil))
			if _, err = d.ExplainFailure(ctx, a, catalog, m.Ref); err == nil {
				t.Fatal("撤权仍披露")
			}
			must(t, s.CommitProgress(ctx, a, store.Progress{Position: 1, TriggerID: o.TriggerID, Ref: answer.Source, Pending: c.CallID}))
			c, err = d.ParkDevice(ctx, c)
			must(t, err)
			count(t, db, "assignments WHERE state='active' AND slot='ordinary'", 0)
			starts := 0
			start := func(string) bool { starts++; return true }
			if s.ClaimCheck(ctx, c, start) == nil {
				t.Fatal("绕过设备")
			}
			second := x.event
			second.Key.EventID = "second"
			second.Thread = "43"
			r, err = s.Record(ctx, second, 3)
			must(t, err)
			other, err := eval.Eval(ctx, r.ID)
			must(t, err)
			q, err := engine.NewScheduler(s, 1)
			must(t, err)
			w := a.Workspace
			w.ID = "ws-b"
			must(t, q.Enqueue(other.TicketID, w, domain.Placement{RunnerID: "cloud", SessionRef: "other"}))
			worker, err := q.Next(ctx)
			must(t, err)
			if worker == nil || worker.Assignment().TicketID == a.TicketID {
				t.Fatal("乙未运行")
			}
			id, pos, err := s.InputOwner(ctx, o.TriggerID)
			if err != protocol.ErrConsumed || id != a.TicketID || pos != 1 {
				t.Fatal(id, pos)
			}
			ready := store.DeviceReady{Workspace: a.Workspace, Version: "v2", Synced: true, Limit: 1}
			if s.ClaimDevice(ctx, c, ready, start) == nil {
				t.Fatal("离线领取")
			}
			ready.Connection = registeredRunner(t, s)
			if s.ClaimDevice(ctx, c, ready, start) == nil {
				t.Fatal("挤占乙单")
			}
			must(t, q.Activity(ctx, worker, engine.Idle))
			ready.Version = "v1"
			if s.ClaimDevice(ctx, c, ready, start) == nil {
				t.Fatal("旧版本领取")
			}
			ready.Version = "v2"
			for i := range 3 {
				err = s.ClaimDevice(ctx, c, ready, start)
				if (i == 0) != (err == nil) {
					t.Fatal(i, err)
				}
			}
			if starts != 1 {
				t.Fatal(starts)
			}
			must(t, s.FinishCheck(ctx, protocol.Fact{Call: c, Version: "v2", Verdict: "passed", DataDigest: protocol.Digest(nil)}))
			step, err = s.DeviceStep(ctx, a.TicketID, c.CallID)
			must(t, err)
			if step.Verdict != "passed" || step.ResultRef == "" || step.Version != "v2" {
				t.Fatal(step)
			}
			if _, err = s.DeviceStep(ctx, other.TicketID, c.CallID); err == nil {
				t.Fatal("串单")
			}
			count(t, db, "assignments WHERE state='active' AND runner_id='cloud'", 2)
			cp, err := s.WorkerCheckpoint(ctx, a.TicketID)
			must(t, err)
			if cp.Cursor != 1 || cp.Progress != answer.Source {
				t.Fatal(cp)
			}
		})
	}
}
