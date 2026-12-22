package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

// 固定官方 2025-11-25 stdio 子集；它不是 Codex/Claude 控制协议的别名。
const MCPProtocolVersion = "2025-11-25"
const MaxBridgeRequests = 256
const MaxBridgeQueue = 16

var (
	ErrBridgeProtocol  = errors.New("MCP 消息、能力或阶段不符合受限 stdio 协议")
	ErrBridgeDuplicate = errors.New("MCP 请求 ID 在本连接已使用，不能重用")
	ErrBridgeClosed    = errors.New("原角色工具桥已断开，不能新增动作")
	ErrBridgeCapacity  = errors.New("角色工具桥消息或队列已达上限")
)

// 复用 F01 原 Worker 的计划、登记和最终执行能力，不接收任意命令或授权回调。
type BridgeWorker interface {
	Assignment() protocol.Assignment
	Plan(context.Context, protocol.Operation) (protocol.Call, error)
	Claim(context.Context, string, protocol.Call) (protocol.Receipt, error)
	Execute(context.Context, protocol.Receipt, func() (string, error)) error
}

type mcpMessage struct {
	id, method string
	params     json.RawMessage
}

func validateMCPJSON(data []byte) error {
	if len(data) == 0 || len(data) > MaxSessionFrameBytes || !utf8.Valid(data) {
		return ErrBridgeProtocol
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 16 {
			return ErrBridgeProtocol
		}
		token, err := decoder.Token()
		if err != nil {
			return ErrBridgeProtocol
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for decoder.More() {
				token, err = decoder.Token()
				key, ok := token.(string)
				if err != nil || !ok || len(key) > 128 || len(seen) >= 128 || seen[strings.ToLower(key)] {
					return ErrBridgeProtocol
				}
				seen[strings.ToLower(key)] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = decoder.Token(); err != nil || token != json.Delim('}') {
				return ErrBridgeProtocol
			}
		case json.Delim('['):
			n := 0
			for decoder.More() {
				n++
				if n > MaxBridgeRequests {
					return ErrBridgeProtocol
				}
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = decoder.Token(); err != nil || token != json.Delim(']') {
				return ErrBridgeProtocol
			}
		case json.Delim('}'), json.Delim(']'):
			return ErrBridgeProtocol
		}
		return nil
	}
	if value(0) != nil {
		return ErrBridgeProtocol
	}
	if _, err := decoder.Token(); err != io.EOF {
		return ErrBridgeProtocol
	}
	return nil
}

func mcpObject(data []byte, names ...string) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' || json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, ErrBridgeProtocol
	}
	for key := range fields {
		if !slices.Contains(names, key) {
			return nil, ErrBridgeProtocol
		}
	}
	return fields, nil
}

func mcpID(raw json.RawMessage) (string, error) {
	var id string
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return "", ErrBridgeProtocol
	}
	if json.Unmarshal(raw, &id) == nil {
		if len(id) == 0 || len(id) > 128 || !utf8.ValidString(id) || strings.ContainsAny(id, "\x00\r\n") {
			return "", ErrBridgeProtocol
		}
		data, _ := json.Marshal(id)
		return string(data), nil
	}
	value := string(bytes.TrimSpace(raw))
	n, err := strconv.ParseInt(value, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != value {
		return "", ErrBridgeProtocol
	}
	return value, nil
}

func decodeMCP(data []byte) (mcpMessage, error) {
	if err := validateMCPJSON(data); err != nil {
		return mcpMessage{}, err
	}
	fields, err := mcpObject(data, "jsonrpc", "id", "method", "params")
	var version string
	if err != nil || json.Unmarshal(fields["jsonrpc"], &version) != nil || version != "2.0" {
		return mcpMessage{}, ErrBridgeProtocol
	}
	var message mcpMessage
	if json.Unmarshal(fields["method"], &message.method) != nil || message.method == "" || len(message.method) > 128 {
		return message, ErrBridgeProtocol
	}
	if raw := fields["id"]; raw != nil {
		if message.id, err = mcpID(raw); err != nil {
			return message, err
		}
	}
	message.params = fields["params"]
	if message.params != nil {
		if _, err = mcpObjectAny(message.params); err != nil {
			if message.id == "" && message.method == "notifications/cancelled" {
				return message, nil
			}
			return message, err
		}
	}
	return message, nil
}
func mcpObjectAny(raw json.RawMessage) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, ErrBridgeProtocol
	}
	return fields, nil
}

