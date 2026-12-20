package provider

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// CodexProtocolVersion 固定已核对的官方默认协议，不表示设备已安装或获准调用。
const CodexProtocolVersion = "0.177.1"
const CodexDesktopProtocolVersion = "0.179.0-alpha.5.1"
const MaxCodexFrameBytes = 64 << 10
const MaxCodexRecords = 256

// CodexVersionSupported 只判定已核对的两份精确默认文本协议，不放行设备或调用。
func CodexVersionSupported(version string) bool {
	return version == CodexProtocolVersion || version == CodexDesktopProtocolVersion
}

var (
	ErrCodexIncompatible = errors.New("Codex 默认协议版本或能力不兼容")
	ErrCodexProtocol     = errors.New("Codex 协议消息或阶段无效")
	ErrCodexMismatch     = errors.New("Codex 消息与原线程、轮次或输入不符")
	ErrCodexTurn         = errors.New("Codex 输入未匹配明确的当前轮次")
	ErrCodexUnknown      = errors.New("Codex 原输入或协议送达待核对，不能重发")
	ErrCodexApproval     = errors.New("Codex 审批不能授予工具或会话权限")
	ErrCodexStale        = errors.New("Codex 协议检查点修订已变化")
	ErrCodexDenied       = errors.New("原工作或角色配置当前不可接续协议")
)

// CodexStream 由受信接入端显式提供一条有界双向消息流。这里不启动进程、打开
// 网络、发现目录或提供默认替身。Send 必须串行；Receive 可与阻塞的 Send 并行。
// 真实进程与 JSONL 分帧归 T029，最终模型交付及费用复核归 T033–T034。
type CodexStream interface {
	Send(context.Context, []byte) error
	Receive(context.Context) ([]byte, error)
}

type CodexKey struct {
	WorkID          string `json:"work_id"`
	Role            string `json:"role"`
	BindingRevision int64  `json:"binding_revision"`
	RunnerID        string `json:"runner_id"`
	ProfileID       string `json:"profile_id"`
	ProfileRevision int64  `json:"profile_revision"`
}

func CodexKeyFor(r UsageRequest) CodexKey {
	t := r.Target
	return CodexKey{t.WorkID, t.Role, t.BindingRevision, t.RunnerID, t.ProfileID, t.ProfileRevision}
}

func (k CodexKey) Validate() error {
	if !validAlias(k.WorkID) || !validRole(k.Role) || k.BindingRevision < 1 || !validAlias(k.RunnerID) || !validAlias(k.ProfileID) || k.ProfileRevision < 1 {
		return ErrUsageIdentity
	}
	return nil
}

type CodexTurn struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

// accepted 仅表示客户端接收原输入；unknown 不能因轮次结束或重启改成 rejected。
// RPCID 保留 JSON 字符串/整数的类型，Target 始终是原 UsageTarget。
type CodexInputReceipt struct {
	Target         UsageTarget `json:"target"`
	Method         string      `json:"method"`
	ThreadID       string      `json:"thread_id"`
	ExpectedTurnID string      `json:"expected_turn_id"`
	TurnID         string      `json:"turn_id"`
	ItemID         string      `json:"item_id"`
	RPCID          string      `json:"rpc_id"`
	Attempt        int         `json:"attempt"`
	Delivery       string      `json:"delivery"`
}

type CodexApproval struct {
	RPCID    string `json:"rpc_id"`
	Method   string `json:"method"`
	ThreadID string `json:"thread_id"`
	TurnID   string `json:"turn_id"`
	ItemID   string `json:"item_id"`
	Digest   string `json:"digest"`
	State    string `json:"state"`
}

type CodexInterrupt struct {
	RPCID  string `json:"rpc_id"`
	TurnID string `json:"turn_id"`
	State  string `json:"state"`
}

type CodexTokenBreakdown struct {
	TotalTokens           int64 `json:"totalTokens"`
	InputTokens           int64 `json:"inputTokens"`
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	ReasoningOutputTokens int64 `json:"reasoningOutputTokens"`
}

type CodexTokens struct {
	TurnID             string              `json:"turn_id"`
	Total              CodexTokenBreakdown `json:"total"`
	Last               CodexTokenBreakdown `json:"last"`
	ModelContextWindow *int64              `json:"modelContextWindow"`
}

// 检查点只保存有界关联和事实，不保存输入正文、命令、目录或客户端原始响应。
// Revision 是同一账本的条件更新版本，初始化状态则只属于本次连接，不可恢复。
type CodexCheckpoint struct {
	Key           CodexKey            `json:"key"`
	Revision      int64               `json:"revision"`
	ThreadID      string              `json:"thread_id"`
	OpenState     string              `json:"open_state"`
	OpenMethod    string              `json:"open_method"`
	OpenRequestID string              `json:"open_request_id"`
	ActiveTurnID  string              `json:"active_turn_id"`
	Blocked       string              `json:"blocked"`
	Turns         []CodexTurn         `json:"turns"`
	Inputs        []CodexInputReceipt `json:"inputs"`
	Approvals     []CodexApproval     `json:"approvals"`
	Interrupts    []CodexInterrupt    `json:"interrupts"`
	Tokens        []CodexTokens       `json:"tokens"`
}

func validTurnStatus(status string) bool {
	return slices.Contains([]string{"inProgress", "completed", "interrupted", "failed"}, status)
}

func (s CodexCheckpoint) turn(id string) int {
	return slices.IndexFunc(s.Turns, func(t CodexTurn) bool { return t.ID == id })
}

func (s CodexCheckpoint) input(id string) int {
	return slices.IndexFunc(s.Inputs, func(r CodexInputReceipt) bool { return r.Target.RequestID == id })
}

