package engine

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type handoffCase struct {
	s          *store.Store
	loc        store.Location
	ctx        context.Context
	ref        store.WorkRef
	a          protocol.Assignment
	p          provider.Profile
	target     store.HandoffTarget
	catalog    *HandoffCatalog
	plan       HandoffPlan
	test, edit protocol.Fact
	latest     int64
}

func handoffCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func handoffObservation(p provider.Profile) *provider.Observation {
	return &provider.Observation{Trusted: true, RunnerID: "runner", Client: p.Client, ClientVersion: "1.2.3", ProfileID: p.ID, ProfileRevision: p.Revision,
		Manager: p.Manager, Forwarded: p.Forwarded, AuthClass: "login", PossibleRoutes: p.Routes, Constrained: true, EvidenceRef: "proof", ObservedAt: time.Now()}
}

func newHandoffCase(t *testing.T, switched bool, workspaces ...protocol.Workspace) *handoffCase {
	t.Helper()
	x := &handoffCase{loc: store.Location{Dir: filepath.Join(t.TempDir(), "原账本")}, catalog: NewHandoffCatalog()}
	identity, err := provider.TrustManagementIdentity("owner", true)
	handoffCheck(t, err)
	x.ctx = provider.WithManagementIdentity(t.Context(), identity)
	x.s, err = store.Open(t.Context(), x.loc)
	handoffCheck(t, err)
	opened := x.s
	t.Cleanup(func() { opened.Close() })
	p := domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "user", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	_, err = x.s.SetPolicy(t.Context(), 0, p)
	handoffCheck(t, err)
	e := domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "42", Kind: domain.Request, AuthorID: p.Requester, AuthorKind: domain.Human, Scope: p.Scope, Strength: domain.Patch, Body: "修复登录错误，先跑全量测试。"}
	r, err := x.s.Record(t.Context(), e, 1)
	handoffCheck(t, err)
	a, _, err := x.s.BeginEval(t.Context(), r.ID)
	handoffCheck(t, err)
	o, err := x.s.FinishEval(t.Context(), store.Proposal{Ref: a.Ref, Action: store.Accept})
	handoffCheck(t, err)
	x.ref = store.WorkRef{TriggerID: r.ID, TicketID: o.TicketID}
	workspace := protocol.Workspace{ID: "ws", Repository: p.Repository, Scope: p.Scope, Base: "base", Target: "login"}
	if len(workspaces) != 0 {
		workspace = workspaces[0]
	}
	x.a, err = x.s.AssignAt(t.Context(), o.TicketID, workspace, domain.Placement{RunnerID: "runner", SessionRef: "original"})
	handoffCheck(t, err)
	x.p = provider.Profile{ID: "profile-a", Revision: 1, Client: "codex", Manager: "native", Forwarded: new(false), Routes: []provider.Route{{Service: "service-a", AccountRef: "account-a", Billing: "subscription"}, {Service: "service-a", AccountRef: "account-b", Billing: "subscription"}}}
	_, err = x.s.Bind(t.Context(), x.ref, provider.SelectionInput{Role: "worker", RunnerID: "runner", Client: x.p.Client, External: &x.p}, handoffObservation(x.p))
	handoffCheck(t, err)
	_, err = x.s.RecordUsageRequest(t.Context(), x.ref, provider.UsageRequestInput{RequestID: "old-request", Role: "worker", RunnerID: "runner", BindingRevision: 1, OperationID: "old-operation", Fingerprint: provider.CodexInputFingerprint("原合成输入")})
	handoffCheck(t, err)
	e.Key.EventID, e.Kind, e.Body = "latest", domain.Comment, "只跑登录模块，保留原测试。"
	r, err = x.s.Record(t.Context(), e, 2)
	handoffCheck(t, err)
	_, _, err = x.s.BeginEval(t.Context(), r.ID)
	handoffCheck(t, err)
	x.latest = r.ID
	// 只在合成夹具中形成已提交的指令修订；不实现或调用 F03 管理入口。
	_, err = x.db(t).Exec("UPDATE tickets SET instruction_rev=2 WHERE id=?", o.TicketID)
	handoffCheck(t, err)
	x.a.Instruction = 2
	input, err := x.s.TransferInput(t.Context(), x.a, 1, time.Now(), func(store.Input, bool) store.InputResult { return store.Received })
	handoffCheck(t, err)
	handoffCheck(t, x.s.CommitProgress(t.Context(), x.a, store.Progress{Position: input.Position, TriggerID: x.latest, Ref: "login-plan"}))
	x.edit = x.complete(t, "edit-original", protocol.Edit, "v1", "v2", "", protocol.Digest([]byte("改动")))
	x.test = x.complete(t, "test-original", protocol.Verify, "v2", "v2", "passed", "")
	if switched {
		b := provider.Profile{ID: "profile-b", Revision: 3, Client: "claude", Manager: "native", Forwarded: new(false), Routes: []provider.Route{{Service: "service-b", AccountRef: "account-b", Billing: "subscription"}}}
		change := store.SwitchChange{Ref: x.ref, Target: provider.SwitchTarget{OperationID: "switch", Role: "worker", ExpectedRevision: 1, RunnerID: "runner", Profile: b, Allowed: b.Routes}}
		result, err := Switch(x.ctx, x.s, change, func(context.Context) (store.SwitchCheck, error) {
			return store.SwitchCheck{Observation: handoffObservation(b), Quota: "available"}, nil
		})
		handoffCheck(t, err)
		if result.State != "bound" || result.AppliedRevision != 2 {
			t.Fatal(result)
		}
		x.p = b
	}
	b, err := x.s.Binding(t.Context(), x.ref, "worker")
	handoffCheck(t, err)
	x.target = store.HandoffTargetFor(b.Binding)
	x.material(t, HandoffMaterial{Ref: "goal", Kind: "goal", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Summary: parts("修复登录错误"), Content: parts("修复登录错误，先跑全量测试。")})
	x.material(t, HandoffMaterial{Ref: "old-instruction", Kind: "instruction", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Instruction: 1, Summary: parts("跑全量测试"), Content: parts("原来要求跑全量测试")})
	x.material(t, HandoffMaterial{Ref: "instruction", Kind: "instruction", Origin: fmt.Sprintf("trigger:%d", x.latest), Instruction: 2, Summary: parts("只跑登录模块，保留原测试。"), Content: parts("只跑登录模块，保留原测试。")})
	x.material(t, HandoffMaterial{Ref: "decision", Kind: "decision", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Summary: parts("接受原工单范围内的修复")})
	x.material(t, HandoffMaterial{Ref: "progress", Kind: "progress", Origin: "call:" + x.test.Call.CallID, Instruction: 2, ProofRef: x.test.Ref(), Summary: parts("登录检查已有匹配原调用的结果")})
	x.material(t, HandoffMaterial{Ref: "change", Kind: "change", Origin: "call:" + x.edit.Call.CallID, Instruction: 2, ProofRef: x.edit.Ref(), Summary: parts("labels.json 已修改")})
	x.material(t, HandoffMaterial{Ref: "command", Kind: "command", Origin: "call:" + x.test.Call.CallID, Instruction: 2, Summary: parts("已执行原登录检查")})
	x.material(t, HandoffMaterial{Ref: "result", Kind: "result", Origin: "call:" + x.test.Call.CallID, Instruction: 2, ProofRef: x.test.Ref(), Proof: HandoffProofFor(x.test), Summary: parts("原登录检查通过"), Content: parts("原登录检查通过，证据属于 v2")})
	x.material(t, HandoffMaterial{Ref: "todo", Kind: "todo", Origin: fmt.Sprintf("trigger:%d", x.latest), Instruction: 2, Summary: parts("整理登录模块结果")})
	x.material(t, HandoffMaterial{Ref: "history", Kind: "history", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Summary: parts("旧讨论"), Content: parts(strings.Repeat("完整历史原话。", 200))})
	x.material(t, HandoffMaterial{Ref: "review", Kind: "history", Origin: fmt.Sprintf("trigger:%d", x.latest), Summary: parts("评审的受限决定"), Content: parts("评审的受限原文")})
	x.material(t, HandoffMaterial{Ref: "derived", Kind: "progress", Origin: "call:" + x.test.Call.CallID, Instruction: 2, ProofRef: x.test.Ref(), Sources: []string{"review"}, Summary: parts("评审的派生摘要"), Content: parts("评审的派生原文")})
	x.material(t, HandoffMaterial{Ref: "log", Kind: "history", Origin: "call:" + x.test.Call.CallID, Summary: parts("登录检查的脱敏日志"), Content: []HandoffPart{{Text: "登录检查成功\n"}, {Text: "API_KEY=synthetic-secret", Sensitive: true}, {Text: "结果属于原测试"}}})
	x.plan = HandoffPlan{Refs: []string{"goal", "old-instruction", "instruction", "decision", "progress", "change", "command", "result", "todo", "history", "review", "derived", "log"}, Steps: []HandoffStepInput{{ID: "independent", Ref: "todo"}, {ID: "depends-review", Ref: "todo", Requires: []string{"derived"}}}}
	return x
}

