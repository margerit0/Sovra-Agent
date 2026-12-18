package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxMessage = 64 << 10

type Direction string

const (
	FromRunner Direction = "runner"
	FromEngine Direction = "engine"
)

var ErrEnvelope = errors.New("控制消息无效")

type Envelope struct {
	Version    int             `json:"v"`
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	DeviceID   string          `json:"device_id"`
	Generation int64           `json:"generation"`
	Body       json.RawMessage `json:"body"`
}

type Capabilities struct {
	TrustRev   int64    `json:"trust_rev"`
	Roles      []string `json:"roles"`
	Workspaces []string `json:"workspace_refs"`
	Slots      int64    `json:"slots"`
}

// 输入为一条完整消息的解压流。先累计字节，再核 UTF-8，允许分片切在码点中间。
func Decode(r io.Reader, dir Direction) (Envelope, error) {
	b, err := io.ReadAll(io.LimitReader(r, MaxMessage+1))
	var e Envelope
	if err != nil || len(b) > MaxMessage || !utf8.Valid(b) || !json.Valid(b) || !fields(b, "v id type device_id generation body") ||
		json.Unmarshal(b, &e) != nil || e.Version != 1 || !ValidRef(e.ID) || !ValidRef(e.DeviceID) || e.Generation < 0 ||
		(e.Generation == 0) != (e.Type == "register") || dir != FromRunner && dir != FromEngine || !e.validBody(dir) {
		return Envelope{}, ErrEnvelope
	}
	return e, nil
}

func ValidRef(s string) bool {
	return len(s) > 0 && len(s) <= 128 && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool {
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_.-", r))
	}) < 0 && s != "." && s != ".."
}

// v1 的两层对象均为封闭字段集，值只允许标量或字符串数组。
// 在解到结构体之前核对原键，避免默认字段折叠及后值覆盖。
func fields(raw []byte, names string) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	missing := map[string]bool{}
	for _, name := range strings.Fields(names) {
		missing[name] = true
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || !missing[name] {
			return false
		}
		delete(missing, name)
		var v json.RawMessage
		if d.Decode(&v) != nil || string(v) == "null" {
			return false
		}
	}
	return len(missing) == 0
}

func ValidRefs(items []string) bool {
	seen := map[string]bool{}
	for _, v := range items {
		if !ValidRef(v) || seen[v] {
			return false
		}
		seen[v] = true
	}
	return items != nil
}

// 尚无业务校验器的动作保持关闭。通过语法检查不赋予任何执行权。
func (e Envelope) validBody(dir Direction) bool {
	b := e.Body
	switch e.Type {
	case "register", "registered", "capabilities", "heartbeat":
		var c Capabilities
		return (e.Type == "registered") == (dir == FromEngine) && fields(b, "trust_rev roles workspace_refs slots") && json.Unmarshal(b, &c) == nil &&
			c.TrustRev > 0 && c.Slots >= 0 && ValidRefs(c.Roles) && ValidRefs(c.Workspaces)
	case "offline_notice":
		var body struct{ Reason string }
		return dir == FromRunner && fields(b, "reason") && json.Unmarshal(b, &body) == nil && (body.Reason == "sleep" || body.Reason == "voluntary")
	case "stop_assignment", "interrupt_assignment":
		required := "ticket_id decision_id attempt_id"
		if e.Type == "interrupt_assignment" {
			required += " pause_id"
		}
		var m map[string]json.RawMessage
		if dir != FromEngine || !fields(b, required+" epoch") || json.Unmarshal(b, &m) != nil {
			return false
		}
		var epoch int64
		if json.Unmarshal(m["epoch"], &epoch) != nil || epoch <= 0 {
			return false
		}
		return bodyRefs(m, required)
	case "cancel_tool", "reconcile":
		var m map[string]json.RawMessage
		return fields(b, "ticket_id operation_id call_id") && json.Unmarshal(b, &m) == nil && bodyRefs(m, "ticket_id operation_id call_id")
	case "recorded", "request_tool":
		var m map[string]json.RawMessage
		if json.Unmarshal(b, &m) != nil {
			return false
		}
		required := "ticket_id operation_id call_id"
		if e.Type == "recorded" {
			required += " ref_id"
			if len(m) == 1 {
				required = "ref_id"
			} else if _, ok := m["decision_id"]; ok {
				required = "ref_id ticket_id decision_id"
			}
		} else {
			required += " attempt_id workspace_ref expected_ref"
			extra := ""
			if ref, ok := m["request_ref"]; ok {
				var value string
				if json.Unmarshal(ref, &value) != nil || len(value) != 64 || !ValidRef(value) {
					return false
				}
				extra = " request_ref"
			}
			if !fields(b, required+" epoch instruction_rev action"+extra) {
				return false
			}
			for _, k := range []string{"epoch", "instruction_rev"} {
				var n int64
				if json.Unmarshal(m[k], &n) != nil || n <= 0 {
					return false
				}
			}
			var action Action
			if json.Unmarshal(m["action"], &action) != nil {
				return false
			}
			switch action {
			case Read, Edit, Verify, Patch, Suggest, "test_login":
			default:
				return false
			}
		}
		if e.Type == "recorded" && !fields(b, required) {
			return false
		}
		return bodyRefs(m, required)
	}
	return false
}

func bodyRefs(m map[string]json.RawMessage, required string) bool {
	for _, k := range strings.Fields(required) {
		var v string
		if json.Unmarshal(m[k], &v) != nil || !ValidRef(v) {
			return false
		}
	}
	return true
}
