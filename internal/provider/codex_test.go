package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/provider"
)

// 双向消息与持久化替身只在测试中显式注入，不启动客户端或模型。
type codexFrame struct {
	data []byte
	err  error
}

type codexStream struct {
	mu     sync.Mutex
	in     chan codexFrame
	out    chan []byte
	fail   error
	onSend func([]byte)
}

func newCodexStream() *codexStream {
	return &codexStream{in: make(chan codexFrame, 32), out: make(chan []byte, 256)}
}

func (s *codexStream) Send(ctx context.Context, data []byte) error {
	s.mu.Lock()
	failure, hook := s.fail, s.onSend
	s.mu.Unlock()
	if hook != nil {
		hook(data)
	}
	if failure != nil {
		return failure
	}
	select {
	case s.out <- append([]byte(nil), data...):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *codexStream) Receive(ctx context.Context) ([]byte, error) {
	select {
	case frame := <-s.in:
		return frame.data, frame.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type codexMemory struct {
	mu    sync.Mutex
	state provider.CodexCheckpoint
	fail  error
}

func copyCodexState(s provider.CodexCheckpoint) provider.CodexCheckpoint {
	b, _ := json.Marshal(s)
	var copy provider.CodexCheckpoint
	_ = json.Unmarshal(b, &copy)
	return copy
}

func (m *codexMemory) LoadCodex(_ context.Context, key provider.CodexKey) (provider.CodexCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Key.WorkID == "" {
		return provider.CodexCheckpoint{Key: key}, nil
	}
	return copyCodexState(m.state), nil
}

func (m *codexMemory) SaveCodex(ctx context.Context, _ provider.UsageRequest, next provider.CodexCheckpoint, _ string) (provider.CodexCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return provider.CodexCheckpoint{}, err
	}
	if m.fail != nil {
		return provider.CodexCheckpoint{}, m.fail
	}
	if next.Revision != m.state.Revision {
		return provider.CodexCheckpoint{}, provider.ErrCodexStale
	}
	if err := next.Validate(); err != nil {
		return provider.CodexCheckpoint{}, err
	}
	next.Revision++
	m.state = copyCodexState(next)
	return copyCodexState(m.state), nil
}

func codexRequest(t *testing.T, id, text string) provider.UsageRequest {
	t.Helper()
	r := usageRequest(t)
	r.Target.RequestID, r.Target.OperationID, r.Target.Fingerprint = id, "model-"+id, provider.CodexInputFingerprint(text)
	return r
}

func makeCodex(t *testing.T, r provider.UsageRequest, stream *codexStream, memory *codexMemory) *provider.Codex {
	t.Helper()
	c, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: r, ClientVersion: provider.CodexProtocolVersion, Stream: stream, Journal: memory})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func codexTake(t *testing.T, s *codexStream, method string) map[string]json.RawMessage {
	t.Helper()
	select {
	case data := <-s.out:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		var actual string
		_ = json.Unmarshal(fields["method"], &actual)
		if actual != method {
			t.Fatalf("协议方法不符：%s != %s", actual, method)
		}
		if strings.Contains(string(data), "experimentalApi\":true") || strings.Contains(string(data), "dynamicTools") || strings.Contains(string(data), "codex exec") {
			t.Fatal("依赖实验能力或重跑整单")
		}
		return fields
	case <-time.After(2 * time.Second):
		t.Fatal("没有收到预期双向消息")
		return nil
	}
}

func codexFeed(t *testing.T, c *provider.Codex, s *codexStream, data string) provider.CodexEvent {
	t.Helper()
	s.in <- codexFrame{data: []byte(data)}
	event, err := c.Receive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func codexInit(t *testing.T, c *provider.Codex, s *codexStream) {
	t.Helper()
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "initialize")
	// userAgent 是应用/平台信息，不能冒充当前安装的 CLI 版本或泄露 codexHome。
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"userAgent":"sovra-test/9.9.9","codexHome":"C:/private/home","platformFamily":"windows","platformOs":"windows"}}`, message["id"]))
	initialized := codexTake(t, s, "initialized")
	if initialized["id"] != nil {
		t.Fatal("initialized 必须是通知")
	}
}

func codexOpen(t *testing.T, c *provider.Codex, s *codexStream, threadID, turns string) {
	t.Helper()
	if err := c.OpenThread(t.Context(), threadID); err != nil {
		t.Fatal(err)
	}
	method := "thread/start"
	if threadID != "" {
		method = "thread/resume"
	}
	message := codexTake(t, s, method)
	if method == "thread/resume" && !strings.Contains(string(message["params"]), `"threadId":"`+threadID+`"`) {
		t.Fatal("没有指定原线程")
	}
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s},"cwd":"C:/private/work","modelProvider":"private-provider"}}`, message["id"], turns))
}