func parts(text string) []HandoffPart { return []HandoffPart{{Text: text}} }
func (x *handoffCase) db(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(x.loc.Dir, "engine.sqlite")))
	handoffCheck(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}
func (x *handoffCase) complete(t *testing.T, id string, action protocol.Action, before, after, verdict, param string) protocol.Fact {
	t.Helper()
	c, err := x.s.PlanCall(t.Context(), x.a, protocol.Operation{ID: id, Action: action, Expected: before, Parameter: param})
	handoffCheck(t, err)
	r, err := runner.Record(t.Context(), x.s, "message-"+id, c)
	handoffCheck(t, err)
	f := protocol.Fact{Call: c, Version: after, Verdict: verdict, DataDigest: protocol.Digest([]byte(id))}
	handoffCheck(t, x.s.DispatchLocal(t.Context(), r, func() (string, error) { return f.Ref(), nil }))
	return f
}
func (x *handoffCase) material(t *testing.T, m HandoffMaterial) {
	t.Helper()
	m.WorkID = x.target.WorkID
	handoffCheck(t, x.catalog.Put(x.ctx, m))
	handoffCheck(t, x.catalog.SetAccess(x.ctx, m.Ref, []HandoffAccess{{Target: x.target, Routes: x.p.Routes}}))
}
func (x *handoffCase) receiver() *SyntheticHandoffReceiver {
	return NewSyntheticHandoffReceiver(x.target, x.p.Routes[0])
}
func (x *handoffCase) deliver(t *testing.T) Handoff {
	t.Helper()
	r := x.receiver()
	handoffCheck(t, DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: x.plan}, r))
	if r.Count() != 1 || r.Last().Handoff == nil {
		t.Fatal("合成接收方没有收到交接")
	}
	return *r.Last().Handoff
}
func (x *handoffCase) recall(t *testing.T, ref string) HandoffRecall {
	t.Helper()
	r := x.receiver()
	handoffCheck(t, RecallHandoff(t.Context(), x.s, x.catalog, HandoffReference{Ref: x.ref, Target: x.target, Reference: ref}, r))
	if r.Count() != 1 || r.Last().Recall == nil {
		t.Fatal("合成接收方没有收到展开结果")
	}
	return *r.Last().Recall
}
func handoffJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	handoffCheck(t, err)
	return string(b)
}