func approvalMethod(method string) bool {
	return slices.Contains([]string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval"}, method)
}

func (s CodexCheckpoint) Validate() error {
	if s.Key.Validate() != nil || s.Revision < 0 || s.ThreadID != "" && !validAlias(s.ThreadID) ||
		!slices.Contains([]string{"", "pending", "opened", "failed"}, s.OpenState) ||
		!slices.Contains([]string{"", "protocol_mismatch", "protocol_invalid", "protocol_incompatible"}, s.Blocked) {
		return ErrCodexProtocol
	}
	if s.OpenState == "" {
		if s.OpenMethod != "" || s.OpenRequestID != "" || s.ThreadID != "" {
			return ErrCodexProtocol
		}
	} else if !slices.Contains([]string{"thread/start", "thread/resume"}, s.OpenMethod) || !validCodexID(s.OpenRequestID) ||
		s.OpenState == "opened" && s.ThreadID == "" || s.OpenMethod == "thread/resume" && s.ThreadID == "" {
		return ErrCodexProtocol
	}
	for _, n := range []int{len(s.Turns), len(s.Inputs), len(s.Approvals), len(s.Interrupts), len(s.Tokens)} {
		if n > MaxCodexRecords {
			return ErrCodexProtocol
		}
	}
	seen := map[string]bool{}
	for _, turn := range s.Turns {
		if s.ThreadID == "" || !validAlias(turn.ID) || !validTurnStatus(turn.Status) || seen[turn.ID] {
			return ErrCodexProtocol
		}
		seen[turn.ID] = true
	}
	if s.ActiveTurnID != "" && (s.turn(s.ActiveTurnID) < 0 || s.Turns[s.turn(s.ActiveTurnID)].Status != "inProgress") {
		return ErrCodexProtocol
	}
	seen = map[string]bool{}
	for _, r := range s.Inputs {
		key := CodexKey{r.Target.WorkID, r.Target.Role, r.Target.BindingRevision, r.Target.RunnerID, r.Target.ProfileID, r.Target.ProfileRevision}
		if !validUsageTarget(r.Target) || r.Target.Client != "codex" || key != s.Key || r.ThreadID == "" || r.ThreadID != s.ThreadID ||
			!slices.Contains([]string{"turn/start", "turn/steer"}, r.Method) || !validCodexID(r.RPCID) || r.Attempt < 1 ||
			!slices.Contains([]string{"unknown", "accepted", "rejected"}, r.Delivery) || seen[r.Target.RequestID] ||
			r.Method == "turn/steer" && s.turn(r.ExpectedTurnID) < 0 || r.Method == "turn/start" && r.ExpectedTurnID != "" ||
			r.TurnID != "" && s.turn(r.TurnID) < 0 || r.ItemID != "" && !validAlias(r.ItemID) || r.Delivery == "accepted" && r.TurnID == "" {
			return ErrCodexProtocol
		}
		seen[r.Target.RequestID] = true
	}
	seen = map[string]bool{}
	for _, a := range s.Approvals {
		if !validCodexID(a.RPCID) || !approvalMethod(a.Method) || a.ThreadID != s.ThreadID || s.turn(a.TurnID) < 0 ||
			!validAlias(a.ItemID) || !usageDigest.MatchString(a.Digest) || !slices.Contains([]string{"pending", "declined", "cancelled"}, a.State) || seen[a.RPCID] {
			return ErrCodexProtocol
		}
		seen[a.RPCID] = true
	}
	seen = map[string]bool{}
	for _, r := range s.Interrupts {
		if !validCodexID(r.RPCID) || s.turn(r.TurnID) < 0 || !slices.Contains([]string{"unknown", "acknowledged"}, r.State) || seen[r.RPCID] {
			return ErrCodexProtocol
		}
		seen[r.RPCID] = true
	}
	seen = map[string]bool{}
	for _, tokens := range s.Tokens {
		if s.turn(tokens.TurnID) < 0 || seen[tokens.TurnID] || !validTokens(tokens.Total) || !validTokens(tokens.Last) || tokens.ModelContextWindow != nil && *tokens.ModelContextWindow < 1 {
			return ErrCodexProtocol
		}
		seen[tokens.TurnID] = true
	}
	return nil
}

func validTokens(t CodexTokenBreakdown) bool {
	return t.TotalTokens >= 0 && t.InputTokens >= 0 && t.CachedInputTokens >= 0 && t.CacheWriteInputTokens >= 0 && t.OutputTokens >= 0 && t.ReasoningOutputTokens >= 0
}

func (s CodexCheckpoint) Clone() CodexCheckpoint {
	s.Turns, s.Inputs, s.Approvals = slices.Clone(s.Turns), slices.Clone(s.Inputs), slices.Clone(s.Approvals)
	s.Interrupts, s.Tokens = slices.Clone(s.Interrupts), slices.Clone(s.Tokens)
	for i := range s.Tokens {
		if s.Tokens[i].ModelContextWindow != nil {
			v := *s.Tokens[i].ModelContextWindow
			s.Tokens[i].ModelContextWindow = &v
		}
	}
	return s
}

// CodexJournal 必须由同一权威 Store 实现。每次 Save 都经普通 write，CAS、原
// 请求、当前工作及原绑定冻结由账本核对；历史 Load 不能授予新的执行能力。
type CodexJournal interface {
	LoadCodex(context.Context, CodexKey) (CodexCheckpoint, error)
	SaveCodex(context.Context, UsageRequest, CodexCheckpoint, string) (CodexCheckpoint, error)
}

type CodexOptions struct {
	Request       UsageRequest
	ClientVersion string // 受信接入端明确核对的安装版本，不从 initialize 响应猜测。
	Stream        CodexStream
	Journal       CodexJournal
}

type CodexEvent struct {
	Kind       string             `json:"kind"`
	ThreadID   string             `json:"thread_id,omitempty"`
	TurnID     string             `json:"turn_id,omitempty"`
	TurnStatus string             `json:"turn_status,omitempty"`
	ItemID     string             `json:"item_id,omitempty"`
	ItemType   string             `json:"item_type,omitempty"`
	Receipt    *CodexInputReceipt `json:"receipt,omitempty"`
	Approval   *CodexApproval     `json:"approval,omitempty"`
	Tokens     *CodexTokens       `json:"tokens,omitempty"`
}

type codexPending struct{ method, requestID string }

type Codex struct {
	mu, writeMu   sync.Mutex
	request       UsageRequest
	stream        CodexStream
	journal       CodexJournal
	state         CodexCheckpoint
	phase         string
	clientVersion string
	connection    string
	sequence      int64
	pending       map[string]codexPending
}

func NewCodex(ctx context.Context, o CodexOptions) (*Codex, error) {
	if !CodexVersionSupported(o.ClientVersion) {
		return nil, ErrCodexIncompatible
	}
	if o.Request.Validate() != nil || o.Request.Target.Client != "codex" || o.Stream == nil || o.Journal == nil {
		return nil, ErrUsageIdentity
	}
	key := CodexKeyFor(o.Request)
	state, err := o.Journal.LoadCodex(ctx, key)
	if err != nil {
		return nil, err
	}
	if state.Key != key || state.Validate() != nil {
		return nil, ErrCodexProtocol
	}
	r := o.Request
	r.Binding.Profile.Routes, r.Binding.Profile.Forwarded = slices.Clone(r.Binding.Profile.Routes), cloneFlag(r.Binding.Profile.Forwarded)
	return &Codex{request: r, stream: o.Stream, journal: o.Journal, state: state.Clone(), phase: "new", clientVersion: o.ClientVersion, connection: rand.Text(), pending: map[string]codexPending{}}, nil
}

func (c *Codex) Snapshot() CodexCheckpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Clone()
}

