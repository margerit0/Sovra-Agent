package provider_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"sovra/internal/provider"
)

const desktopCodexVersion = "0.179.0-alpha.5.1"

// 夹具来自固定程序的公开默认声明；消息、身份、路径及输入全部为合成值。
type desktopObject struct {
	Required   []string            `json:"required"`
	Properties []string            `json:"properties"`
	Types      map[string][]string `json:"types"`
}

type desktopContract struct {
	Version      string                   `json:"version"`
	Archive      string                   `json:"archive_sha256"`
	Schemas      map[string]string        `json:"schema_sha256"`
	Objects      map[string]desktopObject `json:"objects"`
	Reviewers    []string                 `json:"reviewers"`
	TurnStatuses []string                 `json:"turn_statuses"`
}

func desktopFixture(t *testing.T) desktopContract {
	t.Helper()
	data, err := os.ReadFile("testdata/codex_desktop_default.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture desktopContract
	if json.Unmarshal(data, &fixture) != nil || fixture.Version != desktopCodexVersion ||
		fixture.Archive != "247558071a3cbbfa5ff5332f122396919fe50bac2d733489b50e8e8c9dfb0400" ||
		fixture.Schemas["ClientRequest.json"] != "7cd844aed36deb8cf1692e6a7b826ecfa831837297ce1f83f408976c4e849141" ||
		!slices.Contains(fixture.Reviewers, "user") || !slices.Contains(fixture.Reviewers, "auto_review") {
		t.Fatal("默认声明来源或人工审查枚举不符")
	}
	return fixture
}

func desktopJSON(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// 独立声明检查只验证实际使用的对象字段及标量类型；不冒充完整 Schema 引擎。
func desktopObjectMatches(t *testing.T, fixture desktopContract, name string, data []byte) {
	t.Helper()
	spec, ok := fixture.Objects[name]
	if !ok {
		t.Fatal("声明对象缺失", name)
	}
	var object map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&object) != nil || object == nil {
		t.Fatal("协议对象无效", name)
	}
	for _, field := range spec.Required {
		if _, ok := object[field]; !ok {
			t.Fatal("缺少原声明必需字段", name, field)
		}
	}
	for field, value := range object {
		if !slices.Contains(spec.Properties, field) {
			t.Fatal("使用未声明字段", name, field)
		}
		allowed := spec.Types[field]
		if len(allowed) == 0 {
			continue
		}
		kind := "null"
		switch v := value.(type) {
		case string:
			kind = "string"
		case bool:
			kind = "boolean"
		case json.Number:
			kind = "number"
			if !strings.ContainsAny(v.String(), ".eE") {
				kind = "integer"
			}
		case []any:
			kind = "array"
		case map[string]any:
			kind = "object"
		}
		if !slices.Contains(allowed, kind) && !(kind == "integer" && slices.Contains(allowed, "number")) {
			t.Fatal("原声明字段类型不符", name, field, kind, allowed)
		}
	}
}

func desktopNew(t *testing.T, version string, memory *codexMemory) (*provider.Codex, *codexStream, provider.UsageRequest) {
	t.Helper()
	r := codexRequest(t, "desktop-original", "修复登录")
	s := newCodexStream()
	c, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: r, ClientVersion: version, Stream: s, Journal: memory})
	if err != nil {
		t.Fatalf("有效精确版本被拒绝：%s：%v", version, err)
	}
	return c, s, r
}

func desktopInitialize(t *testing.T, fixture desktopContract, c *provider.Codex, stream *codexStream) {
	t.Helper()
	if err := c.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	frame := codexTake(t, stream, "initialize")
	desktopObjectMatches(t, fixture, "initialize", frame["params"])
	var params map[string]json.RawMessage
	_ = json.Unmarshal(frame["params"], &params)
	desktopObjectMatches(t, fixture, "ClientInfo", params["clientInfo"])
	desktopObjectMatches(t, fixture, "InitializeCapabilities", params["capabilities"])
	if !bytes.Contains(params["capabilities"], []byte(`"experimentalApi":false`)) {
		t.Fatal("启用了实验能力")
	}
	family, platform := "unix", "linux"
	if runtime.GOOS == "windows" {
		family, platform = "windows", "windows"
	}
	response := map[string]any{"userAgent": "synthetic/9.9.9", "codexHome": "/synthetic/profile", "platformFamily": family, "platformOs": platform}
	desktopObjectMatches(t, fixture, "InitializeResponse", desktopJSON(t, response))
	codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, response)))
	codexTake(t, stream, "initialized")
}

