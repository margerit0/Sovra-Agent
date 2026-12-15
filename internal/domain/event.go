// Package domain 定义与客户端和投递方式无关的工作事实。
package domain

import (
	"errors"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"
)

type EventKey struct {
	Source     string
	Repository string
	EventID    string // 来源对象的稳定事件标识，不是投递批次或正文摘要
}

type AuthorKind string
type EventKind string
type Strength int

const (
	Human          AuthorKind = "human"
	Bot            AuthorKind = "bot"
	ReviewReopened EventKind  = "review_reopened"
	Replacement    EventKind  = "replacement" // 受信入口判明的停止原单并提出新工作
	Inferred       EventKind  = "inferred"    // 已由受信来源归一化的规则候选
	Request        EventKind  = "request"
	Comment        EventKind  = "comment"
	Read           Strength   = 1
	Patch          Strength   = 2
)

// Event 是可信接入端归一化后的值。Body 只能表达要求，不提供身份或授权。
type Event struct {
	Key        EventKey
	Thread     string
	Kind       EventKind
	AuthorID   string
	AuthorKind AuthorKind
	Scope      string // 本切片只处理单一仓库相对文件，实际写入仍须校验工作区
	Strength   Strength
	Body       string
}

func validID(s string) bool {
	return s != "" && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func validScope(s string) bool {
	return s != "." && strings.TrimSpace(s) != "" && fs.ValidPath(s) && !strings.ContainsAny(s, `\:*?"<>|`) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (e Event) Validate() error {
	switch {
	case !validID(e.Key.Source) || !validID(e.Key.Repository) || !validID(e.Key.EventID) || !validID(e.Thread):
		return errors.New("缺少有效的来源、仓库、事件或对话标识")
	case !validID(e.AuthorID) || (e.AuthorKind != Human && e.AuthorKind != Bot):
		return errors.New("未知发送者")
	case e.Kind != ReviewReopened && e.Kind != Replacement && e.Kind != Inferred && e.Kind != Request && e.Kind != Comment:
		return errors.New("未知事件类型")
	case !validScope(e.Scope) || (e.Strength != Read && e.Strength != Patch):
		return errors.New("工作范围或请求强度无效")
	case !utf8.ValidString(e.Body) || strings.TrimSpace(e.Body) == "" || strings.ContainsRune(e.Body, 0):
		return errors.New("事件正文无效")
	}
	return nil
}