func TestHandoffJourney(t *testing.T) {
	x := newHandoffCase(t, true)
	before := x.tables(t)
	h := x.deliver(t)
	if h.Target != x.target || h.WorkID != x.target.WorkID || h.TicketID != x.ref.TicketID || h.PreviousRevision != 1 || h.Instruction != 2 || h.Goal == nil || h.Goal.Summary != "修复登录错误" || h.LatestInstruction == nil || h.LatestInstruction.Summary != "只跑登录模块，保留原测试。" {
		t.Fatal("目标或最新指令丢失", h)
	}
	if len(h.Decisions) != 1 || len(h.Progress) != 2 || len(h.Changes) != 1 || len(h.Commands) != 1 || len(h.Results) != 1 || len(h.Steps) != 2 || len(h.Tools) != 2 || h.Scope.Workspace != x.a.Workspace || h.Scope.ExecutionAllowed {
		t.Fatal("结构化事实不完整或扩大执行权", h)
	}
	if !slices.ContainsFunc(h.Tools, func(c HandoffTool) bool {
		return c.CallID == x.test.Call.CallID && c.State == "completed" && c.Instruction == 2
	}) {
		t.Fatal("未沿用原测试 ID")
	}
	text := handoffJSON(t, h)
	for _, secret := range []string{"完整历史原话", "评审的受限原文", "synthetic-secret", "跑全量测试"} {
		if strings.Contains(text, secret) {
			t.Fatal("首次交接泄露历史、旧指令或密钥")
		}
	}
	if !reflect.DeepEqual(before, x.tables(t)) {
		t.Fatal("交接改变原账本")
	}
}

func (x *handoffCase) tables(t *testing.T) map[string][]string {
	t.Helper()
	result := map[string][]string{}
	db := x.db(t)
	for _, table := range []string{"triggers", "decisions", "mandates", "tickets", "assignments", "workspace_bindings", "tool_calls", "local_receipts", "reports", "main_turns", "outbox", "provider_bindings", "provider_binding_checks", "provider_switches", "provider_binding_holds", "provider_usage_requests", "provider_usage_checks", "provider_paid_grants", "provider_budget_policies", "provider_charges", "provider_sends"} {
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
		handoffCheck(t, err)
		cols, err := rows.Columns()
		handoffCheck(t, err)
		for rows.Next() {
			values := make([]any, len(cols))
			pointers := make([]any, len(cols))
			for i := range values {
				pointers[i] = &values[i]
			}
			handoffCheck(t, rows.Scan(pointers...))
			result[table] = append(result[table], fmt.Sprint(values))
		}
		handoffCheck(t, rows.Err())
		rows.Close()
	}
	return result
}

func TestHandoffInitialAndRecallRecheck(t *testing.T) {
	for _, stage := range []string{"before-initial", "after-initial", "after-cached-recall"} {
		t.Run(stage, func(t *testing.T) {
			x := newHandoffCase(t, true)
			if stage != "before-initial" {
				x.deliver(t)
			}
			if stage == "after-cached-recall" {
				r := x.recall(t, "review")
				if r.Content == "" {
					t.Fatal("有效对照未读到原文")
				}
			}
			handoffCheck(t, x.catalog.SetAccess(x.ctx, "review", nil))
			h := x.deliver(t)
			if strings.Contains(handoffJSON(t, h), "评审的") || h.Steps[0].State != "available" || h.Steps[1].State != "blocked" {
				t.Fatal("撤权后的派生摘要可读或阻断独立步骤")
			}
			for _, ref := range []string{"review", "derived"} {
				r := x.recall(t, ref)
				if r.State != "unavailable" || r.Content != "" || r.Summary != "" || len(r.Refs) != 0 {
					t.Fatal("原文、摘要或引用绕过当次撤权", r)
				}
			}
		})
	}
}

func TestHandoffTargetIsolation(t *testing.T) {
	for _, name := range []string{"work", "role", "profile", "profile_revision", "binding_revision", "runner", "client", "receiver", "reference_work"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			r := x.receiver()
			target := x.target
			ref := x.ref
			switch name {
			case "work":
				target.WorkID = "work:other:1"
			case "role":
				target.Role = "router"
			case "profile":
				target.ProfileID = "profile-a"
			case "profile_revision":
				target.ProfileRevision++
			case "binding_revision":
				target.BindingRevision = 1
			case "runner":
				target.RunnerID = "other"
			case "client":
				target.Client = "codex"
			case "receiver":
				r = NewSyntheticHandoffReceiver(target, provider.Route{Service: "other", AccountRef: "account-b", Billing: "subscription"})
			case "reference_work":
				ref.TriggerID++
			}
			if DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: ref, Target: target, Plan: x.plan}, r) == nil || r.Count() != 0 {
				t.Fatal("错误交接目标被放行")
			}
			if RecallHandoff(t.Context(), x.s, x.catalog, HandoffReference{Ref: ref, Target: target, Reference: "review"}, r) == nil || r.Count() != 0 {
				t.Fatal("错误展开目标被放行")
			}
		})
	}
}

func TestHandoffCompleteAudience(t *testing.T) {
	for _, name := range []string{"partial", "stitched", "role", "profile", "account", "billing", "work"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, false)
			a := HandoffAccess{Target: x.target, Routes: slices.Clone(x.p.Routes)}
			access := []HandoffAccess{a}
			switch name {
			case "partial":
				access[0].Routes = access[0].Routes[:1]
			case "stitched":
				access = []HandoffAccess{{Target: x.target, Routes: x.p.Routes[:1]}, {Target: x.target, Routes: x.p.Routes[1:]}}
			case "role":
				access[0].Target.Role = "router"
			case "profile":
				access[0].Target.ProfileID = "other"
			case "account":
				access[0].Routes[1].AccountRef = "other"
			case "billing":
				access[0].Routes[1].Billing = "metered"
			case "work":
				access[0].Target.WorkID = "work:other:1"
			}
			err := x.catalog.SetAccess(x.ctx, "review", access)
			if name == "work" {
				if err == nil {
					t.Fatal("跨工作资料许可")
				}
				handoffCheck(t, x.catalog.SetAccess(x.ctx, "review", nil))
			} else {
				handoffCheck(t, err)
			}
			r := x.recall(t, "review")
			if r.Content != "" || r.Summary != "" {
				t.Fatal("不完整或跨范围许可被复用")
			}
		})
	}
}

