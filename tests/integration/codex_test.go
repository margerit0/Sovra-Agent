package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

// 仅测试注入的双向消息流，没有客户端、模型、账号、网络或真实工具出口。
type protocolWire struct {
	mu     sync.Mutex
	output [][]byte
	input  [][]byte
	onSend func([]byte)
}

func (w *protocolWire) Send(_ context.Context, data []byte) error {
	if w.onSend != nil {
		w.onSend(data)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.output = append(w.output, append([]byte(nil), data...))
	return nil
}

func (w *protocolWire) Receive(_ context.Context) ([]byte, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.input) == 0 {
		return nil, errors.New("synthetic stream disconnected")
	}
	data := w.input[0]
	w.input = w.input[1:]
	return data, nil
}

func protocolTake(t *testing.T, w *protocolWire, method string) map[string]json.RawMessage {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.output) == 0 {
		t.Fatal("没有预期的协议消息")
	}
	var fields map[string]json.RawMessage
	must(t, json.Unmarshal(w.output[0], &fields))
	w.output = w.output[1:]
	var actual string
	_ = json.Unmarshal(fields["method"], &actual)
	if actual != method {
		t.Fatal(actual, method)
	}
	return fields
}

func protocolFeed(t *testing.T, c *provider.Codex, w *protocolWire, data string) provider.CodexEvent {
	t.Helper()
	w.input = append(w.input, []byte(data))
	e, err := c.Receive(t.Context())
	must(t, err)
	return e
}

func protocolRequest(t *testing.T, s *store.Store, ref store.WorkRef, id, text string) provider.UsageRequest {
	t.Helper()
	b, err := s.Binding(t.Context(), ref, "router")
	must(t, err)
	r, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: id, Role: "router", OperationID: "model-" + id,
		RunnerID: b.Binding.RunnerID, BindingRevision: b.Binding.Revision, Fingerprint: provider.CodexInputFingerprint(text)})
	must(t, err)
	return r
}

func protocolClient(t *testing.T, s *store.Store, r provider.UsageRequest, w *protocolWire) *provider.Codex {
	t.Helper()
	c, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: r, ClientVersion: provider.CodexProtocolVersion, Journal: s, Stream: w})
	must(t, err)
	return c
}

func protocolInitialize(t *testing.T, c *provider.Codex, w *protocolWire) {
	t.Helper()
	must(t, c.Initialize(t.Context()))
	message := protocolTake(t, w, "initialize")
	protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"userAgent":"synthetic-app/1.0.0","codexHome":"synthetic-home","platformFamily":"unix","platformOs":"linux"}}`, message["id"]))
	protocolTake(t, w, "initialized")
}

const protocolRunning = `{"id":"turn-1","status":"inProgress","items":[]}`
const protocolEnded = `{"id":"turn-1","status":"completed","items":[]}`

func protocolOpen(t *testing.T, c *provider.Codex, w *protocolWire, threadID, turns string) {
	t.Helper()
	must(t, c.OpenThread(t.Context(), threadID))
	method, status := "thread/start", "idle"
	if threadID != "" {
		method = "thread/resume"
	}
	if strings.Contains(turns, "inProgress") {
		status = "active"
	}
	message := protocolTake(t, w, method)
	protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"%s"},"turns":%s}}}`, message["id"], status, turns))
}