func desktopThread(t *testing.T, fixture desktopContract, turns []any) map[string]any {
	t.Helper()
	status := map[string]any{"type": "idle"}
	for _, value := range turns {
		if value.(map[string]any)["status"] == "inProgress" {
			status = map[string]any{"type": "active", "activeFlags": []any{}}
		}
	}
	thread := map[string]any{"id": "thread-desktop", "cliVersion": "0.177.1", "createdAt": 1, "updatedAt": 2,
		"cwd": "/synthetic/work", "ephemeral": true, "modelProvider": "synthetic", "preview": "synthetic",
		"projectId": nil, "sessionId": "synthetic-session", "source": "cli", "status": status, "turns": turns}
	desktopObjectMatches(t, fixture, "Thread", desktopJSON(t, thread))
	return thread
}

func desktopSettings(t *testing.T, fixture desktopContract, turns []any) map[string]any {
	t.Helper()
	return map[string]any{"thread": desktopThread(t, fixture, turns), "model": "synthetic-model", "modelProvider": "synthetic",
		"cwd": "/synthetic/work", "approvalPolicy": "untrusted", "approvalsReviewer": "user",
		"sandbox": map[string]any{"type": "readOnly", "networkAccess": false}}
}

func desktopOpen(t *testing.T, fixture desktopContract, c *provider.Codex, stream *codexStream, version, original string, turns []any) {
	t.Helper()
	if err := c.OpenThread(t.Context(), original); err != nil {
		t.Fatal(err)
	}
	method, responseType := "thread/start", "ThreadStartResponse"
	if original != "" {
		method, responseType = "thread/resume", "ThreadResumeResponse"
	}
	frame := codexTake(t, stream, method)
	desktopObjectMatches(t, fixture, method, frame["params"])
	var params map[string]json.RawMessage
	_ = json.Unmarshal(frame["params"], &params)
	if string(params["approvalPolicy"]) != `"untrusted"` || string(params["sandbox"]) != `"read-only"` ||
		version == desktopCodexVersion && string(params["approvalsReviewer"]) != `"user"` {
		t.Fatal("没有明确要求原权限和人工审批审查")
	}
	response := desktopSettings(t, fixture, turns)
	desktopObjectMatches(t, fixture, responseType, desktopJSON(t, response))
	codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, response)))
}

func desktopTurn(t *testing.T, fixture desktopContract, status string, items []any) map[string]any {
	t.Helper()
	if !slices.Contains(fixture.TurnStatuses, status) {
		t.Fatal("轮次状态未声明", status)
	}
	turn := map[string]any{"id": "turn-desktop", "status": status, "items": items, "error": nil}
	desktopObjectMatches(t, fixture, "Turn", desktopJSON(t, turn))
	return turn
}