func TestHandoffSourcesAndMissingDependencies(t *testing.T) {
	for _, name := range []string{"missing", "unavailable", "unknown_origin", "cross_work", "cycle", "revoked_next_hop"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			switch name {
			case "missing":
				x.material(t, HandoffMaterial{Ref: "dependent", Kind: "progress", Origin: "call:" + x.test.Call.CallID, ProofRef: x.test.Ref(), Instruction: 2, Sources: []string{"absent"}, Summary: parts("不得读到缺来源摘要")})
			case "unavailable":
				handoffCheck(t, x.catalog.SetAvailable(x.ctx, "review", false))
			case "unknown_origin":
				x.material(t, HandoffMaterial{Ref: "dependent", Kind: "progress", Origin: "call:unknown", Summary: parts("不得读到来源不明摘要")})
			case "cross_work":
				m := HandoffMaterial{Ref: "foreign", WorkID: "work:other:1", Kind: "history", Origin: "trigger:1", Content: parts("别单原文")}
				handoffCheck(t, x.catalog.Put(x.ctx, m))
				x.material(t, HandoffMaterial{Ref: "dependent", Kind: "progress", Origin: "call:" + x.test.Call.CallID, Instruction: 2, ProofRef: x.test.Ref(), Sources: []string{"foreign"}, Summary: parts("不得读到别单摘要")})
			case "cycle":
				for _, pair := range [][2]string{{"dependent", "cycle"}, {"cycle", "dependent"}} {
					x.material(t, HandoffMaterial{Ref: pair[0], Kind: "progress", Origin: "call:" + x.test.Call.CallID, Instruction: 2, ProofRef: x.test.Ref(), Sources: []string{pair[1]}, Summary: parts("循环摘要")})
				}
			case "revoked_next_hop":
				handoffCheck(t, x.catalog.SetAccess(x.ctx, "log", nil))
				x.material(t, HandoffMaterial{Ref: "dependent", Kind: "history", Origin: fmt.Sprintf("trigger:%d", x.latest), Sources: []string{"log"}, Content: parts("不得读到下一跳摘要")})
			}
			ref := "dependent"
			if name == "unavailable" {
				ref = "derived"
			}
			r := x.recall(t, ref)
			if r.State != "unavailable" || r.Content != "" || r.Summary != "" || len(r.Refs) != 0 {
				t.Fatal("来源闭包没有过滤", r)
			}
			h := x.deliver(t)
			if len(h.Progress) == 0 || h.Steps[0].State != "available" {
				t.Fatal("缺证阻断了独立进展")
			}
		})
	}
}

func TestHandoffSecretLogAndHistory(t *testing.T) {
	x := newHandoffCase(t, true)
	h := x.deliver(t)
	if strings.Contains(handoffJSON(t, h), "完整历史原话") {
		t.Fatal("首次转发历史")
	}
	r := x.recall(t, "history")
	if !strings.Contains(r.Content, "完整历史原话") {
		t.Fatal("获准历史无法按需展开")
	}
	r = x.recall(t, "log")
	if !strings.Contains(r.Content, "登录检查成功") || strings.Contains(handoffJSON(t, r), "synthetic-secret") {
		t.Fatal("密钥日志未按片段过滤")
	}
	handoffCheck(t, x.catalog.SetAccess(x.ctx, "log", nil))
	r = x.recall(t, "log")
	if r.Content != "" || r.Summary != "" {
		t.Fatal("密钥日志缓存复活旧权限")
	}
}

func TestHandoffUnknownAndHistoricalFacts(t *testing.T) {
	for _, name := range []string{"unknown", "missing_proof", "old_instruction"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			db := x.db(t)
			switch name {
			case "unknown":
				_, err := db.Exec("UPDATE tool_calls SET state='unknown' WHERE call_id=?", x.test.Call.CallID)
				handoffCheck(t, err)
			case "missing_proof":
				_, err := db.Exec("UPDATE local_receipts SET result_ref='different' WHERE call_id=?", x.test.Call.CallID)
				handoffCheck(t, err)
			case "old_instruction":
				_, err := db.Exec("UPDATE tickets SET instruction_rev=3 WHERE id=?", x.ref.TicketID)
				handoffCheck(t, err)
			}
			h := x.deliver(t)
			if len(h.Results) != 0 || len(h.Progress) != 0 {
				t.Fatal("未知或旧结果被报为当前验证通过")
			}
			if name == "old_instruction" && h.LatestInstruction != nil {
				t.Fatal("缺少最新指令时回退旧指令")
			}
			if h.Steps[1].State != "blocked" {
				t.Fatal("依赖不适用证据的步骤未阻断")
			}
			r := x.recall(t, "result")
			if r.Verified || name != "old_instruction" && r.Content != "" {
				t.Fatal("展开把未知或旧结果升级为通过")
			}
		})
	}
}

func TestHandoffKeepSwitchPauseAndUsage(t *testing.T) {
	x := newHandoffCase(t, false)
	b := x.p
	b.ID = "bad-target"
	result, err := Switch(x.ctx, x.s, store.SwitchChange{Ref: x.ref, Target: provider.SwitchTarget{OperationID: "paused-switch", Role: "worker", ExpectedRevision: 1, RunnerID: "runner", Profile: b, Allowed: b.Routes}}, nil)
	handoffCheck(t, err)
	if result.State != "paused" {
		t.Fatal(result)
	}
	before := x.tables(t)
	h := x.deliver(t)
	if h.BindingState != "paused" || h.PauseReason == "" || h.Scope.ExecutionAllowed || !reflect.DeepEqual(before, x.tables(t)) {
		t.Fatal("交接解除暂停或改变旧请求")
	}
	x.recall(t, "result")
	if !reflect.DeepEqual(before, x.tables(t)) {
		t.Fatal("展开改变旧用量")
	}
}

