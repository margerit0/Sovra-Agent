package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
	"sovra/internal/store/testschema"
)

const dropAttemptSchema = testschema.DropDevice + `DROP TABLE control_limits; DROP TABLE reopen_checks; DROP TABLE policy_notices; DROP TABLE stop_candidates; ALTER TABLE policy_versions DROP COLUMN conditions; DROP TABLE intent_links; DROP TABLE attention_blocks; DROP TABLE attention_wakes; DROP TABLE attention_retries; DROP TABLE question_requests; DROP TABLE attention_requests; DROP TABLE attention_content; DROP TRIGGER stop_questions; DROP TABLE questions; DROP TABLE resume_reviews; DROP VIEW runnable_tickets; DROP TABLE global_hold; DROP TRIGGER stop_pause; DROP TABLE pauses; DROP TABLE provider_preferences; DROP TABLE stop_calls; DROP TABLE control_conflicts; DROP TABLE control_events; DROP TABLE control_rules;
ALTER TABLE tickets DROP COLUMN pause_id; ALTER TABLE tickets DROP COLUMN paused_by;
DROP TABLE redirects; DROP TABLE background_checks; DROP TABLE worker_inputs; DROP TRIGGER ticket_execution_guard; DROP TRIGGER attempt_generation;
ALTER TABLE assignments DROP COLUMN slot;
ALTER TABLE assignments DROP COLUMN runner_id;
ALTER TABLE assignments DROP COLUMN session_ref;`

func switchProfile(client, billing string) provider.Profile {
	return provider.Profile{ID: "profile-b", Revision: 3, Client: client, Manager: "native", Forwarded: new(false),
		Routes: []provider.Route{{Service: "service-b", AccountRef: "account-b", Billing: billing}}}
}

func switchObservation(p provider.Profile) *provider.Observation {
	return &provider.Observation{Trusted: true, RunnerID: "runner", ProfileID: p.ID, ProfileRevision: p.Revision,
		Client: p.Client, ClientVersion: "1.2.3", Manager: p.Manager, Forwarded: p.Forwarded,
		AuthClass: "login", PossibleRoutes: p.Routes, Constrained: true, EvidenceRef: "switch-proof", ObservedAt: time.Now()}
}

func switchChange(x *exitCase, id, role string, p provider.Profile) store.SwitchChange {
	return store.SwitchChange{Ref: x.in.Ref, Target: provider.SwitchTarget{OperationID: id, Role: role,
		ExpectedRevision: 1, RunnerID: "runner", Profile: p, Allowed: p.Routes}}
}

func switchInspect(p provider.Profile) func(context.Context) (store.SwitchCheck, error) {
	return func(context.Context) (store.SwitchCheck, error) {
		return store.SwitchCheck{Observation: switchObservation(p), Quota: "available"}, nil
	}
}

func switchBound(t *testing.T, r store.SwitchResult, p provider.Profile) {
	t.Helper()
	if r.State != "bound" || r.Reason != "" || r.PreviousRevision != 1 || r.AppliedRevision != 2 ||
		r.Selection.Binding.Revision != 2 || r.Selection.Binding.Profile.ID != p.ID || r.Selection.Binding.State != "bound" {
		t.Fatalf("改选结果 %+v", r)
	}
}

func switchPause(t *testing.T, r store.SwitchResult, reason string) {
	t.Helper()
	if r.State != "paused" || r.Reason != reason || r.NextAction == "" || r.Selection.Binding.Revision != 1 || r.Selection.Binding.State != "paused" {
		t.Fatalf("暂停结果 %+v，预期 %s", r, reason)
	}
}

func switchNext(t *testing.T, x *exitCase, p provider.Profile, id string) store.Dispatch {
	t.Helper()
	b, err := x.s.Binding(t.Context(), x.in.Ref, x.in.Target.Role)
	exitCheck(t, err)
	fp, err := provider.InputFingerprint(p.Client, exitText)
	exitCheck(t, err)
	r, err := x.s.RecordUsageRequest(t.Context(), x.in.Ref, provider.UsageRequestInput{RequestID: id, Role: b.Binding.Role,
		OperationID: "op-" + id, BindingRevision: b.Binding.Revision, RunnerID: b.Binding.RunnerID, Fingerprint: fp})
	exitCheck(t, err)
	x.in.Target, x.in.Observation, x.in.Allowed = r.Target, switchObservation(p), p.Routes
	x.in.Quota, x.in.Facts = "available", provider.BudgetFacts{}
	return x.run(t, "prepared", "")
}

func switchWait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("未完成隔离交错屏障")
	}
}