func TestCodexDesktopProtocol(t *testing.T) {
	fixture := desktopFixture(t)
	for _, version := range []string{provider.CodexProtocolVersion, desktopCodexVersion} {
		t.Run(version, func(t *testing.T) {
			memory := &codexMemory{}
			c, stream, original := desktopNew(t, version, memory)
			desktopInitialize(t, fixture, c, stream)
			desktopOpen(t, fixture, c, stream, version, "", []any{})
			got, err := c.DeliverInput(t.Context(), original, "修复登录", "")
			if err != nil || got.Delivery != "unknown" {
				t.Fatal("写入被当成实收", got, err)
			}
			frame := codexTake(t, stream, "turn/start")
			desktopObjectMatches(t, fixture, "turn/start", frame["params"])
			input := map[string]any{"type": "text", "text": "修复登录", "text_elements": []any{}}
			desktopObjectMatches(t, fixture, "TextInput", desktopJSON(t, input))
			message := map[string]any{"type": "userMessage", "id": "item-desktop", "clientId": original.Target.RequestID, "content": []any{input}}
			desktopObjectMatches(t, fixture, "UserMessage", desktopJSON(t, message))
			active := desktopTurn(t, fixture, "inProgress", []any{message})
			response := map[string]any{"turn": active}
			desktopObjectMatches(t, fixture, "TurnStartResponse", desktopJSON(t, response))
			codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, response)))
			if got, err = c.DeliverInput(t.Context(), original, "修复登录", ""); err != nil || got.Delivery != "accepted" || len(stream.out) != 0 {
				t.Fatal("原输入被重发", got, err)
			}
			steer := codexRequest(t, "desktop-steer", "只验登录")
			if _, err = c.DeliverInput(t.Context(), steer, "只验登录", "wrong-turn"); err == nil || len(stream.out) != 0 {
				t.Fatal("改令接受了错轮次")
			}
			if got, err = c.DeliverInput(t.Context(), steer, "只验登录", "turn-desktop"); err != nil || got.Delivery != "unknown" {
				t.Fatal(got, err)
			}
			frame = codexTake(t, stream, "turn/steer")
			desktopObjectMatches(t, fixture, "turn/steer", frame["params"])
			response = map[string]any{"turnId": "turn-desktop"}
			desktopObjectMatches(t, fixture, "TurnSteerResponse", desktopJSON(t, response))
			codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, response)))
			if err = c.ReconcileInput(t.Context(), original.Target.RequestID); err != nil {
				t.Fatal(err)
			}
			frame = codexTake(t, stream, "thread/read")
			desktopObjectMatches(t, fixture, "thread/read", frame["params"])
			response = map[string]any{"thread": desktopThread(t, fixture, []any{active})}
			desktopObjectMatches(t, fixture, "ThreadReadResponse", desktopJSON(t, response))
			codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, response)))
			for i, method := range []string{"item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval"} {
				params := map[string]any{"threadId": "thread-desktop", "turnId": "turn-desktop", "itemId": "approval-item", "startedAtMs": 1}
				if i == 2 {
					params["cwd"], params["permissions"] = "/synthetic/work", map[string]any{}
				}
				codexFeed(t, c, stream, fmt.Sprintf(`{"id":%d,"method":%q,"params":%s}`, 77+i, method, desktopJSON(t, params)))
				if len(stream.out) != 0 {
					t.Fatal("审批被自动答复")
				}
				decision := "decline"
				if i == 1 {
					decision = "cancel"
				}
				if err = c.ReplyApproval(t.Context(), fmt.Sprint(77+i), decision); err != nil {
					t.Fatal(err)
				}
				reply := codexTake(t, stream, "")
				name := []string{"CommandExecutionRequestApprovalResponse", "FileChangeRequestApprovalResponse", "PermissionsRequestApprovalResponse"}[i]
				desktopObjectMatches(t, fixture, name, reply["result"])
				if i == 2 && !bytes.Equal(reply["result"], []byte(`{"permissions":{},"scope":"turn"}`)) {
					t.Fatal("否定审批扩大了权限", string(reply["result"]))
				}
			}
			breakdown := map[string]any{"totalTokens": 3, "inputTokens": 1, "cachedInputTokens": 0, "cacheWriteInputTokens": 0, "outputTokens": 2, "reasoningOutputTokens": 0}
			desktopObjectMatches(t, fixture, "TokenUsageBreakdown", desktopJSON(t, breakdown))
			codexFeed(t, c, stream, fmt.Sprintf(`{"method":"thread/tokenUsage/updated","params":{"threadId":"thread-desktop","turnId":"turn-desktop","tokenUsage":{"total":%s,"last":%s,"modelContextWindow":4096}}}`, desktopJSON(t, breakdown), desktopJSON(t, breakdown)))
			if len(c.Snapshot().Tokens) != 1 || c.Snapshot().Tokens[0].Total.TotalTokens != 3 {
				t.Fatal("用量快照丢失或重复相加")
			}
			if err = c.Interrupt(t.Context(), "turn-desktop"); err != nil {
				t.Fatal(err)
			}
			frame = codexTake(t, stream, "turn/interrupt")
			desktopObjectMatches(t, fixture, "turn/interrupt", frame["params"])
			codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":{}}`, frame["id"]))
			ended := desktopTurn(t, fixture, "interrupted", []any{message})
			codexFeed(t, c, stream, fmt.Sprintf(`{"method":"turn/completed","params":{"threadId":"thread-desktop","turn":%s}}`, desktopJSON(t, ended)))
			if c.Snapshot().ActiveTurnID != "" {
				t.Fatal("取消回执或完成通知没有保留原轮次事实")
			}
			resumed, next, _ := desktopNew(t, version, memory)
			desktopInitialize(t, fixture, resumed, next)
			desktopOpen(t, fixture, resumed, next, version, "thread-desktop", []any{ended})
			if got, err = resumed.DeliverInput(t.Context(), original, "修复登录", ""); err != nil || got.Delivery != "accepted" || len(next.out) != 0 || len(resumed.Snapshot().Inputs) != 2 {
				t.Fatal("恢复丢失原输入或重放", got, err)
			}
		})
	}
}