const codexRunningTurn = `{"id":"turn-1","status":"inProgress","items":[],"error":null}`
const codexEndedTurn = `{"id":"turn-1","status":"completed","items":[],"error":null}`

func codexActive(t *testing.T) (*provider.Codex, *codexStream, *codexMemory, provider.UsageRequest) {
	t.Helper()
	r := codexRequest(t, "request-start", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	codexOpen(t, c, s, "", "[]")
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "turn/start")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turn":%s}}`, message["id"], codexRunningTurn))
	return c, s, m, r
}

func codexSteer(t *testing.T, c *provider.Codex, s *codexStream) (provider.UsageRequest, map[string]json.RawMessage) {
	t.Helper()
	r := codexRequest(t, "request-steer", "只验登录模块")
	got, err := c.DeliverInput(t.Context(), r, "只验登录模块", "turn-1")
	if err != nil || got.Delivery != "unknown" || got.Target != r.Target {
		t.Fatal("写入流不证明接收", got, err)
	}
	message := codexTake(t, s, "turn/steer")
	var params map[string]json.RawMessage
	_ = json.Unmarshal(message["params"], &params)
	if string(params["threadId"]) != `"thread-a"` || string(params["expectedTurnId"]) != `"turn-1"` || string(params["clientUserMessageId"]) != `"request-steer"` {
		t.Fatal("改令没有原线程、原轮次与原输入关联")
	}
	return r, message
}

func TestCodexInitializationOrderAndExplicitThread(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	if err := c.OpenThread(t.Context(), "thread-a"); err == nil || len(s.out) != 0 {
		t.Fatal("初始化前发出会话请求")
	}
	codexInit(t, c, s)
	codexOpen(t, c, s, "thread-a", "[]")
	if got := c.Snapshot(); got.ThreadID != "thread-a" || got.OpenState != "opened" || got.Key.WorkID != r.Target.WorkID {
		t.Fatal(got)
	}
	if err := c.OpenThread(t.Context(), "thread-b"); err == nil || len(s.out) != 0 {
		t.Fatal("原工作换到错线程")
	}
}

func TestCodexRejectsIncompatibleVersionBeforeIO(t *testing.T) {
	for _, version := range []string{"", "0.176.0", "0.178.0", "0.177.1-experimental", "latest"} {
		s, m := newCodexStream(), &codexMemory{}
		_, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: codexRequest(t, "request-1", "修复登录"), ClientVersion: version, Stream: s, Journal: m})
		if !errors.Is(err, provider.ErrCodexIncompatible) || len(s.out) != 0 {
			t.Fatal("未知版本被猜测兼容", version, err)
		}
	}
}

func TestCodexResumeFailureCannotStartReplacement(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	if err := c.OpenThread(t.Context(), "thread-a"); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/resume")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"error":{"code":-32000,"message":"private failure"}}`, message["id"]))
	if err := c.OpenThread(t.Context(), ""); err == nil || len(s.out) != 0 || c.Snapshot().ThreadID != "thread-a" {
		t.Fatal("恢复失败后另建线程重放")
	}
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err == nil || len(s.out) != 0 {
		t.Fatal("失败恢复被当成可用")
	}
}

func TestCodexSteerRequiresOriginalActiveTurn(t *testing.T) {
	c, s, _, _ := codexActive(t)
	r := codexRequest(t, "request-steer", "只验登录模块")
	for _, expected := range []string{"", "turn-other"} {
		if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", expected); !errors.Is(err, provider.ErrCodexTurn) || len(s.out) != 0 {
			t.Fatal("改令没有匹配当前轮次", err)
		}
	}
	codexSteer(t, c, s)
}