func TestSwitchExternalDefaultsAndPool(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	ctx := t.Context()
	b := switchProfile("codex", "subscription")
	old, err := x.s.Binding(ctx, x.in.Ref, "worker")
	exitCheck(t, err)
	// 外部默认已经变为 B，原工作仍须复核 A。
	kept, err := x.s.Bind(ctx, x.in.Ref, provider.SelectionInput{Role: "worker", RunnerID: "runner", External: &b}, x.in.Observation)
	exitCheck(t, err)
	if !reflect.DeepEqual(kept.Binding, old.Binding) {
		t.Fatal("外部改选覆盖甲")
	}
	e := x.event
	e.Key.EventID, e.Thread = "second", "43"
	r, err := x.s.Record(ctx, e, 2)
	exitCheck(t, err)
	a, _, err := x.s.BeginEval(ctx, r.ID)
	exitCheck(t, err)
	o, err := x.s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	exitCheck(t, err)
	second := store.WorkRef{TriggerID: r.ID, TicketID: o.TicketID}
	selected, err := x.s.Bind(ctx, second, provider.SelectionInput{Role: "worker", RunnerID: "runner", Client: b.Client, External: &b}, switchObservation(b))
	exitCheck(t, err)
	if selected.Binding.Profile.ID != b.ID || selected.Binding.Layer != "external" {
		t.Fatal("乙未继承 B")
	}
	// 同池账户 b 的合法子集轮换不生成新绑定修订。
	x.in.Observation.PossibleRoutes = x.profile.Routes[1:]
	x.in.Observation.ObservedAt = time.Now()
	selected, err = x.s.Bind(ctx, x.in.Ref, provider.SelectionInput{Role: "worker", RunnerID: "runner", External: &b}, x.in.Observation)
	exitCheck(t, err)
	if selected.Binding.Revision != 1 || selected.Binding.Profile.ID != x.profile.ID || selected.Binding.State != "bound" {
		t.Fatal(selected)
	}
	d := x.run(t, "prepared", "")
	out := x.exit(nil, x.profile.Routes[1])
	sent, err := engine.Send(ctx, x.s, d, out)
	exitCheck(t, err)
	if sent.State != "sent" || out.Count() != 1 {
		t.Fatal(sent)
	}
	exitCount(t, x.db(t), "SELECT count(*) FROM provider_switches", 0)
}

func TestSwitchOnlySpecifiedRole(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	ctx := t.Context()
	_, err := x.s.Bind(ctx, x.in.Ref, provider.SelectionInput{Role: "router", RunnerID: "runner", Client: "codex", External: &x.profile}, switchObservation(x.profile))
	exitCheck(t, err)
	router, err := x.s.Binding(ctx, x.in.Ref, "router")
	exitCheck(t, err)
	w, err := x.s.Work(ctx, x.in.Ref)
	exitCheck(t, err)
	d := x.run(t, "prepared", "")
	u, err := x.s.Usage(ctx, "req")
	exitCheck(t, err)
	c, err := x.s.PlanCall(ctx, x.in.Assignment, protocol.Operation{ID: "original-test", Action: protocol.Read, Expected: "target"})
	exitCheck(t, err)
	_, err = runner.Record(ctx, x.s, "original-message", c)
	exitCheck(t, err)
	b := switchProfile("claude", "subscription")
	originalGlobal, _ := json.Marshal(x.profile)
	r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "switch-worker", "worker", b), switchInspect(b))
	exitCheck(t, err)
	switchBound(t, r, b)
	currentWork, err := x.s.Work(ctx, x.in.Ref)
	exitCheck(t, err)
	currentRouter, err := x.s.Binding(ctx, x.in.Ref, "router")
	exitCheck(t, err)
	currentUsage, err := x.s.Usage(ctx, "req")
	exitCheck(t, err)
	state, err := x.s.CallState(ctx, c.CallID)
	exitCheck(t, err)
	global, _ := json.Marshal(x.profile)
	if currentWork != w || !reflect.DeepEqual(currentRouter, router) || !reflect.DeepEqual(currentUsage, u) || state != "recorded" || string(global) != string(originalGlobal) {
		t.Fatal("改选改变了原工作、其他角色、工具、旧用量或全局样例")
	}
	db := x.db(t)
	exitCount(t, db, "SELECT count(*) FROM tickets", 1)
	exitCount(t, db, "SELECT count(*) FROM assignments WHERE state='active'", 1)
	exitCount(t, db, "SELECT count(*) FROM workspace_bindings", 1)
	exitCount(t, db, "SELECT count(*) FROM tool_calls", 1)
	oldExit := x.exit(nil, x.profile.Routes[0])
	if _, err = engine.Send(ctx, x.s, d, oldExit); err == nil || oldExit.Count() != 0 {
		t.Fatal("旧准备仍可交付", err)
	}
	fresh := switchNext(t, x, b, "after-switch")
	newExit := x.exit(nil, b.Routes[0])
	sent, err := engine.Send(ctx, x.s, fresh, newExit)
	exitCheck(t, err)
	if sent.State != "sent" || newExit.Count() != 1 || newExit.Last().BindingRevision != 2 {
		t.Fatal(sent)
	}
}

func TestSwitchFailureRemainsPaused(t *testing.T) {
	for _, name := range []string{"missing", "failed", "isolation", "quota", "unavailable", "untrusted", "wrong_device", "wrong_profile", "unapproved", "paid", "stop"} {
		t.Run(name, func(t *testing.T) {
			x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
			d := x.run(t, "prepared", "")
			b := switchProfile("codex", "subscription")
			if name == "paid" {
				b.Routes[0].Billing = "metered"
			}
			change := switchChange(x, "failed-switch", "worker", b)
			if name == "unapproved" {
				change.Target.Allowed = x.profile.Routes
			}
			reason := "isolation_lost"
			inspect := func(context.Context) (store.SwitchCheck, error) {
				check := store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}
				switch name {
				case "missing":
					check.Observation = nil
				case "failed":
					reason = "switch_failed"
					return store.SwitchCheck{}, errors.New("合成检查失败")
				case "isolation":
					check.Observation.Constrained = false
				case "quota":
					reason, check.Quota = "quota_unknown", "unknown"
				case "unavailable":
					reason, check.Observation.AuthClass = "auth_unavailable", "unavailable"
				case "untrusted":
					check.Observation.Trusted = false
				case "wrong_device":
					check.Observation.RunnerID = "wrong"
				case "wrong_profile":
					check.Observation.ProfileRevision++
				case "unapproved":
					reason = "route_unapproved"
				case "paid":
					reason = "grant_denied"
				case "stop":
					reason = "work_denied"
					exitCheck(t, x.s.Revoke(t.Context(), x.in.Ref.TicketID))
				}
				return check, nil
			}
			r, err := engine.Switch(exitManager(t), x.s, change, inspect)
			exitCheck(t, err)
			switchPause(t, r, reason)
			ordinary, err := x.s.Bind(t.Context(), x.in.Ref, provider.SelectionInput{Role: "worker", RunnerID: "runner"}, switchObservation(x.profile))
			exitCheck(t, err)
			if ordinary.Binding.State != "paused" || ordinary.Binding.Profile.ID != x.profile.ID {
				t.Fatal("普通核对解除改选暂停")
			}
			out := x.exit(nil, x.profile.Routes[0])
			_, _ = engine.Send(t.Context(), x.s, d, out)
			if out.Count() != 0 {
				t.Fatal("失败后旧出口仍收到输入")
			}
			exitCheck(t, x.s.Close())
			x.s = exitOpen(t, x.loc)
			called := false
			again, err := engine.Switch(exitManager(t), x.s, change, func(context.Context) (store.SwitchCheck, error) {
				called = true
				return store.SwitchCheck{}, nil
			})
			exitCheck(t, err)
			if called || again.State != "paused" || again.Selection.Binding.Revision != 1 {
				t.Fatal("重投或重启重新改选")
			}
		})
	}
}