type desktopJournalProbe struct{ reads, writes atomic.Int32 }

func (p *desktopJournalProbe) LoadCodex(context.Context, provider.CodexKey) (provider.CodexCheckpoint, error) {
	p.reads.Add(1)
	return provider.CodexCheckpoint{}, errors.New("unexpected journal read")
}

func (p *desktopJournalProbe) SaveCodex(context.Context, provider.UsageRequest, provider.CodexCheckpoint, string) (provider.CodexCheckpoint, error) {
	p.writes.Add(1)
	return provider.CodexCheckpoint{}, errors.New("unexpected journal write")
}

func TestCodexDesktopUnknownVersionBeforeIO(t *testing.T) {
	for _, version := range []string{"0.179.0", "0.179.0-alpha.5.2", "0.179.0-alpha", "0.177.1+unknown", " " + desktopCodexVersion, desktopCodexVersion + "\n", "latest"} {
		t.Run(fmt.Sprintf("%q", version), func(t *testing.T) {
			journal, stream := &desktopJournalProbe{}, newCodexStream()
			_, err := provider.NewCodex(t.Context(), provider.CodexOptions{Request: codexRequest(t, "probe", "修复登录"), ClientVersion: version, Stream: stream, Journal: journal})
			if !errors.Is(err, provider.ErrCodexIncompatible) || journal.reads.Load() != 0 || journal.writes.Load() != 0 || len(stream.out) != 0 {
				t.Fatal("未知版本产生了读取、写入或协议发送", err)
			}
		})
	}
}