func protocolStart(t *testing.T, c *provider.Codex, w *protocolWire, r provider.UsageRequest) {
	t.Helper()
	_, err := c.DeliverInput(t.Context(), r, "修复登录", "")
	must(t, err)
	message := protocolTake(t, w, "turn/start")
	protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"turn":%s}}`, message["id"], protocolRunning))
}

func protocolSetup(t *testing.T) (store.Location, *store.Store, store.WorkRef, provider.UsageRequest, *provider.Codex, *protocolWire) {
	t.Helper()
	loc, s := setup(t)
	ref := selectionWork(t, s, 1)
	in, obs := bindingFixture("profile-a")
	_, err := s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	r := protocolRequest(t, s, ref, "request-start", "修复登录")
	_, err = (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
	must(t, err)
	w := &protocolWire{}
	c := protocolClient(t, s, r, w)
	protocolInitialize(t, c, w)
	protocolOpen(t, c, w, "", "[]")
	protocolStart(t, c, w, r)
	return loc, s, ref, r, c, w
}

func TestCodexOriginalWorkRestartAndReceiptHistory(t *testing.T) {
	loc, s := setup(t)
	noise := issue()
	noise.EventID, noise.Author.ID = "noise", "not-allowed"
	record(t, s, noise, 1)
	_, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), 1)
	must(t, err)
	ref := selectionWork(t, s, 2)
	a, ao := bindingFixture("profile-a")
	b, _ := bindingFixture("profile-b")
	bound, err := s.Bind(t.Context(), ref, a, &ao)
	must(t, err)
	r := protocolRequest(t, s, ref, "request-start", "修复登录")
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
	must(t, err)
	if o.TicketID == ref.TriggerID || o.TicketID == 0 {
		t.Fatal("须区分 Trigger 与 Ticket")
	}
	ticket := store.WorkRef{TicketID: o.TicketID}
	for range 3 {
		i := issue()
		i.Number += 2
		i.EventID = "selection:2"
		if replay := record(t, s, i, 2); !replay.Replay || replay.ID != ref.TriggerID {
			t.Fatal(replay)
		}
		if again := protocolRequest(t, s, ticket, r.Target.RequestID, "修复登录"); !reflect.DeepEqual(again, r) {
			t.Fatal("转单改变原请求")
		}
	}
	w := &protocolWire{}
	c := protocolClient(t, s, r, w)
	protocolInitialize(t, c, w)
	protocolOpen(t, c, w, "", "[]")
	protocolStart(t, c, w, r)
	steer := protocolRequest(t, s, ticket, "request-steer", "只验登录模块")
	w.onSend = func(data []byte) {
		if !strings.Contains(string(data), "turn/steer") {
			return
		}
		state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(r))
		must(t, err)
		if len(state.Inputs) != 2 || state.Inputs[1].Target != steer.Target || state.Inputs[1].Delivery != "unknown" {
			t.Fatal("输入未提交便写流")
		}
	}
	_, err = c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1")
	must(t, err)
	message := protocolTake(t, w, "turn/steer")
	protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
	w.onSend = nil
	page, err := s.CodexHistory(t.Context(), provider.CodexKeyFor(r), 0, 100)
	must(t, err)
	if page[len(page)-1].RequestID != steer.Target.RequestID {
		t.Fatal("改令回执历史错关联到首轮请求")
	}
	// 第二条输入回执丢失，结束不能释放它；先保留 unknown 再实际重开账本。
	later := protocolRequest(t, s, ticket, "request-later", "补充登录边界")
	_, err = c.DeliverInput(t.Context(), later, "补充登录边界", "turn-1")
	must(t, err)
	protocolTake(t, w, "turn/steer")
	protocolFeed(t, c, w, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+protocolEnded+`}}`)
	must(t, s.Close())
	s = start(t, loc)
	current, err := s.Bind(t.Context(), ticket, b, &ao)
	must(t, err)
	if !reflect.DeepEqual(current.Binding, bound.Binding) {
		t.Fatal("重启重新继承外部 B")
	}
	w = &protocolWire{}
	c = protocolClient(t, s, r, w)
	protocolInitialize(t, c, w)
	protocolOpen(t, c, w, "thread-a", "["+protocolEnded+"]")
	if got, err := c.DeliverInput(t.Context(), later, "补充登录边界", ""); !errors.Is(err, provider.ErrCodexUnknown) || got.Target != later.Target || len(w.output) != 0 {
		t.Fatal("重启重发未知原输入", got, err)
	}
	must(t, c.ReconcileInput(t.Context(), later.Target.RequestID))
	query := protocolTake(t, w, "thread/read")
	history := `[{"id":"turn-1","status":"completed","items":[{"id":"original-user-item","type":"userMessage","clientId":"request-later","content":[{"type":"text","text":"补充登录边界"}]}]}]`
	protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s}}}`, query["id"], history))
	if got, err := c.DeliverInput(t.Context(), later, "补充登录边界", ""); err != nil || got.Delivery != "accepted" || len(w.output) != 0 {
		t.Fatal("已核对输入重新发送", got, err)
	}
	for _, req := range []provider.UsageRequest{r, steer, later} {
		u, err := s.Usage(t.Context(), req.Target.RequestID)
		must(t, err)
		if u.State != "not_called" || u.Delivery != "not_called" || u.Amount != nil || u.Business != "unknown" {
			t.Fatal("协议事实污染用量或业务状态", u)
		}
	}
	first, err := s.CodexHistory(t.Context(), provider.CodexKeyFor(r), 0, 2)
	must(t, err)
	next, err := s.CodexHistory(t.Context(), provider.CodexKeyFor(r), first[1].ID, 2)
	must(t, err)
	if len(first) != 2 || len(next) != 2 || next[0].ID <= first[1].ID {
		t.Fatal("历史未按有界游标分页")
	}
	for _, item := range append(first, next...) {
		data, err := json.Marshal(item)
		must(t, err)
		if strings.Contains(string(data), "修复登录") || strings.Contains(string(data), "补充登录边界") {
			t.Fatal("协议原文入账")
		}
	}
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "provider_codex_sessions", 1)
	count(t, db, "provider_usage_requests", 3)
	count(t, db, "assignments", 0)
	count(t, db, "tool_calls", 0)
	count(t, db, "outbox", 0)
}