func TestSwitchIntentInterleaving(t *testing.T) {
	for _, drain := range []bool{true, false} {
		t.Run(map[bool]string{true: "未发回执先到", false: "在途尚未核清"}[drain], func(t *testing.T) {
			// 交错与占用采用稳定合成时序；原生产时间拒绝不变。
			synctest.Test(t, func(t *testing.T) {
				x := exitWork(t, "worker", "metered", domain.Patch, "codex")
				x.paid(t)
				d := x.run(t, "prepared", "")
				ready, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
				out := x.exit(func() { close(ready); switchWait(t, release) }, x.profile.Routes[0])
				var sent store.SendResult
				var sendErr error
				go func() { defer close(done); sent, sendErr = engine.Send(t.Context(), x.s, d, out) }()
				switchWait(t, ready)
				b := switchProfile("codex", "subscription")
				r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "interleaved", "worker", b), func(context.Context) (store.SwitchCheck, error) {
					current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
					exitCheck(t, err)
					if current.Binding.State != "paused" || out.Count() != 0 {
						t.Fatal("先检查目标后冻结")
					}
					exitCount(t, x.db(t), "SELECT hold FROM provider_charges", 200)
					if drain {
						close(release)
						switchWait(t, done)
					}
					return store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}, nil
				})
				exitCheck(t, err)
				if drain {
					switchBound(t, r, b)
				} else {
					switchPause(t, r, "outcome_unknown")
					exitCount(t, x.db(t), "SELECT hold FROM provider_charges", 200)
					close(release)
					switchWait(t, done)
				}
				exitCheck(t, sendErr)
				if out.Count() != 0 || sent.State != "not_sent" {
					t.Fatal("冻结后的旧交接越过切换点", sent)
				}
				exitCount(t, x.db(t), "SELECT released FROM provider_charges", 1)
				if !drain {
					r, err = engine.Switch(exitManager(t), x.s, switchChange(x, "explicit-recheck", "worker", b), switchInspect(b))
					exitCheck(t, err)
					switchBound(t, r, b)
				}
			})
		})
	}
}

func TestSwitchSentAndLateOldFacts(t *testing.T) {
	x := exitWork(t, "worker", "metered", domain.Patch, "codex")
	x.paid(t)
	d := x.run(t, "prepared", "")
	out := x.exit(nil, x.profile.Routes[1])
	r, err := engine.Send(t.Context(), x.s, d, out)
	exitCheck(t, err)
	if r.State != "sent" {
		t.Fatal(r)
	}
	oldUsage, err := x.s.Usage(t.Context(), "req")
	exitCheck(t, err)
	oldHistory, err := x.s.UsageHistory(t.Context(), "req", 0, 100)
	exitCheck(t, err)
	b := switchProfile("claude", "subscription")
	result, err := engine.Switch(exitManager(t), x.s, switchChange(x, "after-sent", "worker", b), switchInspect(b))
	exitCheck(t, err)
	switchBound(t, result, b)
	db := x.db(t)
	exitCount(t, db, "SELECT hold FROM provider_charges WHERE profile_id='profile'", 200)
	fact := &provider.UsageEvidence{Target: d.Target, Trusted: true, Kind: "usage", Source: "audit", ID: "old-bill", Ref: "old-bill", Time: time.Now(), Scope: "request",
		Amount: &provider.UsageAmount{Units: 123, Currency: "USD", Precision: 2, Basis: "settled"}}
	for range 2 {
		_, err = x.s.ReconcileUsage(t.Context(), "req", fact)
		exitCheck(t, err)
	}
	exitCount(t, db, "SELECT actual FROM provider_charges WHERE profile_id='profile' AND hold IS NULL", 123)
	u, err := x.s.Usage(t.Context(), "req")
	exitCheck(t, err)
	history, err := x.s.UsageHistory(t.Context(), "req", 0, 100)
	exitCheck(t, err)
	if !reflect.DeepEqual(u.Request, oldUsage.Request) || !reflect.DeepEqual(history[:len(oldHistory)], oldHistory) || out.Count() != 1 {
		t.Fatal("旧账或历史被新配置覆盖")
	}
	fact.ID, fact.Ref, fact.Amount = "old-mismatch", "old-mismatch", nil
	fact.ActualRoute = &provider.Route{Service: "unexpected", AccountRef: "a", Billing: "metered"}
	_, err = x.s.ReconcileUsage(t.Context(), "req", fact)
	exitCheck(t, err)
	current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
	exitCheck(t, err)
	if current.Binding.State != "bound" || current.Binding.Revision != 2 || current.Binding.Profile.ID != b.ID {
		t.Fatal("迟到旧修订冻结污染新版", current)
	}
	exitCount(t, db, "SELECT binding_revision FROM provider_usage_freezes", 1)
	fresh := switchNext(t, x, b, "current-request")
	newExit := x.exit(nil, b.Routes[0])
	sent, err := engine.Send(t.Context(), x.s, fresh, newExit)
	exitCheck(t, err)
	if sent.State != "sent" || newExit.Count() != 1 {
		t.Fatal(sent)
	}
}

