// Package github 将已核实的 Issue 元数据映射为来源事件，不解析正文中的身份声明。
package github

import (
	"errors"
	"io/fs"
	"strconv"
	"strings"

	"sovra/internal/domain"
)

// Identity 仅由可信接入端根据来源核验结果构造，不能从用户提交的 JSON 反序列化。
type Identity struct {
	ID       string
	Kind     domain.AuthorKind
	Verified bool `json:"-"`
}

// Issue 不是 Webhook DTO。Source 标识受信接入配置；EventID 须区分不同来源对象和事件。
type Issue struct {
	Source     string
	Repository string
	Number     int64
	EventID    string
	Kind       domain.EventKind
	Author     Identity
	Scope      string
	Strength   domain.Strength
	Body       string
}

func (i Issue) Event() (domain.Event, error) {
	if !i.Author.Verified {
		return domain.Event{}, errors.New("未核实来源身份")
	}
	if i.Number <= 0 || strings.Count(i.Repository, "/") != 1 || !fs.ValidPath(i.Repository) || strings.ContainsAny(i.Repository, `\:#?`) {
		return domain.Event{}, errors.New("无效的 Issue 目标")
	}
	e := domain.Event{
		Key:    domain.EventKey{Source: i.Source, Repository: strings.ToLower(i.Repository), EventID: i.EventID},
		Thread: strconv.FormatInt(i.Number, 10), Kind: i.Kind, AuthorID: i.Author.ID, AuthorKind: i.Author.Kind,
		Scope: i.Scope, Strength: i.Strength, Body: i.Body,
	}
	if err := e.Validate(); err != nil {
		return domain.Event{}, err
	}
	return e, nil
}