func TestHandoffStoppedAndRestored(t *testing.T) {
	for _, name := range []string{"stopped", "restored"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			if name == "stopped" {
				handoffCheck(t, x.s.Revoke(t.Context(), x.ref.TicketID))
			} else {
				backup := store.Location{Dir: filepath.Join(t.TempDir(), "snapshot")}
				loc := store.Location{Dir: filepath.Join(t.TempDir(), "restored")}
				handoffCheck(t, x.s.Backup(t.Context(), backup))
				handoffCheck(t, store.Restore(t.Context(), backup, loc))
				s, err := store.Open(t.Context(), loc)
				handoffCheck(t, err)
				t.Cleanup(func() { s.Close() })
				x.s = s
			}
			r := x.receiver()
			err := DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: x.plan}, r)
			if err == nil || r.Count() != 0 {
				t.Fatal("停止或旧快照可交接")
			}
			if name == "restored" && !errors.Is(err, store.ErrRestoring) {
				t.Fatal(err)
			}
			if RecallHandoff(t.Context(), x.s, x.catalog, HandoffReference{Ref: x.ref, Target: x.target, Reference: "review"}, r) == nil || r.Count() != 0 {
				t.Fatal("停止或旧快照可展开")
			}
		})
	}
}

func TestHandoffPreparedFactsRecheck(t *testing.T) {
	for _, name := range []string{"revoke_source", "instruction", "stop", "switch"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, false)
			facts, err := x.s.ReadHandoffFacts(t.Context(), x.ref, x.target)
			handoffCheck(t, err)
			switch name {
			case "revoke_source":
				handoffCheck(t, x.catalog.SetAccess(x.ctx, "review", nil))
			case "instruction":
				_, err = x.db(t).Exec("UPDATE tickets SET instruction_rev=3 WHERE id=?", x.ref.TicketID)
				handoffCheck(t, err)
			case "stop":
				handoffCheck(t, x.s.Revoke(t.Context(), x.ref.TicketID))
			case "switch":
				b := x.p
				b.ID = "new-target"
				r, err := Switch(x.ctx, x.s, store.SwitchChange{Ref: x.ref, Target: provider.SwitchTarget{OperationID: "later-switch", Role: "worker", ExpectedRevision: 1, RunnerID: "runner", Profile: b, Allowed: b.Routes}}, func(context.Context) (store.SwitchCheck, error) {
					return store.SwitchCheck{Observation: handoffObservation(b), Quota: "available"}, nil
				})
				handoffCheck(t, err)
				if r.State != "bound" {
					t.Fatal(r)
				}
			}
			for _, stage := range []string{"initial", "recall"} {
				t.Run(stage, func(t *testing.T) {
					r := x.receiver()
					reference := ""
					if stage == "recall" {
						reference = "review"
					}
					err = deliverHandoffFacts(t.Context(), x.s, x.catalog, x.ref, facts, x.plan, reference, r)
					if name == "revoke_source" {
						handoffCheck(t, err)
						if strings.Contains(handoffJSON(t, r.Last()), "评审的") || stage == "recall" && r.Last().Recall == nil || stage == "initial" && r.Last().Handoff == nil {
							t.Fatal("旧准备兑现缓存权限")
						}
					} else if err == nil || r.Count() != 0 {
						t.Fatal("旧事实越过最终复核")
					}
				})
			}
		})
	}
}

func handoffWait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("交错屏障超时")
	}
}

func TestHandoffReceivingAndRevocation(t *testing.T) {
	for _, stage := range []string{"initial", "recall"} {
		t.Run(stage, func(t *testing.T) { handoffReceivingAndRevocation(t, stage == "initial") })
	}
}

func handoffReceivingAndRevocation(t *testing.T, initial bool) {
	t.Helper()
	x := newHandoffCase(t, true)
	r := x.receiver()
	r.mu.Lock()
	done := make(chan struct{})
	var readErr error
	go func() {
		defer close(done)
		if initial {
			readErr = DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: x.plan}, r)
		} else {
			readErr = RecallHandoff(t.Context(), x.s, x.catalog, HandoffReference{Ref: x.ref, Target: x.target, Reference: "review"}, r)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if !x.catalog.mu.TryLock() {
			break
		}
		x.catalog.mu.Unlock()
		if time.Now().After(deadline) {
			r.mu.Unlock()
			t.Fatal("未进入资料读取")
		}
		time.Sleep(time.Millisecond)
	}
	started, revoked := make(chan struct{}), make(chan struct{})
	var revokeErr error
	go func() { close(started); revokeErr = x.catalog.SetAccess(x.ctx, "review", nil); close(revoked) }()
	handoffWait(t, started)
	select {
	case <-revoked:
		r.mu.Unlock()
		t.Fatal("撤权越过正在完成的同步接收")
	default:
	}
	r.mu.Unlock()
	handoffWait(t, done)
	handoffWait(t, revoked)
	handoffCheck(t, readErr)
	handoffCheck(t, revokeErr)
	if !strings.Contains(handoffJSON(t, r.Last()), "评审的") {
		t.Fatal("先完成的接收事实丢失")
	}
	for range 8 {
		if strings.Contains(handoffJSON(t, x.deliver(t)), "评审的") {
			t.Fatal("撤权返回后的初次交接又披露")
		}
		v := x.recall(t, "review")
		if v.Content != "" || v.Summary != "" {
			t.Fatal("撤权返回后又披露")
		}
	}
}

func TestHandoffConcurrentCopies(t *testing.T) {
	x := newHandoffCase(t, true)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			r := x.receiver()
			err := DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: x.plan}, r)
			if err != nil {
				t.Error(err)
				return
			}
			h := r.Last()
			h.Handoff.Goal.Summary = "篡改副本"
			h.Handoff.Refs[0] = "changed"
			if strings.Contains(handoffJSON(t, r.Last()), "篡改副本") {
				t.Error("接收快照共享切片")
			}
		})
	}
	wg.Wait()
	h := x.deliver(t)
	if h.Goal == nil || h.Goal.Summary != "修复登录错误" {
		t.Fatal("并发副本污染资料")
	}
}