func TestCodexStoppedFrozenAndRestoredRemainBlocked(t *testing.T) {
	for _, reason := range []string{"stopped", "frozen"} {
		t.Run(reason, func(t *testing.T) {
			loc, live, ref, r, c, w := protocolSetup(t)
			steer := protocolRequest(t, live, ref, "request-steer", "只验登录模块")
			_, err := c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1")
			must(t, err)
			message := protocolTake(t, w, "turn/steer")
			snapshot, dst := fresh(t, "协议快照"), fresh(t, "协议恢复")
			must(t, live.Backup(t.Context(), snapshot))
			o, err := live.Outcome(t.Context(), ref.TriggerID)
			must(t, err)
			if reason == "stopped" {
				must(t, live.Revoke(t.Context(), o.TicketID))
			} else {
				fact := usageSynthetic(r, "outside-route", "usage")
				fact.Scope, fact.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				if u := usagePost(t, live, r, fact); !u.Frozen {
					t.Fatal(u)
				}
			}
			// 迟到原回执只补协议历史，不改变 Ticket、Mandate 或原用量冻结。
			protocolFeed(t, c, w, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
			if _, err := c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1"); !errors.Is(err, provider.ErrCodexDenied) || len(w.output) != 0 {
				t.Fatal("重复入口绕过当前阻断", err)
			}
			w = &protocolWire{}
			c = protocolClient(t, live, r, w)
			if err := c.Initialize(t.Context()); !errors.Is(err, provider.ErrCodexDenied) || len(w.output) != 0 {
				t.Fatal("历史可恢复变成执行许可", err)
			}
			db := inspect(t, loc)
			if reason == "stopped" {
				count(t, db, "tickets WHERE phase='stopped'", 1)
				count(t, db, "mandates WHERE status='revoked'", 1)
			} else {
				count(t, db, "provider_usage_freezes", 1)
			}
			count(t, db, "assignments", 0)
			count(t, db, "outbox", 0)
			must(t, store.Restore(t.Context(), snapshot, dst))
			for range 2 {
				s := start(t, dst)
				state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(r))
				must(t, err)
				if len(state.Inputs) != 2 || state.Inputs[1].Delivery != "unknown" {
					t.Fatal("快照丢失原未知输入")
				}
				w = &protocolWire{}
				c = protocolClient(t, s, r, w)
				if err := c.Initialize(t.Context()); !errors.Is(err, store.ErrRestoring) || len(w.output) != 0 {
					t.Fatal("历史协议状态提升旧库", err)
				}
				for _, action := range []string{"recheck", "event"} {
					if _, err := s.SaveCodex(t.Context(), r, state, action); !errors.Is(err, store.ErrRestoring) {
						t.Fatal("重复或迟到事实绕过 write", err)
					}
				}
				must(t, s.Close())
			}
		})
	}
}