func TestCodexCompletedBeforeSteerAckDoesNotResend(t *testing.T) {
	c, s, _, _ := codexActive(t)
	r, message := codexSteer(t, c, s)
	codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+codexEndedTurn+`}}`)
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", ""); !errors.Is(err, provider.ErrCodexUnknown) || len(s.out) != 0 {
		t.Fatal("轮次结束后又向新轮重发未知输入", err)
	}
	e := codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
	if e.Receipt == nil || e.Receipt.Delivery != "accepted" || c.Snapshot().ActiveTurnID != "" {
		t.Fatal("迟到回执复活旧轮或丢失接收事实", e)
	}
	if got, err := c.DeliverInput(t.Context(), r, "只验登录模块", ""); err != nil || got.Delivery != "accepted" || len(s.out) != 0 {
		t.Fatal("已接收的改令在下一轮重放", got, err)
	}
}

func TestCodexSteerAckBeforeCompletedDoesNotClaimProcessed(t *testing.T) {
	c, s, _, _ := codexActive(t)
	_, message := codexSteer(t, c, s)
	e := codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
	if e.Receipt == nil || e.Receipt.Delivery != "accepted" || e.Kind != "input_receipt" || c.Snapshot().ActiveTurnID != "turn-1" {
		t.Fatal(e)
	}
	ended := codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+codexEndedTurn+`}}`)
	if ended.Kind != "turn_completed" || ended.TurnStatus != "completed" || len(s.out) != 0 {
		t.Fatal("终态触发新的调用", ended)
	}
	data, _ := json.Marshal(c.Snapshot())
	for _, invented := range []string{"processed", "verified", "settled", "business", "cancelled_tool"} {
		if strings.Contains(string(data), invented) {
			t.Fatal("协议事实冒充业务或费用结论")
		}
	}
}

func codexHistory(id, turn, text string) string {
	content, _ := json.Marshal(text)
	return fmt.Sprintf(`[{"id":"%s","status":"completed","items":[{"type":"userMessage","id":"item-user","clientId":"%s","content":[{"type":"text","text":%s,"text_elements":[]}]}],"error":null}]`, turn, id, content)
}

func TestCodexUnknownDeliveryAcrossRestartRequiresHistory(t *testing.T) {
	c, s, m, base := codexActive(t)
	r, _ := codexSteer(t, c, s)
	s.in <- codexFrame{err: errors.New("private stream disappeared")}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexUnknown) {
		t.Fatal(err)
	}
	s = newCodexStream()
	c = makeCodex(t, base, s, m)
	codexInit(t, c, s)
	codexOpen(t, c, s, "thread-a", "["+codexEndedTurn+"]")
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", ""); !errors.Is(err, provider.ErrCodexUnknown) || len(s.out) != 0 {
		t.Fatal("重启释放了未知输入", err)
	}
	if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/read")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s}}}`, message["id"], codexHistory(r.Target.RequestID, "turn-1", "只验登录模块")))
	got, err := c.DeliverInput(t.Context(), r, "只验登录模块", "")
	if err != nil || got.Delivery != "accepted" || len(s.out) != 0 {
		t.Fatal("核对已接收输入后仍重发", got, err)
	}
}

func TestCodexHistoryMissingOrWrongClientIDKeepsUnknown(t *testing.T) {
	for _, turns := range []string{"[]", codexHistory("another-input", "turn-1", "只验登录模块")} {
		c, s, _, _ := codexActive(t)
		r, _ := codexSteer(t, c, s)
		if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil {
			t.Fatal(err)
		}
		message := codexTake(t, s, "thread/read")
		codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s}}}`, message["id"], turns))
		if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", ""); !errors.Is(err, provider.ErrCodexUnknown) || len(s.out) != 0 {
			t.Fatal("缺少原 clientId 的历史被当作未送达", err)
		}
	}
}

func TestCodexHistoryWrongTurnOrBodyIsRejected(t *testing.T) {
	for _, turns := range []string{codexHistory("request-steer", "turn-other", "只验登录模块"), codexHistory("request-steer", "turn-1", "重跑全部工作")} {
		c, s, _, _ := codexActive(t)
		r, _ := codexSteer(t, c, s)
		if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil {
			t.Fatal(err)
		}
		message := codexTake(t, s, "thread/read")
		s.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s}}}`, message["id"], turns))}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexMismatch) || c.Snapshot().Blocked == "" {
			t.Fatal("错轮次或异义历史核实了原输入", err)
		}
	}
}

