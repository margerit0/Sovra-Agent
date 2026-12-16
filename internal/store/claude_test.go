package store

import (
	"errors"
	"reflect"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/provider"
	"sovra/internal/store/testschema"
)

const dropClaudeSchema = dropGrantSchema + "DROP TABLE provider_claude_checks; DROP TABLE provider_claude_sessions;"
const storeClaudeSession = "11111111-1111-4111-8111-111111111111"
const storeClaudeInput = "22222222-2222-4222-8222-222222222222"

func claudeStoreFixture(t *testing.T) (*Store, Location, WorkRef, provider.UsageRequest) {
	t.Helper()
	loc := location(t)
	s := mustOpen(t, loc)
	e := event()
	_, err := s.SetPolicy(t.Context(), 0, domain.Policy{RuleID: "claude-test", Enabled: true, Source: e.Key.Source,
		AgentID: "sovra-agent", Requester: e.AuthorID, Repository: e.Key.Repository, Scope: e.Scope, MaxStrength: e.Strength})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(t.Context(), e, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	in, o := bindingInput("claude-a")
	in.Role, in.Client, in.External.Client = "worker", "claude", "claude"
	o.Client, o.ClientVersion = "claude", provider.ClaudeProtocolVersion
	if _, err = s.Bind(t.Context(), ref, in, &o); err != nil {
		t.Fatal(err)
	}
	req, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: "claude-input", Role: "worker",
		RunnerID: "local-1", BindingRevision: 1, OperationID: "model-claude-input", Fingerprint: provider.ClaudeInputFingerprint("修复登录")})
	if err != nil {
		t.Fatal(err)
	}
	return s, loc, ref, req
}

func claudeStoreState(t *testing.T, s *Store, r provider.UsageRequest, withInput bool) provider.ClaudeCheckpoint {
	t.Helper()
	state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(r))
	if err != nil {
		t.Fatal(err)
	}
	state.SessionID, state.OpenState = storeClaudeSession, "pending"
	state, err = s.SaveClaude(t.Context(), r, state, "initialize")
	if err != nil {
		t.Fatal(err)
	}
	if withInput {
		state.Inputs = []provider.ClaudeInputReceipt{{Target: r.Target, UUID: storeClaudeInput, SessionID: storeClaudeSession, Delivery: "unknown"}}
		state, err = s.SaveClaude(t.Context(), r, state, "input")
		if err != nil {
			t.Fatal(err)
		}
	}
	return state
}

func TestClaudeCheckpointCASAndOriginalIdentity(t *testing.T) {
	s, _, _, req := claudeStoreFixture(t)
	initial, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(req))
	if err != nil || initial.Revision != 0 {
		t.Fatal(initial, err)
	}
	saved := claudeStoreState(t, s, req, false)
	for range 3 {
		got, err := s.SaveClaude(t.Context(), req, saved, "recheck")
		if err != nil || !reflect.DeepEqual(got, saved) {
			t.Fatal("重复检查增记或丢失原记录", got, err)
		}
	}
	if _, err = s.SaveClaude(t.Context(), req, initial, "initialize"); !errors.Is(err, provider.ErrClaudeStale) {
		t.Fatal("旧检查点覆盖当前记录", err)
	}
	wrong := req
	wrong.Target.Fingerprint = provider.ClaudeInputFingerprint("异义")
	if _, err = s.SaveClaude(t.Context(), wrong, saved, "initialize"); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal("改变原请求身份", err)
	}
	usageCount(t, s, "provider_claude_sessions", 1)
	usageCount(t, s, "provider_claude_checks", 1)
	usageCount(t, s, "provider_usage_requests", 1)
}

func TestClaudeCheckpointRollbackAndRestartUnknown(t *testing.T) {
	s, loc, _, req := claudeStoreFixture(t)
	state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(req))
	if err != nil {
		t.Fatal(err)
	}
	state.SessionID, state.OpenState = storeClaudeSession, "pending"
	if _, err = s.writer.Exec("CREATE TRIGGER fail_claude AFTER INSERT ON provider_claude_checks BEGIN SELECT RAISE(ABORT,'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveClaude(t.Context(), req, state, "initialize"); err == nil {
		t.Fatal("历史写入故障没有回滚")
	}
	usageCount(t, s, "provider_claude_sessions", 0)
	usageCount(t, s, "provider_claude_checks", 0)
	if _, err = s.writer.Exec("DROP TRIGGER fail_claude"); err != nil {
		t.Fatal(err)
	}
	saved := claudeStoreState(t, s, req, true)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	got, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(req))
	if err != nil || !reflect.DeepEqual(got, saved) || got.Inputs[0].Delivery != "unknown" {
		t.Fatal("重开释放原未知输入", got, err)
	}
	page, err := s.ClaudeHistory(t.Context(), got.Key, 0, 1)
	if err != nil || len(page) != 1 {
		t.Fatal(page, err)
	}
	next, err := s.ClaudeHistory(t.Context(), got.Key, page[0].ID, 1)
	if err != nil || len(next) != 1 || next[0].ID <= page[0].ID {
		t.Fatal(next, err)
	}
	for _, args := range [][2]int64{{-1, 1}, {0, 0}, {0, 101}} {
		if _, err := s.ClaudeHistory(t.Context(), got.Key, args[0], int(args[1])); err == nil {
			t.Fatal("无限或非法历史分页")
		}
	}
	usageCount(t, s, "tickets", 0)
	usageCount(t, s, "assignments", 0)
	usageCount(t, s, "outbox", 0)
}

