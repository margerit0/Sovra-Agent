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

const claudeSessionA = "11111111-1111-4111-8111-111111111111"
const claudeSessionB = "22222222-2222-4222-8222-222222222222"
const claudeResultA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const claudeResultB = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"

// 传输、认证、账户和用量均由测试显式合成，没有原版客户端或模型出口。
type claudeFrame struct {
	data []byte
	err  error
}

type claudeStream struct {
	mu     sync.Mutex
	conn   provider.ClaudeConnection
	in     chan claudeFrame
	out    chan []byte
	fail   error
	onSend func([]byte)
}

func newClaudeStream(resume bool) *claudeStream {
	return &claudeStream{conn: provider.ClaudeConnection{SessionID: claudeSessionA, Resume: resume, ClientVersion: provider.ClaudeProtocolVersion},
		in: make(chan claudeFrame, 64), out: make(chan []byte, 256)}
}

func (s *claudeStream) Connection() provider.ClaudeConnection { return s.conn }
func (s *claudeStream) Send(ctx context.Context, data []byte) error {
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
func (s *claudeStream) Receive(ctx context.Context) ([]byte, error) {
	select {
	case frame := <-s.in:
		return frame.data, frame.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type claudeMemory struct {
	mu    sync.Mutex
	state provider.ClaudeCheckpoint
	fail  error
}

func (m *claudeMemory) LoadClaude(_ context.Context, key provider.ClaudeKey) (provider.ClaudeCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Key.WorkID == "" {
		return provider.ClaudeCheckpoint{Key: key}, nil
	}
	return m.state.Clone(), nil
}
func (m *claudeMemory) SaveClaude(ctx context.Context, _ provider.UsageRequest, next provider.ClaudeCheckpoint, _ string) (provider.ClaudeCheckpoint, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return provider.ClaudeCheckpoint{}, err
	}
	if m.fail != nil {
		return provider.ClaudeCheckpoint{}, m.fail
	}
	if next.Revision != m.state.Revision {
		return provider.ClaudeCheckpoint{}, provider.ErrClaudeStale
	}
	if err := next.Validate(); err != nil {
		return provider.ClaudeCheckpoint{}, err
	}
	next.Revision++
	m.state = next.Clone()
	return m.state.Clone(), nil
}

func claudeObservation(r provider.UsageRequest) provider.Observation {
	return provider.Observation{Trusted: true, RunnerID: r.Target.RunnerID, ProfileID: r.Target.ProfileID,
		ProfileRevision: r.Target.ProfileRevision, Client: "claude", ClientVersion: provider.ClaudeProtocolVersion,
		Manager: r.Binding.Profile.Manager, Forwarded: r.Binding.Profile.Forwarded, AuthClass: "login", Constrained: true,
		PossibleRoutes: append([]provider.Route(nil), r.Binding.Profile.Routes...), EvidenceRef: "synthetic-claude-observation", ObservedAt: time.Unix(1000, 0)}
}
func claudeRequest(t *testing.T, id, text string) provider.UsageRequest {
	t.Helper()
	p, o := choice("claude-profile", "claude")
	o.ClientVersion = provider.ClaudeProtocolVersion
	b := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "worker", Client: "claude", External: &p}, nil, &o).Binding
	return provider.UsageRequest{Binding: b, Target: provider.UsageTarget{RequestID: id, WorkID: b.WorkID, Role: b.Role,
		OperationID: "model-" + id, Fingerprint: provider.ClaudeInputFingerprint(text), BindingRevision: b.Revision,
		RunnerID: b.RunnerID, Client: "claude", ProfileID: p.ID, ProfileRevision: p.Revision}}
}
func makeClaude(t *testing.T, r provider.UsageRequest, s *claudeStream, m *claudeMemory) *provider.Claude {
	t.Helper()
	o := claudeObservation(r)
	c, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Observation: &o, Stream: s, Journal: m})
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func claudeTake(t *testing.T, s *claudeStream, kind string) map[string]json.RawMessage {
	t.Helper()
	select {
	case data := <-s.out:
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["type"]) != `"`+kind+`"` || fields["jsonrpc"] != nil || fields["threadId"] != nil {
			t.Fatal("Claude 消息被当作 JSON-RPC 或错类型", string(data))
		}
		return fields
	case <-time.After(2 * time.Second):
		t.Fatal("未收到合成流的预期消息")
		return nil
	}
}
func claudeFeed(t *testing.T, c *provider.Claude, s *claudeStream, data string) provider.ClaudeEvent {
	t.Helper()
	s.in <- claudeFrame{data: []byte(data)}
	e, err := c.Receive(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func claudeInitFrame(session, source string) string {
	return fmt.Sprintf(`{"type":"system","subtype":"init","session_id":%q,"uuid":%q,"claude_code_version":%q,"apiKeySource":%q,"permissionMode":"default","model":"synthetic-model","cwd":"C:/private/work","tools":[],"mcp_servers":[]}`, session, claudeResultA, provider.ClaudeProtocolVersion, source)
}
func claudeInitialize(t *testing.T, c *provider.Claude, s *claudeStream, confirm bool) {
	t.Helper()
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	frame := claudeTake(t, s, "control_request")
	var request map[string]json.RawMessage
	_ = json.Unmarshal(frame["request"], &request)
	if string(request["subtype"]) != `"initialize"` || string(request["hooks"]) != "null" {
		t.Fatal("初始化扩大了钩子或用了其他协议")
	}
	claudeFeed(t, c, s, fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%s,"response":{"commands":[],"models":[]}}}`, frame["request_id"]))
	if confirm {
		claudeFeed(t, c, s, claudeInitFrame(claudeSessionA, "none"))
	}
}
func claudeEcho(uuid, text string) string {
	return fmt.Sprintf(`{"type":"user","session_id":%q,"uuid":%q,"parent_tool_use_id":null,"message":{"role":"user","content":%q}}`, claudeSessionA, uuid, text)
}
func claudeActive(t *testing.T) (*provider.Claude, *claudeStream, *claudeMemory, provider.UsageRequest, provider.ClaudeInputReceipt) {
	t.Helper()
	r := claudeRequest(t, "request-start", "修复登录")
	s, m := newClaudeStream(false), &claudeMemory{}
	c := makeClaude(t, r, s, m)
	claudeInitialize(t, c, s, true)
	receipt, err := c.DeliverInput(t.Context(), r, "修复登录")
	if err != nil || receipt.Delivery != "unknown" {
		t.Fatal(receipt, err)
	}
	message := claudeTake(t, s, "user")
	if string(message["uuid"]) != fmt.Sprintf("%q", receipt.UUID) || string(message["session_id"]) != fmt.Sprintf("%q", claudeSessionA) {
		t.Fatal("输入丢失原 UUID 或会话")
	}
	e := claudeFeed(t, c, s, claudeEcho(receipt.UUID, "修复登录"))
	if e.Receipt == nil || e.Receipt.Delivery != "accepted" || e.Receipt.Target != r.Target {
		t.Fatal(e)
	}
	return c, s, m, r, *e.Receipt
}
func claudeTool(uuid, toolID string) string {
	return fmt.Sprintf(`{"type":"assistant","session_id":%q,"uuid":%q,"parent_tool_use_id":null,"user_message_uuid":%q,"message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":"mcp__sovra__test","input":{"target":"login"}}]}}`, claudeSessionA, claudeResultB, uuid, toolID)
}
func claudePermission(id, toolID, target string) string {
	return fmt.Sprintf(`{"type":"control_request","request_id":%q,"request":{"subtype":"can_use_tool","tool_name":"mcp__sovra__test","tool_use_id":%q,"input":{"target":%q},"permission_suggestions":[],"blocked_path":"C:/private/path","decision_reason":"private reason"}}`, id, toolID, target)
}
func claudeResult(id, uuid string, cost any, usage any) string {
	raw := map[string]any{"type": "result", "subtype": "success", "uuid": id, "session_id": claudeSessionA,
		"is_error": false, "terminal_reason": "completed", "num_turns": 1, "result": "private model answer", "total_cost_usd": cost, "usage": usage}
	if uuid != "" {
		raw["user_message_uuid"], raw["user_message_uuids"] = uuid, []string{uuid}
	}
	data, _ := json.Marshal(raw)
	return string(data)
}

func TestClaudeExplicitConnectionAndVersion(t *testing.T) {
	r := claudeRequest(t, "request-1", "修复登录")
	for _, version := range []string{"", "latest", "2.1.339", "2.1.337-experimental"} {
		s := newClaudeStream(false)
		s.conn.ClientVersion = version
		o := claudeObservation(r)
		if _, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Observation: &o, Stream: s, Journal: &claudeMemory{}}); !errors.Is(err, provider.ErrClaudeIncompatible) || len(s.out) != 0 {
			t.Fatal("猜测了未核对版本", version, err)
		}
	}
	for _, session := range []string{"", "default", "latest", "../private", "--continue"} {
		s := newClaudeStream(true)
		s.conn.SessionID = session
		o := claudeObservation(r)
		if _, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Observation: &o, Stream: s, Journal: &claudeMemory{}}); err == nil || len(s.out) != 0 {
			t.Fatal("恢复未指定原会话", session)
		}
	}
	for _, resume := range []bool{false, true} {
		s := newClaudeStream(resume)
		args, err := s.conn.Args()
		if err != nil || !strings.Contains(strings.Join(args, " "), "--input-format=stream-json") || !strings.Contains(strings.Join(args, " "), "--output-format=stream-json") {
			t.Fatal(args, err)
		}
		want := "--session-id=" + claudeSessionA
		if resume {
			want = "--resume=" + claudeSessionA
		}
		if !slicesContains(args, want) || slicesContains(args, "--continue") || slicesContains(args, "--bare") || slicesContains(args, "--dangerously-skip-permissions") {
			t.Fatal("启动描述丢失原会话或扩大能力", args)
		}
	}
}
func slicesContains(values []string, value string) bool {
	for _, item := range values {
		if item == value {
			return true
		}
	}
	return false
}

func TestClaudeInitializationMustPrecedeInput(t *testing.T) {
	r := claudeRequest(t, "request-1", "修复登录")
	s, m := newClaudeStream(false), &claudeMemory{}
	c := makeClaude(t, r, s, m)
	if _, err := c.DeliverInput(t.Context(), r, "修复登录"); err == nil || len(s.out) != 0 {
		t.Fatal("未初始化便发送输入")
	}
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	frame := claudeTake(t, s, "control_request")
	if _, err := c.DeliverInput(t.Context(), r, "修复登录"); err == nil || len(s.out) != 0 {
		t.Fatal("初始化回执未提交便发送输入")
	}
	// 新连接不能接收上一条连接的初始化响应。
	other := newClaudeStream(true)
	next := makeClaude(t, r, other, m)
	other.in <- claudeFrame{data: []byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%s,"response":{}}}`, frame["request_id"]))}
	if _, err := next.Receive(t.Context()); err == nil || len(other.out) != 0 {
		t.Fatal("旧响应绕过本连接握手")
	}
}