type mcpPending struct {
	method               string
	cancel               context.CancelFunc
	cancelled, completed bool
}
type mcpJob struct {
	message mcpMessage
	ctx     context.Context
	ready   <-chan struct{}
}
type mcpWrite struct {
	id          string
	frame       []byte
	initialized bool
}
type bridgeCall struct {
	receipt protocol.Receipt
	value   string
	result  *Result
}
type BridgeStats struct{ Received, Denied, Registered, Executed, Cancelled int64 }
type BridgeResult struct {
	CallID     string `json:"call_id"`
	State      string `json:"state"`
	Version    string `json:"version,omitempty"`
	Verdict    string `json:"verdict,omitempty"`
	DataDigest string `json:"data_digest,omitempty"`
	Problem    string `json:"problem,omitempty"`
}

// Bridge 身份仅来自 Session.Start 配对的所属 stdio；没有网络端口、令牌、
// 自报目标或更新权限入口。工具请求只登记意图，Execute 只供受信 Runner 调用。
type Bridge struct {
	boundary   func() error
	ctx        context.Context
	cancel     context.CancelFunc
	ledger     *store.Store
	role       store.RoleSession
	worker     BridgeWorker
	workspace  *Workspace
	input      io.ReadCloser
	output     io.WriteCloser
	jobs       chan mcpJob
	writes     chan mcpWrite
	done       chan struct{}
	once       sync.Once
	mu         sync.Mutex
	phase      string
	compatible bool
	initSeen   bool
	ready      chan struct{}
	pending    map[string]*mcpPending
	calls      map[string]bridgeCall
	stats      BridgeStats
	problem    error
	check      func() error
}

func (*Bridge) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "runner.Bridge") }

func newBridge(ctx context.Context, ledger *store.Store, role store.RoleSession, worker BridgeWorker, workspace *Workspace, input io.ReadCloser, output io.WriteCloser) (*Bridge, error) {
	if ledger == nil || input == nil || output == nil || role.Request.Validate() != nil {
		return nil, store.ErrRoleSession
	}
	ctx, cancel := context.WithCancel(ctx)
	return &Bridge{ctx: ctx, cancel: cancel, ledger: ledger, role: role.Clone(), worker: worker, workspace: workspace,
		input: input, output: output, jobs: make(chan mcpJob, MaxBridgeQueue), writes: make(chan mcpWrite, MaxBridgeQueue), done: make(chan struct{}),
		phase: "new", pending: map[string]*mcpPending{}, calls: map[string]bridgeCall{}}, nil
}
func (b *Bridge) Done() <-chan struct{} { return b.done }
func (b *Bridge) Stats() BridgeStats    { b.mu.Lock(); defer b.mu.Unlock(); return b.stats }
func (b *Bridge) Err() error            { b.mu.Lock(); defer b.mu.Unlock(); return b.problem }
func (b *Bridge) fail(err error) {
	b.once.Do(func() {
		b.mu.Lock()
		b.phase, b.problem = "closed", err
		b.mu.Unlock()
		b.cancel()
		close(b.done)
		_ = b.input.Close()
		_ = b.output.Close()
	})
}
func (b *Bridge) active() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.phase == "ready" }
func (b *Bridge) roleSnapshot() store.RoleSession {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.role.Clone()
}
func (b *Bridge) checkSession() error {
	if b.check != nil {
		if err := b.check(); err != nil {
			b.fail(err)
			return err
		}
	}
	return nil
}

func (b *Bridge) callContext(ctx context.Context, role store.RoleSession) context.Context {
	return store.WithRoleSessionVerifier(ctx, role, b.ctx, func() error {
		if b.boundary == nil {
			return nil
		}
		if err := b.boundary(); err != nil {
			b.fail(err)
			return err
		}
		return nil
	})
}

func (b *Bridge) queue(id string, result any, code int, problem string, initialized bool) {
	message := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if code != 0 {
		message["error"] = map[string]any{"code": code, "message": problem}
	} else {
		message["result"] = result
	}
	frame, err := json.Marshal(message)
	if err != nil || len(frame) > MaxSessionFrameBytes {
		b.fail(ErrBridgeCapacity)
		return
	}
	b.mu.Lock()
	p := b.pending[id]
	if p == nil || p.cancelled || b.phase == "closed" {
		b.mu.Unlock()
		return
	}
	p.completed = true
	b.mu.Unlock()
	select {
	case b.writes <- mcpWrite{id, frame, initialized}:
	case <-b.done:
	default:
		b.fail(ErrBridgeCapacity)
	}
}