func TestSwitchLostReceiptRetainsHold(t *testing.T) {
	x := exitWork(t, "worker", "metered", domain.Patch, "codex")
	x.paid(t)
	d := x.run(t, "prepared", "")
	db := x.db(t)
	_, err := db.Exec("CREATE TRIGGER switch_lost_receipt BEFORE UPDATE ON provider_sends WHEN new.state='sent' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END")
	exitCheck(t, err)
	out := x.exit(nil, x.profile.Routes[0])
	sent, err := engine.Send(t.Context(), x.s, d, out)
	if err == nil || sent.State != "unknown" || out.Count() != 1 {
		t.Fatal(sent, err)
	}
	b := switchProfile("codex", "subscription")
	r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "unknown-receipt", "worker", b), switchInspect(b))
	exitCheck(t, err)
	switchPause(t, r, "outcome_unknown")
	exitCount(t, db, "SELECT hold FROM provider_charges", 200)
	_, err = db.Exec("DROP TRIGGER switch_lost_receipt")
	exitCheck(t, err)
	_, err = x.s.ReconcileUsage(t.Context(), "req", deliveryFact(d, "sent", d.PreparationID))
	exitCheck(t, err)
	r, err = engine.Switch(exitManager(t), x.s, switchChange(x, "confirmed-receipt", "worker", b), switchInspect(b))
	exitCheck(t, err)
	switchBound(t, r, b)
	exitCount(t, db, "SELECT hold FROM provider_charges", 200)
	_, _ = engine.Send(t.Context(), x.s, d, out)
	if out.Count() != 1 {
		t.Fatal("切换重发未知请求")
	}
}

func TestSwitchConcurrentDuplicateAndStale(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	b := switchProfile("codex", "subscription")
	change := switchChange(x, "same-switch", "worker", b)
	var calls atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, err := engine.Switch(exitManager(t), x.s, change, func(context.Context) (store.SwitchCheck, error) {
				calls.Add(1)
				return store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}, nil
			})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatal("重复执行改选检查", calls.Load())
	}
	exitCount(t, x.db(t), "SELECT count(*) FROM provider_bindings", 2)
	change.Target.OperationID = "stale-switch"
	if _, err := engine.Switch(exitManager(t), x.s, change, switchInspect(b)); !errors.Is(err, provider.ErrStaleRevision) {
		t.Fatal("旧修订可覆盖新版", err)
	}
	change.Target.OperationID, change.Target.Profile.ID = "same-switch", "different"
	if _, err := engine.Switch(exitManager(t), x.s, change, switchInspect(b)); !errors.Is(err, provider.ErrIDConflict) {
		t.Fatal("同键异义未拒绝", err)
	}
	c := switchProfile("claude", "subscription")
	c.ID = "profile-c"
	third := switchChange(x, "third-revision", "worker", c)
	third.Target.ExpectedRevision = 2
	r, err := engine.Switch(exitManager(t), x.s, third, switchInspect(c))
	exitCheck(t, err)
	if r.AppliedRevision != 3 || r.Selection.Binding.Revision != 3 {
		t.Fatal(r)
	}
	called := false
	r, err = engine.Switch(exitManager(t), x.s, switchChange(x, "same-switch", "worker", b), func(context.Context) (store.SwitchCheck, error) { called = true; return store.SwitchCheck{}, nil })
	exitCheck(t, err)
	if called || r.AppliedRevision != 2 || r.Selection.Binding.Revision != 3 || r.Selection.Binding.Profile.ID != c.ID {
		t.Fatal("旧操作重投回退当前配置", r)
	}
}

func TestSwitchConcurrentDifferentTargets(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	start := make(chan struct{})
	var successes atomic.Int64
	var wg sync.WaitGroup
	for _, id := range []string{"first", "second"} {
		wg.Go(func() {
			<-start
			b := switchProfile("codex", "subscription")
			b.ID = "profile-" + id
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, id, "worker", b), switchInspect(b))
			if err == nil && r.State == "bound" {
				successes.Add(1)
			} else if !errors.Is(err, provider.ErrStaleRevision) {
				t.Error(r, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatal("两个目标同时生效")
	}
	exitCount(t, x.db(t), "SELECT count(*) FROM provider_switches WHERE state='bound'", 1)
}

func TestSwitchManagementAndWrongTargets(t *testing.T) {
	for _, name := range []string{"identity", "role", "work", "revision", "json", "operation"} {
		t.Run(name, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, "codex")
			x.paid(t)
			b := switchProfile("codex", "subscription")
			change := switchChange(x, "invalid-switch", "worker", b)
			ctx := exitManager(t)
			switch name {
			case "identity":
				ctx = t.Context()
			case "role":
				change.Target.Role = "unknown"
			case "work":
				change.Ref.TriggerID++
			case "revision":
				change.Target.ExpectedRevision = 2
			case "json":
				if json.Unmarshal([]byte(`{"Ref":{"TicketID":1},"Target":{"Role":"worker"}}`), &change) == nil {
					t.Fatal("JSON 自报改选意图")
				}
				return
			case "operation":
				change.Target.OperationID = "grant"
			}
			called := false
			_, err := engine.Switch(ctx, x.s, change, func(context.Context) (store.SwitchCheck, error) { called = true; return store.SwitchCheck{}, nil })
			if err == nil || called {
				t.Fatal("非法改选进入目标检查")
			}
			current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
			exitCheck(t, err)
			if current.Binding.State != "bound" || current.Binding.Revision != 1 {
				t.Fatal("非法目标影响原工作")
			}
			exitCount(t, x.db(t), "SELECT count(*) FROM provider_switches", 0)
		})
	}
}