func TestClaudeCheckpointFactsAreMonotonic(t *testing.T) {
	s, _, _, req := claudeStoreFixture(t)
	saved := claudeStoreState(t, s, req, true)
	saved.Inputs[0].Delivery = "accepted"
	var err error
	saved, err = s.SaveClaude(t.Context(), req, saved, "event")
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*provider.ClaudeCheckpoint){
		func(s *provider.ClaudeCheckpoint) { s.SessionID = storeClaudeInput },
		func(s *provider.ClaudeCheckpoint) { s.Inputs[0].UUID = storeClaudeSession },
		func(s *provider.ClaudeCheckpoint) { s.Inputs[0].Delivery = "unknown" },
		func(s *provider.ClaudeCheckpoint) { s.Inputs = nil },
	} {
		wrong := saved.Clone()
		change(&wrong)
		if _, err := s.SaveClaude(t.Context(), req, wrong, "event"); err == nil {
			t.Fatal("原会话或接收事实被改写")
		}
	}
	saved.Blocked = "protocol_mismatch"
	saved, err = s.SaveClaude(t.Context(), req, saved, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	saved.Blocked = ""
	if _, err = s.SaveClaude(t.Context(), req, saved, "recheck"); !errors.Is(err, provider.ErrClaudeMismatch) {
		t.Fatal("恢复解除了原协议阻断", err)
	}
}

func TestClaudeEventCannotCreateSendingIntent(t *testing.T) {
	s, _, ref, req := claudeStoreFixture(t)
	saved := claudeStoreState(t, s, req, true)
	other, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: "other-input", Role: "worker", RunnerID: "local-1",
		BindingRevision: 1, OperationID: "model-other", Fingerprint: provider.ClaudeInputFingerprint("只验登录")})
	if err != nil {
		t.Fatal(err)
	}
	wrong := saved.Clone()
	wrong.Inputs = append(wrong.Inputs, provider.ClaudeInputReceipt{Target: other.Target, UUID: storeClaudeSession, SessionID: storeClaudeSession, Delivery: "unknown"})
	if _, err = s.SaveClaude(t.Context(), other, wrong, "event"); err == nil {
		t.Fatal("迟到事实入口创建了新输入意图")
	}
	a, _, err := s.BeginEval(t.Context(), ref.TriggerID)
	if err != nil || a == nil {
		t.Fatal(err)
	}
	o, err := s.FinishEval(t.Context(), Proposal{Ref: a.Ref, Action: Accept})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Revoke(t.Context(), o.TicketID); err != nil {
		t.Fatal(err)
	}
	saved.Inputs[0].Delivery = "accepted"
	saved, err = s.SaveClaude(t.Context(), req, saved, "event")
	if err != nil || saved.Inputs[0].Delivery != "accepted" {
		t.Fatal("停止后不能补原协议事实", err)
	}
	for _, action := range []string{"initialize", "input", "permission_reply", "recheck"} {
		if _, err := s.SaveClaude(t.Context(), req, saved, action); !errors.Is(err, provider.ErrClaudeDenied) {
			t.Fatal("重复或控制入口复活停止工单", action, err)
		}
	}
	usageCount(t, s, "tickets WHERE phase='stopped'", 1)
	usageCount(t, s, "mandates WHERE status='revoked'", 1)
}

func TestClaudeFrozenAndPolicyDeniedCannotInitialize(t *testing.T) {
	for _, reason := range []string{"frozen", "policy"} {
		t.Run(reason, func(t *testing.T) {
			s, _, _, req := claudeStoreFixture(t)
			state := claudeStoreState(t, s, req, true)
			if reason == "frozen" {
				_, evidence := usageVerified(t, s, req)
				evidence.ID, evidence.Ref = "late-conflict", "synthetic-late-conflict"
				evidence.Amount.Units++
				usageApply(t, s, req, evidence)
			} else {
				_, p, err := currentPolicy(t.Context(), s.reader)
				if err != nil {
					t.Fatal(err)
				}
				p.Enabled = false
				if _, err = s.SetPolicy(t.Context(), 1, p); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.SaveClaude(t.Context(), req, state, "initialize"); !errors.Is(err, provider.ErrClaudeDenied) {
				t.Fatal("历史绑定兑现当前执行权", err)
			}
			state.Inputs[0].Delivery = "accepted"
			if _, err := s.SaveClaude(t.Context(), req, state, "event"); err != nil {
				t.Fatal("原迟到回显被丢失", err)
			}
		})
	}
}

func TestClaudeMigrationFrom011PreservesCodexAndUsage(t *testing.T) {
	s, loc, ref, req := claudeStoreFixture(t)
	origin := s.origin
	in, obs := bindingInput("codex-original")
	if _, err := s.Bind(t.Context(), ref, in, &obs); err != nil {
		t.Fatal(err)
	}
	codexReq, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: "codex-original", Role: "router",
		RunnerID: "local-1", BindingRevision: 1, OperationID: "model-codex", Fingerprint: provider.CodexInputFingerprint("原 Codex 输入")})
	if err != nil {
		t.Fatal(err)
	}
	codexState, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(codexReq))
	if err != nil {
		t.Fatal(err)
	}
	codexState, err = s.SaveCodex(t.Context(), codexReq, codexState, "initialize")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.writer.Exec(dropClaudeSchema + "PRAGMA user_version=11"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	var version int
	if err = s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version || s.origin != origin {
		t.Fatal(version, err)
	}
	u, err := s.Usage(t.Context(), req.Target.RequestID)
	if err != nil || !reflect.DeepEqual(u.Request, req) || u.State != "not_called" {
		t.Fatal("迁移改变原请求或配置", u, err)
	}
	current, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(codexReq))
	if err != nil || !reflect.DeepEqual(current, codexState) {
		t.Fatal("Claude 迁移重做 Codex 状态", current, err)
	}
	state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(req))
	if err != nil || state.Revision != 0 {
		t.Fatal(state, err)
	}
}
