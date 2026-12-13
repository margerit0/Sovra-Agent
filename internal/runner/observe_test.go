package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"sovra/internal/provider"
	"sovra/internal/runner"
)

func observeFixture(t *testing.T) (provider.Profile, provider.Observation, provider.InspectTarget, string, runner.ConfigFile) {
	t.Helper()
	f := false
	p := provider.Profile{ID: "profile-a", Revision: 1, Client: "codex", Manager: "cc_switch", Forwarded: &f,
		Routes: []provider.Route{{Service: "svc-a", AccountRef: "account-a", Billing: "subscription"}}}
	o := provider.Observation{RunnerID: "device-1", ProfileID: p.ID, ProfileRevision: 1, Client: p.Client,
		Manager: p.Manager, ClientVersion: "1.2.3", Forwarded: &f, AuthClass: "login", Constrained: true,
		PossibleRoutes: append([]provider.Route(nil), p.Routes...), EvidenceRef: "evidence-a", ObservedAt: time.Unix(1000, 0)}
	target := provider.InspectTarget{RunnerID: o.RunnerID, ProfileID: p.ID, ProfileRevision: 1, Client: p.Client, Role: "router"}
	path := filepath.Join(t.TempDir(), "明确批准 配置.json")
	observeWrite(t, path, o)
	file, err := runner.AllowConfigFile(p, path)
	if err != nil {
		t.Fatal(err)
	}
	return p, o, target, path, file
}