func CodexInputFingerprint(text string) string {
	data, _ := json.Marshal([]any{"codex-text-v1", text})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (c *Codex) nextID() string {
	c.sequence++
	b, _ := json.Marshal("codex-" + c.connection + "-" + strconv.FormatInt(c.sequence, 10))
	return string(b)
}

func codexRequestFrame(id, method string, params any) []byte {
	b, _ := json.Marshal(struct {
		ID     json.RawMessage `json:"id,omitempty"`
		Method string          `json:"method"`
		Params any             `json:"params,omitempty"`
	}{json.RawMessage(id), method, params})
	return b
}

func (c *Codex) save(ctx context.Context, r UsageRequest, next CodexCheckpoint, action string) error {
	if err := next.Validate(); err != nil {
		return err
	}
	saved, err := c.journal.SaveCodex(ctx, r, next, action)
	if err != nil {
		return err
	}
	if saved.Key != next.Key || saved.Revision < next.Revision || saved.Validate() != nil {
		return ErrCodexProtocol
	}
	c.state = saved.Clone()
	return nil
}

func (c *Codex) send(ctx context.Context, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if err := c.stream.Send(ctx, data); err != nil {
		c.mu.Lock()
		c.phase = "disconnected"
		c.mu.Unlock()
		// 不回显原始流错误。已保存的 intent 无论写入了多少字节都继续待核对。
		return errors.Join(ErrCodexUnknown, ctx.Err())
	}
	return nil
}

func (c *Codex) ready() error {
	if c.state.Blocked != "" {
		return ErrCodexMismatch
	}
	if c.phase != "opened" || c.state.OpenState != "opened" {
		return ErrCodexProtocol
	}
	return nil
}

func (c *Codex) Initialize(ctx context.Context) error {
	c.mu.Lock()
	if c.phase != "new" || c.state.Blocked != "" {
		c.mu.Unlock()
		return ErrCodexProtocol
	}
	id := c.nextID()
	if err := c.save(ctx, c.request, c.state.Clone(), "initialize"); err != nil {
		c.mu.Unlock()
		return err
	}
	c.phase, c.pending[id] = "initializing", codexPending{method: "initialize"}
	data := codexRequestFrame(id, "initialize", map[string]any{"clientInfo": map[string]any{"name": "sovra", "title": "Sovra Agent", "version": "0.1.0"}, "capabilities": map[string]any{"experimentalApi": false}})
	c.mu.Unlock()
	return c.send(ctx, data)
}

// 空 threadID 仅用于无原线程的新工作。存在原线程或未知创建意图时不能另建。
func (c *Codex) OpenThread(ctx context.Context, threadID string) error {
	c.mu.Lock()
	if c.phase != "initialized" || c.state.Blocked != "" || threadID != "" && !validAlias(threadID) {
		c.mu.Unlock()
		return ErrCodexProtocol
	}
	if c.state.ThreadID != "" && threadID != c.state.ThreadID || threadID == "" && c.state.OpenState != "" {
		c.mu.Unlock()
		return ErrCodexMismatch
	}
	next := c.state.Clone()
	method := "thread/start"
	params := map[string]any{"approvalPolicy": "untrusted", "sandbox": "read-only"}
	if c.clientVersion == CodexDesktopProtocolVersion {
		params["approvalsReviewer"] = "user"
	}
	if threadID != "" {
		method, next.ThreadID = "thread/resume", threadID
		params["threadId"] = threadID
	}
	id := c.nextID()
	next.OpenMethod, next.OpenState, next.OpenRequestID = method, "pending", id
	if err := c.save(ctx, c.request, next, strings.ReplaceAll(method, "/", "_")); err != nil {
		c.mu.Unlock()
		return err
	}
	c.phase = "opening"
	c.mu.Unlock()
	return c.send(ctx, codexRequestFrame(id, method, params))
}

// DeliverInput 每个可触发模型的原业务操作复用独立 UsageRequest。先保存 unknown
// 及完整身份，再交给流；这不是最终受控发送路径或费用许可。
func (c *Codex) DeliverInput(ctx context.Context, request UsageRequest, text, expectedTurnID string) (CodexInputReceipt, error) {
	r, data, err := c.prepareInput(ctx, request, text, expectedTurnID)
	if err != nil || data == nil {
		return r, err
	}
	// 外部背压或回调退出都不持有状态锁，接收循环仍能处理结束和审批交错。
	if err = c.send(ctx, data); err != nil {
		return r, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Inputs[c.state.input(request.Target.RequestID)], nil
}

func (c *Codex) prepareInput(ctx context.Context, request UsageRequest, text, expectedTurnID string) (CodexInputReceipt, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if request.Validate() != nil || CodexKeyFor(request) != c.state.Key || request.Target.Client != "codex" ||
		!reflect.DeepEqual(request.Binding.Profile, c.request.Binding.Profile) || !utf8.ValidString(text) || strings.TrimSpace(text) == "" ||
		strings.ContainsRune(text, 0) || len(text) > 32<<10 || request.Target.Fingerprint != CodexInputFingerprint(text) {
		return CodexInputReceipt{}, nil, ErrUsageIdentity
	}
	if c.state.Blocked != "" {
		return CodexInputReceipt{}, nil, ErrCodexMismatch
	}
	next := c.state.Clone()
	i, attempt := next.input(request.Target.RequestID), 1
	if i >= 0 {
		old := next.Inputs[i]
		if old.Target != request.Target {
			return CodexInputReceipt{}, nil, ErrUsageIdentity
		}
		if old.Delivery != "rejected" {
			if err := c.save(ctx, request, next, "recheck"); err != nil {
				return CodexInputReceipt{}, nil, err
			}
			if old.Delivery == "unknown" {
				return old, nil, ErrCodexUnknown
			}
			return old, nil, nil
		}
		// 仅明确拒绝且原轮已结束后，允许调用端显式再提交这个原输入。
		if c.state.ActiveTurnID != "" || old.ExpectedTurnID != "" && (next.turn(old.ExpectedTurnID) < 0 || next.Turns[next.turn(old.ExpectedTurnID)].Status == "inProgress") {
			return old, nil, ErrCodexTurn
		}
		attempt = old.Attempt + 1
	}
	if err := c.ready(); err != nil {
		return CodexInputReceipt{}, nil, err
	}
	if slices.ContainsFunc(next.Inputs, func(r CodexInputReceipt) bool { return r.Delivery == "unknown" }) {
		return CodexInputReceipt{}, nil, ErrCodexUnknown
	}
	method := "turn/start"
	params := map[string]any{"threadId": next.ThreadID, "clientUserMessageId": request.Target.RequestID,
		"input": []any{map[string]any{"type": "text", "text": text, "text_elements": []any{}}}}
	if next.ActiveTurnID != "" {
		if expectedTurnID != next.ActiveTurnID {
			return CodexInputReceipt{}, nil, ErrCodexTurn
		}
		method = "turn/steer"
		params["expectedTurnId"] = expectedTurnID
	} else if expectedTurnID != "" {
		return CodexInputReceipt{}, nil, ErrCodexTurn
	}
	id := c.nextID()
	data := codexRequestFrame(id, method, params)
	if len(data) > MaxCodexFrameBytes {
		return CodexInputReceipt{}, nil, ErrCodexProtocol
	}
	r := CodexInputReceipt{Target: request.Target, Method: method, ThreadID: next.ThreadID, ExpectedTurnID: expectedTurnID, RPCID: id, Attempt: attempt, Delivery: "unknown"}
	if i < 0 {
		next.Inputs = append(next.Inputs, r)
	} else {
		next.Inputs[i] = r
	}
	if err := c.save(ctx, request, next, "input"); err != nil {
		return CodexInputReceipt{}, nil, err
	}
	return r, data, nil
}

func (c *Codex) ReconcileInput(ctx context.Context, requestID string) error {
	c.mu.Lock()
	if c.state.Blocked != "" || c.state.OpenState != "opened" || c.phase != "opened" && c.phase != "history_needed" {
		c.mu.Unlock()
		return ErrCodexProtocol
	}
	i := c.state.input(requestID)
	if i < 0 {
		c.mu.Unlock()
		return ErrUsageIdentity
	}
	r := UsageRequest{Target: c.state.Inputs[i].Target, Binding: c.request.Binding}
	if err := c.save(ctx, r, c.state.Clone(), "history"); err != nil {
		c.mu.Unlock()
		return err
	}
	id := c.nextID()
	c.pending[id] = codexPending{method: "thread/read", requestID: requestID}
	threadID := c.state.ThreadID
	c.mu.Unlock()
	return c.send(ctx, codexRequestFrame(id, "thread/read", map[string]any{"threadId": threadID, "includeTurns": true}))
}

func (c *Codex) Interrupt(ctx context.Context, turnID string) error {
	c.mu.Lock()
	if err := c.ready(); err != nil {
		c.mu.Unlock()
		return err
	}
	if turnID == "" || turnID != c.state.ActiveTurnID {
		c.mu.Unlock()
		return ErrCodexTurn
	}
	next := c.state.Clone()
	for _, r := range next.Interrupts {
		if r.TurnID == turnID {
			err := c.save(ctx, c.request, next, "recheck")
			c.mu.Unlock()
			if err == nil && r.State == "unknown" {
				err = ErrCodexUnknown
			}
			return err
		}
	}
	id := c.nextID()
	next.Interrupts = append(next.Interrupts, CodexInterrupt{id, turnID, "unknown"})
	if err := c.save(ctx, c.request, next, "interrupt"); err != nil {
		c.mu.Unlock()
		return err
	}
	threadID := next.ThreadID
	c.mu.Unlock()
	return c.send(ctx, codexRequestFrame(id, "turn/interrupt", map[string]any{"threadId": threadID, "turnId": turnID}))
}

// 本层没有工具批准能力。仅显式 decline/cancel 可形成否定响应；会话级授权、
// 策略修订及接受权限均留给 T029 的原工具边界，不接受一个布尔自报许可。
func (c *Codex) ReplyApproval(ctx context.Context, rpcID, decision string) error {
	c.mu.Lock()
	if decision != "decline" && decision != "cancel" || !validCodexID(rpcID) {
		c.mu.Unlock()
		return ErrCodexApproval
	}
	if err := c.ready(); err != nil {
		c.mu.Unlock()
		return err
	}
	next := c.state.Clone()
	i := slices.IndexFunc(next.Approvals, func(a CodexApproval) bool { return a.RPCID == rpcID })
	if i < 0 {
		c.mu.Unlock()
		return ErrCodexApproval
	}
	a := &next.Approvals[i]
	a.State = "declined"
	if decision == "cancel" {
		a.State = "cancelled"
	}
	result := any(map[string]any{"decision": decision})
	if a.Method == "item/permissions/requestApproval" {
		result = map[string]any{"permissions": map[string]any{}, "scope": "turn"}
	}
	if err := c.save(ctx, c.request, next, "approval_reply"); err != nil {
		c.mu.Unlock()
		return err
	}
	data, _ := json.Marshal(struct {
		ID     json.RawMessage `json:"id"`
		Result any             `json:"result"`
	}{json.RawMessage(rpcID), result})
	c.mu.Unlock()
	return c.send(ctx, data)
}

type codexEnvelope struct {
	id, method string
	params     json.RawMessage
	result     json.RawMessage
	errorValue json.RawMessage
}

func validCodexID(id string) bool {
	canonical, ok := canonicalCodexID(id)
	return ok && canonical == id
}

func canonicalCodexID(id string) (string, bool) {
	if id == "" {
		return "", false
	}
	var text string
	if json.Unmarshal([]byte(id), &text) == nil {
		if !validAlias(text) {
			return "", false
		}
		data, _ := json.Marshal(text)
		return string(data), true
	}
	n, err := strconv.ParseInt(id, 10, 64)
	return strconv.FormatInt(n, 10), err == nil && strconv.FormatInt(n, 10) == id
}

// 递归拒绝重复键（包括转义后的重复）和有业务含义字段的大小写别名。
// 未使用的正常扩展字段不被保存或解释为授权，正文处理全在事务外。
func validateCodexJSON(data []byte) error {
	if len(data) > MaxCodexFrameBytes || !utf8.Valid(data) {
		return ErrCodexProtocol
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 32 {
			return ErrCodexProtocol
		}
		token, err := d.Token()
		if err != nil {
			return ErrCodexProtocol
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				token, err = d.Token()
				key, ok := token.(string)
				if err != nil || !ok || seen[key] {
					return ErrCodexProtocol
				}
				for _, name := range []string{"id", "method", "params", "result", "error", "jsonrpc", "threadId", "turnId", "clientId", "clientUserMessageId", "status", "type", "turn", "thread", "items", "content", "text", "tokenUsage", "total", "last", "totalTokens", "inputTokens", "cachedInputTokens", "cacheWriteInputTokens", "outputTokens", "reasoningOutputTokens", "modelContextWindow", "itemId", "item", "userAgent", "platformFamily", "platformOs"} {
					if key != name && strings.EqualFold(key, name) {
						return ErrCodexProtocol
					}
				}
				seen[key] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = d.Token(); err != nil || token != json.Delim('}') {
				return ErrCodexProtocol
			}
		case json.Delim('['):
			for d.More() {
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = d.Token(); err != nil || token != json.Delim(']') {
				return ErrCodexProtocol
			}
		case json.Delim('}'), json.Delim(']'):
			return ErrCodexProtocol
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrCodexProtocol
	}
	return nil
}

func decodeCodexFrame(data []byte) (codexEnvelope, error) {
	if err := validateCodexJSON(data); err != nil {
		return codexEnvelope{}, err
	}
	fields, err := managedObject(data, []string{"id", "method", "params", "result", "error", "jsonrpc"})
	if err != nil {
		return codexEnvelope{}, ErrCodexProtocol
	}
	e := codexEnvelope{params: fields["params"], result: fields["result"], errorValue: fields["error"]}
	if raw := fields["jsonrpc"]; raw != nil && string(raw) != `"2.0"` {
		return e, ErrCodexProtocol
	}
	if raw := fields["id"]; raw != nil {
		var compact bytes.Buffer
		_ = json.Compact(&compact, raw)
		var ok bool
		e.id, ok = canonicalCodexID(compact.String())
		if !ok {
			return e, ErrCodexProtocol
		}
	}
	if raw := fields["method"]; raw != nil {
		if json.Unmarshal(raw, &e.method) != nil || e.method == "" || len(e.method) > 128 || e.result != nil || e.errorValue != nil {
			return e, ErrCodexProtocol
		}
	} else if e.id == "" || e.params != nil || (e.result == nil) == (e.errorValue == nil) {
		return e, ErrCodexProtocol
	}
	return e, nil
}

func decodeCodex(data json.RawMessage, v any) error {
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) || json.Unmarshal(data, v) != nil {
		return ErrCodexProtocol
	}
	return nil
}

// 原帧已递归核对重复键。新版本设置只采纳精确字段，不能由通知或历史替代。
func codexDesktopSettings(data json.RawMessage) error {
	var fields map[string]json.RawMessage
	if decodeCodex(data, &fields) != nil || fields == nil {
		return ErrCodexProtocol
	}
	for key := range fields {
		for _, name := range []string{"approvalPolicy", "approvalsReviewer", "sandbox"} {
			if key != name && strings.EqualFold(key, name) {
				return ErrCodexProtocol
			}
		}
	}
	var policy, reviewer string
	if decodeCodex(fields["approvalPolicy"], &policy) != nil || decodeCodex(fields["approvalsReviewer"], &reviewer) != nil {
		return ErrCodexProtocol
	}
	if policy != "untrusted" || reviewer != "user" {
		return ErrCodexIncompatible
	}
	sandbox, err := managedObject(fields["sandbox"], []string{"type", "networkAccess"})
	if err != nil {
		return ErrCodexProtocol
	}
	var kind string
	if decodeCodex(sandbox["type"], &kind) != nil {
		return ErrCodexProtocol
	}
	if kind != "readOnly" {
		return ErrCodexIncompatible
	}
	if raw := sandbox["networkAccess"]; raw != nil {
		var network bool
		if decodeCodex(raw, &network) != nil {
			return ErrCodexProtocol
		}
		if network {
			return ErrCodexIncompatible
		}
	}
	return nil
}

func (c *Codex) block(ctx context.Context, cause error) error {
	c.phase = "disconnected"
	next := c.state.Clone()
	if next.Blocked == "" {
		next.Blocked = "protocol_mismatch"
		if errors.Is(cause, ErrCodexProtocol) {
			next.Blocked = "protocol_invalid"
		} else if errors.Is(cause, ErrCodexIncompatible) {
			next.Blocked = "protocol_incompatible"
		}
	}
	if err := c.save(ctx, c.request, next, "blocked"); err != nil {
		return err
	}
	return cause
}

func (c *Codex) Receive(ctx context.Context) (CodexEvent, error) {
	data, err := c.stream.Receive(ctx)
	if err != nil {
		c.mu.Lock()
		c.phase = "disconnected"
		c.mu.Unlock()
		return CodexEvent{}, errors.Join(ErrCodexUnknown, ctx.Err())
	}
	envelope, parseErr := decodeCodexFrame(data)
	c.mu.Lock()
	if parseErr != nil {
		err = c.block(ctx, parseErr)
		c.mu.Unlock()
		return CodexEvent{}, err
	}
	if c.state.Blocked != "" {
		c.mu.Unlock()
		return CodexEvent{}, ErrCodexMismatch
	}
	next := c.state.Clone()
	record := c.request
	if pending, ok := c.pending[envelope.id]; ok && pending.requestID != "" {
		if i := c.state.input(pending.requestID); i >= 0 {
			record = UsageRequest{Target: c.state.Inputs[i].Target, Binding: c.request.Binding}
		}
	}
	event, outgoing, handleErr := c.handle(envelope, &next)
	if handleErr != nil {
		err = c.block(ctx, handleErr)
		c.mu.Unlock()
		return CodexEvent{}, err
	}
	if event.Kind != "ignored" {
		if event.Receipt != nil {
			record = UsageRequest{Target: event.Receipt.Target, Binding: c.request.Binding}
		}
		if err = c.save(ctx, record, next, "event"); err != nil {
			c.phase = "disconnected"
			c.mu.Unlock()
			return CodexEvent{}, err
		}
	}
	c.mu.Unlock()
	if outgoing != nil {
		if err = c.send(ctx, outgoing); err != nil {
			return CodexEvent{}, err
		}
		c.mu.Lock()
		if c.phase == "initializing_notification" {
			c.phase = "initialized"
		}
		c.mu.Unlock()
	}
	return event, nil
}

type codexWireTurn struct {
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Items  []json.RawMessage `json:"items"`
}

type codexWireThread struct {
	ID     string          `json:"id"`
	Turns  []codexWireTurn `json:"turns"`
	Status struct {
		Type string `json:"type"`
	} `json:"status"`
}

func mergeCodexTurn(s *CodexCheckpoint, turn codexWireTurn, allowNew bool) error {
	if !validAlias(turn.ID) || !validTurnStatus(turn.Status) {
		return ErrCodexProtocol
	}
	i := s.turn(turn.ID)
	if i < 0 {
		if !allowNew {
			return ErrCodexMismatch
		}
		s.Turns = append(s.Turns, CodexTurn{turn.ID, turn.Status})
		i = len(s.Turns) - 1
	} else if s.Turns[i].Status != "inProgress" {
		if turn.Status != "inProgress" && turn.Status != s.Turns[i].Status {
			return ErrCodexMismatch
		}
		return nil // 迟到 started 或旧摘要不能恢复已结束的轮次。
	} else {
		s.Turns[i].Status = turn.Status
	}
	if turn.Status == "inProgress" {
		if s.ActiveTurnID != "" && s.ActiveTurnID != turn.ID {
			return ErrCodexMismatch
		}
		s.ActiveTurnID = turn.ID
	} else if s.ActiveTurnID == turn.ID {
		s.ActiveTurnID = ""
	}
	return nil
}

func acceptCodexInput(s *CodexCheckpoint, i int, turnID string) error {
	r := &s.Inputs[i]
	if !validAlias(turnID) || r.Method == "turn/steer" && turnID != r.ExpectedTurnID || r.TurnID != "" && r.TurnID != turnID || r.Delivery == "rejected" {
		return ErrCodexMismatch
	}
	r.TurnID, r.Delivery = turnID, "accepted"
	return nil
}

// 历史只提供正向接收证据。缺项、部分加载、正文相同或轮次结束都不能确认未发。
func codexItems(s *CodexCheckpoint, turn codexWireTurn) error {
	for _, raw := range turn.Items {
		var item struct {
			Type     string `json:"type"`
			ID       string `json:"id"`
			ClientID string `json:"clientId"`
			Content  []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if decodeCodex(raw, &item) != nil {
			return ErrCodexProtocol
		}
		if item.Type != "userMessage" || item.ClientID == "" {
			continue
		}
		i := s.input(item.ClientID)
		if i < 0 {
			continue
		}
		if !validAlias(item.ID) || len(item.Content) != 1 || item.Content[0].Type != "text" ||
			CodexInputFingerprint(item.Content[0].Text) != s.Inputs[i].Target.Fingerprint || s.Inputs[i].ItemID != "" && s.Inputs[i].ItemID != item.ID {
			return ErrCodexMismatch
		}
		if err := acceptCodexInput(s, i, turn.ID); err != nil {
			return err
		}
		s.Inputs[i].ItemID = item.ID
	}
	return nil
}

func codexThread(s *CodexCheckpoint, thread codexWireThread, history bool) error {
	if !validAlias(thread.ID) || s.ThreadID != "" && thread.ID != s.ThreadID {
		return ErrCodexMismatch
	}
	if !slices.Contains([]string{"idle", "active", "notLoaded", "systemError"}, thread.Status.Type) {
		return ErrCodexProtocol
	}
	s.ThreadID = thread.ID
	if history {
		// 先合并终态，再合并活动轮，避免历史数组次序制造两个活动轮。
		for _, active := range []bool{false, true} {
			for _, turn := range thread.Turns {
				if (turn.Status == "inProgress") != active {
					continue
				}
				if err := mergeCodexTurn(s, turn, true); err != nil {
					return err
				}
				if err := codexItems(s, turn); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func currentCodexThread(s *CodexCheckpoint, thread codexWireThread) bool {
	if thread.Status.Type == "idle" {
		return s.ActiveTurnID == ""
	}
	return thread.Status.Type == "active" && s.ActiveTurnID != "" &&
		slices.ContainsFunc(thread.Turns, func(t codexWireTurn) bool { return t.ID == s.ActiveTurnID && t.Status == "inProgress" })
}

func (c *Codex) handle(e codexEnvelope, s *CodexCheckpoint) (CodexEvent, []byte, error) {
	if e.method != "" {
		if e.id != "" {
			return c.handleApproval(e, s)
		}
		return c.handleNotification(e, s)
	}
	if pending, ok := c.pending[e.id]; ok {
		if e.errorValue != nil {
			delete(c.pending, e.id)
			if pending.method == "initialize" {
				return CodexEvent{}, nil, ErrCodexIncompatible
			}
			return CodexEvent{Kind: "history_unavailable", ThreadID: s.ThreadID}, nil, nil
		}
		if pending.method == "initialize" {
			var result struct {
				UserAgent      string `json:"userAgent"`
				PlatformFamily string `json:"platformFamily"`
				PlatformOS     string `json:"platformOs"`
			}
			if c.phase != "initializing" || decodeCodex(e.result, &result) != nil || result.UserAgent == "" ||
				!slices.Contains([]string{"windows", "unix"}, result.PlatformFamily) || !slices.Contains([]string{"windows", "linux", "macos"}, result.PlatformOS) {
				return CodexEvent{}, nil, ErrCodexProtocol
			}
			delete(c.pending, e.id)
			c.phase = "initializing_notification"
			return CodexEvent{Kind: "initialized"}, codexRequestFrame("", "initialized", nil), nil
		}
		var result struct {
			Thread codexWireThread `json:"thread"`
		}
		if decodeCodex(e.result, &result) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if err := codexThread(s, result.Thread, true); err != nil {
			return CodexEvent{}, nil, err
		}
		if result.Thread.Status.Type == "notLoaded" || result.Thread.Status.Type == "systemError" {
			s.OpenState, c.phase = "failed", "initialized"
		} else if currentCodexThread(s, result.Thread) {
			c.phase = "opened"
		} else {
			c.phase = "history_needed"
		}
		delete(c.pending, e.id)
		return CodexEvent{Kind: "history", ThreadID: s.ThreadID}, nil, nil
	}
	if e.id == s.OpenRequestID && s.OpenState == "pending" {
		if c.phase != "opening" && c.phase != "initialized" {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if e.errorValue != nil {
			s.OpenState, c.phase = "failed", "initialized"
			return CodexEvent{Kind: "thread_unavailable", ThreadID: s.ThreadID}, nil, nil
		}
		if c.clientVersion == CodexDesktopProtocolVersion {
			if err := codexDesktopSettings(e.result); err != nil {
				return CodexEvent{}, nil, err
			}
		}
		var result struct {
			Thread codexWireThread `json:"thread"`
		}
		if decodeCodex(e.result, &result) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if err := codexThread(s, result.Thread, s.OpenMethod == "thread/resume"); err != nil {
			return CodexEvent{}, nil, err
		}
		if result.Thread.Status.Type != "idle" && result.Thread.Status.Type != "active" {
			s.OpenState, c.phase = "failed", "initialized"
			return CodexEvent{Kind: "thread_unavailable", ThreadID: s.ThreadID}, nil, nil
		}
		s.OpenState, c.phase = "opened", "history_needed"
		if currentCodexThread(s, result.Thread) {
			c.phase = "opened"
		}
		return CodexEvent{Kind: "thread_opened", ThreadID: s.ThreadID}, nil, nil
	}
	for i := range s.Inputs {
		r := &s.Inputs[i]
		if r.RPCID != e.id {
			continue
		}
		if e.errorValue != nil {
			var failure struct {
				Code int `json:"code"`
			}
			if decodeCodex(e.errorValue, &failure) != nil {
				return CodexEvent{}, nil, ErrCodexProtocol
			}
			if failure.Code == -32601 {
				return CodexEvent{}, nil, ErrCodexIncompatible
			}
			if failure.Code == -32600 || failure.Code == -32602 {
				if r.Delivery == "accepted" {
					return CodexEvent{}, nil, ErrCodexMismatch
				}
				r.Delivery = "rejected"
			}
		} else if r.Method == "turn/steer" {
			var response struct {
				TurnID string `json:"turnId"`
			}
			if decodeCodex(e.result, &response) != nil {
				return CodexEvent{}, nil, ErrCodexProtocol
			}
			if err := acceptCodexInput(s, i, response.TurnID); err != nil {
				return CodexEvent{}, nil, err
			}
		} else {
			var response struct {
				Turn codexWireTurn `json:"turn"`
			}
			if decodeCodex(e.result, &response) != nil {
				return CodexEvent{}, nil, ErrCodexProtocol
			}
			if err := mergeCodexTurn(s, response.Turn, true); err != nil {
				return CodexEvent{}, nil, err
			}
			if err := acceptCodexInput(s, i, response.Turn.ID); err != nil {
				return CodexEvent{}, nil, err
			}
			if err := codexItems(s, response.Turn); err != nil {
				return CodexEvent{}, nil, err
			}
		}
		copy := *r
		return CodexEvent{Kind: "input_receipt", ThreadID: s.ThreadID, TurnID: r.TurnID, Receipt: &copy}, nil, nil
	}
	for i := range s.Interrupts {
		r := &s.Interrupts[i]
		if r.RPCID == e.id {
			if e.errorValue == nil {
				fields, err := managedObject(e.result, nil)
				if err != nil || len(fields) != 0 {
					return CodexEvent{}, nil, ErrCodexProtocol
				}
				r.State = "acknowledged"
			}
			return CodexEvent{Kind: "interrupt_receipt", ThreadID: s.ThreadID, TurnID: r.TurnID}, nil, nil
		}
	}
	return CodexEvent{}, nil, ErrCodexMismatch
}

func (c *Codex) handleApproval(e codexEnvelope, s *CodexCheckpoint) (CodexEvent, []byte, error) {
	if !approvalMethod(e.method) {
		return CodexEvent{}, nil, ErrCodexIncompatible
	}
	var params struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
		ItemID   string `json:"itemId"`
		Kind     string `json:"kind"`
	}
	if decodeCodex(e.params, &params) != nil {
		return CodexEvent{}, nil, ErrCodexProtocol
	}
	acceptPhase := c.phase == "opened" || c.phase == "history_needed" ||
		c.phase == "opening" && s.OpenState == "pending" && s.OpenMethod == "thread/resume"
	if !acceptPhase || params.ThreadID != s.ThreadID || s.turn(params.TurnID) < 0 || !validAlias(params.ItemID) {
		return CodexEvent{}, nil, ErrCodexMismatch
	}
	if params.Kind == "humanCommand" {
		return CodexEvent{}, nil, ErrCodexIncompatible
	}
	// Canonical JSON 只用于指纹，原命令、目录及权限原文不会落入检查点或事件。
	var values any
	d := json.NewDecoder(bytes.NewReader(e.params))
	d.UseNumber()
	_ = d.Decode(&values)
	canonical, _ := json.Marshal(values)
	sum := sha256.Sum256(canonical)
	a := CodexApproval{RPCID: e.id, Method: e.method, ThreadID: params.ThreadID, TurnID: params.TurnID, ItemID: params.ItemID, Digest: hex.EncodeToString(sum[:]), State: "pending"}
	i := slices.IndexFunc(s.Approvals, func(old CodexApproval) bool { return old.RPCID == e.id })
	if i >= 0 {
		old := s.Approvals[i]
		if old.Method != a.Method || old.ThreadID != a.ThreadID || old.TurnID != a.TurnID || old.ItemID != a.ItemID || old.Digest != a.Digest {
			return CodexEvent{}, nil, ErrCodexMismatch
		}
		a = old
	} else {
		s.Approvals = append(s.Approvals, a)
	}
	return CodexEvent{Kind: "approval", ThreadID: a.ThreadID, TurnID: a.TurnID, ItemID: a.ItemID, Approval: &a}, nil, nil
}

func (c *Codex) handleNotification(e codexEnvelope, s *CodexCheckpoint) (CodexEvent, []byte, error) {
	if e.method == "thread/started" {
		var params struct {
			Thread codexWireThread `json:"thread"`
		}
		acceptPhase := c.phase == "opening" || c.phase == "opened" || c.phase == "history_needed"
		if !acceptPhase || s.OpenState != "pending" && s.OpenState != "opened" || decodeCodex(e.params, &params) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if err := codexThread(s, params.Thread, false); err != nil {
			return CodexEvent{}, nil, err
		}
		return CodexEvent{Kind: "thread_started", ThreadID: s.ThreadID}, nil, nil
	}
	switch e.method {
	case "turn/started", "turn/completed":
		var params struct {
			ThreadID string        `json:"threadId"`
			Turn     codexWireTurn `json:"turn"`
		}
		if decodeCodex(e.params, &params) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if params.ThreadID != s.ThreadID || s.ThreadID == "" {
			return CodexEvent{}, nil, ErrCodexMismatch
		}
		allowNew := slices.ContainsFunc(s.Inputs, func(r CodexInputReceipt) bool { return r.Method == "turn/start" && r.Delivery == "unknown" })
		if e.method == "turn/started" && params.Turn.Status != "inProgress" || e.method == "turn/completed" && params.Turn.Status == "inProgress" {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if allowNew && s.turn(params.Turn.ID) < 0 {
			for i := range s.Inputs {
				r := &s.Inputs[i]
				if r.Method == "turn/start" && r.Delivery == "unknown" {
					if r.TurnID != "" && r.TurnID != params.Turn.ID {
						return CodexEvent{}, nil, ErrCodexMismatch
					}
					r.TurnID = params.Turn.ID // 只约束关联，不确认输入已经接收。
				}
			}
		}
		if err := mergeCodexTurn(s, params.Turn, allowNew); err != nil {
			return CodexEvent{}, nil, err
		}
		if err := codexItems(s, params.Turn); err != nil {
			return CodexEvent{}, nil, err
		}
		kind := "turn_started"
		if e.method == "turn/completed" {
			kind = "turn_completed"
		}
		return CodexEvent{Kind: kind, ThreadID: s.ThreadID, TurnID: params.Turn.ID, TurnStatus: params.Turn.Status}, nil, nil
	case "thread/tokenUsage/updated":
		var params struct {
			ThreadID   string          `json:"threadId"`
			TurnID     string          `json:"turnId"`
			TokenUsage json.RawMessage `json:"tokenUsage"`
		}
		if decodeCodex(e.params, &params) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if params.ThreadID != s.ThreadID || s.turn(params.TurnID) < 0 {
			return CodexEvent{}, nil, ErrCodexMismatch
		}
		tokens, err := decodeCodexTokens(params.TokenUsage)
		if err != nil {
			return CodexEvent{}, nil, err
		}
		tokens.TurnID = params.TurnID
		i := slices.IndexFunc(s.Tokens, func(t CodexTokens) bool { return t.TurnID == params.TurnID })
		if i < 0 {
			s.Tokens = append(s.Tokens, tokens)
		} else {
			s.Tokens[i] = tokens // cumulative 与 last 原样快照，不相加、不结算。
		}
		return CodexEvent{Kind: "tokens", ThreadID: s.ThreadID, TurnID: params.TurnID, Tokens: &tokens}, nil, nil
	case "item/started", "item/completed":
		var params struct {
			ThreadID string          `json:"threadId"`
			TurnID   string          `json:"turnId"`
			Item     json.RawMessage `json:"item"`
		}
		if decodeCodex(e.params, &params) != nil {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if params.ThreadID != s.ThreadID || s.turn(params.TurnID) < 0 {
			return CodexEvent{}, nil, ErrCodexMismatch
		}
		var item struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if decodeCodex(params.Item, &item) != nil || !validAlias(item.ID) || !validAlias(item.Type) {
			return CodexEvent{}, nil, ErrCodexProtocol
		}
		if err := codexItems(s, codexWireTurn{ID: params.TurnID, Items: []json.RawMessage{params.Item}}); err != nil {
			return CodexEvent{}, nil, err
		}
		return CodexEvent{Kind: "item", ThreadID: s.ThreadID, TurnID: params.TurnID, ItemID: item.ID, ItemType: item.Type}, nil, nil
	default:
		// 未使用的通知（包括账号和扩展进度）不产生业务事实，也不回显原文。
		return CodexEvent{Kind: "ignored"}, nil, nil
	}
}

func (c *Codex) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "provider.Codex") }

func decodeCodexTokens(raw json.RawMessage) (CodexTokens, error) {
	var fields map[string]json.RawMessage
	var tokens CodexTokens
	if decodeCodex(raw, &fields) != nil || decodeCodex(raw, &tokens) != nil {
		return tokens, ErrCodexProtocol
	}
	for _, name := range []string{"total", "last"} {
		var breakdown map[string]json.RawMessage
		if decodeCodex(fields[name], &breakdown) != nil {
			return tokens, ErrCodexProtocol
		}
		for _, required := range []string{"totalTokens", "inputTokens", "cachedInputTokens", "outputTokens", "reasoningOutputTokens"} {
			var number int64
			if decodeCodex(breakdown[required], &number) != nil {
				return tokens, ErrCodexProtocol
			}
		}
		if value := breakdown["cacheWriteInputTokens"]; value != nil {
			var number int64
			if decodeCodex(value, &number) != nil {
				return tokens, ErrCodexProtocol
			}
		}
	}
	if !validTokens(tokens.Total) || !validTokens(tokens.Last) || tokens.ModelContextWindow != nil && *tokens.ModelContextWindow < 1 {
		return tokens, ErrCodexProtocol
	}
	return tokens, nil
}