func TestHandoffCatalogGuards(t *testing.T) {
	x := newHandoffCase(t, true)
	if x.catalog.SetAccess(t.Context(), "review", nil) == nil || x.catalog.SetAvailable(t.Context(), "review", false) == nil {
		t.Fatal("自报身份可改资料权限")
	}
	for _, input := range []any{new(HandoffRequest), new(HandoffReference), new(HandoffPlan), new(HandoffAccess), new(store.HandoffTarget), new(HandoffProof), new(HandoffPart)} {
		if json.Unmarshal([]byte(`{}`), input) == nil {
			t.Fatal("JSON 构造受信输入", fmt.Sprintf("%T", input))
		}
	}
	for _, plan := range []HandoffPlan{
		{Refs: []string{"review", "review"}},
		{Refs: []string{"https://invalid.test/token"}},
		{Steps: []HandoffStepInput{{ID: "same", Ref: "todo"}, {ID: "same", Ref: "todo"}}},
	} {
		r := x.receiver()
		if DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: plan}, r) == nil || r.Count() != 0 {
			t.Fatal("非法计划可交接")
		}
	}
	for _, name := range []string{"json", "url_ref", "secret_ref", "public_key", "duplicate", "oversize", "oversize_summary"} {
		t.Run(name, func(t *testing.T) {
			m := HandoffMaterial{Ref: "guard", WorkID: x.target.WorkID, Kind: "history", Origin: "trigger:1", Content: parts("公开资料")}
			switch name {
			case "json":
				if json.Unmarshal([]byte(`{"Ref":"guard","Content":[{"Text":"secret"}]}`), &m) == nil {
					t.Fatal("JSON 构造受信资料")
				}
				return
			case "url_ref":
				m.Ref = "https://invalid.test/token"
			case "secret_ref":
				m.Ref = "sk-synthetic-secret"
			case "public_key":
				m.Content = parts("API_KEY=synthetic-secret")
			case "duplicate":
				m.Ref = "review"
			case "oversize":
				m.Content = parts(strings.Repeat("x", (32<<10)+1))
			case "oversize_summary":
				m.Summary = parts(strings.Repeat("x", 2049))
			}
			if x.catalog.Put(x.ctx, m) == nil {
				t.Fatal("非法资料被登记")
			}
		})
	}
	m := HandoffMaterial{Ref: "private", WorkID: x.target.WorkID, Kind: "history", Origin: "trigger:1", Content: []HandoffPart{{Text: "synthetic-secret", Sensitive: true}}}
	if strings.Contains(fmt.Sprintf("%+v", m), "synthetic-secret") || strings.Contains(handoffJSON(t, m), "synthetic-secret") || strings.Contains(fmt.Sprintf("%+v", x.catalog), "评审") {
		t.Fatal("格式化或日志暴露原资料")
	}
	newCatalog := NewHandoffCatalog()
	handoffCheck(t, newCatalog.Put(x.ctx, HandoffMaterial{Ref: "review", WorkID: x.target.WorkID, Kind: "history", Origin: fmt.Sprintf("trigger:%d", x.latest), Content: parts("旧缓存原文")}))
	r := x.receiver()
	handoffCheck(t, RecallHandoff(t.Context(), x.s, newCatalog, HandoffReference{Ref: x.ref, Target: x.target, Reference: "review"}, r))
	if r.Last().Recall.Content != "" {
		t.Fatal("重建目录从缓存恢复权限")
	}
}

func TestHandoffInstructionMissingAndAmbiguous(t *testing.T) {
	for _, name := range []string{"missing", "ambiguous"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			if name == "missing" {
				handoffCheck(t, x.catalog.SetAvailable(x.ctx, "instruction", false))
			} else {
				x.material(t, HandoffMaterial{Ref: "another-instruction", Kind: "instruction", Origin: fmt.Sprintf("trigger:%d", x.latest), Instruction: 2, Summary: parts("相互矛盾的指令")})
				x.plan.Refs = append(x.plan.Refs, "another-instruction")
			}
			h := x.deliver(t)
			if h.LatestInstruction != nil || len(h.Gaps) == 0 {
				t.Fatal("缺少唯一最新指令时猜测或回退")
			}
			if len(h.Progress) == 0 {
				t.Fatal("指令缺口阻断全部已知进展")
			}
		})
	}
}

func TestHandoffOriginalInputCannotImpersonateLatest(t *testing.T) {
	x := newHandoffCase(t, true)
	handoffCheck(t, x.catalog.SetAvailable(x.ctx, "instruction", false))
	x.material(t, HandoffMaterial{Ref: "forged-instruction", Kind: "instruction", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Instruction: 2, Summary: parts("旧输入伪装最新指令"), Content: parts("旧输入伪装的原文")})
	x.plan.Refs = append(x.plan.Refs, "forged-instruction")
	h := x.deliver(t)
	if h.LatestInstruction != nil || strings.Contains(handoffJSON(t, h), "旧输入伪装") {
		t.Fatal("原目标输入冒充后续指令修订")
	}
	r := x.recall(t, "forged-instruction")
	if r.State != "unavailable" || r.Content != "" || r.Summary != "" {
		t.Fatal("展开接受伪造的最新指令", r)
	}
}

func TestHandoffCompletedIsNotPassed(t *testing.T) {
	x := newHandoffCase(t, true)
	f := x.complete(t, "failed-original", protocol.Verify, "v2", "v2", "failed", "")
	x.material(t, HandoffMaterial{Ref: "failed-result", Kind: "result", Origin: "call:" + f.Call.CallID, Instruction: 2, ProofRef: f.Ref(), Summary: parts("原检查已完成且失败"), Content: parts("原失败结果")})
	x.plan.Refs = append(x.plan.Refs, "failed-result")
	h := x.deliver(t)
	if !slices.ContainsFunc(h.Results, func(e HandoffEntry) bool { return e.Ref == "failed-result" && e.State == "confirmed" && !e.Verified }) {
		t.Fatal("完成事实被提升为测试通过")
	}
	r := x.recall(t, "failed-result")
	if r.Content != "原失败结果" || r.Verified {
		t.Fatal("展开把失败结果提升为通过", r)
	}
}

func TestHandoffPartDoesNotLogContent(t *testing.T) {
	p := HandoffPart{Text: "synthetic-secret", Sensitive: true}
	if strings.Contains(fmt.Sprintf("%+v %v %#v", p, &p, p), "synthetic-secret") || strings.Contains(handoffJSON(t, p), "synthetic-secret") {
		t.Fatal("单个资料片段日志回显敏感正文")
	}
}