func observeWrite(t *testing.T, path string, o provider.Observation) {
	t.Helper()
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func observeNew(t *testing.T, files ...runner.ConfigFile) *runner.ConfigObserver {
	t.Helper()
	o, err := runner.NewConfigObserver("device-1", files...)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestObserveOnlyRegisteredIdentity(t *testing.T) {
	p, _, target, path, file := observeFixture(t)
	o := observeNew(t, file)
	got, err := o.Observe(t.Context(), target)
	if err != nil || !got.Trusted || got.ReadProblem != "" || got.LocalRef != "" {
		t.Fatal(got, err)
	}
	for _, change := range []func(*provider.InspectTarget){
		func(v *provider.InspectTarget) { v.ProfileRevision++ },
		func(v *provider.InspectTarget) { v.ProfileID = "profile-b" },
		func(v *provider.InspectTarget) { v.Client = "claude" },
	} {
		other := target
		change(&other)
		got, err := o.Observe(t.Context(), other)
		if err != nil || got.ReadProblem != "config_not_approved" || len(got.PossibleRoutes) != 0 {
			t.Fatal("从同名、旧修订或其他客户端代取了观测", got, err)
		}
	}
	target.RunnerID = "device-2"
	if got, err := o.Observe(t.Context(), target); err == nil || !reflect.DeepEqual(got, provider.Observation{}) {
		t.Fatal("跨设备自报观测")
	}
	// JSON 无法构造带路径或设备信任的接入能力。
	var forgedFile runner.ConfigFile
	data, err := json.Marshal(map[string]any{"path": path, "profile_id": p.ID, "revision": 1, "client": p.Client})
	if err != nil || json.Unmarshal(data, &forgedFile) != nil {
		t.Fatal(err)
	}
	if _, err = runner.NewConfigObserver("device-1", forgedFile); err == nil {
		t.Fatal("JSON 生成了获准文件引用")
	}
	var forgedObserver runner.ConfigObserver
	if err = json.Unmarshal([]byte("{\"runnerID\":\"device-2\",\"trusted\":true}"), &forgedObserver); err != nil {
		t.Fatal(err)
	}
	if _, err = forgedObserver.Observe(t.Context(), target); err == nil {
		t.Fatal("JSON 生成了受信接入端")
	}
}

func TestObserveRejectsInvalidRegistration(t *testing.T) {
	p, _, _, path, file := observeFixture(t)
	for _, candidate := range []string{"relative.json", path + ":stream.json", filepath.Join(filepath.Dir(path), "private.db"),
		filepath.Join(filepath.Dir(path), "missing", "file.json"), "\\\\host\\private\\file.json", path + string(filepath.Separator) + ".."} {
		if _, err := runner.AllowConfigFile(p, candidate); err == nil || strings.Contains(err.Error(), candidate) {
			t.Fatal("无效引用获准或错误泄露路径")
		}
	}
	p.ID = "sk-private-metadata"
	if _, err := runner.AllowConfigFile(p, path); err == nil || strings.Contains(err.Error(), p.ID) {
		t.Fatal("登记了原始秘密代号")
	}
	for _, id := range []string{"", "sk-private-device", "device/private"} {
		if _, err := runner.NewConfigObserver(id, file); err == nil {
			t.Fatal("非法设备身份")
		}
	}
	if _, err := runner.NewConfigObserver("device-1", file, file); err == nil {
		t.Fatal("同一身份登记多个来源时猜测其中一个")
	}
}

func TestObserveFileGuards(t *testing.T) {
	for _, tc := range []struct{ name, problem string }{
		{"missing", "config_unavailable"}, {"invalid", "config_invalid"}, {"too_large", "config_invalid"},
		{"directory", "config_changed"}, {"hardlink", "config_changed"}, {"symlink", "config_changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, obs, target, path, file := observeFixture(t)
			observer := observeNew(t, file)
			switch tc.name {
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "invalid":
				if err := os.WriteFile(path, []byte("{raw-private"), 0600); err != nil {
					t.Fatal(err)
				}
			case "too_large":
				if err := os.WriteFile(path, []byte(strings.Repeat(" ", provider.MaxManagedBytes+1)), 0600); err != nil {
					t.Fatal(err)
				}
			case "directory":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
			case "hardlink":
				if err := os.Link(path, filepath.Join(filepath.Dir(path), "alias.json")); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				other := filepath.Join(t.TempDir(), "unapproved.json")
				observeWrite(t, other, obs)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, path); err != nil {
					if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
						t.Skip("Windows 当前身份缺少创建文件符号链接权限；Linux 单独实测，不修改全局权限")
					}
					t.Fatal(err)
				}
			}
			got, err := observer.Observe(t.Context(), target)
			if err != nil || got.ReadProblem != tc.problem || got.LocalRef != "" || len(got.PossibleRoutes) != 0 {
				t.Fatal("失效文件产生了可用观测或隐式缺省", got, err)
			}
		})
	}
}

func TestObserveDirectoryReplacement(t *testing.T) {
	p, obs, target, _, _ := observeFixture(t)
	base := t.TempDir()
	dir := filepath.Join(base, "approved")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "current.json")
	observeWrite(t, path, obs)
	file, err := runner.AllowConfigFile(p, path)
	if err != nil {
		t.Fatal(err)
	}
	observer := observeNew(t, file)
	if err := os.Rename(dir, filepath.Join(base, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	observeWrite(t, path, obs) // 即使内容相同也不是原获准目录。
	got, err := observer.Observe(t.Context(), target)
	if err != nil || got.ReadProblem != "config_changed" {
		t.Fatal("沿相同路径读取了被替换的目录", got, err)
	}
}

func TestObserveCancellationAndIndependentReads(t *testing.T) {
	_, original, target, _, file := observeFixture(t)
	observer := observeNew(t, file)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := observer.Observe(ctx, target)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(got, provider.Observation{}) {
		t.Fatal("已取消的读取变成观测事实", got, err)
	}
	first, err := observer.Observe(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	first.PossibleRoutes[0].AccountRef = "changed"
	*first.Forwarded = true
	second, err := observer.Observe(t.Context(), target)
	if err != nil || !reflect.DeepEqual(second.PossibleRoutes, original.PossibleRoutes) || *second.Forwarded {
		t.Fatal("改写返回值改变后续观测", second, err)
	}
}
