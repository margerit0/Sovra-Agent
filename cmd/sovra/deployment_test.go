package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovra/internal/control"
)

func TestB16DeploymentCommands(t *testing.T) {
	for _, mode := range []string{"engine", "runner"} {
		t.Run(mode+"-help", func(t *testing.T) {
			var out bytes.Buffer
			if code := run(t.Context(), []string{mode, "--help"}, &out, control.Client{}); code != 0 || !strings.Contains(out.String(), "受信宿主") {
				t.Fatalf("%s 入口尚不能说明装配边界：%d %s", mode, code, out.String())
			}
		})
		t.Run(mode+"-disabled", func(t *testing.T) {
			raw := `{"version":1,"ledger_ref":"ledger","source_ref":"source","project_ref":"project","control_ref":"control","repository":"owner/demo","scope":"labels.json","router":{"client":"codex","config_ref":"router-profile"},"worker":{"client":"claude","config_ref":"worker-profile"},"slots":1,"transport_ref":"paired"}`
			if mode == "runner" {
				raw = `{"version":1,"connection_ref":"paired","device_ref":"pc","journal_ref":"journal"}`
			}
			file := filepath.Join(t.TempDir(), "explicit.json")
			if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if code := run(t.Context(), []string{mode, "--config", file}, &out, control.Client{}); code != 1 || !strings.Contains(out.String(), "受信宿主") || strings.Contains(out.String(), file) {
				t.Fatalf("合法引用缺能力须明确禁用：%d %s", code, out.String())
			}
		})
		t.Run(mode+"-reject-config", func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "forged.json")
			if err := os.WriteFile(file, []byte(`{"version":1,"test_mode":true,"maintainer":"owner","program":"client"}`), 0600); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if code := run(t.Context(), []string{mode, "--config", file}, &out, control.Client{}); code != 2 || out.Len() == 0 || strings.Contains(out.String(), "client") || strings.Contains(out.String(), "test_mode") {
				t.Fatalf("配置不能选择程序、替身或身份：%d %s", code, out.String())
			}
		})
	}
}
