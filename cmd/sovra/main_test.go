package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sovra/internal/control"
)

func TestB09LocalCommand(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"local", "--help"}} {
		var out bytes.Buffer
		if run(t.Context(), args, &out, control.Client{}) != 0 || !strings.Contains(out.String(), "受信宿主") {
			t.Fatal(out.String())
		}
	}
	for _, raw := range []string{`{"test_mode":true}`, `{"version":1,"ledger_ref":"ledger","source_ref":"source","project_ref":"project","control_ref":"control","repository":"owner/demo","scope":"labels.json","router":{"client":"codex","config_ref":"router-profile"},"worker":{"client":"claude","config_ref":"worker-profile"},"slots":1}`} {
		file := filepath.Join(t.TempDir(), "local.json")
		if err := os.WriteFile(file, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := run(t.Context(), []string{"local", "--config", file}, &out, control.Client{})
		if code == 0 || out.Len() == 0 || strings.Contains(out.String(), file) || strings.Contains(out.String(), "test_mode") {
			t.Fatal(code, out.String())
		}
	}
	var out bytes.Buffer
	if code := run(t.Context(), []string{"ctl", "stop", "1"}, &out, control.Client{}); code == 0 {
		t.Fatal("独立 ctl 默认取得了身份")
	}
}
