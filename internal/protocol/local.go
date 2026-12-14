// Package protocol 定义全本地进程内契约。消息号不是业务身份。
package protocol

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"sovra/internal/domain"
)

var (
	ErrDenied   = errors.New("执行权、目标或指令已失效")
	ErrConflict = errors.New("原操作或消息标识冲突")
	ErrConsumed = errors.New("原调用已交付，不能重复执行")
	ErrUnknown  = errors.New("工作区仍有未核清的调用")
)

// Workspace 由本机工具端从受信配置取得，消息不携带绝对路径。
type Workspace struct{ ID, Repository, Scope, Base, Target string }
type Assignment struct {
	TicketID, Epoch, Instruction int64
	AssignmentID, AttemptID      string
	Workspace                    Workspace
	Placement                    domain.Placement
	Strength                     domain.Strength
}

type Action string

const (
	Suggest Action = "suggest"
	Read    Action = "read"
	Edit    Action = "edit"
	Verify  Action = "verify"
	Patch   Action = "patch"
)

type Operation struct {
	ID        string
	Action    Action
	Expected  string
	Parameter string // 获准编辑参数的摘要，不保存明文
}

type Call struct {
	Assignment
	Operation Operation
	CallID    string
}
type Receipt struct {
	MessageID string
	Call      Call
}

func (a Assignment) Allows(op Operation) bool {
	if op.ID == "" || len(op.ID) > 128 || op.Expected == "" || len(op.Expected) > 128 || len(op.Parameter) > 128 || !utf8.ValidString(op.ID) || !utf8.ValidString(op.Expected) || !utf8.ValidString(op.Parameter) {
		return false
	}
	switch op.Action {
	case Read:
		return op.Parameter == ""
	case Suggest, Verify, Patch:
		return a.Strength == domain.Patch && op.Parameter == ""
	case Edit:
		return a.Strength == domain.Patch && op.Parameter != ""
	}
	return false
}

// 跨尝试保持原业务键。执行权、调用号和传输号另行逐项核对。
func (c Call) Fingerprint() [32]byte {
	b, _ := json.Marshal([]any{1, c.TicketID, c.Workspace, c.Instruction, c.Operation})
	return sha256.Sum256(b)
}

// Fact 是执行端结果的可复核摘要。指纹核对请求，Ref 独立核对返回值。
type Fact struct {
	Call                         Call
	Version, Verdict, DataDigest string
}

func Digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func (f Fact) Ref() string {
	b, _ := json.Marshal([]any{1, f.Call.CallID, f.Version, f.Verdict, f.DataDigest})
	return Digest(b)
}
