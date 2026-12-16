package store

import (
	"errors"
	"reflect"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/provider"
	"sovra/internal/store/testschema"
)

const dropCodexSchema = dropClaudeSchema + "DROP TABLE provider_codex_checks; DROP TABLE provider_codex_sessions;"

func codexFixture(t *testing.T) (*Store, Location, provider.UsageRequest) {
	t.Helper()
	s, loc, _, _, _, req := usageFixture(t)
	e := event()
	_, err := s.SetPolicy(t.Context(), 0, domain.Policy{RuleID: "codex-test", Enabled: true, Source: e.Key.Source,
		AgentID: "sovra-agent", Requester: e.AuthorID, Repository: e.Key.Repository, Scope: e.Scope, MaxStrength: e.Strength})
	if err != nil {
		t.Fatal(err)
	}
	return s, loc, req
}

func TestCodexCheckpointCASAndOriginalIdentity(t *testing.T) {
	s, _, req := codexFixture(t)
	key := provider.CodexKeyFor(req)
	initial, err := s.LoadCodex(t.Context(), key)
	if err != nil || initial.Revision != 0 || initial.Key != key {
		t.Fatal(initial, err)
	}
	saved, err := s.SaveCodex(t.Context(), req, initial, "initialize")
	if err != nil || saved.Revision != 1 {
		t.Fatal(saved, err)
	}
	for range 3 {
		got, err := s.SaveCodex(t.Context(), req, saved, "recheck")
		if err != nil || !reflect.DeepEqual(got, saved) {
			t.Fatal("相邻核对不应制造新协议事实", got, err)
		}
	}
	if _, err = s.SaveCodex(t.Context(), req, initial, "initialize"); !errors.Is(err, provider.ErrCodexStale) {
		t.Fatal("旧检查点覆盖新记录", err)
	}
	wrong := req
	wrong.Target.Fingerprint = provider.CodexInputFingerprint("异义内容")
	if _, err = s.SaveCodex(t.Context(), wrong, saved, "initialize"); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal("原请求身份被替换", err)
	}
	wrongState := saved
	wrongState.Key.ProfileRevision++
	if _, err = s.SaveCodex(t.Context(), req, wrongState, "initialize"); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal("新配置修订接管原会话", err)
	}
	usageCount(t, s, "provider_codex_sessions", 1)
	usageCount(t, s, "provider_codex_checks", 1)
	usageCount(t, s, "provider_usage_requests", 1)
	usageCount(t, s, "provider_usage_checks", 1)
}

func TestCodexCheckpointRollbackAndPendingRestart(t *testing.T) {
	s, loc, req := codexFixture(t)
	initial, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(req))
	if err != nil {
		t.Fatal(err)
	}
	initial.OpenState, initial.OpenMethod, initial.OpenRequestID = "pending", "thread/start", `"wire-start"`
	if _, err = s.writer.Exec("CREATE TRIGGER fail_codex AFTER INSERT ON provider_codex_checks BEGIN SELECT RAISE(ABORT,'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	got, err := s.SaveCodex(t.Context(), req, initial, "thread_start")
	if err == nil || !reflect.DeepEqual(got, provider.CodexCheckpoint{}) {
		t.Fatal(got, err)
	}
	usageCount(t, s, "provider_codex_sessions", 0)
	usageCount(t, s, "provider_codex_checks", 0)
	if _, err = s.writer.Exec("DROP TRIGGER fail_codex"); err != nil {
		t.Fatal(err)
	}
	saved, err := s.SaveCodex(t.Context(), req, initial, "thread_start")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	current, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(req))
	if err != nil || !reflect.DeepEqual(current, saved) || current.OpenState != "pending" || current.ThreadID != "" {
		t.Fatal("重开丢失创建线程的未知窗口", current, err)
	}
	usageCount(t, s, "tickets", 0)
	usageCount(t, s, "assignments", 0)
	usageCount(t, s, "outbox", 0)
}

func TestCodexCheckpointInputReferencesAndMonotonicBlock(t *testing.T) {
	s, _, req := codexFixture(t)
	state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(req))
	if err != nil {
		t.Fatal(err)
	}
	state.ThreadID, state.OpenState, state.OpenMethod, state.OpenRequestID = "thread-a", "opened", "thread/start", `"wire-open"`
	state.Inputs = []provider.CodexInputReceipt{{Target: req.Target, Method: "turn/start", ThreadID: "thread-a", RPCID: `"wire-input"`, Attempt: 1, Delivery: "unknown"}}
	saved, err := s.SaveCodex(t.Context(), req, state, "input")
	if err != nil {
		t.Fatal(err)
	}
	wrong := saved
	wrong.Inputs = append([]provider.CodexInputReceipt(nil), saved.Inputs...)
	wrong.Inputs[0].Target.RequestID = "not-registered"
	if _, err = s.SaveCodex(t.Context(), req, wrong, "event"); err == nil {
		t.Fatal("检查点引用不存在的原请求")
	}
	saved.Blocked = "protocol_mismatch"
	saved, err = s.SaveCodex(t.Context(), req, saved, "blocked")
	if err != nil {
		t.Fatal(err)
	}
	saved.Blocked = ""
	if _, err = s.SaveCodex(t.Context(), req, saved, "recheck"); !errors.Is(err, provider.ErrCodexMismatch) {
		t.Fatal("恢复清除了协议差异", err)
	}
	usageCount(t, s, "provider_codex_checks", 2)
}

func TestCodexCheckpointFrozenBindingCannotInitialize(t *testing.T) {
	s, _, req := codexFixture(t)
	state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(req))
	if err != nil {
		t.Fatal(err)
	}
	_, evidence := usageVerified(t, s, req)
	evidence.ID, evidence.Ref = "late-conflict", "synthetic-late-conflict"
	evidence.Amount.Units++
	usageApply(t, s, req, evidence)
	if _, err = s.SaveCodex(t.Context(), req, state, "initialize"); !errors.Is(err, provider.ErrCodexDenied) {
		t.Fatal("历史 bound 和客户端恢复解除了原冻结", err)
	}
	usageCount(t, s, "provider_codex_sessions", 0)
	usageCount(t, s, "provider_usage_freezes", 1)
}

func TestCodexMigrationFrom010KeepsOriginalUsage(t *testing.T) {
	s, loc, ref, in, obs, req := usageFixture(t)
	origin := s.origin
	if _, err := s.writer.Exec(dropCodexSchema + "PRAGMA user_version=10"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	var version int
	if err := s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version || s.origin != origin {
		t.Fatal(version, s.origin, err)
	}
	bound, err := s.Bind(t.Context(), ref, in, &obs)
	if err != nil || !reflect.DeepEqual(bound.Binding, req.Binding) {
		t.Fatal("协议迁移改变原配置", bound, err)
	}
	u, err := s.Usage(t.Context(), req.Target.RequestID)
	if err != nil || !reflect.DeepEqual(u.Request, req) || u.State != "not_called" {
		t.Fatal("协议迁移改变原用量身份", u, err)
	}
	state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(req))
	if err != nil || state.Revision != 0 {
		t.Fatal(state, err)
	}
}