func TestClaudeEchoOnlyRecordsOriginalReception(t *testing.T) {
	c, s, _, r, receipt := claudeActive(t)
	for range 3 {
		got, err := c.DeliverInput(t.Context(), r, "修复登录")
		if err != nil || got != receipt || len(s.out) != 0 {
			t.Fatal("已接收输入被重发", got, err)
		}
	}
	data, _ := json.Marshal(c.Snapshot())
	for _, invented := range []string{"processed", "verified", "settled", "business", "read_cursor"} {
		if strings.Contains(string(data), invented) {
			t.Fatal("回显推进了业务、已读或结算")
		}
	}
}

func TestClaudeSameBodyDifferentUUIDCannotConfirm(t *testing.T) {
	c, s, _, _, _ := claudeActive(t)
	r := claudeRequest(t, "request-next", "只验登录模块")
	receipt, err := c.DeliverInput(t.Context(), r, "只验登录模块")
	if err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
	claudeFeed(t, c, s, claudeEcho(claudeResultA, "只验登录模块"))
	if err := c.ReconcileInput(t.Context(), r.Target.RequestID); !errors.Is(err, provider.ErrClaudeUnknown) || len(s.out) != 0 {
		t.Fatal("凭相同正文核对或发送探测输入", err)
	}
	if got, err := c.DeliverInput(t.Context(), r, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || got.UUID != receipt.UUID || len(s.out) != 0 {
		t.Fatal("相似输入导致重发", got, err)
	}
	claudeFeed(t, c, s, claudeEcho(receipt.UUID, "只验登录模块"))
	if err := c.ReconcileInput(t.Context(), r.Target.RequestID); err != nil || len(s.out) != 0 {
		t.Fatal(err)
	}
}

func TestClaudeWrongSessionOrEchoBodyBlocks(t *testing.T) {
	for _, wrong := range []string{"session", "body"} {
		c, s, _, _, receipt := claudeActive(t)
		frame := claudeEcho(receipt.UUID, "修复登录")
		if wrong == "session" {
			frame = strings.Replace(frame, claudeSessionA, claudeSessionB, 1)
		} else {
			frame = claudeEcho(receipt.UUID, "重跑整单")
		}
		s.in <- claudeFrame{data: []byte(frame)}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeMismatch) || c.Snapshot().Blocked == "" || len(s.out) != 0 {
			t.Fatal("错会话或异义回显核实了输入", err)
		}
	}
}