func TestCodexExplicitRejectionCanMoveOriginalInputOnce(t *testing.T) {
	c, s, _, _ := codexActive(t)
	r, message := codexSteer(t, c, s)
	codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+codexEndedTurn+`}}`)
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"error":{"code":-32600,"message":"active turn mismatch"}}`, message["id"]))
	if len(s.out) != 0 {
		t.Fatal("拒绝回执自动重发")
	}
	got, err := c.DeliverInput(t.Context(), r, "只验登录模块", "")
	if err != nil || got.Attempt != 2 || got.Target != r.Target || got.Delivery != "unknown" {
		t.Fatal("显式再提交改变原业务身份", got, err)
	}
	message = codexTake(t, s, "turn/start")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turn":{"id":"turn-2","status":"inProgress","items":[]}}}`, message["id"]))
	// 旧轮迟到结束不关闭当前新轮；同一输入仍只被接收一次。
	codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+codexEndedTurn+`}}`)
	if c.Snapshot().ActiveTurnID != "turn-2" {
		t.Fatal("旧轮结束关闭了新轮")
	}
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", "turn-2"); err != nil || len(s.out) != 0 {
		t.Fatal("已接收输入又在新轮发一次", err)
	}
}

func TestCodexRejectsWrongObjectsAndExperimentalRequests(t *testing.T) {
	for _, frame := range []string{
		`{"method":"turn/completed","params":{"threadId":"thread-b","turn":` + codexEndedTurn + `}}`,
		`{"method":"turn/completed","params":{"threadId":"thread-a","turn":{"id":"turn-other","status":"completed","items":[]}}}`,
		`{"id":"unexpected-response","result":{"turnId":"turn-1"}}`,
		`{"id":7,"method":"item/tool/call","params":{"threadId":"thread-a","turnId":"turn-1","callId":"call-x"}}`,
		`{"id":8,"method":"account/chatgptAuthTokens/refresh","params":{}}`,
	} {
		c, s, _, _ := codexActive(t)
		s.in <- codexFrame{data: []byte(frame)}
		if _, err := c.Receive(t.Context()); err == nil || c.Snapshot().Blocked == "" || len(s.out) != 0 {
			t.Fatal("错对象、动态工具或凭据请求未拒绝", err)
		}
	}
}