func (b *Bridge) serve() {
	stop := context.AfterFunc(b.ctx, func() { b.fail(ErrBridgeClosed) })
	defer stop()
	go b.writeLoop()
	for range 4 {
		go b.jobLoop()
	}
	reader := bufio.NewReader(b.input)
	for {
		data, err := readJSONL(reader)
		if err != nil {
			if errors.Is(err, ErrSessionProtocol) {
				b.fail(ErrBridgeProtocol)
			} else {
				b.fail(ErrBridgeClosed)
			}
			return
		}
		message, err := decodeMCP(data)
		b.mu.Lock()
		b.stats.Received++
		b.mu.Unlock()
		if err != nil {
			b.fail(ErrBridgeProtocol)
			return
		}
		if message.id == "" {
			if err := b.notification(message); err != nil {
				b.fail(err)
				return
			}
			continue
		}
		b.mu.Lock()
		if _, exists := b.pending[message.id]; exists {
			b.mu.Unlock()
			b.fail(ErrBridgeDuplicate)
			return
		}
		if len(b.pending) >= MaxBridgeRequests {
			b.mu.Unlock()
			b.fail(ErrBridgeCapacity)
			return
		}
		ctx, cancel := context.WithTimeout(b.ctx, 5*time.Second)
		b.pending[message.id] = &mcpPending{method: message.method, cancel: cancel}
		phase, initSeen, ready := b.phase, b.initSeen, b.ready
		b.mu.Unlock()
		if message.method == "initialize" {
			if phase != "new" || b.initialize(message) != nil {
				cancel()
				b.queue(message.id, nil, -32602, "受限初始化无效", false)
				continue
			}
			cancel()
			continue
		}
		if phase != "ready" && !(phase == "responding" && initSeen) && message.method != "ping" {
			cancel()
			b.queue(message.id, nil, -32002, "工具桥尚未初始化", false)
			continue
		}
		select {
		case b.jobs <- mcpJob{message: message, ctx: ctx, ready: ready}:
		case <-b.done:
			cancel()
			return
		default:
			cancel()
			b.fail(ErrBridgeCapacity)
			return
		}
	}
}

func (b *Bridge) initialize(message mcpMessage) error {
	fields, err := mcpObject(message.params, "protocolVersion", "capabilities", "clientInfo")
	if err != nil {
		return err
	}
	var version string
	if json.Unmarshal(fields["protocolVersion"], &version) != nil || len(version) > 64 {
		return ErrBridgeProtocol
	}
	capabilities, err := mcpObject(fields["capabilities"])
	if err != nil || len(capabilities) != 0 {
		return ErrBridgeProtocol
	}
	info, err := mcpObject(fields["clientInfo"], "name", "version", "title")
	if err != nil {
		return err
	}
	for _, key := range []string{"name", "version"} {
		var value string
		if json.Unmarshal(info[key], &value) != nil || value == "" || len(value) > 128 {
			return ErrBridgeProtocol
		}
	}
	if raw := info["title"]; raw != nil {
		var title string
		if json.Unmarshal(raw, &title) != nil || len(title) > 128 {
			return ErrBridgeProtocol
		}
	}
	b.mu.Lock()
	b.compatible, b.phase, b.ready = version == MCPProtocolVersion, "responding", make(chan struct{})
	b.mu.Unlock()
	b.queue(message.id, map[string]any{"protocolVersion": MCPProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
		"serverInfo": map[string]any{"name": "sovra", "version": "0.1.0"}}, 0, "", true)
	return nil
}