func TestClaudeUnknownInputSurvivesDisconnectAndResume(t *testing.T) {
	c, s, m, base, _ := claudeActive(t)
	r := claudeRequest(t, "request-next", "只验登录模块")
	receipt, err := c.DeliverInput(t.Context(), r, "只验登录模块")
	if err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
	s.in <- claudeFrame{err: errors.New("private stream lost")}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeUnknown) || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	s = newClaudeStream(true)
	c = makeClaude(t, base, s, m)
	claudeInitialize(t, c, s, true)
	if got, err := c.DeliverInput(t.Context(), r, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || got.UUID != receipt.UUID || len(s.out) != 0 {
		t.Fatal("重启释放了未知输入", got, err)
	}
	other := claudeRequest(t, "request-other", "补充登录边界")
	if _, err := c.DeliverInput(t.Context(), other, "补充登录边界"); !errors.Is(err, provider.ErrClaudeUnknown) || len(s.out) != 0 {
		t.Fatal("原输入未核对便另发新输入", err)
	}
	claudeFeed(t, c, s, claudeEcho(receipt.UUID, "只验登录模块"))
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块"); err != nil || len(s.out) != 0 {
		t.Fatal("恢复回显后重发原输入", err)
	}
}

func TestClaudeResumeNeedsFreshSessionEvidence(t *testing.T) {
	_, _, m, r, _ := claudeActive(t)
	s := newClaudeStream(true)
	c := makeClaude(t, r, s, m)
	claudeInitialize(t, c, s, false)
	other := claudeRequest(t, "request-next", "只验登录模块")
	if _, err := c.DeliverInput(t.Context(), other, "只验登录模块"); err == nil || len(s.out) != 0 {
		t.Fatal("旧 confirmed 检查点兑现当前会话")
	}
	claudeFeed(t, c, s, claudeInitFrame(claudeSessionA, "none"))
	if _, err := c.DeliverInput(t.Context(), other, "只验登录模块"); err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
}

