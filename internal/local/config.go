// Package local 装配单机旅程。配置只含引用；身份、进程与出口能力由受信宿主独立提供。
package local

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"unicode/utf8"
)

var (
	ErrConfig   = errors.New("本机配置无效或包含未支持的字段")
	ErrDisabled = errors.New("本机装配缺少受信身份、角色或受控出口")
	refPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	repository  = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}/[a-z0-9][a-z0-9_.-]{0,99}$`)
	filePattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9._-]{0,100}\.json$`)
)

type RoleConfig struct {
	Client    string `json:"client"`
	ConfigRef string `json:"config_ref"`
}

type Config struct {
	Version    int        `json:"version"`
	LedgerRef  string     `json:"ledger_ref"`
	SourceRef  string     `json:"source_ref"`
	ProjectRef string     `json:"project_ref"`
	ControlRef string     `json:"control_ref"`
	Repository string     `json:"repository"`
	Scope      string     `json:"scope"`
	Router     RoleConfig `json:"router"`
	Worker     RoleConfig `json:"worker"`
	Slots      int        `json:"slots"`
}

func (c Config) Validate() error {
	if c.Version != 1 || !repository.MatchString(c.Repository) || !filePattern.MatchString(c.Scope) || c.Slots < 1 || c.Slots > 16 {
		return ErrConfig
	}
	for _, ref := range []string{c.LedgerRef, c.SourceRef, c.ProjectRef, c.ControlRef, c.Router.ConfigRef, c.Worker.ConfigRef} {
		if !refPattern.MatchString(ref) {
			return ErrConfig
		}
	}
	for _, role := range []RoleConfig{c.Router, c.Worker} {
		if role.Client != "codex" && role.Client != "claude" {
			return ErrConfig
		}
	}
	return nil
}

// Parse 不发现配置目录、不解析启动器或凭据，所有错误均不回显输入。
func Parse(r io.Reader) (Config, error) {
	raw, err := io.ReadAll(io.LimitReader(r, (32<<10)+1))
	if err != nil || len(raw) > 32<<10 || !utf8.Valid(raw) || !json.Valid(raw) {
		return Config{}, ErrConfig
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if uniqueValue(d) != nil {
		return Config{}, ErrConfig
	}
	if _, err = d.Token(); !errors.Is(err, io.EOF) {
		return Config{}, ErrConfig
	}
	fields, err := keys(raw, "version", "ledger_ref", "source_ref", "project_ref", "control_ref", "repository", "scope", "router", "worker", "slots")
	if err != nil || len(fields) != 10 {
		return Config{}, ErrConfig
	}
	for _, name := range []string{"router", "worker"} {
		role, e := keys(fields[name], "client", "config_ref")
		if e != nil || len(role) != 2 {
			return Config{}, ErrConfig
		}
	}
	var c Config
	if json.Unmarshal(raw, &c) != nil || c.Validate() != nil {
		return Config{}, ErrConfig
	}
	return c, nil
}

func keys(raw []byte, allowed ...string) (map[string]json.RawMessage, error) {
	var value map[string]json.RawMessage
	if json.Unmarshal(raw, &value) != nil || value == nil {
		return nil, ErrConfig
	}
	for key := range value {
		found := false
		for _, name := range allowed {
			found = found || key == name
		}
		if !found {
			return nil, ErrConfig
		}
	}
	return value, nil
}

func uniqueValue(d *json.Decoder) error {
	t, err := d.Token()
	if err != nil {
		return ErrConfig
	}
	switch t {
	case json.Delim('{'):
		seen := map[string]bool{}
		for d.More() {
			key, err := d.Token()
			name, ok := key.(string)
			if err != nil || !ok || seen[name] {
				return ErrConfig
			}
			seen[name] = true
			if uniqueValue(d) != nil {
				return ErrConfig
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim('}') {
			return ErrConfig
		}
	case json.Delim('['):
		for d.More() {
			if uniqueValue(d) != nil {
				return ErrConfig
			}
		}
		end, err := d.Token()
		if err != nil || end != json.Delim(']') {
			return ErrConfig
		}
	}
	return nil
}