func (b *Bridge) notification(message mcpMessage) error {
	if message.method == "notifications/cancelled" {
		fields, err := mcpObject(message.params, "requestId", "reason")
		if err != nil {
			return nil
		} // 无响应的取消通知，错误或迟到关联按规范忽略。
		id, err := mcpID(fields["requestId"])
		if err != nil {
			return nil
		}
		if raw := fields["reason"]; raw != nil {
			var reason string
			if json.Unmarshal(raw, &reason) != nil || len(reason) > 4096 {
				return nil
			}
		}
		b.mu.Lock()
		p := b.pending[id]
		if p != nil && p.method != "initialize" && !p.completed && !p.cancelled {
			p.cancelled = true
			p.cancel()
			b.stats.Cancelled++
		}
		b.mu.Unlock()
		return nil // 仅取消协议等待，不取消原工具、模型轮次或整张工单。
	}
	if message.method != "notifications/initialized" {
		return ErrBridgeProtocol
	}
	if message.params != nil {
		if _, err := mcpObject(message.params); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.phase != "responded" && b.phase != "responding" || !b.compatible || b.initSeen {
		return ErrBridgeProtocol
	}
	b.initSeen = true
	if b.phase == "responded" {
		b.phase = "ready"
		close(b.ready)
	}
	return nil
}

func (b *Bridge) writeLoop() {
	for {
		select {
		case write := <-b.writes:
			b.mu.Lock()
			p := b.pending[write.id]
			cancelled := p == nil || p.cancelled
			b.mu.Unlock()
			if cancelled {
				continue
			}
			timer := time.AfterFunc(2*time.Second, func() { b.fail(ErrBridgeCapacity) })
			frame := append(write.frame, '\n')
			n, err := b.output.Write(frame)
			timer.Stop()
			if err != nil || n != len(frame) {
				b.fail(ErrBridgeClosed)
				return
			}
			if write.initialized {
				b.mu.Lock()
				if b.phase == "responding" {
					b.phase = "responded"
					if b.initSeen {
						b.phase = "ready"
						close(b.ready)
					}
				}
				b.mu.Unlock()
			}
		case <-b.done:
			return
		}
	}
}

func (b *Bridge) jobLoop() {
	for {
		select {
		case job := <-b.jobs:
			if job.ready != nil && job.message.method != "ping" {
				select {
				case <-job.ready:
				case <-job.ctx.Done():
					continue
				case <-b.done:
					return
				}
			}
			if job.ctx.Err() != nil {
				continue
			}
			result, code, problem := b.handle(job.ctx, job.message)
			b.queue(job.message.id, result, code, problem, false)
			b.mu.Lock()
			b.pending[job.message.id].cancel()
			b.mu.Unlock()
		case <-b.done:
			return
		}
	}
}

func bridgeProblem(err error) string {
	switch {
	case errors.Is(err, store.ErrRestoring):
		return "restoring"
	case errors.Is(err, store.ErrRoleUnknown):
		return "input_unknown"
	case errors.Is(err, protocol.ErrUnknown):
		return "tool_unknown"
	case errors.Is(err, protocol.ErrConsumed):
		return "already_executed"
	case errors.Is(err, protocol.ErrConflict):
		return "id_conflict"
	case errors.Is(err, ErrChanged):
		return "workspace_changed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "request_cancelled"
	default:
		return "operation_denied"
	}
}
func toolResponse(result BridgeResult) map[string]any {
	text, _ := json.Marshal(result)
	return map[string]any{"content": []any{map[string]any{"type": "text", "text": string(text)}}, "structuredContent": result, "isError": result.Problem != ""}
}
func bridgeAlias(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for i, c := range []byte(value) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if i == 0 || c != '-' && c != '_' && c != ':' {
			return false
		}
	}
	return true
}
func bridgeExpected(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	for _, c := range value {
		if c < '0' || c > '9' {
			if c < 'a' || c > 'f' {
				return false
			}
		}
	}
	return true
}