func TestClaudeResumeFailureCannotCreateReplacement(t *testing.T) {
	_, _, m, r, _ := claudeActive(t)
	s := newClaudeStream(true)
	c := makeClaude(t, r, s, m)
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	frame := claudeTake(t, s, "control_request")
	s.in <- claudeFrame{data: []byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"error","request_id":%s,"error":"private resume failure"}}`, frame["request_id"]))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeUnavailable) || strings.Contains(err.Error(), "private") || len(s.out) != 0 {
		t.Fatal(err)
	}
	other := newClaudeStream(false)
	other.conn.SessionID = claudeSessionB
	o := claudeObservation(r)
	if _, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Observation: &o, Stream: other, Journal: m}); err == nil || len(other.out) != 0 {
		t.Fatal("恢复失败后另建会话重放")
	}
}

func TestClaudeAuthenticationConflictBeforeIO(t *testing.T) {
	r := claudeRequest(t, "request-1", "修复登录")
	for _, auth := range []string{"conflict", "helper_required", "unavailable", "unknown", "api_key"} {
		s := newClaudeStream(false)
		o := claudeObservation(r)
		o.AuthClass = auth
		if _, err := provider.NewClaude(t.Context(), provider.ClaudeOptions{Request: r, Observation: &o, Stream: s, Journal: &claudeMemory{}}); err == nil || len(s.out) != 0 || strings.Contains(err.Error(), "sk-") {
			t.Fatal("认证缺口自动选择另一来源", auth, err)
		}
	}
}

func TestClaudeRuntimeCredentialSourceConflictBlocks(t *testing.T) {
	c, s, _, r, _ := claudeActive(t)
	s.in <- claudeFrame{data: []byte(claudeInitFrame(claudeSessionA, "ANTHROPIC_API_KEY"))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeAuth) || c.Snapshot().Blocked != "auth_conflict" || len(s.out) != 0 {
		t.Fatal("客户端自报密钥接管订阅", err)
	}
	if _, err := c.DeliverInput(t.Context(), r, "修复登录"); err == nil || len(s.out) != 0 {
		t.Fatal("重复入口绕过认证阻断")
	}
}

func TestClaudePermissionRequiresOriginalToolAndNeverAllows(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	e := claudeFeed(t, c, s, claudePermission("permission-1", "tool-1", "login"))
	if e.Permission == nil || e.Permission.State != "pending" || len(s.out) != 0 {
		t.Fatal("权限被自动答复", e)
	}
	if err := c.ReplyPermission(t.Context(), "permission-1", "deny"); !errors.Is(err, provider.ErrClaudePermission) || len(s.out) != 0 {
		t.Fatal("未知工具关联被放行", err)
	}
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	for _, decision := range []string{"allow", "accept", "acceptForSession", "bypassPermissions", "cancel"} {
		if err := c.ReplyPermission(t.Context(), "permission-1", decision); !errors.Is(err, provider.ErrClaudePermission) || len(s.out) != 0 {
			t.Fatal("权限响应扩大了授权", decision, err)
		}
	}
	if err := c.ReplyPermission(t.Context(), "permission-1", "deny"); err != nil {
		t.Fatal(err)
	}
	frame := claudeTake(t, s, "control_response")
	var response struct {
		Subtype, RequestID string
		Response           map[string]json.RawMessage
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(frame["response"], &fields)
	_ = json.Unmarshal(fields["subtype"], &response.Subtype)
	_ = json.Unmarshal(fields["request_id"], &response.RequestID)
	_ = json.Unmarshal(fields["response"], &response.Response)
	if response.Subtype != "success" || response.RequestID != "permission-1" || string(response.Response["behavior"]) != `"deny"` || response.Response["updatedPermissions"] != nil || response.Response["updatedInput"] != nil {
		t.Fatal("否定响应不符合原版控制格式", string(frame["response"]))
	}
	if err := c.ReplyPermission(t.Context(), "permission-1", "deny"); err != nil || len(s.out) != 0 {
		t.Fatal("重复否定决定又写流", err)
	}
}

func TestClaudePermissionReplayAndCanonicalRequestID(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	frame := claudePermission("ab", "tool-1", "login")
	claudeFeed(t, c, s, strings.Replace(frame, `"request_id":"ab"`, `"request_id":"a\u0062"`, 1))
	claudeFeed(t, c, s, frame)
	if len(c.Snapshot().Permissions) != 1 || len(s.out) != 0 {
		t.Fatal("等价请求号被拆分或自动批准")
	}
	s.in <- claudeFrame{data: []byte(claudePermission("ab", "tool-1", "all"))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeMismatch) || c.Snapshot().Blocked == "" {
		t.Fatal("同请求号异义扩大了工具参数", err)
	}
}

func TestClaudeControlCancellationKeepsOriginalPermission(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	claudeFeed(t, c, s, claudePermission("permission-1", "tool-1", "login"))
	for range 3 {
		claudeFeed(t, c, s, `{"type":"control_cancel_request","request_id":"permission-1"}`)
	}
	if got := c.Snapshot().Permissions[0]; got.State != "cancelled" || got.ToolUseID != "tool-1" || got.SessionID != claudeSessionA || len(s.out) != 0 {
		t.Fatal("客户端取消被当作工具退出或丢失原关联", got)
	}
	if err := c.ReplyPermission(t.Context(), "permission-1", "deny"); err == nil || len(s.out) != 0 {
		t.Fatal("已取消请求仍被答复")
	}
}

func TestClaudeUnknownControlCapabilitiesAreRejected(t *testing.T) {
	for _, subtype := range []string{"hook_callback", "mcp_message", "set_permission_mode", "account_refresh"} {
		c, s, _, _, _ := claudeActive(t)
		s.in <- claudeFrame{data: []byte(fmt.Sprintf(`{"type":"control_request","request_id":"unsupported","request":{"subtype":%q}}`, subtype))}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeIncompatible) || len(s.out) != 0 || c.Snapshot().Blocked == "" {
			t.Fatal("未知能力或凭据请求被执行", subtype, err)
		}
	}
}

func TestClaudeResultAssociationDoesNotConfirmInput(t *testing.T) {
	c, s, _, _, _ := claudeActive(t)
	r := claudeRequest(t, "request-next", "只验登录模块")
	receipt, err := c.DeliverInput(t.Context(), r, "只验登录模块")
	if err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
	e := claudeFeed(t, c, s, claudeResult(claudeResultA, receipt.UUID, json.Number("0.1"), map[string]int{"input_tokens": 100, "output_tokens": 10}))
	if e.Result == nil || len(e.Result.RequestIDs) != 1 || e.Result.RequestIDs[0] != r.Target.RequestID || c.Snapshot().Inputs[1].Delivery != "unknown" || len(s.out) != 0 {
		t.Fatal("结果号冒充输入接收、业务完成或另轮重发", e)
	}
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || len(s.out) != 0 {
		t.Fatal("结果终态释放了未知输入", err)
	}
}

func TestClaudeCumulativeSnapshotsAndMissingUsage(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	frame := claudeResult(claudeResultA, receipt.UUID, json.Number("0.1"), map[string]int{"input_tokens": 100, "output_tokens": 10})
	for range 3 {
		claudeFeed(t, c, s, frame)
	}
	if len(c.Snapshot().Results) != 1 || *c.Snapshot().Results[0].Usage.CostUSD != "0.1" {
		t.Fatal("重复累计金额相加")
	}
	claudeFeed(t, c, s, claudeResult(claudeResultB, receipt.UUID, json.Number("0.3"), map[string]int{"input_tokens": 200}))
	got := c.Snapshot().Results[1].Usage
	if got.Scope != "session_snapshot" || *got.CostUSD != "0.3" || *got.InputTokens != 200 || got.OutputTokens != nil || got.CacheReadInputTokens != nil {
		t.Fatal("累计值重复相加、缺字段填零或当作结算", got)
	}
	claudeFeed(t, c, s, claudeResult(claudeSessionB, "", nil, nil))
	last := c.Snapshot().Results[2]
	if last.Usage.CostUSD != nil || last.Usage.InputTokens != nil || len(last.RequestIDs) != 0 || len(s.out) != 0 {
		t.Fatal("缺失金额当作零或分摊到最近输入", last)
	}
}

func TestClaudeUnassociatedResultAndRestoreCostStayUnknown(t *testing.T) {
	_, _, m, r, _ := claudeActive(t)
	s := newClaudeStream(true)
	c := makeClaude(t, r, s, m)
	claudeInitialize(t, c, s, true)
	e := claudeFeed(t, c, s, claudeResult(claudeResultA, claudeSessionB, json.Number("99.5"), map[string]int{"input_tokens": 9000}))
	if e.Result == nil || len(e.Result.RequestIDs) != 0 || *e.Result.Usage.CostUSD != "99.5" || len(s.out) != 0 {
		t.Fatal("恢复前费用被猜作本请求支出", e)
	}
}

func TestClaudeToolResultIsSeparateFromInputEcho(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	r := claudeRequest(t, "request-next", "只验登录模块")
	next, err := c.DeliverInput(t.Context(), r, "只验登录模块")
	if err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
	e := claudeFeed(t, c, s, fmt.Sprintf(`{"type":"user","session_id":%q,"uuid":%q,"parent_tool_use_id":null,"message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"private command output"}]}}`, claudeSessionA, next.UUID))
	if e.ToolResult == nil || e.ToolResult.ToolUseID != "tool-1" || e.ToolResult.IsError != nil || e.Receipt != nil || c.Snapshot().Inputs[1].Delivery != "unknown" {
		t.Fatal("工具声明冒充输入回显或真实终态", e)
	}
}