func TestHandoffVerificationProof(t *testing.T) {
	for _, name := range []string{"valid", "missing", "call", "fingerprint", "work", "instruction", "action", "version", "failed", "actual_failed", "actual_version_mismatch", "copied"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			f := x.test
			switch name {
			case "call":
				f.Call.CallID = "other-call"
			case "fingerprint":
				f.Call.Operation.ID = "other-operation"
			case "work":
				f.Call.TicketID++
			case "instruction":
				f.Call.Instruction++
			case "action":
				f.Call.Operation.Action = protocol.Edit
			case "version":
				f.Version = "v3"
			case "failed":
				f.Verdict = "failed"
			case "actual_failed":
				f = x.complete(t, "actual-failed", protocol.Verify, "v2", "v2", "failed", "")
			case "actual_version_mismatch":
				f = x.complete(t, "actual-wrong-version", protocol.Verify, "v2", "v3", "passed", "")
			}
			m := HandoffMaterial{Ref: "proof-result", Kind: "result", Origin: "call:" + x.test.Call.CallID, ProofRef: x.test.Ref(), Instruction: 2, Proof: HandoffProofFor(f), Summary: parts("原调用完成事实"), Content: parts("核对原结果")}
			if strings.HasPrefix(name, "actual_") {
				m.Origin, m.ProofRef = "call:"+f.Call.CallID, f.Ref()
			}
			if name == "missing" {
				m.Proof = nil
			}
			x.material(t, m)
			if name == "copied" {
				m.Proof.fact.Verdict = "failed"
			}
			r := x.recall(t, m.Ref)
			want := name == "valid" || name == "copied"
			if r.State != "confirmed" || r.Verified != want || r.Content != "核对原结果" {
				t.Fatal("原事实与验证结论未分别核对", r)
			}
			if strings.Contains(fmt.Sprintf("%+v %#v", m.Proof, m), "核对原结果") || strings.Contains(handoffJSON(t, m.Proof), "核对原结果") {
				t.Fatal("证据格式化泄露资料")
			}
		})
	}
}

func TestHandoffRealWorkspaceAndReport(t *testing.T) {
	for _, value := range []string{"Sign in", "Still wrong"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			gitSample := func(args ...string) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "git", args...)
				cmd.Dir = dir
				cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "HOME=" + dir}
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("隔离 Git 失败：%v %s", err, out)
				}
			}
			gitSample("init", "-q", "--template=")
			handoffCheck(t, os.WriteFile(filepath.Join(dir, "labels.json"), []byte("{\"login\":\"Sing in\"}\n"), 0600))
			gitSample("add", "labels.json")
			gitSample("-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
			workspace, err := runner.Bind(t.Context(), dir, "org/repo", "labels.json", runner.Check{Key: "login", Want: "Sign in"})
			handoffCheck(t, err)
			x := newHandoffCase(t, false, workspace.Ref())
			worker := Worker{ledger: x.s, assignment: x.a}
			report, err := worker.Repair(t.Context(), workspace, value)
			handoffCheck(t, err)
			handoffCheck(t, (Router{Ledger: x.s}).Submit(t.Context(), workspace, report))
			var reportID int64
			handoffCheck(t, x.db(t).QueryRow("SELECT id FROM reports WHERE ticket_id=?", x.ref.TicketID).Scan(&reportID))
			fact := report.Verification.Fact()
			x.material(t, HandoffMaterial{Ref: "real-result", Kind: "result", Origin: "call:" + fact.Call.CallID, Instruction: 2, ProofRef: fact.Ref(), Proof: HandoffProofFor(fact), Summary: parts("隔离工作区目标检查结论")})
			x.material(t, HandoffMaterial{Ref: "real-report", Kind: "result", Origin: fmt.Sprintf("report:%d", reportID), Instruction: 2, ProofRef: fact.Ref(), Summary: parts("原已提交报告结论")})
			x.plan.Refs = append(x.plan.Refs, "real-result", "real-report")
			before := x.tables(t)
			contents, err := os.ReadFile(filepath.Join(dir, "labels.json"))
			handoffCheck(t, err)
			h := x.deliver(t)
			if h.Scope.Workspace != workspace.Ref() || h.ProgressRevision == 0 {
				t.Fatal("丢失原工作区或已提交进展")
			}
			for _, ref := range []string{"real-result", "real-report"} {
				r := x.recall(t, ref)
				if r.State != "confirmed" || r.Verified != (value == "Sign in") {
					t.Fatal("实际验证结果或报告被误标", r)
				}
			}
			after, err := os.ReadFile(filepath.Join(dir, "labels.json"))
			handoffCheck(t, err)
			if string(contents) != string(after) || !reflect.DeepEqual(before, x.tables(t)) {
				t.Fatal("交接改变了原工作区、账本或发送权")
			}
		})
	}
}