func TestCodexApprovalIDsDoNotAuthorizeTools(t *testing.T) {
	c, s, _, _ := codexActive(t)
	for _, rawID := range []string{"7", `"7"`} {
		e := codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"method":"item/commandExecution/requestApproval","params":{"threadId":"thread-a","turnId":"turn-1","itemId":"tool-1","startedAtMs":1,"command":"private command","cwd":"C:/private/work"}}`, rawID))
		if e.Approval == nil || e.Approval.RPCID != rawID || e.Approval.State != "pending" || len(s.out) != 0 {
			t.Fatal("审批没有保留原 ID 或被自动批准", e)
		}
		for _, decision := range []string{"accept", "acceptForSession", "acceptWithExecpolicyAmendment"} {
			if err := c.ReplyApproval(t.Context(), rawID, decision); !errors.Is(err, provider.ErrCodexApproval) || len(s.out) != 0 {
				t.Fatal("协议审批扩展工具权限", err)
			}
		}
		if err := c.ReplyApproval(t.Context(), rawID, "decline"); err != nil {
			t.Fatal(err)
		}
		response := codexTake(t, s, "")
		if string(response["id"]) != rawID || string(response["result"]) != `{"decision":"decline"}` || c.Snapshot().ActiveTurnID != "turn-1" {
			t.Fatal("审批响应错关联或被当作工具退出")
		}
	}
	if len(c.Snapshot().Approvals) != 2 {
		t.Fatal("数字与字符串 ID 被合并")
	}
}

func TestCodexApprovalReplayConflictStopsNewInputs(t *testing.T) {
	c, s, _, _ := codexActive(t)
	const frame = `{"id":9,"method":"item/fileChange/requestApproval","params":{"threadId":"thread-a","turnId":"turn-1","itemId":"file-1","startedAtMs":1,"reason":"private reason","grantRoot":"C:/private"}}`
	codexFeed(t, c, s, frame)
	codexFeed(t, c, s, frame)
	if len(c.Snapshot().Approvals) != 1 || len(s.out) != 0 {
		t.Fatal("重复审批增记或被批准")
	}
	s.in <- codexFrame{data: []byte(strings.Replace(frame, "private reason", "changed reason", 1))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexMismatch) || c.Snapshot().Blocked == "" {
		t.Fatal("同审批号异义没有阻断", err)
	}
}

func TestCodexInterruptIsOnlyTurnRequest(t *testing.T) {
	c, s, _, _ := codexActive(t)
	if err := c.Interrupt(t.Context(), "turn-other"); !errors.Is(err, provider.ErrCodexTurn) || len(s.out) != 0 {
		t.Fatal(err)
	}
	if err := c.Interrupt(t.Context(), "turn-1"); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "turn/interrupt")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{}}`, message["id"]))
	if c.Snapshot().ActiveTurnID != "turn-1" {
		t.Fatal("中断回执被当作轮次或工具终态")
	}
	codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":{"id":"turn-1","status":"interrupted","items":[]}}}`)
	if c.Snapshot().ActiveTurnID != "" || len(s.out) != 0 {
		t.Fatal("轮次中断触发工具取消或整单重跑")
	}
}

func TestCodexTokensAreSnapshotsAndNotUsage(t *testing.T) {
	c, s, _, _ := codexActive(t)
	const frame = `{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-a","turnId":"turn-1","tokenUsage":{"total":{"totalTokens":100,"inputTokens":70,"cachedInputTokens":20,"outputTokens":30,"reasoningOutputTokens":10},"last":{"totalTokens":40,"inputTokens":30,"cachedInputTokens":0,"outputTokens":10,"reasoningOutputTokens":5},"modelContextWindow":null}}}`
	for range 3 {
		e := codexFeed(t, c, s, frame)
		if e.Tokens == nil || e.Tokens.Total.TotalTokens != 100 || e.Tokens.Last.TotalTokens != 40 || len(s.out) != 0 {
			t.Fatal("累计用量重复相加或被当成结算", e)
		}
	}
	if len(c.Snapshot().Tokens) != 1 || c.Snapshot().Tokens[0].Total.TotalTokens != 100 {
		t.Fatal("重复统计增记")
	}
}

func TestCodexMalformedFramesAndPrivateResponses(t *testing.T) {
	for _, frame := range []string{
		`{"method":"turn/completed","method":"turn/started","params":{}}`,
		`{"method":"turn/completed","params":{"threadId":"thread-a","thread\u0049d":"thread-b"}}`,
		`{"method":"turn/completed","params":{"threadId":"thread-a","ThreadId":"thread-b"}}`,
		`{"id":1.5,"result":{}}`, `{"id":null,"result":{}}`, `{"id":1,"result":{},"error":{"code":1}}`,
		`{"id":1,"result":{}} {}`, strings.Repeat(" ", provider.MaxCodexFrameBytes+1),
	} {
		c, s, _, _ := codexActive(t)
		s.in <- codexFrame{data: []byte(frame)}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexProtocol) {
			t.Fatal("模糊协议消息未拒绝", err)
		}
	}
	c, s, _, _ := codexActive(t)
	codexFeed(t, c, s, `{"id":77,"method":"item/permissions/requestApproval","params":{"threadId":"thread-a","turnId":"turn-1","itemId":"permission-1","startedAtMs":1,"cwd":"C:/private","reason":"sk-synthetic-secret","permissions":{"network":{"enabled":true}}}}`)
	data, _ := json.Marshal(c.Snapshot())
	for _, private := range []string{"private", "sk-synthetic-secret", "修复登录", "codexHome", "command", "permissions\":{"} {
		if strings.Contains(string(data), private) {
			t.Fatal("检查点泄露正文、命令或私人配置")
		}
	}
	if err := c.ReplyApproval(t.Context(), "77", "decline"); err != nil {
		t.Fatal(err)
	}
	response := codexTake(t, s, "")
	if string(response["result"]) != `{"permissions":{},"scope":"turn"}` {
		t.Fatal("拒绝权限却授予了新的范围")
	}
}