func TestClaudeMalformedFramesCannotChangeFacts(t *testing.T) {
	for _, frame := range []string{
		`{"type":"result","type":"user"}`, `{"type":"user","session_id":"x","session\u005fid":"y"}`,
		`{"Type":"result"}`, `{"type":"control_request","request_id":7,"request":{"subtype":"can_use_tool"}}`,
		`{"jsonrpc":"2.0","id":7,"result":{}}`, `{"type":"user"} {}`, `null`,
		strings.Repeat(" ", provider.MaxClaudeFrameBytes+1),
	} {
		c, s, _, _, _ := claudeActive(t)
		s.in <- claudeFrame{data: []byte(frame)}
		if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeProtocol) || len(s.out) != 0 {
			t.Fatal("模糊或不兼容格式被接受", err)
		}
	}
}

func TestClaudeJournalFailuresStopFurtherSending(t *testing.T) {
	r := claudeRequest(t, "request-1", "修复登录")
	s, m := newClaudeStream(false), &claudeMemory{fail: errors.New("injected journal failure")}
	c := makeClaude(t, r, s, m)
	if err := c.Initialize(t.Context()); err == nil || len(s.out) != 0 {
		t.Fatal("初始化未保存便写流")
	}
	c, s, m, _, _ = claudeActive(t)
	m.fail = errors.New("injected receipt commit failure")
	s.in <- claudeFrame{data: []byte(claudeResult(claudeResultA, "", nil, nil))}
	if _, err := c.Receive(t.Context()); err == nil {
		t.Fatal("故障注入未生效")
	}
	m.fail = nil
	if _, err := c.DeliverInput(t.Context(), claudeRequest(t, "request-next", "只验登录模块"), "只验登录模块"); err == nil || len(s.out) != 0 {
		t.Fatal("未保存接收事实便沿旧状态继续发送")
	}
}

