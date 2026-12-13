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
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
)

// ClaudeProtocolVersion 对应已核对的官方公开类型，不证明设备安装或真实准入。
const ClaudeProtocolVersion = "2.1.337"
const MaxClaudeFrameBytes = 64 << 10
const MaxClaudeRecords = 256

var (
	ErrClaudeIncompatible = errors.New("Claude 文本协议版本或能力不兼容")
	ErrClaudeProtocol     = errors.New("Claude 消息、字段或连接阶段无效")
	ErrClaudeMismatch     = errors.New("Claude 消息与原会话、输入或工具关联不符")
	ErrClaudeUnknown      = errors.New("Claude 原输入或响应送达待核对，不能重发")
	ErrClaudePermission   = errors.New("Claude 权限请求关联未核清或决定不支持")
	ErrClaudeAuth         = errors.New("Claude 认证来源缺证或冲突；不刷新身份、运行脚本或切换来源")
	ErrClaudeUnavailable  = errors.New("Claude 原会话或控制初始化不可用，不能创建替代会话")
	ErrClaudeStale        = errors.New("Claude 协议检查点修订已变化")
	ErrClaudeDenied       = errors.New("原工作或角色配置当前不可接续 Claude 协议")
	claudeUUIDPattern     = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ClaudeConnection 来自受信装配端，与它显式提供的流配对。不是客户端自报字段，
// 不发现最近会话、配置或身份。Args 只是纯启动描述，真实进程监督仍归 T029。
type ClaudeConnection struct {
	SessionID     string
	Resume        bool
	ClientVersion string
}

func (c ClaudeConnection) Args() ([]string, error) {
	if c.ClientVersion != ClaudeProtocolVersion {
		return nil, ErrClaudeIncompatible
	}
	if !validClaudeUUID(c.SessionID) {
		return nil, ErrClaudeProtocol
	}
	args := []string{"-p", "--input-format=stream-json", "--output-format=stream-json", "--verbose",
		"--replay-user-messages", "--permission-prompt-tool=stdio"}
	flag := "--session-id="
	if c.Resume {
		flag = "--resume="
	}
	return append(args, flag+c.SessionID), nil
}

// ClaudeStream 不提供默认实现。元数据须固定；Send 串行，Receive 可独立推进。
// 这里不启动客户端、不读账号或目录、不打开网络、不装配最终模型或工具出口。
type ClaudeStream interface {
	Connection() ClaudeConnection
	Send(context.Context, []byte) error
	Receive(context.Context) ([]byte, error)
}

type ClaudeKey struct {
	WorkID          string `json:"work_id"`
	Role            string `json:"role"`
	BindingRevision int64  `json:"binding_revision"`
	RunnerID        string `json:"runner_id"`
	ProfileID       string `json:"profile_id"`
	ProfileRevision int64  `json:"profile_revision"`
}

func ClaudeKeyFor(r UsageRequest) ClaudeKey {
	t := r.Target
	return ClaudeKey{t.WorkID, t.Role, t.BindingRevision, t.RunnerID, t.ProfileID, t.ProfileRevision}
}
func (k ClaudeKey) Validate() error {
	if !validAlias(k.WorkID) || !validRole(k.Role) || k.BindingRevision < 1 || !validAlias(k.RunnerID) || !validAlias(k.ProfileID) || k.ProfileRevision < 1 {
		return ErrUsageIdentity
	}
	return nil
}
func validClaudeUUID(id string) bool { return claudeUUIDPattern.MatchString(id) }

// accepted 只记录原 UUID、会话及正文指纹匹配的回显；不提供已读或实际模型发送事实。
type ClaudeInputReceipt struct {
	Target    UsageTarget `json:"target"`
	UUID      string      `json:"uuid"`
	SessionID string      `json:"session_id"`
	Delivery  string      `json:"delivery"`
}

// 权限请求没有必需的 session_id；关联来自固定流及原 tool_use_id 的工具声明。
// denied 仅是本地否定决定，写流没有独立回执，不能宣称客户端已处理或工具已退出。
type ClaudePermission struct {
	RequestID        string   `json:"request_id"`
	SessionID        string   `json:"session_id"`
	ToolUseID        string   `json:"tool_use_id"`
	ToolName         string   `json:"tool_name"`
	Digest           string   `json:"digest"`
	InputDigest      string   `json:"input_digest"`
	InputUUIDs       []string `json:"input_uuids"`
	PrimaryInputUUID string   `json:"primary_input_uuid"`
	State            string   `json:"state"`
	Cancelled        bool     `json:"cancelled"`
}

type ClaudeTool struct {
	SessionID        string   `json:"session_id"`
	ToolUseID        string   `json:"tool_use_id"`
	Name             string   `json:"name"`
	Digest           string   `json:"digest"`
	InputUUIDs       []string `json:"input_uuids"`
	PrimaryInputUUID string   `json:"primary_input_uuid"`
}
type ClaudeToolResult struct {
	SessionID string `json:"session_id"`
	ToolUseID string `json:"tool_use_id"`
	Digest    string `json:"digest"`
	IsError   *bool  `json:"is_error"`
}

// 客户端快照保留可空字段，金额是估算的十进制原值，不结算或分摊到单请求。
type ClaudeUsage struct {
	Scope                    string  `json:"scope"`
	InputTokens              *int64  `json:"input_tokens"`
	OutputTokens             *int64  `json:"output_tokens"`
	CacheCreationInputTokens *int64  `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64  `json:"cache_read_input_tokens"`
	CostUSD                  *string `json:"cost_usd"`
}
type ClaudeResult struct {
	UUID             string      `json:"uuid"`
	SessionID        string      `json:"session_id"`
	Digest           string      `json:"digest"`
	Subtype          string      `json:"subtype"`
	IsError          bool        `json:"is_error"`
	TerminalReason   string      `json:"terminal_reason"`
	InputUUIDs       []string    `json:"input_uuids"`
	PrimaryInputUUID string      `json:"primary_input_uuid"`
	RequestIDs       []string    `json:"request_ids"`
	Usage            ClaudeUsage `json:"usage"`
}

// 独立的 Claude 检查点仅含有界事实和指纹，不保存原文、命令、路径或账号响应。
// OpenState 是历史，本连接的初始化和会话核对状态不从它恢复。
type ClaudeCheckpoint struct {
	Key         ClaudeKey            `json:"key"`
	Revision    int64                `json:"revision"`
	SessionID   string               `json:"session_id"`
	OpenState   string               `json:"open_state"`
	Blocked     string               `json:"blocked"`
	Inputs      []ClaudeInputReceipt `json:"inputs"`
	Permissions []ClaudePermission   `json:"permissions"`
	Tools       []ClaudeTool         `json:"tools"`
	ToolResults []ClaudeToolResult   `json:"tool_results"`
	Results     []ClaudeResult       `json:"results"`
}

func (s ClaudeCheckpoint) input(id string) int {
	return slices.IndexFunc(s.Inputs, func(r ClaudeInputReceipt) bool { return r.Target.RequestID == id })
}
func (s ClaudeCheckpoint) inputUUID(id string) int {
	return slices.IndexFunc(s.Inputs, func(r ClaudeInputReceipt) bool { return r.UUID == id })
}
func validClaudeUUIDs(ids []string) bool {
	if len(ids) > 64 {
		return false
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if !validClaudeUUID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
func (u ClaudeUsage) Validate() error {
	if u.Scope != "session_snapshot" {
		return ErrClaudeProtocol
	}
	for _, n := range []*int64{u.InputTokens, u.OutputTokens, u.CacheCreationInputTokens, u.CacheReadInputTokens} {
		if n != nil && *n < 0 {
			return ErrClaudeProtocol
		}
	}
	if u.CostUSD != nil {
		value, err := claudeDecimal(*u.CostUSD)
		if err != nil || value != *u.CostUSD {
			return ErrClaudeProtocol
		}
	}
	return nil
}
func (s ClaudeCheckpoint) Validate() error {
	if s.Key.Validate() != nil || s.Revision < 0 || s.SessionID != "" && !validClaudeUUID(s.SessionID) ||
		!slices.Contains([]string{"", "pending", "confirmed", "failed"}, s.OpenState) ||
		!slices.Contains([]string{"", "protocol_invalid", "protocol_mismatch", "protocol_incompatible", "auth_conflict", "session_unavailable"}, s.Blocked) ||
		s.OpenState != "" && s.SessionID == "" {
		return ErrClaudeProtocol
	}
	for _, n := range []int{len(s.Inputs), len(s.Permissions), len(s.Tools), len(s.ToolResults), len(s.Results)} {
		if n > MaxClaudeRecords || s.SessionID == "" && n != 0 {
			return ErrClaudeProtocol
		}
	}
	seen, uuids := map[string]bool{}, map[string]bool{}
	for _, r := range s.Inputs {
		if !validUsageTarget(r.Target) || r.Target.Client != "claude" || ClaudeKeyFor(UsageRequest{Target: r.Target}) != s.Key ||
			r.SessionID != s.SessionID || !validClaudeUUID(r.UUID) || !slices.Contains([]string{"unknown", "accepted"}, r.Delivery) || seen[r.Target.RequestID] || uuids[r.UUID] {
			return ErrClaudeProtocol
		}
		seen[r.Target.RequestID], uuids[r.UUID] = true, true
	}
	seen = map[string]bool{}
	for _, a := range s.Permissions {
		if !validAlias(a.RequestID) || a.SessionID != s.SessionID || !validAlias(a.ToolUseID) || !validAlias(a.ToolName) ||
			!usageDigest.MatchString(a.Digest) || !usageDigest.MatchString(a.InputDigest) || !validClaudeUUIDs(a.InputUUIDs) || a.PrimaryInputUUID != "" && !validClaudeUUID(a.PrimaryInputUUID) ||
			!slices.Contains([]string{"pending", "denied", "cancelled"}, a.State) || a.State == "cancelled" && !a.Cancelled || seen[a.RequestID] {
			return ErrClaudeProtocol
		}
		seen[a.RequestID] = true
	}
	seen = map[string]bool{}
	for _, t := range s.Tools {
		if t.SessionID != s.SessionID || !validAlias(t.ToolUseID) || !validAlias(t.Name) || !usageDigest.MatchString(t.Digest) || !validClaudeUUIDs(t.InputUUIDs) || t.PrimaryInputUUID != "" && !validClaudeUUID(t.PrimaryInputUUID) || seen[t.ToolUseID] {
			return ErrClaudeProtocol
		}
		seen[t.ToolUseID] = true
	}
	seen = map[string]bool{}
	for _, r := range s.ToolResults {
		if r.SessionID != s.SessionID || !validAlias(r.ToolUseID) || !usageDigest.MatchString(r.Digest) || seen[r.ToolUseID] {
			return ErrClaudeProtocol
		}
		seen[r.ToolUseID] = true
	}
	seen = map[string]bool{}
	for _, r := range s.Results {
		key := r.UUID
		if key == "" {
			key = r.Digest
		}
		if r.SessionID != s.SessionID || r.UUID != "" && !validClaudeUUID(r.UUID) || !usageDigest.MatchString(r.Digest) ||
			!validAlias(r.Subtype) || r.TerminalReason != "" && !validAlias(r.TerminalReason) || !validClaudeUUIDs(r.InputUUIDs) || r.PrimaryInputUUID != "" && !validClaudeUUID(r.PrimaryInputUUID) || r.Usage.Validate() != nil || seen[key] || len(r.RequestIDs) > 65 {
			return ErrClaudeProtocol
		}
		seen[key] = true
		requests := map[string]bool{}
		for _, id := range r.RequestIDs {
			i := s.input(id)
			if i < 0 || requests[id] || !slices.Contains(r.InputUUIDs, s.Inputs[i].UUID) && r.PrimaryInputUUID != s.Inputs[i].UUID {
				return ErrClaudeProtocol
			}
			requests[id] = true
		}
	}
	return nil
}

func claudeInt(n *int64) *int64 {
	if n == nil {
		return nil
	}
	v := *n
	return &v
}
func (u ClaudeUsage) clone() ClaudeUsage {
	u.InputTokens, u.OutputTokens = claudeInt(u.InputTokens), claudeInt(u.OutputTokens)
	u.CacheCreationInputTokens, u.CacheReadInputTokens = claudeInt(u.CacheCreationInputTokens), claudeInt(u.CacheReadInputTokens)
	if u.CostUSD != nil {
		v := *u.CostUSD
		u.CostUSD = &v
	}
	return u
}
func (s ClaudeCheckpoint) Clone() ClaudeCheckpoint {
	s.Inputs, s.Permissions, s.Tools = slices.Clone(s.Inputs), slices.Clone(s.Permissions), slices.Clone(s.Tools)
	s.ToolResults, s.Results = slices.Clone(s.ToolResults), slices.Clone(s.Results)
	for i := range s.Permissions {
		s.Permissions[i].InputUUIDs = slices.Clone(s.Permissions[i].InputUUIDs)
	}
	for i := range s.Tools {
		s.Tools[i].InputUUIDs = slices.Clone(s.Tools[i].InputUUIDs)
	}
	for i := range s.ToolResults {
		s.ToolResults[i].IsError = cloneFlag(s.ToolResults[i].IsError)
	}
	for i := range s.Results {
		s.Results[i].InputUUIDs, s.Results[i].RequestIDs = slices.Clone(s.Results[i].InputUUIDs), slices.Clone(s.Results[i].RequestIDs)
		s.Results[i].Usage = s.Results[i].Usage.clone()
	}
	return s
}

type ClaudeJournal interface {
	LoadClaude(context.Context, ClaudeKey) (ClaudeCheckpoint, error)
	SaveClaude(context.Context, UsageRequest, ClaudeCheckpoint, string) (ClaudeCheckpoint, error)
}
type ClaudeOptions struct {
	Request     UsageRequest
	Observation *Observation // 复用 T025 受信、脱敏观测，不读真实环境或凭据。
	Stream      ClaudeStream
	Journal     ClaudeJournal
}
type ClaudeEvent struct {
	Kind       string              `json:"kind"`
	SessionID  string              `json:"session_id,omitempty"`
	Receipt    *ClaudeInputReceipt `json:"receipt,omitempty"`
	Permission *ClaudePermission   `json:"permission,omitempty"`
	Tool       *ClaudeTool         `json:"tool,omitempty"`
	ToolResult *ClaudeToolResult   `json:"tool_result,omitempty"`
	Result     *ClaudeResult       `json:"result,omitempty"`
}
type Claude struct {
	mu, writeMu, readMu sync.Mutex
	request             UsageRequest
	stream              ClaudeStream
	journal             ClaudeJournal
	conn                ClaudeConnection
	state               ClaudeCheckpoint
	phase, initID       string
	authClass           string
	confirmed           bool
	initialized         bool
}

func NewClaude(ctx context.Context, o ClaudeOptions) (*Claude, error) {
	if o.Stream == nil || o.Journal == nil || o.Request.Validate() != nil || o.Request.Target.Client != "claude" {
		return nil, ErrUsageIdentity
	}
	conn := o.Stream.Connection()
	if _, err := conn.Args(); err != nil {
		return nil, err
	}
	check, err := Inspect(o.Request.Binding.target(), o.Request.Binding.Profile, o.Observation)
	if err != nil || check.Status != "observed" || o.Observation == nil {
		return nil, ErrClaudeAuth
	}
	if o.Observation.ClientVersion != conn.ClientVersion {
		return nil, ErrClaudeIncompatible
	}
	key := ClaudeKeyFor(o.Request)
	state, err := o.Journal.LoadClaude(ctx, key)
	if err != nil {
		return nil, err
	}
	if state.Key != key || state.Validate() != nil {
		return nil, ErrClaudeProtocol
	}
	if state.SessionID != "" && state.SessionID != conn.SessionID || state.Revision > 0 && !conn.Resume {
		return nil, ErrClaudeMismatch
	}
	r := o.Request
	r.Binding.Profile.Routes, r.Binding.Profile.Forwarded = slices.Clone(r.Binding.Profile.Routes), cloneFlag(r.Binding.Profile.Forwarded)
	return &Claude{request: r, stream: o.Stream, journal: o.Journal, conn: conn, state: state.Clone(), phase: "new", authClass: o.Observation.AuthClass}, nil
}
func (c *Claude) Snapshot() ClaudeCheckpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Clone()
}
func (c *Claude) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "provider.Claude") }
func ClaudeInputFingerprint(text string) string {
	data, _ := json.Marshal([]any{"claude-text-v1", text})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func claudeNewUUID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrClaudeProtocol
	}
	b[6], b[8] = b[6]&15|64, b[8]&63|128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
func claudeFrameBytes(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
func (c *Claude) save(ctx context.Context, r UsageRequest, next ClaudeCheckpoint, action string) error {
	if err := next.Validate(); err != nil {
		c.phase = "failed"
		return err
	}
	saved, err := c.journal.SaveClaude(ctx, r, next, action)
	if err != nil {
		c.phase = "failed"
		return err
	}
	if saved.Key != next.Key || saved.Revision < next.Revision || saved.Validate() != nil {
		c.phase = "failed"
		return ErrClaudeProtocol
	}
	c.state = saved.Clone()
	return nil
}
func (c *Claude) send(ctx context.Context, data []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.mu.Lock()
	failed := c.phase == "failed" || c.phase == "disconnected" || c.state.Blocked != ""
	c.mu.Unlock()
	if failed {
		return ErrClaudeUnknown
	}
	if err := c.stream.Send(ctx, data); err != nil {
		c.mu.Lock()
		c.phase = "disconnected"
		c.mu.Unlock()
		return errors.Join(ErrClaudeUnknown, ctx.Err())
	}
	return nil
}
func (c *Claude) Initialize(ctx context.Context) error {
	c.mu.Lock()
	if c.phase != "new" || c.state.Blocked != "" {
		c.mu.Unlock()
		return ErrClaudeProtocol
	}
	next := c.state.Clone()
	next.SessionID = c.conn.SessionID
	if next.OpenState == "" {
		next.OpenState = "pending"
	}
	if err := c.save(ctx, c.request, next, "initialize"); err != nil {
		c.mu.Unlock()
		return err
	}
	c.phase, c.initID = "initializing", "claude-"+rand.Text()
	data := claudeFrameBytes(map[string]any{"type": "control_request", "request_id": c.initID, "request": map[string]any{"subtype": "initialize", "hooks": nil}})
	c.mu.Unlock()
	return c.send(ctx, data)
}

// 完整帧先在事务外解析。重复键、大小写别名、非法 UTF-8 和第二份 JSON 均拒绝。
func validateClaudeJSON(data []byte) error {
	if len(data) > MaxClaudeFrameBytes || !utf8.Valid(data) {
		return ErrClaudeProtocol
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value func(int) error
	value = func(depth int) error {
		if depth > 32 {
			return ErrClaudeProtocol
		}
		token, err := d.Token()
		if err != nil {
			return ErrClaudeProtocol
		}
		switch token {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				token, err = d.Token()
				key, ok := token.(string)
				if err != nil || !ok || seen[key] {
					return ErrClaudeProtocol
				}
				for _, name := range []string{"type", "subtype", "session_id", "uuid", "request_id", "request", "response", "error", "message", "role", "content", "parent_tool_use_id", "tool_use_id", "tool_name", "input", "id", "name", "agent_id", "is_error", "user_message_uuid", "user_message_uuids", "total_cost_usd", "usage", "input_tokens", "output_tokens", "cache_creation_input_tokens", "cache_read_input_tokens", "terminal_reason", "apiKeySource", "claude_code_version", "permissionMode"} {
					if key != name && strings.EqualFold(key, name) {
						return ErrClaudeProtocol
					}
				}
				seen[key] = true
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = d.Token(); err != nil || token != json.Delim('}') {
				return ErrClaudeProtocol
			}
		case json.Delim('['):
			for d.More() {
				if err = value(depth + 1); err != nil {
					return err
				}
			}
			if token, err = d.Token(); err != nil || token != json.Delim(']') {
				return ErrClaudeProtocol
			}
		case json.Delim('}'), json.Delim(']'):
			return ErrClaudeProtocol
		}
		return nil
	}
	if err := value(0); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return ErrClaudeProtocol
	}
	return nil
}
func claudeFields(data json.RawMessage) (map[string]json.RawMessage, error) {
	data = bytes.TrimSpace(data)
	var fields map[string]json.RawMessage
	if len(data) == 0 || data[0] != '{' || json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, ErrClaudeProtocol
	}
	return fields, nil
}
func claudeString(fields map[string]json.RawMessage, name string, required bool) (string, error) {
	raw := fields[name]
	if missingManagedField(raw) {
		if required {
			return "", ErrClaudeProtocol
		}
		return "", nil
	}
	var value string
	if json.Unmarshal(raw, &value) != nil || required && value == "" {
		return "", ErrClaudeProtocol
	}
	return value, nil
}
func claudeCanonical(data json.RawMessage) (string, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value any
	if err := d.Decode(&value); err != nil {
		return "", ErrClaudeProtocol
	}
	canonical, err := json.Marshal(value)
	if err != nil {
		return "", ErrClaudeProtocol
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
func claudeDecimal(value string) (string, error) {
	if len(value) == 0 || len(value) > 128 || strings.HasPrefix(value, "-") || !json.Valid([]byte(value)) {
		return "", ErrClaudeProtocol
	}
	var n any
	d := json.NewDecoder(strings.NewReader(value))
	d.UseNumber()
	if d.Decode(&n) != nil {
		return "", ErrClaudeProtocol
	}
	if _, ok := n.(json.Number); !ok {
		return "", ErrClaudeProtocol
	}
	r, ok := new(big.Rat).SetString(value)
	if !ok || r.Sign() < 0 {
		return "", ErrClaudeProtocol
	}
	mantissa, exponent, scale := strings.ToLower(value), 0, 0
	if i := strings.IndexByte(mantissa, 'e'); i >= 0 {
		var err error
		exponent, err = strconv.Atoi(mantissa[i+1:])
		if err != nil || exponent < -128 || exponent > 128 {
			return "", ErrClaudeProtocol
		}
		mantissa = mantissa[:i]
	}
	if i := strings.IndexByte(mantissa, '.'); i >= 0 {
		scale = len(mantissa) - i - 1
	}
	scale = max(0, scale-exponent)
	if scale > 128 {
		return "", ErrClaudeProtocol
	}
	result := r.FloatString(scale)
	if strings.ContainsRune(result, '.') {
		result = strings.TrimRight(strings.TrimRight(result, "0"), ".")
	}
	return result, nil
}
func claudeUsage(fields map[string]json.RawMessage) (ClaudeUsage, error) {
	u := ClaudeUsage{Scope: "session_snapshot"}
	if raw := fields["total_cost_usd"]; !missingManagedField(raw) {
		value, err := claudeDecimal(string(raw))
		if err != nil {
			return u, err
		}
		u.CostUSD = &value
	}
	if raw := fields["usage"]; !missingManagedField(raw) {
		values, err := claudeFields(raw)
		if err != nil {
			return u, err
		}
		for _, item := range []struct {
			name string
			out  **int64
		}{{"input_tokens", &u.InputTokens}, {"output_tokens", &u.OutputTokens}, {"cache_creation_input_tokens", &u.CacheCreationInputTokens}, {"cache_read_input_tokens", &u.CacheReadInputTokens}} {
			if raw := values[item.name]; !missingManagedField(raw) {
				var n int64
				if json.Unmarshal(raw, &n) != nil || n < 0 {
					return u, ErrClaudeProtocol
				}
				*item.out = &n
			}
		}
	}
	return u, nil
}
func claudeInputUUIDs(fields map[string]json.RawMessage) ([]string, error) {
	primary, err := claudeString(fields, "user_message_uuid", false)
	if err != nil || primary != "" && !validClaudeUUID(primary) {
		return nil, ErrClaudeProtocol
	}
	if raw := fields["user_message_uuids"]; !missingManagedField(raw) {
		var ids []string
		if json.Unmarshal(raw, &ids) != nil || !validClaudeUUIDs(ids) {
			return nil, ErrClaudeProtocol
		}
		if primary != "" && len(ids) > 0 && len(ids) < 64 && !slices.Contains(ids, primary) {
			return nil, ErrClaudeMismatch
		}
		return ids, nil // 完整或截断的列表按原值保存，不拿单个“最近”值补齐。
	}
	if primary != "" {
		return []string{primary}, nil
	}
	return nil, nil
}

func (c *Claude) block(ctx context.Context, cause error) error {
	c.phase = "failed"
	next := c.state.Clone()
	if next.SessionID == "" {
		next.SessionID, next.OpenState = c.conn.SessionID, "pending"
	}
	if next.Blocked == "" {
		next.Blocked = "protocol_mismatch"
		switch {
		case errors.Is(cause, ErrClaudeProtocol):
			next.Blocked = "protocol_invalid"
		case errors.Is(cause, ErrClaudeIncompatible):
			next.Blocked = "protocol_incompatible"
		case errors.Is(cause, ErrClaudeAuth):
			next.Blocked = "auth_conflict"
		case errors.Is(cause, ErrClaudeUnavailable):
			next.Blocked, next.OpenState = "session_unavailable", "failed"
		}
	}
	if err := c.save(ctx, c.request, next, "blocked"); err != nil {
		return err
	}
	return cause
}
func (c *Claude) Receive(ctx context.Context) (ClaudeEvent, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	data, err := c.stream.Receive(ctx)
	if err != nil {
		c.mu.Lock()
		c.phase = "disconnected"
		c.mu.Unlock()
		return ClaudeEvent{}, errors.Join(ErrClaudeUnknown, ctx.Err())
	}
	parseErr := validateClaudeJSON(data)
	fields, fieldErr := claudeFields(data)
	c.mu.Lock()
	defer c.mu.Unlock()
	if parseErr != nil || fieldErr != nil {
		return ClaudeEvent{}, c.block(ctx, ErrClaudeProtocol)
	}
	if c.state.Blocked != "" {
		return ClaudeEvent{}, ErrClaudeMismatch
	}
	next := c.state.Clone()
	event, err := c.handle(fields, &next)
	if err != nil {
		return ClaudeEvent{}, c.block(ctx, err)
	}
	r := c.request
	if event.Receipt != nil {
		r.Target = event.Receipt.Target
	} else if event.Result != nil && len(event.Result.RequestIDs) == 1 {
		r.Target = next.Inputs[next.input(event.Result.RequestIDs[0])].Target
	} else if event.Permission != nil && len(event.Permission.InputUUIDs) == 1 {
		if i := next.inputUUID(event.Permission.InputUUIDs[0]); i >= 0 {
			r.Target = next.Inputs[i].Target
		}
	}
	if err := c.save(ctx, r, next, "event"); err != nil {
		return ClaudeEvent{}, err
	}
	return event, nil
}

func (c *Claude) handle(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	kind, err := claudeString(fields, "type", true)
	if err != nil || fields["jsonrpc"] != nil || fields["method"] != nil || fields["params"] != nil || fields["threadId"] != nil || fields["turnId"] != nil {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	if c.phase == "new" {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	if raw := fields["session_id"]; raw != nil {
		id, err := claudeString(fields, "session_id", true)
		if err != nil || !validClaudeUUID(id) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		if id != c.conn.SessionID {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
	}
	switch kind {
	case "control_response":
		response, err := claudeFields(fields["response"])
		if err != nil {
			return ClaudeEvent{}, err
		}
		id, err := claudeString(response, "request_id", true)
		if err != nil || !validAlias(id) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		if c.phase != "initializing" || id != c.initID {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
		subtype, err := claudeString(response, "subtype", true)
		if err != nil {
			return ClaudeEvent{}, err
		}
		if subtype == "error" {
			if response["response"] != nil {
				return ClaudeEvent{}, ErrClaudeProtocol
			}
			if _, err := claudeString(response, "error", true); err != nil {
				return ClaudeEvent{}, err
			}
			return ClaudeEvent{}, ErrClaudeUnavailable
		}
		if subtype != "success" || response["response"] == nil || response["error"] != nil {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		if !missingManagedField(response["response"]) {
			if _, err := claudeFields(response["response"]); err != nil {
				return ClaudeEvent{}, err
			}
		}
		c.phase, c.initialized = "initialized", true
		return ClaudeEvent{Kind: "initialized", SessionID: c.conn.SessionID}, nil
	case "control_request":
		return c.permission(fields, s)
	case "control_cancel_request":
		id, err := claudeString(fields, "request_id", true)
		if err != nil || !validAlias(id) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		i := slices.IndexFunc(s.Permissions, func(a ClaudePermission) bool { return a.RequestID == id })
		if i < 0 {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
		a := &s.Permissions[i]
		a.Cancelled = true
		if a.State == "pending" {
			a.State = "cancelled"
		}
		return ClaudeEvent{Kind: "permission_cancelled", SessionID: s.SessionID, Permission: a}, nil
	case "system":
		subtype, err := claudeString(fields, "subtype", true)
		if err != nil {
			return ClaudeEvent{}, err
		}
		if subtype == "init" {
			return c.session(fields, s)
		}
		if subtype == "conversation_reset" {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
	case "conversation_reset":
		return ClaudeEvent{}, ErrClaudeMismatch
	case "auth_status":
		return ClaudeEvent{}, ErrClaudeAuth
	case "user", "assistant", "result":
		if !c.initialized || fields["session_id"] == nil {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		parent, err := claudeString(fields, "parent_tool_use_id", false)
		if err != nil {
			return ClaudeEvent{}, err
		}
		if parent != "" {
			return ClaudeEvent{}, ErrClaudeIncompatible
		}
		if kind == "user" {
			return c.user(fields, s)
		}
		if kind == "assistant" {
			return c.assistant(fields, s)
		}
		return c.result(fields, s)
	}
	return ClaudeEvent{Kind: "ignored"}, nil
}

func (c *Claude) session(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	id, err := claudeString(fields, "session_id", true)
	if err != nil || id != c.conn.SessionID {
		return ClaudeEvent{}, ErrClaudeMismatch
	}
	version, err := claudeString(fields, "claude_code_version", true)
	if err != nil || version != ClaudeProtocolVersion {
		return ClaudeEvent{}, ErrClaudeIncompatible
	}
	source, err := claudeString(fields, "apiKeySource", true)
	if err != nil || source == "apiKeyHelper" {
		return ClaudeEvent{}, ErrClaudeAuth
	}
	if source != "none" && (c.authClass != "api_key" || source != "ANTHROPIC_API_KEY" && source != "/login managed key") ||
		source == "none" && c.authClass == "api_key" {
		return ClaudeEvent{}, ErrClaudeAuth
	}
	mode, err := claudeString(fields, "permissionMode", true)
	if err != nil || !slices.Contains([]string{"default", "plan", "dontAsk"}, mode) {
		return ClaudeEvent{}, ErrClaudeIncompatible
	}
	c.confirmed, s.OpenState = true, "confirmed"
	return ClaudeEvent{Kind: "session_ready", SessionID: s.SessionID}, nil
}

func (c *Claude) user(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	message, err := claudeFields(fields["message"])
	if err != nil {
		return ClaudeEvent{}, err
	}
	role, err := claudeString(message, "role", true)
	if err != nil || role != "user" {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	var text string
	raw := message["content"]
	if json.Unmarshal(raw, &text) != nil {
		var blocks []json.RawMessage
		if missingManagedField(raw) || json.Unmarshal(raw, &blocks) != nil || len(blocks) == 0 || len(blocks) > MaxClaudeRecords {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		var event ClaudeEvent
		for _, raw := range blocks {
			block, err := claudeFields(raw)
			if err != nil {
				return ClaudeEvent{}, err
			}
			kind, err := claudeString(block, "type", true)
			if err != nil {
				return ClaudeEvent{}, err
			}
			if kind == "text" && len(blocks) == 1 {
				text, err = claudeString(block, "text", false)
				if err != nil {
					return ClaudeEvent{}, err
				}
				break
			}
			if kind != "tool_result" {
				return ClaudeEvent{}, ErrClaudeIncompatible
			}
			id, err := claudeString(block, "tool_use_id", true)
			if err != nil || !validAlias(id) {
				return ClaudeEvent{}, ErrClaudeProtocol
			}
			if !slices.ContainsFunc(s.Tools, func(t ClaudeTool) bool { return t.ToolUseID == id }) {
				return ClaudeEvent{}, ErrClaudeMismatch
			}
			digest, err := claudeCanonical(raw)
			if err != nil {
				return ClaudeEvent{}, err
			}
			r := ClaudeToolResult{SessionID: s.SessionID, ToolUseID: id, Digest: digest}
			if raw := block["is_error"]; !missingManagedField(raw) {
				var flag bool
				if json.Unmarshal(raw, &flag) != nil {
					return ClaudeEvent{}, ErrClaudeProtocol
				}
				r.IsError = &flag
			}
			i := slices.IndexFunc(s.ToolResults, func(r ClaudeToolResult) bool { return r.ToolUseID == id })
			if i < 0 {
				s.ToolResults = append(s.ToolResults, r)
			} else if s.ToolResults[i].Digest != digest {
				return ClaudeEvent{}, ErrClaudeMismatch
			}
			event = ClaudeEvent{Kind: "tool_result", SessionID: s.SessionID, ToolResult: &r}
		}
		if event.Kind != "" {
			return event, nil // 工具声明绝不作为输入回显或真实命令终态。
		}
	}
	uuid, err := claudeString(fields, "uuid", false)
	if err != nil || uuid != "" && !validClaudeUUID(uuid) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	i := s.inputUUID(uuid)
	if uuid == "" || i < 0 {
		return ClaudeEvent{Kind: "input_unmatched", SessionID: s.SessionID}, nil
	}
	r := &s.Inputs[i]
	if r.Target.Fingerprint != ClaudeInputFingerprint(text) {
		return ClaudeEvent{}, ErrClaudeMismatch
	}
	r.Delivery = "accepted"
	return ClaudeEvent{Kind: "input_receipt", SessionID: s.SessionID, Receipt: r}, nil
}

func (c *Claude) assistant(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	message, err := claudeFields(fields["message"])
	if err != nil {
		return ClaudeEvent{}, err
	}
	role, err := claudeString(message, "role", true)
	if err != nil || role != "assistant" {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	var blocks []json.RawMessage
	if missingManagedField(message["content"]) || json.Unmarshal(message["content"], &blocks) != nil || len(blocks) > MaxClaudeRecords {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	ids, err := claudeInputUUIDs(fields)
	if err != nil {
		return ClaudeEvent{}, err
	}
	primary, _ := claudeString(fields, "user_message_uuid", false)
	event := ClaudeEvent{Kind: "assistant", SessionID: s.SessionID}
	for _, raw := range blocks {
		block, err := claudeFields(raw)
		if err != nil {
			return ClaudeEvent{}, err
		}
		kind, err := claudeString(block, "type", true)
		if err != nil {
			return ClaudeEvent{}, err
		}
		if kind != "tool_use" {
			continue // 文本、推理和其他内容不产生执行或业务事实，不保存原文。
		}
		id, err := claudeString(block, "id", true)
		if err != nil || !validAlias(id) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		name, err := claudeString(block, "name", true)
		if err != nil || !validAlias(name) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		if _, err := claudeFields(block["input"]); err != nil {
			return ClaudeEvent{}, err
		}
		digest, err := claudeCanonical(block["input"])
		if err != nil {
			return ClaudeEvent{}, err
		}
		t := ClaudeTool{SessionID: s.SessionID, ToolUseID: id, Name: name, Digest: digest, InputUUIDs: slices.Clone(ids), PrimaryInputUUID: primary}
		i := slices.IndexFunc(s.Tools, func(t ClaudeTool) bool { return t.ToolUseID == id })
		if i < 0 {
			s.Tools = append(s.Tools, t)
		} else {
			old := s.Tools[i]
			if old.Name != name || old.Digest != digest || len(old.InputUUIDs) != 0 && len(ids) != 0 && !slices.Equal(old.InputUUIDs, ids) ||
				old.PrimaryInputUUID != "" && primary != "" && old.PrimaryInputUUID != primary {
				return ClaudeEvent{}, ErrClaudeMismatch
			}
			if len(t.InputUUIDs) == 0 {
				t.InputUUIDs = slices.Clone(old.InputUUIDs)
			}
			if t.PrimaryInputUUID == "" {
				t.PrimaryInputUUID = old.PrimaryInputUUID
			}
			s.Tools[i] = t
		}
		for j := range s.Permissions {
			a := &s.Permissions[j]
			if a.ToolUseID != id {
				continue
			}
			if a.InputDigest != digest || a.ToolName != name {
				return ClaudeEvent{}, ErrClaudeMismatch
			}
			a.InputUUIDs = slices.Clone(t.InputUUIDs)
			a.PrimaryInputUUID = t.PrimaryInputUUID
		}
		event.Kind, event.Tool = "tool", &t
	}
	return event, nil
}

func (c *Claude) permission(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	id, err := claudeString(fields, "request_id", true)
	if err != nil || !validAlias(id) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	request, err := claudeFields(fields["request"])
	if err != nil {
		return ClaudeEvent{}, err
	}
	if request["session_id"] != nil {
		session, err := claudeString(request, "session_id", true)
		if err != nil || !validClaudeUUID(session) {
			return ClaudeEvent{}, ErrClaudeProtocol
		}
		if session != c.conn.SessionID {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
	}
	subtype, err := claudeString(request, "subtype", true)
	if err != nil {
		return ClaudeEvent{}, err
	}
	agent, err := claudeString(request, "agent_id", false)
	if err != nil {
		return ClaudeEvent{}, err
	}
	if subtype != "can_use_tool" || agent != "" {
		return ClaudeEvent{}, ErrClaudeIncompatible
	}
	toolID, err := claudeString(request, "tool_use_id", true)
	if err != nil || !validAlias(toolID) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	name, err := claudeString(request, "tool_name", true)
	if err != nil || !validAlias(name) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	if _, err := claudeFields(request["input"]); err != nil {
		return ClaudeEvent{}, err
	}
	digest, err := claudeCanonical(fields["request"])
	if err != nil {
		return ClaudeEvent{}, err
	}
	inputDigest, err := claudeCanonical(request["input"])
	if err != nil {
		return ClaudeEvent{}, err
	}
	a := ClaudePermission{RequestID: id, SessionID: s.SessionID, ToolUseID: toolID, ToolName: name, Digest: digest, InputDigest: inputDigest, State: "pending"}
	if i := slices.IndexFunc(s.Tools, func(t ClaudeTool) bool { return t.ToolUseID == toolID }); i >= 0 {
		t := s.Tools[i]
		if t.Name != name || t.Digest != inputDigest {
			return ClaudeEvent{}, ErrClaudeMismatch
		}
		a.InputUUIDs = slices.Clone(t.InputUUIDs)
		a.PrimaryInputUUID = t.PrimaryInputUUID
	}
	i := slices.IndexFunc(s.Permissions, func(a ClaudePermission) bool { return a.RequestID == id })
	if i < 0 {
		s.Permissions = append(s.Permissions, a)
	} else if s.Permissions[i].Digest != digest || s.Permissions[i].ToolUseID != toolID || s.Permissions[i].ToolName != name {
		return ClaudeEvent{}, ErrClaudeMismatch
	} else {
		a = s.Permissions[i] // 重投保留否定或取消决定，不重新进入 pending。
	}
	return ClaudeEvent{Kind: "permission", SessionID: s.SessionID, Permission: &a}, nil
}

func (c *Claude) result(fields map[string]json.RawMessage, s *ClaudeCheckpoint) (ClaudeEvent, error) {
	r := ClaudeResult{SessionID: s.SessionID}
	var err error
	r.UUID, err = claudeString(fields, "uuid", false)
	if err != nil || r.UUID != "" && !validClaudeUUID(r.UUID) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	r.Subtype, err = claudeString(fields, "subtype", true)
	if err != nil || !validAlias(r.Subtype) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	if missingManagedField(fields["is_error"]) || json.Unmarshal(fields["is_error"], &r.IsError) != nil {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	r.TerminalReason, err = claudeString(fields, "terminal_reason", false)
	if err != nil || r.TerminalReason != "" && !validAlias(r.TerminalReason) {
		return ClaudeEvent{}, ErrClaudeProtocol
	}
	r.InputUUIDs, err = claudeInputUUIDs(fields)
	if err != nil {
		return ClaudeEvent{}, err
	}
	r.PrimaryInputUUID, _ = claudeString(fields, "user_message_uuid", false)
	r.Usage, err = claudeUsage(fields)
	if err != nil {
		return ClaudeEvent{}, err
	}
	// 只按显式 UUID 映射已有原请求，未知或缺失不归到最近输入；不改变接收状态。
	ids := slices.Clone(r.InputUUIDs)
	if r.PrimaryInputUUID != "" && !slices.Contains(ids, r.PrimaryInputUUID) {
		ids = append(ids, r.PrimaryInputUUID)
	}
	for _, uuid := range ids {
		if i := s.inputUUID(uuid); i >= 0 {
			r.RequestIDs = append(r.RequestIDs, s.Inputs[i].Target.RequestID)
		}
	}
	fact := r
	fact.RequestIDs = nil
	r.Digest, err = claudeCanonical(claudeFrameBytes(fact))
	if err != nil {
		return ClaudeEvent{}, err
	}
	i := slices.IndexFunc(s.Results, func(old ClaudeResult) bool {
		return r.UUID != "" && old.UUID == r.UUID || r.UUID == "" && old.UUID == "" && old.Digest == r.Digest
	})
	if i < 0 {
		s.Results = append(s.Results, r)
	} else if s.Results[i].Digest != r.Digest {
		return ClaudeEvent{}, ErrClaudeMismatch
	} else {
		r = s.Results[i]
	}
	return ClaudeEvent{Kind: "result", SessionID: s.SessionID, Result: &r}, nil
}

// DeliverInput 先落原身份和 unknown，再交给显式流；不提供最终模型出口或费用许可。
func (c *Claude) DeliverInput(ctx context.Context, r UsageRequest, text string) (ClaudeInputReceipt, error) {
	if r.Validate() != nil || ClaudeKeyFor(r) != ClaudeKeyFor(c.request) || r.Target.Client != "claude" ||
		!reflect.DeepEqual(r.Binding.Profile, c.request.Binding.Profile) || !utf8.ValidString(text) || strings.TrimSpace(text) == "" ||
		strings.ContainsRune(text, 0) || len(text) > 32<<10 || r.Target.Fingerprint != ClaudeInputFingerprint(text) {
		return ClaudeInputReceipt{}, ErrUsageIdentity
	}
	receipt, data, err := c.prepareInput(ctx, r, text)
	if err != nil || data == nil {
		return receipt, err
	}
	if err = c.send(ctx, data); err != nil {
		return receipt, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state.Inputs[c.state.input(r.Target.RequestID)], nil
}
func (c *Claude) prepareInput(ctx context.Context, r UsageRequest, text string) (ClaudeInputReceipt, []byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state.Blocked != "" {
		return ClaudeInputReceipt{}, nil, ErrClaudeMismatch
	}
	if i := c.state.input(r.Target.RequestID); i >= 0 {
		old := c.state.Inputs[i]
		if old.Target != r.Target {
			return ClaudeInputReceipt{}, nil, ErrUsageIdentity
		}
		if err := c.save(ctx, r, c.state.Clone(), "recheck"); err != nil {
			return old, nil, err
		}
		if old.Delivery == "unknown" {
			return old, nil, ErrClaudeUnknown
		}
		return old, nil, nil
	}
	if c.phase != "initialized" || !c.confirmed && (c.conn.Resume || len(c.state.Inputs) != 0) {
		return ClaudeInputReceipt{}, nil, ErrClaudeProtocol
	}
	if slices.ContainsFunc(c.state.Inputs, func(r ClaudeInputReceipt) bool { return r.Delivery == "unknown" }) {
		return ClaudeInputReceipt{}, nil, ErrClaudeUnknown
	}
	uuid, err := claudeNewUUID()
	if err != nil {
		return ClaudeInputReceipt{}, nil, err
	}
	data := claudeFrameBytes(map[string]any{"type": "user", "uuid": uuid, "session_id": c.conn.SessionID, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": text}})
	if len(data) > MaxClaudeFrameBytes {
		return ClaudeInputReceipt{}, nil, ErrClaudeProtocol
	}
	receipt := ClaudeInputReceipt{Target: r.Target, UUID: uuid, SessionID: c.conn.SessionID, Delivery: "unknown"}
	next := c.state.Clone()
	next.Inputs = append(next.Inputs, receipt)
	if err := c.save(ctx, r, next, "input"); err != nil {
		return ClaudeInputReceipt{}, nil, err
	}
	return receipt, data, nil
}

// 默认协议没有可靠的历史查询请求；核对只读取原检查点并等待原回显，不发探测输入。
func (c *Claude) ReconcileInput(ctx context.Context, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := c.state.input(requestID)
	if i < 0 {
		return ErrUsageIdentity
	}
	r := UsageRequest{Target: c.state.Inputs[i].Target, Binding: c.request.Binding}
	if err := c.save(ctx, r, c.state.Clone(), "recheck"); err != nil {
		return err
	}
	if c.state.Blocked != "" || c.state.Inputs[i].Delivery == "unknown" {
		return ErrClaudeUnknown
	}
	return nil
}

func (c *Claude) ReplyPermission(ctx context.Context, requestID, decision string) error {
	c.mu.Lock()
	if decision != "deny" || !validAlias(requestID) {
		c.mu.Unlock()
		return ErrClaudePermission
	}
	if c.phase != "initialized" || !c.confirmed || c.state.Blocked != "" {
		c.mu.Unlock()
		return ErrClaudeProtocol
	}
	next := c.state.Clone()
	i := slices.IndexFunc(next.Permissions, func(a ClaudePermission) bool { return a.RequestID == requestID })
	if i < 0 || next.Permissions[i].Cancelled {
		c.mu.Unlock()
		return ErrClaudePermission
	}
	a := &next.Permissions[i]
	ids := slices.Clone(a.InputUUIDs)
	if a.PrimaryInputUUID != "" && !slices.Contains(ids, a.PrimaryInputUUID) {
		ids = append(ids, a.PrimaryInputUUID)
	}
	tool := slices.IndexFunc(next.Tools, func(t ClaudeTool) bool { return t.ToolUseID == a.ToolUseID })
	if tool < 0 || next.Tools[tool].Digest != a.InputDigest || next.Tools[tool].Name != a.ToolName || next.Tools[tool].PrimaryInputUUID != a.PrimaryInputUUID || len(ids) == 0 ||
		slices.ContainsFunc(ids, func(id string) bool { i := next.inputUUID(id); return i < 0 || next.Inputs[i].Delivery != "accepted" }) {
		c.mu.Unlock()
		return ErrClaudePermission
	}
	r := c.request
	if len(ids) == 1 {
		r.Target = next.Inputs[next.inputUUID(ids[0])].Target
	}
	if a.State == "denied" {
		err := c.save(ctx, r, next, "recheck")
		c.mu.Unlock()
		return err
	}
	a.State = "denied"
	if err := c.save(ctx, r, next, "permission_reply"); err != nil {
		c.mu.Unlock()
		return err
	}
	data := claudeFrameBytes(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": requestID,
		"response": map[string]any{"behavior": "deny", "message": "此请求未取得 Sovra 工具许可。"}}})
	c.mu.Unlock()
	return c.send(ctx, data)
}