func TestCodexJournalFailurePreventsIO(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{fail: errors.New("injected journal failure")}
	c := makeCodex(t, r, s, m)
	if err := c.Initialize(t.Context()); err == nil || len(s.out) != 0 {
		t.Fatal("持久化失败仍向流发送")
	}
	c, s, m, _ = codexActive(t)
	m.fail = errors.New("injected journal failure")
	if _, err := c.DeliverInput(t.Context(), codexRequest(t, "request-steer", "只验登录模块"), "只验登录模块", "turn-1"); err == nil || len(s.out) != 0 {
		t.Fatal("输入未保存就发送")
	}
}

func TestCodexInputIdentityFingerprintAndDuplicate(t *testing.T) {
	c, s, _, _ := codexActive(t)
	r := codexRequest(t, "request-steer", "只验登录模块")
	for _, change := range []func(*provider.UsageRequest){
		func(v *provider.UsageRequest) { v.Target.WorkID = "another-work" },
		func(v *provider.UsageRequest) { v.Target.Role = "worker" },
		func(v *provider.UsageRequest) { v.Target.RunnerID = "cloud-1" },
		func(v *provider.UsageRequest) { v.Target.ProfileRevision++ },
	} {
		wrong := r
		change(&wrong)
		if _, err := c.DeliverInput(t.Context(), wrong, "只验登录模块", "turn-1"); err == nil || len(s.out) != 0 {
			t.Fatal("错原请求被送入会话")
		}
	}
	if _, err := c.DeliverInput(t.Context(), r, "重跑全部工作", "turn-1"); err == nil || len(s.out) != 0 {
		t.Fatal("正文与原指纹不符仍发送")
	}
	_, message := codexSteer(t, c, s)
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
	before := c.Snapshot()
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块", "turn-1"); err != nil || len(s.out) != 0 {
		t.Fatal("重复原输入被发送两次")
	}
	view := c.Snapshot()
	view.Inputs[0].Target.OperationID = "mutated-view"
	if !reflect.DeepEqual(before.Inputs, c.Snapshot().Inputs) {
		t.Fatal("返回视图改写原身份")
	}
}

func TestCodexDuplexReaderCanProgressDuringBlockedWriter(t *testing.T) {
	c, s, _, _ := codexActive(t)
	entered, release := make(chan struct{}), make(chan struct{})
	s.onSend = func(data []byte) {
		if strings.Contains(string(data), "turn/steer") {
			close(entered)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.DeliverInput(t.Context(), codexRequest(t, "request-steer", "只验登录模块"), "只验登录模块", "turn-1")
		done <- err
	}()
	<-entered
	s.in <- codexFrame{data: []byte(`{"method":"turn/completed","params":{"threadId":"thread-a","turn":` + codexEndedTurn + `}}`)}
	read := make(chan error, 1)
	go func() { _, err := c.Receive(t.Context()); read <- err }()
	select {
	case err := <-read:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("写者背压阻止读者核对轮次结束")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "turn/steer")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"turnId":"turn-1"}}`, message["id"]))
	if c.Snapshot().ActiveTurnID != "" || len(s.out) != 0 {
		t.Fatal("背压与结束交错导致重跑")
	}
}

func TestCodexMissingTokenFieldsCannotBecomeZero(t *testing.T) {
	for _, usage := range []string{`{}`, `{"total":{},"last":{}}`, `{"total":null,"last":null}`,
		`{"total":{"totalTokens":0,"inputTokens":0,"cachedInputTokens":0,"outputTokens":0},"last":{}}`} {
		c, s, _, _ := codexActive(t)
		s.in <- codexFrame{data: []byte(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-a","turnId":"turn-1","tokenUsage":` + usage + `}}`)}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexProtocol) || len(c.Snapshot().Tokens) != 0 {
			t.Fatal("缺失 token 字段被保存为零", err)
		}
	}
}