func TestClaudeFailedWritePreservesOriginalUnknown(t *testing.T) {
	c, s, m, base, _ := claudeActive(t)
	r := claudeRequest(t, "request-next", "只验登录模块")
	s.fail = errors.New("private write failed")
	receipt, err := c.DeliverInput(t.Context(), r, "只验登录模块")
	if !errors.Is(err, provider.ErrClaudeUnknown) || strings.Contains(err.Error(), "private") || receipt.Delivery != "unknown" {
		t.Fatal(receipt, err)
	}
	s = newClaudeStream(true)
	c = makeClaude(t, base, s, m)
	claudeInitialize(t, c, s, true)
	if got, err := c.DeliverInput(t.Context(), r, "只验登录模块"); !errors.Is(err, provider.ErrClaudeUnknown) || got.UUID != receipt.UUID || len(s.out) != 0 {
		t.Fatal("失败写入被当作确认未送达", got, err)
	}
}

func TestClaudeDuplexReaderProgressesDuringBlockedSend(t *testing.T) {
	c, s, _, _, _ := claudeActive(t)
	entered, release := make(chan struct{}), make(chan struct{})
	s.onSend = func(data []byte) {
		if strings.Contains(string(data), `"type":"user"`) {
			close(entered)
			<-release
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := c.DeliverInput(t.Context(), claudeRequest(t, "request-next", "只验登录模块"), "只验登录模块")
		done <- err
	}()
	<-entered
	s.in <- claudeFrame{data: []byte(claudeResult(claudeResultA, "", nil, nil))}
	read := make(chan error, 1)
	go func() { _, err := c.Receive(t.Context()); read <- err }()
	select {
	case err := <-read:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(2 * time.Second):
		t.Error("背压阻挡协议读取")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	claudeTake(t, s, "user")
}

func TestClaudeSnapshotCopiesAndPrivateDataExcluded(t *testing.T) {
	c, s, _, r, receipt := claudeActive(t)
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	claudeFeed(t, c, s, claudePermission("permission-1", "tool-1", "login"))
	claudeFeed(t, c, s, claudeResult(claudeResultA, receipt.UUID, json.Number("0.1"), map[string]int{"input_tokens": 100}))
	before := c.Snapshot()
	view := c.Snapshot()
	view.Inputs[0].Target.OperationID = "mutated"
	*view.Results[0].Usage.InputTokens = 1
	view.Results[0].RequestIDs[0] = "mutated"
	if !reflect.DeepEqual(before, c.Snapshot()) {
		t.Fatal("视图改写原账本状态")
	}
	data, _ := json.Marshal(c.Snapshot())
	for _, private := range []string{"修复登录", "private", "C:/", "model answer", "decision_reason", "updatedPermissions"} {
		if strings.Contains(string(data), private) || strings.Contains(fmt.Sprintf("%+v", c), private) {
			t.Fatal("协议摘要或普通格式化泄露原文")
		}
	}
	wrong := r
	wrong.Target.Fingerprint = provider.ClaudeInputFingerprint("重跑整单")
	if _, err := c.DeliverInput(t.Context(), wrong, "重跑整单"); err == nil || len(s.out) != 0 {
		t.Fatal("同原请求异义仍被接受")
	}
}

func TestClaudeConversationResetCannotChangeOriginalSession(t *testing.T) {
	c, s, _, _, _ := claudeActive(t)
	s.in <- claudeFrame{data: []byte(fmt.Sprintf(`{"type":"conversation_reset","session_id":%q,"new_conversation_id":%q,"uuid":%q}`, claudeSessionA, claudeSessionB, claudeResultA))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeMismatch) || c.Snapshot().SessionID != claudeSessionA || len(s.out) != 0 {
		t.Fatal("会话重置释放原输入或费用", err)
	}
}

func TestClaudeNestedPermissionSessionCannotBorrowConnection(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	claudeFeed(t, c, s, claudeTool(receipt.UUID, "tool-1"))
	frame := claudePermission("wrong-session", "tool-1", "login")
	frame = strings.Replace(frame, `"subtype":"can_use_tool"`, `"subtype":"can_use_tool","session_id":"`+claudeSessionB+`"`, 1)
	s.in <- claudeFrame{data: []byte(frame)}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeMismatch) || len(s.out) != 0 {
		t.Fatal("嵌套错会话借用了流的原会话身份", err)
	}
}

func TestClaudeConflictingInputUUIDFieldsCannotBindPermission(t *testing.T) {
	c, s, _, _, receipt := claudeActive(t)
	frame := claudeTool(receipt.UUID, "tool-1")
	frame = strings.Replace(frame, `"user_message_uuid":`, `"user_message_uuids":["`+claudeSessionB+`"],"user_message_uuid":`, 1)
	s.in <- claudeFrame{data: []byte(frame)}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeMismatch) || len(s.out) != 0 {
		t.Fatal("矛盾 UUID 字段把工具关联到另一输入", err)
	}
}