func TestHandoffExistingRouterAndOtherWork(t *testing.T) {
	x := newHandoffCase(t, true)
	_, err := x.s.Bind(t.Context(), x.ref, provider.SelectionInput{Role: "router", RunnerID: "runner", Client: x.p.Client, External: &x.p}, handoffObservation(x.p))
	handoffCheck(t, err)
	b, err := x.s.Binding(t.Context(), x.ref, "router")
	handoffCheck(t, err)
	e := domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: "other-issue"}, Thread: "43", Kind: domain.Request, AuthorID: "user", AuthorKind: domain.Human, Scope: "labels.json", Strength: domain.Patch, Body: "另一单合成请求"}
	trigger, err := x.s.Record(t.Context(), e, 3)
	handoffCheck(t, err)
	a, _, err := x.s.BeginEval(t.Context(), trigger.ID)
	handoffCheck(t, err)
	outcome, err := x.s.FinishEval(t.Context(), store.Proposal{Ref: a.Ref, Action: store.Accept})
	handoffCheck(t, err)
	otherRef := store.WorkRef{TriggerID: trigger.ID, TicketID: outcome.TicketID}
	otherBinding, err := x.s.Bind(t.Context(), otherRef, provider.SelectionInput{Role: "worker", RunnerID: "runner", Client: x.p.Client, External: &x.p}, handoffObservation(x.p))
	handoffCheck(t, err)
	for _, tc := range []struct {
		s      *store.Store
		ref    store.WorkRef
		target store.HandoffTarget
		route  provider.Route
	}{
		{x.s, x.ref, store.HandoffTargetFor(b.Binding), x.p.Routes[0]},
		{x.s, otherRef, store.HandoffTargetFor(otherBinding.Binding), x.p.Routes[0]},
	} {
		r := NewSyntheticHandoffReceiver(tc.target, tc.route)
		handoffCheck(t, RecallHandoff(t.Context(), tc.s, x.catalog, HandoffReference{Ref: tc.ref, Target: tc.target, Reference: "review"}, r))
		if r.Last().Recall.State != "unavailable" || r.Last().Recall.Content != "" || r.Last().Recall.Summary != "" {
			t.Fatal("有效但未获准的其他角色或工作读取了 Worker 资料")
		}
	}
	if x.recall(t, "review").Content == "" {
		t.Fatal("获准 Worker 对照不可读")
	}
}

func TestHandoffInstructionSourceScope(t *testing.T) {
	for _, name := range []string{"source", "thread", "requester", "scope", "agent", "unrouted"} {
		t.Run(name, func(t *testing.T) {
			x := newHandoffCase(t, true)
			e := domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: "foreign-input"}, Thread: "42", Kind: domain.Comment, AuthorID: "user", AuthorKind: domain.Human, Scope: "labels.json", Strength: domain.Patch, Body: "未经确认的指令"}
			switch name {
			case "source":
				e.Key.Source = "other"
			case "thread":
				e.Thread = "43"
			case "requester":
				e.AuthorID = "other"
			case "scope":
				e.Scope = "other.json"
			case "agent":
				e.AuthorKind = domain.Bot
			}
			position := int64(3)
			if name == "source" {
				position = 1
			}
			r, err := x.s.Record(t.Context(), e, position)
			handoffCheck(t, err)
			if name != "unrouted" {
				_, _, err = x.s.BeginEval(t.Context(), r.ID)
				handoffCheck(t, err)
			}
			x.material(t, HandoffMaterial{Ref: "foreign-input", Kind: "instruction", Origin: fmt.Sprintf("trigger:%d", r.ID), Instruction: 2, Summary: parts("未经确认的指令")})
			read := x.recall(t, "foreign-input")
			if read.State != "unavailable" || read.Summary != "" || read.Content != "" {
				t.Fatal("其他来源或未路由的输入成为当前指令", read)
			}
		})
	}
}

func TestHandoffBoundedOutput(t *testing.T) {
	x := newHandoffCase(t, true)
	for i := range 32 {
		ref := fmt.Sprintf("large-%d", i)
		x.material(t, HandoffMaterial{Ref: ref, Kind: "decision", Origin: fmt.Sprintf("trigger:%d", x.ref.TriggerID), Summary: parts(strings.Repeat("字", 600))})
		x.plan.Refs = append(x.plan.Refs, ref)
	}
	r := x.receiver()
	if DeliverHandoff(t.Context(), x.s, x.catalog, HandoffRequest{Ref: x.ref, Target: x.target, Plan: x.plan}, r) == nil || r.Count() != 0 {
		t.Fatal("超限返回半份可用交接")
	}
}

func TestHandoffOriginalTestProcess(t *testing.T) {
	if os.Getenv("SOVRA_T036_PROCESS") == "original-test" {
		fmt.Println("READY")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	x := newHandoffCase(t, false)
	c, err := x.s.PlanCall(t.Context(), x.a, protocol.Operation{ID: "long-original-test", Action: protocol.Verify, Expected: "v2"})
	handoffCheck(t, err)
	ack, err := runner.Record(t.Context(), x.s, "long-test-message", c)
	handoffCheck(t, err)
	ready, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseTest := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		releaseTest()
		handoffWait(t, done)
	})
	var runErr error
	var starts int
	go func() {
		defer close(done)
		runErr = x.s.DispatchLocal(t.Context(), ack, func() (string, error) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHandoffOriginalTestProcess$")
			cmd.Env = []string{"SOVRA_T036_PROCESS=original-test", "SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
			input, err := cmd.StdinPipe()
			if err != nil {
				return "", err
			}
			output, err := cmd.StdoutPipe()
			if err != nil {
				return "", err
			}
			if err = cmd.Start(); err != nil {
				return "", err
			}
			starts++
			line, err := bufio.NewReader(output).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != "READY" {
				input.Close()
				cmd.Wait()
				return "", errors.New("合成原测试未就绪")
			}
			close(ready)
			<-release
			_, err = input.Write([]byte("exit\n"))
			input.Close()
			if err != nil {
				return "", err
			}
			if err = cmd.Wait(); err != nil {
				return "", err
			}
			return "original-result", nil
		})
	}()
	handoffWait(t, ready)
	x.material(t, HandoffMaterial{Ref: "long-test", Kind: "command", Origin: "call:" + c.CallID, Instruction: 2, Summary: parts("原测试仍在运行")})
	x.plan.Refs = append(x.plan.Refs, "long-test")
	for range 3 {
		h := x.deliver(t)
		if !slices.ContainsFunc(h.Tools, func(v HandoffTool) bool { return v.CallID == c.CallID && v.State == "dispatching" }) {
			releaseTest()
			handoffWait(t, done)
			t.Fatal("交接不按原 ID 跟踪在途测试")
		}
		x.recall(t, "long-test")
	}
	state, err := x.s.CallState(t.Context(), c.CallID)
	handoffCheck(t, err)
	if state != "dispatching" {
		releaseTest()
		handoffWait(t, done)
		t.Fatal("交接改变原测试状态")
	}
	releaseTest()
	handoffWait(t, done)
	handoffCheck(t, runErr)
	if starts != 1 {
		t.Fatal("交接重启原测试")
	}
}