func TestCodexCanonicalApprovalIDRetainsOneRequest(t *testing.T) {
	c, s, _, _ := codexActive(t)
	for _, id := range []string{`"a\u0062"`, `"ab"`} {
		e := codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"method":"item/fileChange/requestApproval","params":{"threadId":"thread-a","turnId":"turn-1","itemId":"item-1","startedAtMs":1}}`, id))
		if e.Approval == nil || e.Approval.RPCID != `"ab"` {
			t.Fatal("等价字符串 ID 未规范化", e)
		}
	}
	if len(c.Snapshot().Approvals) != 1 || len(s.out) != 0 {
		t.Fatal("同一审批被拆成两个请求")
	}
	if err := c.ReplyApproval(t.Context(), `"ab"`, "cancel"); err != nil {
		t.Fatal(err)
	}
	codexTake(t, s, "")
}

func TestCodexTwoHistoryMessagesCannotConfirmOneInput(t *testing.T) {
	c, s, _, _ := codexActive(t)
	r, _ := codexSteer(t, c, s)
	if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/read")
	turns := codexHistory(r.Target.RequestID, "turn-1", "只验登录模块")
	turns = strings.Replace(turns, `}],"error":null`, `},{"type":"userMessage","id":"second-item","clientId":"request-steer","content":[{"type":"text","text":"只验登录模块"}]}],"error":null`, 1)
	s.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":%s}}}`, message["id"], turns))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexMismatch) || c.Snapshot().Blocked == "" {
		t.Fatal("两条不同消息用一个 clientId 核实了输入", err)
	}
}

func TestCodexTurnStartedCannotConfirmOrRenameOriginalInput(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	codexOpen(t, c, s, "", "[]")
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "turn/start")
	codexFeed(t, c, s, `{"method":"turn/started","params":{"threadId":"thread-a","turn":`+codexRunningTurn+`}}`)
	if c.Snapshot().Inputs[0].Delivery != "unknown" {
		t.Fatal("started 冒充输入接收")
	}
	codexFeed(t, c, s, `{"method":"turn/completed","params":{"threadId":"thread-a","turn":`+codexEndedTurn+`}}`)
	s.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":{"turn":{"id":"turn-other","status":"inProgress","items":[]}}}`, message["id"]))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexMismatch) || c.Snapshot().ActiveTurnID != "" {
		t.Fatal("迟到响应把原输入改关联到另一个轮次", err)
	}
}

func TestCodexUnloadedResumeCannotAcceptInput(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	if err := c.OpenThread(t.Context(), "thread-a"); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/resume")
	s.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"notLoaded"},"turns":[]}}}`, message["id"]))}
	_, _ = c.Receive(t.Context())
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err == nil || len(s.out) != 0 {
		t.Fatal("未加载的原线程被当成恢复成功")
	}
}

func TestCodexServerErrorAndFailedWriteKeepUnknown(t *testing.T) {
	for _, point := range []string{"server_error", "write_error"} {
		c, s, m, base := codexActive(t)
		r := codexRequest(t, "request-steer", "只验登录模块")
		if point == "write_error" {
			s.fail = errors.New("private write error")
		}
		_, err := c.DeliverInput(t.Context(), r, "只验登录模块", "turn-1")
		if point == "write_error" {
			if !errors.Is(err, provider.ErrCodexUnknown) || strings.Contains(err.Error(), "private") {
				t.Fatal(err)
			}
		} else {
			if err != nil {
				t.Fatal(err)
			}
			message := codexTake(t, s, "turn/steer")
			codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"error":{"code":-32000,"message":"private server error"}}`, message["id"]))
		}
		s = newCodexStream()
		c = makeCodex(t, base, s, m)
		codexInit(t, c, s)
		codexOpen(t, c, s, "thread-a", "["+codexEndedTurn+"]")
		if got, err := c.DeliverInput(t.Context(), r, "只验登录模块", ""); !errors.Is(err, provider.ErrCodexUnknown) || got.Delivery != "unknown" || len(s.out) != 0 {
			t.Fatal("不明确的服务端错误或写失败释放了输入", got, err)
		}
	}
}