func TestSwitchWriteRollbackAndRestored(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	b := switchProfile("codex", "subscription")
	db := x.db(t)
	_, err := db.Exec("CREATE TRIGGER switch_reject_new BEFORE INSERT ON provider_bindings WHEN new.revision>1 BEGIN SELECT RAISE(ABORT,'synthetic failure'); END")
	exitCheck(t, err)
	r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "failed-commit", "worker", b), switchInspect(b))
	if err == nil {
		t.Fatal("提交失败报告成功", r)
	}
	current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
	exitCheck(t, err)
	if current.Binding.Revision != 1 || current.Binding.State != "paused" {
		t.Fatal("提交失败丢失冻结")
	}
	exitCount(t, db, "SELECT count(*) FROM provider_bindings", 1)
	_, err = db.Exec("DROP TRIGGER switch_reject_new")
	exitCheck(t, err)
	r, err = engine.Switch(exitManager(t), x.s, switchChange(x, "explicit-after-failure", "worker", b), switchInspect(b))
	exitCheck(t, err)
	switchBound(t, r, b)
	backup := store.Location{Dir: filepath.Join(t.TempDir(), "snapshot")}
	restored := store.Location{Dir: filepath.Join(t.TempDir(), "restored")}
	exitCheck(t, x.s.Backup(t.Context(), backup))
	exitCheck(t, store.Restore(t.Context(), backup, restored))
	copy := exitOpen(t, restored)
	change := switchChange(x, "restored-switch", "worker", b)
	change.Target.ExpectedRevision = 2
	if _, err = engine.Switch(exitManager(t), copy, change, switchInspect(b)); !errors.Is(err, store.ErrRestoring) {
		t.Fatal("恢复库可改选", err)
	}
}

func TestSwitchProcessCrash(t *testing.T) {
	if dir := os.Getenv("SOVRA_SWITCH_DIR"); dir != "" {
		s := exitOpen(t, store.Location{Dir: dir})
		u, err := s.Usage(t.Context(), "req")
		exitCheck(t, err)
		w, err := s.Work(t.Context(), store.WorkRef{TriggerID: 1})
		exitCheck(t, err)
		x := &exitCase{in: store.Preparation{Ref: store.WorkRef{TriggerID: w.TriggerID, TicketID: w.TicketID}}}
		b := switchProfile(u.Request.Target.Client, "subscription")
		inspect := switchInspect(b)
		if os.Getenv("SOVRA_SWITCH_POINT") == "freeze" {
			inspect = func(context.Context) (store.SwitchCheck, error) { os.Exit(53); return store.SwitchCheck{}, nil }
		}
		r, err := engine.Switch(exitManager(t), s, switchChange(x, "process-switch", "worker", b), inspect)
		exitCheck(t, err)
		switchBound(t, r, b)
		os.Exit(54)
	}
	for _, point := range []string{"freeze", "commit"} {
		t.Run(point, func(t *testing.T) {
			x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
			exitCheck(t, x.s.Close())
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSwitchProcessCrash$")
			cmd.Env = []string{"SOVRA_SWITCH_DIR=" + x.loc.Dir, "SOVRA_SWITCH_POINT=" + point, "TMPDIR=" + t.TempDir(), "TEMP=" + t.TempDir()}
			data, err := cmd.CombinedOutput()
			var status *exec.ExitError
			want := 54
			if point == "freeze" {
				want = 53
			}
			if !errors.As(err, &status) || status.ExitCode() != want {
				t.Fatal(err, string(data))
			}
			x.s = exitOpen(t, x.loc)
			b := switchProfile("codex", "subscription")
			called := false
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "process-switch", "worker", b), func(context.Context) (store.SwitchCheck, error) { called = true; return store.SwitchCheck{}, nil })
			exitCheck(t, err)
			if called {
				t.Fatal("进程重开重做改选")
			}
			if point == "freeze" {
				switchPause(t, r, "switch_interrupted")
			} else {
				switchBound(t, r, b)
			}
			u, err := x.s.Usage(t.Context(), "req")
			exitCheck(t, err)
			if u.Request.Target.BindingRevision != 1 || u.Delivery != "not_called" {
				t.Fatal("进程恢复重写旧用量")
			}
		})
	}
}