func TestClaudeInitializeResponseCannotMixSuccessAndError(t *testing.T) {
	r := claudeRequest(t, "request-1", "修复登录")
	s := newClaudeStream(false)
	c := makeClaude(t, r, s, &claudeMemory{})
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	frame := claudeTake(t, s, "control_request")
	s.in <- claudeFrame{data: []byte(fmt.Sprintf(`{"type":"control_response","response":{"subtype":"success","request_id":%s,"response":{},"error":"private contradictory failure"}}`, frame["request_id"]))}
	if _, err := c.Receive(t.Context()); !errors.Is(err, provider.ErrClaudeProtocol) || strings.Contains(err.Error(), "private") {
		t.Fatal("混合成功和错误的响应取得初始化许可", err)
	}
}

func TestClaudeCappedResultRetainsExplicitPrimaryInput(t *testing.T) {
	c, s, _, r, receipt := claudeActive(t)
	ids := make([]string, 64)
	for i := range ids {
		ids[i] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1)
	}
	data, _ := json.Marshal(map[string]any{"type": "result", "uuid": claudeResultA, "session_id": claudeSessionA, "subtype": "success",
		"is_error": false, "user_message_uuid": receipt.UUID, "user_message_uuids": ids})
	e := claudeFeed(t, c, s, string(data))
	encoded, _ := json.Marshal(e.Result)
	if !strings.Contains(string(encoded), `"primary_input_uuid":"`+receipt.UUID+`"`) || len(e.Result.RequestIDs) != 1 || e.Result.RequestIDs[0] != r.Target.RequestID {
		t.Fatal("截断列表丢失显式原输入关联", string(encoded))
	}
	if c.Snapshot().Inputs[0].Delivery != "accepted" || e.Result.Usage.CostUSD != nil || len(s.out) != 0 {
		t.Fatal("截断列表被用来分摊金额或重发")
	}
}