func TestCodexResumeNeedsFreshActiveTurnEvidence(t *testing.T) {
	_, _, m, r := codexActive(t)
	s := newCodexStream()
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	// 恢复成功却没有旧轮终态或当前活动轮，不能兑现历史 ActiveTurnID。
	codexOpen(t, c, s, "thread-a", "[]")
	steer := codexRequest(t, "request-steer", "只验登录模块")
	if _, err := c.DeliverInput(t.Context(), steer, "只验登录模块", "turn-1"); err == nil || len(s.out) != 0 {
		t.Fatal("恢复后沿用旧快照的活动轮次")
	}
	if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/read")
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":[%s]}}}`, message["id"], codexEndedTurn))
	if _, err := c.DeliverInput(t.Context(), steer, "只验登录模块", ""); err != nil {
		t.Fatal(err)
	}
	codexTake(t, s, "turn/start")
}

func TestCodexFailedReceiptCommitStopsFurtherInputs(t *testing.T) {
	c, s, m, _ := codexActive(t)
	m.fail = errors.New("injected commit failure")
	s.in <- codexFrame{data: []byte(`{"method":"turn/completed","params":{"threadId":"thread-a","turn":` + codexEndedTurn + `}}`)}
	if _, err := c.Receive(t.Context()); err == nil {
		t.Fatal("注入失败未生效")
	}
	m.fail = nil
	if _, err := c.DeliverInput(t.Context(), codexRequest(t, "request-steer", "只验登录模块"), "只验登录模块", "turn-1"); err == nil || len(s.out) != 0 {
		t.Fatal("接收事实未保存便沿用旧活动轮发送")
	}
}

func TestCodexApprovalReplayDuringExplicitResume(t *testing.T) {
	_, _, m, r := codexActive(t)
	s := newCodexStream()
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	if err := c.OpenThread(t.Context(), "thread-a"); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/resume")
	e := codexFeed(t, c, s, `{"id":91,"method":"item/fileChange/requestApproval","params":{"threadId":"thread-a","turnId":"turn-1","itemId":"file-1","startedAtMs":1}}`)
	if e.Approval == nil || e.Approval.State != "pending" || len(s.out) != 0 {
		t.Fatal("恢复交错丢失原审批或自动批准")
	}
	if err := c.ReplyApproval(t.Context(), "91", "decline"); err == nil || len(s.out) != 0 {
		t.Fatal("未完成恢复便答审批")
	}
	codexFeed(t, c, s, fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"active"},"turns":[%s]}}}`, message["id"], codexRunningTurn))
	if err := c.ReplyApproval(t.Context(), "91", "decline"); err != nil {
		t.Fatal(err)
	}
	codexTake(t, s, "")
}

func TestCodexThreadResponseCannotBypassInitialization(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	if err := c.OpenThread(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	message := codexTake(t, s, "thread/start")
	s = newCodexStream()
	c = makeCodex(t, r, s, m)
	s.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":[]}}}`, message["id"]))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrCodexProtocol) {
		t.Fatal("旧响应绕过当前初始化", err)
	}
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err == nil || len(s.out) != 0 {
		t.Fatal("没有握手便向线程发送")
	}
}

func TestCodexThreadStartedAfterResponseDoesNotReopen(t *testing.T) {
	r := codexRequest(t, "request-1", "修复登录")
	s, m := newCodexStream(), &codexMemory{}
	c := makeCodex(t, r, s, m)
	codexInit(t, c, s)
	codexOpen(t, c, s, "", "[]")
	e := codexFeed(t, c, s, `{"method":"thread/started","params":{"thread":{"id":"thread-a","status":{"type":"idle"},"turns":[]}}}`)
	if e.ThreadID != "thread-a" || c.Snapshot().OpenState != "opened" || len(s.out) != 0 {
		t.Fatal("正常通知重开线程或丢失关联")
	}
	if _, err := c.DeliverInput(t.Context(), r, "修复登录", ""); err != nil {
		t.Fatal(err)
	}
	codexTake(t, s, "turn/start")
}