func TestCodexDesktopNegotiatedSettings(t *testing.T) {
	fixture := desktopFixture(t)
	cases := []struct {
		name   string
		change func(map[string]any)
		raw    func(string) string
	}{
		{"missing-reviewer", func(v map[string]any) { delete(v, "approvalsReviewer") }, nil},
		{"missing-policy", func(v map[string]any) { delete(v, "approvalPolicy") }, nil},
		{"null-policy", func(v map[string]any) { v["approvalPolicy"] = nil }, nil},
		{"missing-sandbox", func(v map[string]any) { delete(v, "sandbox") }, nil},
		{"null-sandbox", func(v map[string]any) { v["sandbox"] = nil }, nil},
		{"automatic-reviewer", func(v map[string]any) { v["approvalsReviewer"] = "auto_review" }, nil},
		{"legacy-automatic-reviewer", func(v map[string]any) { v["approvalsReviewer"] = "guardian_subagent" }, nil},
		{"other-policy", func(v map[string]any) { v["approvalPolicy"] = "never" }, nil},
		{"other-sandbox", func(v map[string]any) { v["sandbox"] = map[string]any{"type": "workspaceWrite"} }, nil},
		{"network-enabled", func(v map[string]any) { v["sandbox"] = map[string]any{"type": "readOnly", "networkAccess": true} }, nil},
		{"null-network", func(v map[string]any) { v["sandbox"] = map[string]any{"type": "readOnly", "networkAccess": nil} }, nil},
		{"wrong-network-type", func(v map[string]any) { v["sandbox"] = map[string]any{"type": "readOnly", "networkAccess": "false"} }, nil},
		{"wrong-reviewer-type", func(v map[string]any) { v["approvalsReviewer"] = true }, nil},
		{"null-reviewer", func(v map[string]any) { v["approvalsReviewer"] = nil }, nil},
		{"alias-reviewer", nil, func(s string) string {
			return strings.Replace(s, `"approvalsReviewer":"user"`, `"approvalsReviewer":"user","ApprovalsReviewer":"auto_review"`, 1)
		}},
		{"duplicate-reviewer", nil, func(s string) string {
			return strings.Replace(s, `"approvalsReviewer":"user"`, `"approvalsReviewer":"user","approvalsReviewer":"auto_review"`, 1)
		}},
		{"alias-policy", nil, func(s string) string {
			return strings.Replace(s, `"approvalPolicy":"untrusted"`, `"approvalPolicy":"untrusted","ApprovalPolicy":"never"`, 1)
		}},
		{"alias-sandbox", nil, func(s string) string {
			return strings.Replace(s, `"sandbox":`, `"Sandbox":{"type":"dangerFullAccess"},"sandbox":`, 1)
		}},
		{"alias-network", nil, func(s string) string {
			return strings.Replace(s, `"networkAccess":false`, `"networkAccess":false,"NetworkAccess":true`, 1)
		}},
	}
	for _, original := range []string{"", "thread-desktop"} {
		for _, tc := range cases {
			t.Run(original+"/"+tc.name, func(t *testing.T) {
				memory := &codexMemory{}
				if original != "" {
					r := codexRequest(t, "desktop-original", "修复登录")
					memory.state = provider.CodexCheckpoint{Key: provider.CodexKeyFor(r), Revision: 1, ThreadID: original, OpenState: "opened", OpenMethod: "thread/start", OpenRequestID: `"original"`}
				}
				c, stream, request := desktopNew(t, desktopCodexVersion, memory)
				desktopInitialize(t, fixture, c, stream)
				if err := c.OpenThread(t.Context(), original); err != nil {
					t.Fatal(err)
				}
				method := "thread/start"
				if original != "" {
					method = "thread/resume"
				}
				frame := codexTake(t, stream, method)
				settings := desktopSettings(t, fixture, []any{})
				if tc.change != nil {
					tc.change(settings)
				}
				data := string(desktopJSON(t, settings))
				if tc.raw != nil {
					data = tc.raw(data)
				}
				stream.in <- codexFrame{data: []byte(fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], data))}
				if _, err := c.Receive(t.Context()); err == nil || c.Snapshot().Blocked == "" {
					t.Fatal("扩大或不明的设置没有持久阻断", err)
				}
				if _, err := c.DeliverInput(t.Context(), request, "修复登录", ""); err == nil || len(stream.out) != 0 {
					t.Fatal("设置未核准仍发送输入", err)
				}
				if err := c.OpenThread(t.Context(), ""); err == nil || len(stream.out) != 0 {
					t.Fatal("设置失败自动创建替代线程")
				}
			})
		}
	}
}

func TestCodexDesktopThreadNotificationNeedsSettings(t *testing.T) {
	fixture := desktopFixture(t)
	c, stream, request := desktopNew(t, desktopCodexVersion, &codexMemory{})
	desktopInitialize(t, fixture, c, stream)
	if err := c.OpenThread(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	frame := codexTake(t, stream, "thread/start")
	thread := desktopThread(t, fixture, []any{})
	codexFeed(t, c, stream, fmt.Sprintf(`{"method":"thread/started","params":{"thread":%s}}`, desktopJSON(t, thread)))
	if _, err := c.DeliverInput(t.Context(), request, "修复登录", ""); err == nil || len(stream.out) != 0 {
		t.Fatal("线程通知代替了设置响应")
	}
	settings := desktopSettings(t, fixture, []any{})
	delete(settings["sandbox"].(map[string]any), "networkAccess") // 精确默认声明为 false。
	codexFeed(t, c, stream, fmt.Sprintf(`{"id":%s,"result":%s}`, frame["id"], desktopJSON(t, settings)))
	if _, err := c.DeliverInput(t.Context(), request, "修复登录", ""); err != nil {
		t.Fatal("已核准的缺省禁网设置被误拒", err)
	}
	codexTake(t, stream, "turn/start")
}
