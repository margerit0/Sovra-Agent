package local

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

const example = `{"version":1,"ledger_ref":"ledger","source_ref":"source","project_ref":"project","control_ref":"control","repository":"owner/demo","scope":"labels.json","router":{"client":"codex","config_ref":"router-profile"},"worker":{"client":"claude","config_ref":"worker-profile"},"slots":1}`

func TestB09Config(t *testing.T) {
	c, err := Parse(strings.NewReader(example))
	if err != nil || c.Router.Client != "codex" || c.Worker.Client != "claude" {
		t.Fatal(c, err)
	}
	for name, raw := range map[string]string{
		"test-mode":      strings.Replace(example, `"version":1`, `"version":1,"test_mode":true`, 1),
		"launcher":       strings.Replace(example, `"version":1`, `"version":1,"launcher":"synthetic"`, 1),
		"identity":       strings.Replace(example, `"version":1`, `"version":1,"identity":{"Verified":true}`, 1),
		"external":       strings.Replace(example, `"version":1`, `"version":1,"external":true`, 1),
		"environment":    strings.Replace(example, `"version":1`, `"version":1,"environment":{}`, 1),
		"duplicate":      strings.Replace(example, `"version":1`, `"version":1,"version":1`, 1),
		"role-duplicate": strings.Replace(example, `"client":"claude"`, `"client":"claude","client":"claude"`, 1),
		"alias":          strings.Replace(example, `"source_ref"`, `"Source_Ref"`, 1),
		"role-alias":     strings.Replace(example, `"client":"claude"`, `"Client":"claude"`, 1),
		"role-fake":      strings.Replace(example, `"client":"claude"`, `"client":"synthetic"`, 1),
		"role-extra":     strings.Replace(example, `"client":"claude"`, `"client":"claude","synthetic":true`, 1),
		"ref-path":       strings.Replace(example, `"worker-profile"`, `"../fixture"`, 1),
		"scope":          strings.Replace(example, `"labels.json"`, `"../labels.json"`, 1),
		"tail":           example + `{}`,
		"size":           strings.Repeat(" ", 32<<10) + example,
		"missing":        strings.Replace(example, `,"slots":1`, "", 1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse(strings.NewReader(raw)); !errors.Is(err, ErrConfig) {
				t.Fatal("生产配置选择了未支持的路径", err)
			}
		})
	}
	for name, v := range map[string]any{"host": &Host{}, "input": &Input{}} {
		t.Run(name, func(t *testing.T) {
			if json.Unmarshal([]byte(`{}`), v) == nil {
				t.Fatal("从 JSON 构造了受信装配能力")
			}
		})
	}
}