func TestCodexStreamAndOldReaderDoNotHoldStopTransaction(t *testing.T) {
	loc, s, ref, r, c, w := protocolSetup(t)
	steer := protocolRequest(t, s, ref, "request-steer", "只验登录模块")
	db := inspect(t, loc)
	old, err := db.BeginTx(t.Context(), nil)
	must(t, err)
	defer old.Rollback()
	var before string
	must(t, old.QueryRow("SELECT checkpoint FROM provider_codex_sessions").Scan(&before))
	entered, release := make(chan struct{}), make(chan struct{})
	w.onSend = func(data []byte) {
		if strings.Contains(string(data), "turn/steer") {
			close(entered)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() { _, err := c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1"); done <- err }()
	<-entered
	o, err := s.Outcome(t.Context(), ref.TriggerID)
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	err = s.Revoke(ctx, o.TicketID)
	cancel()
	close(release)
	must(t, <-done)
	must(t, err)
	var unchanged string
	must(t, old.QueryRow("SELECT checkpoint FROM provider_codex_sessions").Scan(&unchanged))
	if before != unchanged {
		t.Fatal("旧读快照被改写")
	}
	current, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(r))
	must(t, err)
	if len(current.Inputs) != 2 || current.Inputs[1].Delivery != "unknown" {
		t.Fatal("外部流未保留未知输入")
	}
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "mandates WHERE status='revoked'", 1)
	count(t, db, "tool_calls", 0)
}

func TestCodexConcurrentOriginalInputIsSentOnce(t *testing.T) {
	loc, s, ref, r, c, w := protocolSetup(t)
	steer := protocolRequest(t, s, ref, "request-steer", "只验登录模块")
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			<-start
			receipt, err := c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1")
			if err != nil && !errors.Is(err, provider.ErrCodexUnknown) || receipt.Target != steer.Target {
				t.Error("同一原输入并发提交丢失关联", err)
			}
		})
	}
	close(start)
	wg.Wait()
	if len(w.output) != 1 {
		t.Fatal("原输入被多次写入出口", len(w.output))
	}
	protocolTake(t, w, "turn/steer")
	state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(r))
	must(t, err)
	if len(state.Inputs) != 2 || state.Inputs[1].Target != steer.Target || state.Inputs[1].Attempt != 1 || state.Inputs[1].Delivery != "unknown" {
		t.Fatal("并发重复生成发送尝试")
	}
	count(t, inspect(t, loc), "provider_usage_requests", 2)
}

func TestCodexProtocolProcessRecovery(t *testing.T) {
	if dir := os.Getenv("SOVRA_T027_CRASH_DB"); dir != "" {
		s := start(t, store.Location{Dir: dir})
		r, err := s.Usage(t.Context(), "request-start")
		must(t, err)
		steer, err := s.Usage(t.Context(), "request-steer")
		must(t, err)
		w := &protocolWire{}
		c := protocolClient(t, s, r.Request, w)
		protocolInitialize(t, c, w)
		protocolOpen(t, c, w, "thread-a", "["+protocolRunning+"]")
		w.onSend = func(data []byte) {
			if !strings.Contains(string(data), "turn/steer") {
				return
			}
			if os.Getenv("SOVRA_T027_CRASH_POINT") == "before" {
				os.Exit(71)
			}
			must(t, os.WriteFile(filepath.Join(dir, "synthetic-received"), []byte("received"), 0600))
			os.Exit(72)
		}
		_, err = c.DeliverInput(t.Context(), steer.Request, "只验登录模块", "turn-1")
		must(t, err)
		t.Fatal("故障注入未退出")
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			loc, s, ref, r, _, _ := protocolSetup(t)
			steer := protocolRequest(t, s, ref, "request-steer", "只验登录模块")
			must(t, s.Close())
			cmd := exec.Command(os.Args[0], "-test.run=^TestCodexProtocolProcessRecovery$")
			for _, key := range []string{"SystemRoot", "WINDIR", "PATH", "TEMP", "TMP"} {
				if value := os.Getenv(key); value != "" {
					cmd.Env = append(cmd.Env, key+"="+value)
				}
			}
			cmd.Env = append(cmd.Env, "SOVRA_T027_CRASH_DB="+loc.Dir, "SOVRA_T027_CRASH_POINT="+point)
			out, err := cmd.CombinedOutput()
			want := 71
			if point == "after" {
				want = 72
			}
			if err == nil || cmd.ProcessState.ExitCode() != want {
				t.Fatalf("%v: %s", err, out)
			}
			s = start(t, loc)
			state, err := s.LoadCodex(t.Context(), provider.CodexKeyFor(r))
			must(t, err)
			if state.ThreadID != "thread-a" || len(state.Inputs) != 2 || state.Inputs[1].Target != steer.Target || state.Inputs[1].Delivery != "unknown" {
				t.Fatal("进程中断丢失未知窗口")
			}
			_, markerErr := os.Stat(filepath.Join(loc.Dir, "synthetic-received"))
			if (markerErr == nil) != (point == "after") {
				t.Fatal("合成接收端标记不符", markerErr)
			}
			w := &protocolWire{}
			c := protocolClient(t, s, r, w)
			protocolInitialize(t, c, w)
			protocolOpen(t, c, w, "thread-a", "["+protocolEnded+"]")
			if _, err := c.DeliverInput(t.Context(), steer, "只验登录模块", ""); !errors.Is(err, provider.ErrCodexUnknown) || len(w.output) != 0 {
				t.Fatal("崩溃后重发原输入", err)
			}
			count(t, inspect(t, loc), "provider_usage_requests", 2)
			count(t, inspect(t, loc), "provider_codex_sessions", 1)
		})
	}
}