func switchSession(t *testing.T, x *exitCase, delivery string) (store.RoleSession, provider.CodexCheckpoint, provider.ClaudeCheckpoint) {
	t.Helper()
	u, err := x.s.Usage(t.Context(), "req")
	exitCheck(t, err)
	r := u.Request
	role := store.RoleSession{Request: r, Resume: true, Assignment: x.in.Assignment}
	var codex provider.CodexCheckpoint
	var claude provider.ClaudeCheckpoint
	if r.Target.Client == "codex" {
		role.ClientVersion, role.SessionID = provider.CodexProtocolVersion, "old-thread"
		codex = provider.CodexCheckpoint{Key: provider.CodexKeyFor(r), ThreadID: role.SessionID, OpenState: "opened", OpenMethod: "thread/start", OpenRequestID: `"open"`,
			Turns: []provider.CodexTurn{{ID: "old-turn", Status: "completed"}}}
		codex, err = x.s.SaveCodex(t.Context(), r, codex, "initialize")
		exitCheck(t, err)
		if delivery != "" {
			codex.Inputs = []provider.CodexInputReceipt{{Target: r.Target, Method: "turn/start", ThreadID: role.SessionID, TurnID: "old-turn", RPCID: `"original-input"`, Attempt: 1, Delivery: "unknown"}}
			codex, err = x.s.SaveCodex(t.Context(), r, codex, "input")
			exitCheck(t, err)
			if delivery == "accepted" {
				codex.Inputs[0].Delivery = delivery
				codex, err = x.s.SaveCodex(t.Context(), r, codex, "event")
				exitCheck(t, err)
			}
		}
	} else {
		role.ClientVersion, role.SessionID = provider.ClaudeProtocolVersion, "11111111-1111-4111-8111-111111111111"
		claude = provider.ClaudeCheckpoint{Key: provider.ClaudeKeyFor(r), SessionID: role.SessionID, OpenState: "confirmed"}
		claude, err = x.s.SaveClaude(t.Context(), r, claude, "initialize")
		exitCheck(t, err)
		if delivery != "" {
			claude.Inputs = []provider.ClaudeInputReceipt{{Target: r.Target, UUID: "22222222-2222-4222-8222-222222222222", SessionID: role.SessionID, Delivery: "unknown"}}
			claude, err = x.s.SaveClaude(t.Context(), r, claude, "input")
			exitCheck(t, err)
			if delivery == "accepted" {
				claude.Inputs[0].Delivery = delivery
				claude, err = x.s.SaveClaude(t.Context(), r, claude, "event")
				exitCheck(t, err)
			}
		}
	}
	return role, codex, claude
}

func TestSwitchRevokesOldSessionsAndBridge(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			x := exitWork(t, "worker", "subscription", domain.Patch, client)
			d := x.run(t, "prepared", "")
			out := x.exit(nil, x.profile.Routes[0])
			sent, err := engine.Send(t.Context(), x.s, d, out)
			exitCheck(t, err)
			if sent.State != "sent" {
				t.Fatal(sent)
			}
			role, codex, claude := switchSession(t, x, "accepted")
			exitCheck(t, x.s.CheckRoleSession(t.Context(), role, true))
			oldCtx := store.WithRoleSession(t.Context(), role)
			c, err := x.s.PlanCall(oldCtx, x.in.Assignment, protocol.Operation{ID: "old-bridge-tool", Action: protocol.Read, Expected: "target"})
			exitCheck(t, err)
			receipt, err := runner.Record(oldCtx, x.s, "old-bridge-message", c)
			exitCheck(t, err)
			fp, _ := provider.InputFingerprint(client, exitText)
			extra, err := x.s.RecordUsageRequest(t.Context(), x.in.Ref, provider.UsageRequestInput{RequestID: "unattempted-old", Role: "worker", OperationID: "old-next", BindingRevision: 1, RunnerID: "runner", Fingerprint: fp})
			exitCheck(t, err)
			b := switchProfile(client, "subscription")
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "old-session-switch", "worker", b), switchInspect(b))
			exitCheck(t, err)
			switchBound(t, r, b)
			if err = x.s.CheckRoleSession(t.Context(), role, false); err == nil {
				t.Fatal("旧会话可以恢复")
			}
			if err = x.s.CheckRoleSession(t.Context(), role, true); err == nil {
				t.Fatal("旧会话可以发工具")
			}
			var effects int
			if err = x.s.DispatchLocal(oldCtx, receipt, func() (string, error) { effects++; return "result", nil }); err == nil || effects != 0 {
				t.Fatal("旧桥兑现工具")
			}
			if client == "codex" {
				pending := codex.Clone()
				pending.Inputs = append(pending.Inputs, provider.CodexInputReceipt{Target: extra.Target, Method: "turn/start", ThreadID: role.SessionID, RPCID: `"next"`, Attempt: 1, Delivery: "unknown"})
				if _, err = x.s.SaveCodex(t.Context(), role.Request, pending, "input"); err == nil {
					t.Fatal("旧修订提交新输入")
				}
				if _, err = x.s.SaveCodex(t.Context(), role.Request, pending, "event"); err == nil {
					t.Fatal("旧事实伪装新输入")
				}
				codex.Blocked = "protocol_mismatch"
				_, err = x.s.SaveCodex(t.Context(), role.Request, codex, "event")
			} else {
				pending := claude.Clone()
				pending.Inputs = append(pending.Inputs, provider.ClaudeInputReceipt{Target: extra.Target, UUID: "33333333-3333-4333-8333-333333333333", SessionID: role.SessionID, Delivery: "unknown"})
				if _, err = x.s.SaveClaude(t.Context(), role.Request, pending, "input"); err == nil {
					t.Fatal("旧修订提交新输入")
				}
				if _, err = x.s.SaveClaude(t.Context(), role.Request, pending, "event"); err == nil {
					t.Fatal("旧事实伪装新输入")
				}
				claude.Blocked = "protocol_mismatch"
				_, err = x.s.SaveClaude(t.Context(), role.Request, claude, "event")
			}
			exitCheck(t, err)
			if out.Count() != 1 {
				t.Fatal("旧事实引发重发")
			}
			current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
			exitCheck(t, err)
			if current.Binding.State != "bound" || current.Binding.Revision != 2 {
				t.Fatal("旧事实改变新角色")
			}
		})
	}
}