func (b *Bridge) handle(ctx context.Context, message mcpMessage) (any, int, string) {
	role := b.roleSnapshot()
	invalid := func() (any, int, string) {
		b.mu.Lock()
		b.stats.Denied++
		b.mu.Unlock()
		return nil, -32602, "受限工具请求无效"
	}
	if message.method == "ping" || message.method == "tools/list" {
		if message.params != nil {
			if _, err := mcpObject(message.params); err != nil {
				return invalid()
			}
		}
		if message.method == "ping" {
			return map[string]any{}, 0, ""
		}
		tools := []any{}
		if role.Request.Target.Role == "worker" && b.worker != nil {
			tools = []any{
				map[string]any{"name": "sovra_operation", "description": "登记原工作区的受限操作意图；登记不是执行许可。", "inputSchema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation_id", "action", "expected"},
					"properties": map[string]any{"operation_id": map[string]any{"type": "string"}, "action": map[string]any{"enum": []string{"read", "edit", "verify", "patch"}}, "expected": map[string]any{"type": "string"}, "value": map[string]any{"type": "string", "maxLength": 4096}}}},
				map[string]any{"name": "sovra_result", "description": "按原调用查询状态，不重启工具。", "inputSchema": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"call_id"}, "properties": map[string]any{"call_id": map[string]any{"type": "string"}}}},
			}
		}
		return map[string]any{"tools": tools}, 0, ""
	}
	if message.method != "tools/call" {
		return nil, -32601, "受限工具桥不支持此方法"
	}
	if err := b.checkSession(); err != nil {
		return nil, -32000, "原会话目录已改变"
	}
	fields, err := mcpObject(message.params, "name", "arguments")
	if err != nil {
		return invalid()
	}
	var name string
	if json.Unmarshal(fields["name"], &name) != nil || !slices.Contains([]string{"sovra_operation", "sovra_result"}, name) || role.Request.Target.Role != "worker" || b.worker == nil {
		return invalid()
	}
	if name == "sovra_result" {
		args, err := mcpObject(fields["arguments"], "call_id")
		var id string
		if err != nil || json.Unmarshal(args["call_id"], &id) != nil || !bridgeAlias(id) {
			return invalid()
		}
		result, err := b.State(ctx, id)
		if err != nil {
			result.Problem = bridgeProblem(err)
		}
		return toolResponse(result), 0, ""
	}
	args, err := mcpObject(fields["arguments"], "operation_id", "action", "expected", "value")
	if err != nil {
		return invalid()
	}
	var id, action, expected, value string
	for _, item := range []struct {
		name  string
		value *string
	}{{"operation_id", &id}, {"action", &action}, {"expected", &expected}} {
		if json.Unmarshal(args[item.name], item.value) != nil {
			return invalid()
		}
	}
	if raw := args["value"]; raw != nil {
		if json.Unmarshal(raw, &value) != nil {
			return invalid()
		}
	}
	if !bridgeAlias(id) || !bridgeExpected(expected) || !slices.Contains([]string{"read", "edit", "verify", "patch"}, action) || len(value) > 4096 || !utf8.ValidString(value) || strings.ContainsRune(value, 0) || action == "edit" && value == "" || action != "edit" && value != "" {
		return invalid()
	}
	op := protocol.Operation{ID: id, Action: protocol.Action(action), Expected: expected}
	if value != "" {
		op.Parameter = Digest([]byte(value))
	}
	ctx = b.callContext(ctx, role)
	call, err := b.worker.Plan(ctx, op)
	if err != nil {
		b.mu.Lock()
		b.stats.Denied++
		b.mu.Unlock()
		return toolResponse(BridgeResult{Problem: bridgeProblem(err)}), 0, ""
	}
	if !b.active() || ctx.Err() != nil {
		return toolResponse(BridgeResult{CallID: call.CallID, Problem: "bridge_closed"}), 0, ""
	}
	receipt, err := b.worker.Claim(ctx, "bridge-"+rand.Text(), call)
	if err != nil {
		return toolResponse(BridgeResult{CallID: call.CallID, Problem: bridgeProblem(err)}), 0, ""
	}
	b.mu.Lock()
	if _, exists := b.calls[call.CallID]; !exists {
		b.calls[call.CallID] = bridgeCall{receipt: receipt, value: value}
		b.stats.Registered++
	}
	b.mu.Unlock()
	result, err := b.State(ctx, call.CallID)
	if err != nil {
		result.Problem = bridgeProblem(err)
	}
	return toolResponse(result), 0, ""
}

func (b *Bridge) State(ctx context.Context, id string) (BridgeResult, error) {
	if err := b.checkSession(); err != nil {
		return BridgeResult{}, err
	}
	b.mu.Lock()
	call, exists := b.calls[id]
	b.mu.Unlock()
	if !exists {
		return BridgeResult{}, protocol.ErrDenied
	}
	if err := b.ledger.CheckRoleSession(ctx, b.roleSnapshot(), true); err != nil {
		return BridgeResult{CallID: id}, err
	}
	state, err := b.ledger.CallState(ctx, id)
	result := BridgeResult{CallID: id, State: state}
	if call.result != nil {
		result.Version, result.Verdict, result.DataDigest = call.result.Version, call.result.Verdict, Digest(call.result.Data)
	}
	return result, err
}

// Execute 是独立的受信 Runner 入口。MCP 客户端没有此方法，也不能通过注册
// 得到自动执行。断桥后不启动，已经交付的原工具仍按自己的上下文补记事实。
func (b *Bridge) Execute(ctx context.Context, id string) (Result, error) {
	if err := b.checkSession(); err != nil {
		return Result{}, err
	}
	if !b.active() {
		return Result{}, ErrBridgeClosed
	}
	b.mu.Lock()
	call, exists := b.calls[id]
	b.mu.Unlock()
	if !exists || b.worker == nil {
		return Result{}, protocol.ErrDenied
	}
	ctx = b.callContext(ctx, b.roleSnapshot())
	var result Result
	var err error
	if tools, remote := b.worker.(RoutedTools); remote {
		result, err = tools.RunTool(ctx, call.receipt, call.value)
	} else if b.workspace != nil {
		result, err = b.workspace.Run(ctx, b.worker, call.receipt, call.value)
	} else {
		return Result{}, protocol.ErrDenied
	}
	if err != nil {
		return Result{}, err
	}
	cached := result
	cached.Data = bytes.Clone(result.Data)
	b.mu.Lock()
	saved := b.calls[id]
	saved.result = &cached
	b.calls[id] = saved
	b.stats.Executed++
	b.mu.Unlock()
	return result, nil
}