func TestClaudeCapacityFailureKeepsOriginalInputs(t *testing.T) {
	r := claudeRequest(t, "request-overflow", "只验登录模块")
	m := &claudeMemory{state: provider.ClaudeCheckpoint{Key: provider.ClaudeKeyFor(r), Revision: 1, SessionID: claudeSessionA, OpenState: "confirmed"}}
	for i := range provider.MaxClaudeRecords {
		target := r.Target
		target.RequestID, target.OperationID = fmt.Sprintf("original-%d", i), fmt.Sprintf("model-original-%d", i)
		m.state.Inputs = append(m.state.Inputs, provider.ClaudeInputReceipt{Target: target, UUID: fmt.Sprintf("%08x-0000-4000-8000-000000000000", i+1), SessionID: claudeSessionA, Delivery: "accepted"})
	}
	s := newClaudeStream(true)
	c := makeClaude(t, r, s, m)
	claudeInitialize(t, c, s, true)
	before := c.Snapshot()
	if _, err := c.DeliverInput(t.Context(), r, "只验登录模块"); !errors.Is(err, provider.ErrClaudeProtocol) || len(s.out) != 0 {
		t.Fatal("超限输入删除历史或继续写流", err)
	}
	if !reflect.DeepEqual(before.Inputs, c.Snapshot().Inputs) {
		t.Fatal("超限改写原输入历史")
	}
}
