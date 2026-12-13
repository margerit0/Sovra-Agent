package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

const claudeItSession = "11111111-1111-4111-8111-111111111111"

// 仅复用测试内的原始双向帧容器，不复用 Codex 检查点或 JSON-RPC 语义。
type claudeWire struct {
	protocolWire
	conn provider.ClaudeConnection
}

func claudeItWire(resume bool) *claudeWire {
	return &claudeWire{conn: provider.ClaudeConnection{SessionID: claudeItSession, Resume: resume, ClientVersion: provider.ClaudeProtocolVersion}}
}
func (w *claudeWire) Connection() provider.ClaudeConnection { return w.conn }

func claudeItTake(t *testing.T, w *claudeWire, kind string) map[string]json.RawMessage {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.output) == 0 {
		t.Fatal("缺少预期 Claude 双向消息")
	}
	var fields map[string]json.RawMessage
	must(t, json.Unmarshal(w.output[0], &fields))
	w.output = w.output[1:]
	if string(fields["type"]) != fmt.Sprintf("%q", kind) || fields["jsonrpc"] != nil {
		t.Fatal("Claude 消息类型或格式不符")
	}
	return fields
}
func claudeItFeed(t *testing.T, c *provider.Claude, w *claudeWire, data string) provider.ClaudeEvent {
	t.Helper()
	w.input = append(w.input, []byte(data))
	e, err := c.Receive(t.Context())
	must(t, err)
	return e
}
func claudeItBinding(id string) (provider.SelectionInput, provider.Observation) {
	in, obs := bindingFixture(id)
	in.Client, in.External.Client, obs.Client, obs.ClientVersion = "claude", "claude", "claude", provider.ClaudeProtocolVersion
	return in, obs
}
func claudeItRequest(t *testing.T, s *store.Store, ref store.WorkRef, id, text string) provider.UsageRequest {
	t.Helper()
	b, err := s.Binding(t.Context(), ref, "router")
	must(t, err)
	r, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: id, Role: "router", OperationID: "model-" + id,
		RunnerID: b.Binding.RunnerID, BindingRevision: b.Binding.Revision, Fingerprint: provider.ClaudeInputFingerprint(text)})
	must(t, err)
	return r
}
func claudeItClient(t *testing.T, s *store.Store, r provider.UsageRequest, w *claudeWire) *provider.Claude {
	t.Helper()
	_, obs := claudeItBinding(r.Target.ProfileID)
	obs.RunnerID, obs.ProfileRevision = r.Target.RunnerID, r.Target.ProfileRevision
	obs.PossibleRoutes = append([]provider.Route(nil), r.Binding.Profile.Routes...)
	c, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Stream: w, Journal: s, Observation: &obs})
	must(t, err)
	return c
}
func claudeItInitialize(t *testing.T, c *provider.Claude, w *claudeWire) {
	t.Helper()
	must(t, c.Initialize(t.Context()))
	frame := claudeItTake(t, w, "control_request")
	claudeItFeed(t, c, w, fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%s,"response":{"commands":[]}}}`, frame["request_id"]))
	claudeItFeed(t, c, w, fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"uuid":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","claude_code_version":%q,"apiKeySource":"none","permissionMode":"default","tools":[],"mcp_servers":[],"cwd":"synthetic-session"}`, claudeItSession, provider.ClaudeProtocolVersion))
}
func claudeItEcho(uuid, text string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,"session_id":%q,"parent_tool_use_id":null,"message":{"role":"user","content":%q}}`, uuid, claudeItSession, text)
}
func claudeItSetup(t *testing.T) (store.Location, *store.Store, store.WorkRef, provider.UsageRequest, *provider.Claude, *claudeWire) {
	t.Helper()
	loc, s := setup(t)
	ref := selectionWork(t, s, 1)
	in, obs := claudeItBinding("claude-a")
	_, err := s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	r := claudeItRequest(t, s, ref, "request-start", "修复登录")
	_, err = (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
	must(t, err)
	w := claudeItWire(false)
	c := claudeItClient(t, s, r, w)
	claudeItInitialize(t, c, w)
	receipt, err := c.DeliverInput(t.Context(), r, "修复登录")
	must(t, err)
	claudeItTake(t, w, "user")
	claudeItFeed(t, c, w, claudeItEcho(receipt.UUID, "修复登录"))
	return loc, s, ref, r, c, w
}

func TestClaudeOriginalWorkAndUnknownAcrossRestart(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(server.Close)
	privateDir := t.TempDir()
	private := filepath.Join(privateDir, "private.json")
	const privateData = `{"api_key":"sk-synthetic-never-read","apiKeyHelper":"synthetic-helper"}`
	must(t, os.WriteFile(private, []byte(privateData), 0600))
	t.Setenv("CLAUDE_CONFIG_DIR", privateDir)
	t.Setenv("ANTHROPIC_API_KEY", "sk-synthetic-never-read")
	t.Setenv("HTTPS_PROXY", server.URL)
	beforeEnv := os.Environ()
	loc, s := setup(t)
	noise := issue()
	noise.Author.ID, noise.EventID = "not-allowed", "noise"
	record(t, s, noise, 1)
	_, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), 1)
	must(t, err)
	ref := selectionWork(t, s, 2)
	in, obs := claudeItBinding("claude-a")
	b, err := s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	r := claudeItRequest(t, s, ref, "request-start", "修复登录")
	outcome, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
	must(t, err)
	if outcome.TicketID == ref.TriggerID || outcome.TicketID == 0 {
		t.Fatal("须区分原事件与工单 ID")
	}
	ticket := store.WorkRef{TicketID: outcome.TicketID}
	for range 3 {
		i := issue()
		i.Number += 2
		i.EventID = "selection:2"
		if replay := record(t, s, i, 2); !replay.Replay || replay.ID != ref.TriggerID {
			t.Fatal(replay)
		}
		if again := claudeItRequest(t, s, ticket, r.Target.RequestID, "修复登录"); !reflect.DeepEqual(again, r) {
			t.Fatal("转单或重投改变原输入身份")
		}
	}
	w := claudeItWire(false)
	c := claudeItClient(t, s, r, w)
	claudeItInitialize(t, c, w)
	receipt, err := c.DeliverInput(t.Context(), r, "修复登录")
	must(t, err)
	claudeItTake(t, w, "user")
	claudeItFeed(t, c, w, claudeItEcho(receipt.UUID, "修复登录"))
	next := claudeItRequest(t, s, ticket, "request-next", "只验登录模块")
	w.onSend = func(data []byte) {
		if !strings.Contains(string(data), `"type":"user"`) {
			return
		}
		state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(r))
		must(t, err)
		if len(state.Inputs) != 2 || state.Inputs[1].Target != next.Target || state.Inputs[1].Delivery != "unknown" {
			t.Fatal("未提交原 unknown 输入便交给流")
		}
	}
	unknown, err := c.DeliverInput(t.Context(), next, "只验登录模块")
	must(t, err)
	claudeItTake(t, w, "user")
	w.onSend = nil
	must(t, s.Close())
	s = start(t, loc)
	other, _ := claudeItBinding("claude-b")
	rebound, err := s.Bind(t.Context(), ticket, other, &obs)
	must(t, err)
	if !reflect.DeepEqual(rebound.Binding, b.Binding) {
		t.Fatal("外部 B 覆盖原 A")
	}
	w = claudeItWire(true)
	c = claudeItClient(t, s, r, w)
	claudeItInitialize(t, c, w)
	args, err := w.conn.Args()
	must(t, err)
	if !strings.Contains(strings.Join(args, " "), "--resume="+claudeItSession) {
		t.Fatal("恢复未指定原 ID")
	}
	if got, err := c.DeliverInput(t.Context(), next, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || got.UUID != unknown.UUID || len(w.output) != 0 {
		t.Fatal("未知输入重启后重发", got, err)
	}
	if err := c.ReconcileInput(t.Context(), next.Target.RequestID); !errors.Is(err, provider.ErrClaudeUnknown) || len(w.output) != 0 {
		t.Fatal("发送探测输入或伪造历史查询", err)
	}
	claudeItFeed(t, c, w, claudeItEcho(unknown.UUID, "只验登录模块"))
	if got, err := c.DeliverInput(t.Context(), next, "只验登录模块"); err != nil || got.Delivery != "accepted" || len(w.output) != 0 {
		t.Fatal("原回显已核对却再次发送", got, err)
	}
	page, err := s.ClaudeHistory(t.Context(), provider.ClaudeKeyFor(r), 0, 100)
	must(t, err)
	if page[len(page)-1].RequestID != next.Target.RequestID {
		t.Fatal("回显历史关联到首个请求")
	}
	for _, item := range page {
		data, err := json.Marshal(item)
		must(t, err)
		if strings.Contains(string(data), "修复登录") || strings.Contains(string(data), privateDir) || strings.Contains(string(data), "sk-synthetic") {
			t.Fatal("正文或私人引用入协议账本")
		}
	}
	for _, req := range []provider.UsageRequest{r, next} {
		u, err := s.Usage(t.Context(), req.Target.RequestID)
		must(t, err)
		if u.Delivery != "not_called" || u.Business != "unknown" || u.SourceState != "pending" || u.Amount != nil {
			t.Fatal("协议回显污染用量或业务", u)
		}
	}
	data, err := os.ReadFile(private)
	must(t, err)
	if string(data) != privateData || !reflect.DeepEqual(beforeEnv, os.Environ()) || calls.Load() != 0 {
		t.Fatal("协议读取私人配置、改全局或访问真实出口")
	}
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "provider_claude_sessions", 1)
	count(t, db, "provider_usage_requests", 2)
	count(t, db, "assignments", 0)
	count(t, db, "tool_calls", 0)
	count(t, db, "outbox", 0)
}

func TestClaudeStoppedFrozenAndRestoredRemainBlocked(t *testing.T) {
	for _, reason := range []string{"stopped", "frozen"} {
		t.Run(reason, func(t *testing.T) {
			loc, s, ref, r, c, w := claudeItSetup(t)
			next := claudeItRequest(t, s, ref, "request-next", "只验登录模块")
			receipt, err := c.DeliverInput(t.Context(), next, "只验登录模块")
			must(t, err)
			claudeItTake(t, w, "user")
			snapshot, dst := fresh(t, "Claude 快照"), fresh(t, "Claude 恢复")
			must(t, s.Backup(t.Context(), snapshot))
			outcome, err := s.Outcome(t.Context(), ref.TriggerID)
			must(t, err)
			if reason == "stopped" {
				must(t, s.Revoke(t.Context(), outcome.TicketID))
			} else {
				e := usageSynthetic(r, "outside-route", "usage")
				e.Scope, e.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				if got := usagePost(t, s, r, e); !got.Frozen {
					t.Fatal(got)
				}
			}
			claudeItFeed(t, c, w, claudeItEcho(receipt.UUID, "只验登录模块"))
			if _, err := c.DeliverInput(t.Context(), next, "只验登录模块"); !errors.Is(err, provider.ErrClaudeDenied) || len(w.output) != 0 {
				t.Fatal("重复输入绕过当前停止或冻结", err)
			}
			if err := c.ReconcileInput(t.Context(), next.Target.RequestID); !errors.Is(err, provider.ErrClaudeDenied) {
				t.Fatal("核对入口变成继续许可", err)
			}
			w = claudeItWire(true)
			c = claudeItClient(t, s, r, w)
			if err := c.Initialize(t.Context()); !errors.Is(err, provider.ErrClaudeDenied) || len(w.output) != 0 {
				t.Fatal("原会话恢复复活工单", err)
			}
			db := inspect(t, loc)
			if reason == "stopped" {
				count(t, db, "tickets WHERE phase='stopped'", 1)
				count(t, db, "mandates WHERE status='revoked'", 1)
			} else {
				count(t, db, "provider_usage_freezes", 1)
			}
			must(t, store.Restore(t.Context(), snapshot, dst))
			for range 2 {
				restored := start(t, dst)
				state, err := restored.LoadClaude(t.Context(), provider.ClaudeKeyFor(r))
				must(t, err)
				if state.Inputs[1].Delivery != "unknown" {
					t.Fatal("快照释放了原未知输入")
				}
				for _, action := range []string{"initialize", "recheck", "event"} {
					if _, err := restored.SaveClaude(t.Context(), r, state, action); !errors.Is(err, store.ErrRestoring) {
						t.Fatal("普通协议写绕过恢复保护", action, err)
					}
				}
				w = claudeItWire(true)
				c = claudeItClient(t, restored, r, w)
				if err := c.Initialize(t.Context()); !errors.Is(err, store.ErrRestoring) || len(w.output) != 0 {
					t.Fatal("历史读取提升了活动 Engine", err)
				}
				must(t, restored.Close())
			}
		})
	}
}

func TestClaudeBlockedStreamAndOldReaderDoNotHoldStop(t *testing.T) {
	loc, s, ref, r, c, w := claudeItSetup(t)
	next := claudeItRequest(t, s, ref, "request-next", "只验登录模块")
	db := inspect(t, loc)
	old, err := db.BeginTx(t.Context(), nil)
	must(t, err)
	defer old.Rollback()
	var before string
	must(t, old.QueryRow("SELECT checkpoint FROM provider_claude_sessions").Scan(&before))
	entered, release := make(chan struct{}), make(chan struct{})
	w.onSend = func(data []byte) {
		if strings.Contains(string(data), `"type":"user"`) {
			close(entered)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() { _, err := c.DeliverInput(t.Context(), next, "只验登录模块"); done <- err }()
	<-entered
	outcome, err := s.Outcome(t.Context(), ref.TriggerID)
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	err = s.Revoke(ctx, outcome.TicketID)
	cancel()
	close(release)
	must(t, <-done)
	must(t, err)
	var after string
	must(t, old.QueryRow("SELECT checkpoint FROM provider_claude_sessions").Scan(&after))
	if after != before {
		t.Fatal("原历史读快照被改写")
	}
	state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(r))
	must(t, err)
	if len(state.Inputs) != 2 || state.Inputs[1].Delivery != "unknown" {
		t.Fatal("背压丢失原输入 unknown")
	}
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "mandates WHERE status='revoked'", 1)
}

func TestClaudeConcurrentOriginalInputIsSentOnce(t *testing.T) {
	loc, s, ref, r, c, w := claudeItSetup(t)
	next := claudeItRequest(t, s, ref, "request-next", "只验登录模块")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			<-start
			got, err := c.DeliverInput(t.Context(), next, "只验登录模块")
			if err != nil && !errors.Is(err, provider.ErrClaudeUnknown) || got.Target != next.Target {
				t.Error("并发原输入身份或状态变化", got, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if len(w.output) != 1 {
		t.Fatal("同原输入多次写流", len(w.output))
	}
	claudeItTake(t, w, "user")
	state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(r))
	must(t, err)
	if len(state.Inputs) != 2 || state.Inputs[1].Target != next.Target || state.Inputs[1].Delivery != "unknown" {
		t.Fatal("并发改写原 unknown 输入")
	}
	count(t, inspect(t, loc), "provider_usage_requests", 2)
}

func TestClaudeProtocolProcessRecovery(t *testing.T) {
	if dir := os.Getenv("SOVRA_T028_CRASH_DB"); dir != "" {
		s := start(t, store.Location{Dir: dir})
		base, err := s.Usage(t.Context(), "request-start")
		must(t, err)
		next, err := s.Usage(t.Context(), "request-next")
		must(t, err)
		w := claudeItWire(true)
		c := claudeItClient(t, s, base.Request, w)
		claudeItInitialize(t, c, w)
		w.onSend = func(data []byte) {
			if !strings.Contains(string(data), `"type":"user"`) {
				return
			}
			if os.Getenv("SOVRA_T028_CRASH_POINT") == "before" {
				os.Exit(81)
			}
			must(t, os.WriteFile(filepath.Join(dir, "synthetic-claude-received"), []byte("received"), 0600))
			os.Exit(82)
		}
		_, err = c.DeliverInput(t.Context(), next.Request, "只验登录模块")
		must(t, err)
		t.Fatal("故障注入没有退出")
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			loc, s, ref, base, _, _ := claudeItSetup(t)
			next := claudeItRequest(t, s, ref, "request-next", "只验登录模块")
			must(t, s.Close())
			cmd := exec.Command(os.Args[0], "-test.run=^TestClaudeProtocolProcessRecovery$")
			for _, key := range []string{"SystemRoot", "WINDIR", "PATH", "TEMP", "TMP"} {
				if value := os.Getenv(key); value != "" {
					cmd.Env = append(cmd.Env, key+"="+value)
				}
			}
			cmd.Env = append(cmd.Env, "SOVRA_T028_CRASH_DB="+loc.Dir, "SOVRA_T028_CRASH_POINT="+point)
			out, err := cmd.CombinedOutput()
			want := 81
			if point == "after" {
				want = 82
			}
			if err == nil || cmd.ProcessState.ExitCode() != want {
				t.Fatalf("%v: %s", err, out)
			}
			s = start(t, loc)
			state, err := s.LoadClaude(t.Context(), provider.ClaudeKeyFor(base))
			must(t, err)
			if len(state.Inputs) != 2 || state.Inputs[1].Target != next.Target || state.Inputs[1].Delivery != "unknown" {
				t.Fatal("进程中断丢失未知输入")
			}
			_, markerErr := os.Stat(filepath.Join(loc.Dir, "synthetic-claude-received"))
			if (markerErr == nil) != (point == "after") {
				t.Fatal("合成接收端标记不符", markerErr)
			}
			w := claudeItWire(true)
			c := claudeItClient(t, s, base, w)
			claudeItInitialize(t, c, w)
			if got, err := c.DeliverInput(t.Context(), next, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || got.UUID != state.Inputs[1].UUID || len(w.output) != 0 {
				t.Fatal("崩溃后重发未知原输入", got, err)
			}
			count(t, inspect(t, loc), "provider_claude_sessions", 1)
			count(t, inspect(t, loc), "provider_usage_requests", 2)
		})
	}
}