func TestSwitchUnknownProtocolAndTools(t *testing.T) {
	for _, name := range []string{"codex", "claude", "tool", "external"} {
		t.Run(name, func(t *testing.T) {
			// 未知事实的交错不依赖墙钟前进，生产许可时间检查保持原样。
			synctest.Test(t, func(t *testing.T) {
				client := "codex"
				if name == "claude" {
					client = "claude"
				}
				x := exitWork(t, "worker", "metered", domain.Patch, client)
				x.paid(t)
				d := x.run(t, "prepared", "")
				if name == "codex" || name == "claude" {
					switchSession(t, x, "unknown")
				}
				if name == "tool" {
					c, err := x.s.PlanCall(t.Context(), x.in.Assignment, protocol.Operation{ID: "uncertain-tool", Action: protocol.Read, Expected: "target"})
					exitCheck(t, err)
					receipt, err := runner.Record(t.Context(), x.s, "uncertain-message", c)
					exitCheck(t, err)
					if err = x.s.DispatchLocal(t.Context(), receipt, func() (string, error) { return "", errors.New("合成未知") }); !errors.Is(err, protocol.ErrUnknown) {
						t.Fatal(err)
					}
				}
				if name == "external" {
					_, err := x.s.ReconcileUsage(t.Context(), "req", deliveryFact(d, "possible", "external"))
					exitCheck(t, err)
				}
				b := switchProfile(client, "subscription")
				r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "unknown-switch", "worker", b), switchInspect(b))
				exitCheck(t, err)
				switchPause(t, r, "outcome_unknown")
				exitCount(t, x.db(t), "SELECT hold FROM provider_charges", 200)
				exitCount(t, x.db(t), "SELECT count(*) FROM provider_bindings", 1)
			})
		})
	}
}

func TestSwitchAcceptedInputWithoutDeliveryIsUnknown(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, client)
			x.paid(t)
			x.run(t, "prepared", "")
			switchSession(t, x, "accepted")
			b := switchProfile(client, "subscription")
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "accepted-not-proof", "worker", b), switchInspect(b))
			exitCheck(t, err)
			switchPause(t, r, "outcome_unknown")
			exitCount(t, x.db(t), "SELECT hold FROM provider_charges", 200)
		})
	}
}

func TestSwitchRequiresCurrentObservation(t *testing.T) {
	for _, name := range []string{"before_freeze", "future"} {
		t.Run(name, func(t *testing.T) {
			x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
			b := switchProfile("codex", "subscription")
			o := switchObservation(b)
			if name == "before_freeze" {
				// Windows 相邻墙钟读数可能相同；明确构造严格过期的输入。
				o.ObservedAt = o.ObservedAt.Add(-time.Hour)
			} else {
				o.ObservedAt = o.ObservedAt.Add(time.Hour)
			}
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "old-observation", "worker", b), func(context.Context) (store.SwitchCheck, error) {
				return store.SwitchCheck{Observation: o, Quota: "available"}, nil
			})
			exitCheck(t, err)
			switchPause(t, r, "isolation_lost")
		})
	}
}

// 仅在测试私有临时账本还原真实 016 的两张父表；旧用量、费用、协议及外键原样保留。
func switchDowngrade016(t *testing.T, x *exitCase) *sql.DB {
	t.Helper()
	exitCheck(t, x.s.Close())
	db := x.db(t)
	_, err := db.Exec(dropAttemptSchema + `DROP TABLE provider_binding_holds; DROP TABLE provider_switches;
CREATE TABLE old_bindings (
work_id TEXT NOT NULL, trigger_id INTEGER NOT NULL REFERENCES triggers(id), role TEXT NOT NULL CHECK(role IN ('router','worker')),
revision INTEGER NOT NULL CHECK(revision>0), runner_id TEXT NOT NULL, layer TEXT NOT NULL CHECK(layer IN ('task','role','external','native')), profile TEXT NOT NULL,
PRIMARY KEY(work_id,role), UNIQUE(trigger_id,role), UNIQUE(work_id,role,revision)) STRICT;
INSERT INTO old_bindings SELECT * FROM provider_bindings;
DROP TABLE provider_bindings; ALTER TABLE old_bindings RENAME TO provider_bindings;
CREATE TABLE old_operations (
operation_id TEXT PRIMARY KEY, actor TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('grant','narrow','revoke','budget')),
target TEXT NOT NULL, profile_id TEXT NOT NULL, expected_revision INTEGER NOT NULL CHECK(expected_revision>=0), applied_revision INTEGER NOT NULL CHECK(applied_revision>0),
fingerprint TEXT NOT NULL CHECK(length(fingerprint)=64), effective_at TEXT NOT NULL);
INSERT INTO old_operations SELECT * FROM provider_management_operations;
DROP TABLE provider_management_operations; ALTER TABLE old_operations RENAME TO provider_management_operations;
PRAGMA user_version=16`)
	exitCheck(t, err)
	return db
}

func TestSwitchMigrationPreserves016Facts(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, client)
			x.paid(t)
			d := x.run(t, "prepared", "")
			out := x.exit(nil, x.profile.Routes[0])
			_, err := engine.Send(t.Context(), x.s, d, out)
			exitCheck(t, err)
			switchSession(t, x, "accepted")
			u, err := x.s.Usage(t.Context(), "req")
			exitCheck(t, err)
			db := switchDowngrade016(t, x)
			exitCheck(t, db.Close())
			x.s = exitOpen(t, x.loc)
			current, err := x.s.Usage(t.Context(), "req")
			exitCheck(t, err)
			if !reflect.DeepEqual(current, u) {
				t.Fatal("016 升级改写旧事实")
			}
			db = x.db(t)
			exitCount(t, db, "PRAGMA user_version", testschema.Version)
			exitCount(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
			exitCount(t, db, "SELECT count(*) FROM provider_management_operations", 2)
			exitCount(t, db, "SELECT hold FROM provider_charges", 200)
			b := switchProfile(client, "subscription")
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "migrated-switch", "worker", b), switchInspect(b))
			exitCheck(t, err)
			switchBound(t, r, b)
			exitCount(t, db, "SELECT count(*) FROM pragma_foreign_key_check", 0)
		})
	}
}

func TestSwitchMigrationRejectsMissingOldReference(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	db := switchDowngrade016(t, x)
	_, err := db.Exec("INSERT INTO provider_usage_requests VALUES('missing-old','wrong-work','worker',1,'bound','old-op',?)", provider.CodexInputFingerprint(exitText))
	exitCheck(t, err)
	broken, err := store.Open(t.Context(), x.loc)
	if err == nil {
		broken.Close()
		t.Fatal("迁移绕过丢失的旧外键")
	}
	exitCount(t, db, "PRAGMA user_version", 16)
	exitCount(t, db, "SELECT count(*) FROM provider_bindings", 1)
	exitCount(t, db, "SELECT count(*) FROM sqlite_schema WHERE name IN ('provider_switches','provider_bindings_next','provider_management_operations_next')", 0)
}

func TestSwitchRouterAndCurrentAuthority(t *testing.T) {
	for _, name := range []string{"assess", "progress", "old_policy", "mandate_kept", "new_instruction"} {
		t.Run(name, func(t *testing.T) {
			role := "worker"
			if name == "assess" || name == "old_policy" {
				role = "router"
			}
			x := exitWork(t, role, "subscription", domain.Patch, "codex")
			var worker provider.Selection
			if name == "progress" {
				var err error
				worker, err = x.s.Binding(t.Context(), x.in.Ref, "worker")
				exitCheck(t, err)
				role = "router"
				_, err = x.s.Bind(t.Context(), x.in.Ref, provider.SelectionInput{Role: role, RunnerID: "runner", Client: "codex", External: &x.profile}, switchObservation(x.profile))
				exitCheck(t, err)
			}
			b := switchProfile("claude", "subscription")
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "router-authority", role, b), func(context.Context) (store.SwitchCheck, error) {
				if name == "old_policy" || name == "mandate_kept" {
					_, err := x.s.SetPolicy(t.Context(), 1, x.p)
					exitCheck(t, err)
				}
				if name == "new_instruction" {
					_, err := x.db(t).Exec("UPDATE tickets SET instruction_rev=instruction_rev+1")
					exitCheck(t, err)
				}
				return store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}, nil
			})
			exitCheck(t, err)
			if name == "old_policy" || name == "new_instruction" {
				switchPause(t, r, "work_denied")
				return
			}
			switchBound(t, r, b)
			if name == "progress" {
				current, err := x.s.Binding(t.Context(), x.in.Ref, "worker")
				exitCheck(t, err)
				if !reflect.DeepEqual(current, worker) {
					t.Fatal("Router 改选改变 Worker")
				}
			}
			if name == "assess" {
				d := switchNext(t, x, b, "new-assessment")
				out := x.exit(nil, b.Routes[0])
				sent, err := engine.Send(t.Context(), x.s, d, out)
				exitCheck(t, err)
				if sent.State != "sent" || out.Count() != 1 {
					t.Fatal(sent)
				}
			}
		})
	}
}

func TestSwitchTargetPermissionRechecked(t *testing.T) {
	for _, name := range []string{"approved", "revoked", "wrong_role"} {
		t.Run(name, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, "codex")
			x.paid(t)
			x.run(t, "prepared", "")
			b := switchProfile("codex", "metered")
			scope := provider.GrantScope{Role: "worker", Project: x.p.Repository, Purpose: "repair"}
			if name == "wrong_role" {
				scope.Role, scope.Purpose = "router", "progress"
			}
			_, err := x.s.ChangePaidGrant(exitManager(t), b, provider.GrantChange{OperationID: "target-grant", Action: "grant", GrantID: "target-grant", ProfileID: b.ID, Routes: b.Routes, Scope: []provider.GrantScope{scope}})
			exitCheck(t, err)
			r, err := engine.Switch(exitManager(t), x.s, switchChange(x, "paid-target", "worker", b), func(context.Context) (store.SwitchCheck, error) {
				if name == "revoked" {
					_, err := x.s.ChangePaidGrant(exitManager(t), b, provider.GrantChange{OperationID: "target-revoke", Action: "revoke", GrantID: "target-grant", ProfileID: b.ID, ExpectedRevision: 1})
					exitCheck(t, err)
				}
				return store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}, nil
			})
			exitCheck(t, err)
			if name == "approved" {
				switchBound(t, r, b)
				d := switchNext(t, x, b, "new-paid-request")
				out := x.exit(nil, b.Routes[0])
				sent, err := engine.Send(t.Context(), x.s, d, out)
				exitCheck(t, err)
				if sent.State != "sent" || out.Count() != 1 {
					t.Fatal(sent)
				}
			} else {
				switchPause(t, r, "grant_denied")
			}
			exitCount(t, x.db(t), "SELECT hold FROM provider_charges WHERE profile_id='profile'", 200)
		})
	}
}

func TestSwitchCancelledInspectionRemainsPaused(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	b := switchProfile("codex", "subscription")
	ctx, cancel := context.WithCancel(exitManager(t))
	defer cancel()
	r, err := engine.Switch(ctx, x.s, switchChange(x, "cancelled-inspection", "worker", b), func(context.Context) (store.SwitchCheck, error) {
		cancel()
		return store.SwitchCheck{Observation: switchObservation(b), Quota: "available"}, nil
	})
	exitCheck(t, err)
	switchPause(t, r, "switch_failed")
}
