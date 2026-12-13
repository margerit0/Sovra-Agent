package provider_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/provider"
)

func flag(v bool) *bool { return &v }

func inspectionFixture() (provider.InspectTarget, provider.Profile, provider.Observation) {
	target := provider.InspectTarget{RunnerID: "local-1", Role: "router", Client: "codex", ProfileID: "profile-a", ProfileRevision: 1}
	profile := provider.Profile{ID: target.ProfileID, Revision: 1, Client: target.Client, Manager: "native", Forwarded: flag(false),
		Routes: []provider.Route{{Service: "openai", AccountRef: "acct-7", Billing: "subscription"}}}
	obs := provider.Observation{Trusted: true, RunnerID: target.RunnerID, ProfileID: profile.ID, ProfileRevision: profile.Revision,
		Client: profile.Client, ClientVersion: "0.177.1", LocalRef: "device-private-reference", Manager: "native", Forwarded: flag(false),
		AuthClass: "login", PossibleRoutes: append([]provider.Route(nil), profile.Routes...), Constrained: true,
		EvidenceRef: "obs-41", ObservedAt: time.Date(2026, 12, 13, 9, 0, 0, 0, time.FixedZone("fixture", 8*60*60))}
	return target, profile, obs
}

func diagnostic(got provider.Inspection, code string) bool {
	for _, d := range got.Diagnostics {
		if d.Code == code && d.NextAction != "" {
			return true
		}
	}
	return false
}

func TestInspectConfigurationScenarios(t *testing.T) {
	for _, tc := range []struct {
		name, client, version, manager, auth, billing string
		forwarded                                     bool
	}{
		{"codex native", "codex", "0.177.1", "native", "login", "subscription", false},
		{"claude native", "claude", "2.1.339", "native", "login", "subscription", false},
		{"CC Switch direct", "codex", "0.177.1", "cc_switch", "login", "subscription", false},
		{"CC Switch forwarded", "claude", "2.1.339", "cc_switch", "gateway", "metered", true},
		{"Magpie pool", "claude", "2.1.339", "magpie", "gateway", "subscription", true},
		{"unknown manager known route", "codex", "0.177.1", "unknown", "api_key", "metered", false},
		{"extra paid distinct", "claude", "2.1.339", "native", "login", "extra_paid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, profile, obs := inspectionFixture()
			target.Client, profile.Client, obs.Client = tc.client, tc.client, tc.client
			profile.Manager, obs.Manager = tc.manager, tc.manager
			profile.Forwarded, obs.Forwarded = flag(tc.forwarded), flag(tc.forwarded)
			profile.Routes[0].Billing = tc.billing
			obs.PossibleRoutes[0].Billing = tc.billing
			obs.ClientVersion, obs.AuthClass = tc.version, tc.auth
			if tc.name == "Magpie pool" {
				profile.Routes = append(profile.Routes, provider.Route{Service: "svc-b", AccountRef: "acct-8", Billing: "subscription"})
				obs.PossibleRoutes = append(obs.PossibleRoutes, profile.Routes[1])
			}
			got, err := provider.Inspect(target, profile, &obs)
			if err != nil {
				t.Fatal(err)
			}
			if got.Status != "observed" || got.Usage != "not_called" || len(got.Diagnostics) != 0 || got.Target != target || got.Observed == nil {
				t.Fatalf("配置检查被误作调用或丢失目标: %+v", got)
			}
			if got.Observed.Manager != tc.manager || *got.Observed.Forwarded != tc.forwarded || got.Observed.AuthClass != tc.auth || !got.Observed.Constrained {
				t.Fatalf("管理来源、转发和认证被混用: %+v", got.Observed)
			}
			if !reflect.DeepEqual(got.Observed.PossibleRoutes, obs.PossibleRoutes) || !got.Observed.ObservedAt.Equal(obs.ObservedAt) || got.Observed.ObservedAt.Location() != time.UTC {
				t.Fatal("路径组合或观测时间丢失")
			}
			b, err := json.Marshal(got)
			if err != nil || strings.Contains(string(b), "verified") || strings.Contains(string(b), "authorized") {
				t.Fatal("仅预检不得报告订阅核实或发送许可")
			}
		})
	}
}

func TestInspectUnknownDoesNotGuess(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		change     func(*provider.Observation)
	}{
		{"no evidence", "evidence_missing", func(o *provider.Observation) { o.EvidenceRef = "" }},
		{"no observation time", "evidence_missing", func(o *provider.Observation) { o.ObservedAt = time.Time{} }},
		{"no version", "client_version_unknown", func(o *provider.Observation) { o.ClientVersion = "" }},
		{"unknown forwarding", "forwarding_unknown", func(o *provider.Observation) { o.Forwarded = nil }},
		{"unknown authentication", "auth_unknown", func(o *provider.Observation) { o.AuthClass = "unknown" }},
		{"expired authentication", "auth_unavailable", func(o *provider.Observation) { o.AuthClass = "unavailable" }},
		{"conflicting credentials", "auth_conflict", func(o *provider.Observation) { o.AuthClass = "conflict" }},
		{"credential script required", "auth_check_required", func(o *provider.Observation) { o.AuthClass = "helper_required" }},
		{"unknown upstream", "route_unknown", func(o *provider.Observation) { o.PossibleRoutes[0].Service = "" }},
		{"only pool known", "route_unknown", func(o *provider.Observation) { o.PossibleRoutes[0].AccountRef = "" }},
		{"unknown billing", "route_unknown", func(o *provider.Observation) { o.PossibleRoutes[0].Billing = "unknown" }},
		{"no routes", "route_unknown", func(o *provider.Observation) { o.PossibleRoutes = nil }},
		{"not constrained", "isolation_unverified", func(o *provider.Observation) { o.Constrained = false }},
		{"key does not prove subscription", "auth_conflict", func(o *provider.Observation) { o.AuthClass = "api_key" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, profile, obs := inspectionFixture()
			tc.change(&obs)
			got, err := provider.Inspect(target, profile, &obs)
			if err != nil || got.Status != "unverified" || got.Usage != "not_called" || got.Observed == nil || got.Observed.Constrained || !diagnostic(got, tc.code) {
				t.Fatalf("不能把缺口当作可用路径: %+v, %v", got, err)
			}
			if !reflect.DeepEqual(got.Observed.PossibleRoutes, obs.PossibleRoutes) {
				t.Fatal("不能用预期配置补齐未知上游、账户或计费")
			}
		})
	}
	target, profile, _ := inspectionFixture()
	got, err := provider.Inspect(target, profile, nil)
	if err != nil || got.Observed != nil || got.Status != "unverified" || !diagnostic(got, "observation_missing") || got.Usage != "not_called" {
		t.Fatal("未取得观测时不能用其他设备或默认配置补位")
	}
}

func TestInspectDeviceAndRevisionIdentity(t *testing.T) {
	target, profile, local := inspectionFixture()
	first, err := provider.Inspect(target, profile, &local)
	if err != nil {
		t.Fatal(err)
	}
	cloudTarget, cloudProfile, cloud := inspectionFixture()
	cloudTarget.RunnerID, cloud.RunnerID = "cloud-1", "cloud-1"
	cloudProfile.Routes[0].AccountRef, cloud.PossibleRoutes[0].AccountRef = "acct-99", "acct-99"
	cloud.EvidenceRef = "obs-99"
	second, err := provider.Inspect(cloudTarget, cloudProfile, &cloud)
	if err != nil || first.Observed.RunnerID == second.Observed.RunnerID || second.Observed.PossibleRoutes[0].AccountRef != "acct-99" {
		t.Fatal("同名配置串用了另一设备的身份")
	}
	for name, change := range map[string]func(*provider.Observation){
		"runner":    func(o *provider.Observation) { o.RunnerID = "cloud-1" },
		"client":    func(o *provider.Observation) { o.Client = "claude" },
		"profile":   func(o *provider.Observation) { o.ProfileID = "profile-b" },
		"revision":  func(o *provider.Observation) { o.ProfileRevision = 2 },
		"untrusted": func(o *provider.Observation) { o.Trusted = false },
	} {
		t.Run(name, func(t *testing.T) {
			_, _, obs := inspectionFixture()
			change(&obs)
			got, err := provider.Inspect(target, profile, &obs)
			if err == nil || !reflect.DeepEqual(got, provider.Inspection{}) {
				t.Fatal("错设备、旧修订或未核实来源不能生成可用视图")
			}
		})
	}
}

func TestInspectKeepsRouteCombinations(t *testing.T) {
	target, profile, obs := inspectionFixture()
	profile.Routes = []provider.Route{{Service: "svc-a", AccountRef: "acct-a", Billing: "subscription"}, {Service: "svc-b", AccountRef: "acct-b", Billing: "metered"}}
	obs.PossibleRoutes = []provider.Route{{Service: "svc-a", AccountRef: "acct-b", Billing: "metered"}}
	got, err := provider.Inspect(target, profile, &obs)
	if err != nil || got.Status != "unverified" || !diagnostic(got, "route_mismatch") || got.Observed.Constrained {
		t.Fatal("服务、账户、计费不得拆列拼接成新路径")
	}
	obs.PossibleRoutes = append([]provider.Route(nil), profile.Routes...)
	obs.PossibleRoutes = append(obs.PossibleRoutes, provider.Route{Billing: "unknown"})
	got, err = provider.Inspect(target, profile, &obs)
	if err != nil || len(got.Observed.PossibleRoutes) != 3 || !diagnostic(got, "route_unknown") || got.Status != "unverified" {
		t.Fatal("未知备用路径不能被过滤掉后放行")
	}
	_, profile, obs = inspectionFixture()
	obs.Forwarded = flag(true)
	got, err = provider.Inspect(target, profile, &obs)
	if err != nil || !diagnostic(got, "configuration_changed") || got.Observed.Constrained || !*got.Observed.Forwarded || *got.Expected.Forwarded {
		t.Fatal("预期直连和已观测转发须分别保留")
	}
}

func TestInspectNoSideEffectsOrPrivateReferences(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	dir := filepath.Join(t.TempDir(), "仅检查 配置")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const secret = "sk-fixture-never-copy-credential"
	marker := filepath.Join(dir, "hook-ran")
	config := filepath.Join(dir, "settings.json")
	b, _ := json.Marshal(map[string]any{
		"apiKeyHelper": "write marker " + marker, "hooks": []string{"write marker " + marker},
		"refresh_url": server.URL + "/refresh", "model_url": server.URL + "/model", "api_key": secret,
	})
	if err := os.WriteFile(config, b, 0600); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"CODEX_HOME": dir, "CLAUDE_CONFIG_DIR": dir, "OPENAI_API_KEY": secret, "ANTHROPIC_API_KEY": secret, "HTTP_PROXY": server.URL, "HTTPS_PROXY": server.URL} {
		t.Setenv(k, v)
	}
	beforeEnv := os.Environ()
	target, profile, obs := inspectionFixture()
	obs.LocalRef = config + "?private=" + secret
	obs.AuthClass = "helper_required"
	for range 3 {
		got, err := provider.Inspect(target, profile, &obs)
		if err != nil || !diagnostic(got, "auth_check_required") || got.Usage != "not_called" {
			t.Fatalf("应保留需要另行核对的原因: %+v, %v", got, err)
		}
		encoded, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		for _, output := range []string{string(encoded), fmt.Sprintf("%+v", got), fmt.Sprintf("%#v", got), fmt.Sprintf("%+v", got.Observed)} {
			for _, private := range []string{secret, config, server.URL, "apiKeyHelper", "LocalRef", "Trusted"} {
				if strings.Contains(output, private) {
					t.Fatal("诊断或序列化泄露了设备内引用、钩子或凭据")
				}
			}
		}
	}
	after, err := os.ReadFile(config)
	if err != nil || string(after) != string(b) || !reflect.DeepEqual(beforeEnv, os.Environ()) || calls.Load() != 0 {
		t.Fatal("只读检查发生了全局改写、身份刷新或网络调用")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("只读检查执行了配置钩子")
	}
}

func TestInspectRejectsSensitiveOrMalformedMetadata(t *testing.T) {
	for name, change := range map[string]func(*provider.InspectTarget, *provider.Profile, *provider.Observation){
		"secret target": func(r *provider.InspectTarget, _ *provider.Profile, _ *provider.Observation) {
			r.RunnerID = "sk-fixture-secret"
		},
		"unknown role":    func(r *provider.InspectTarget, _ *provider.Profile, _ *provider.Observation) { r.Role = "admin" },
		"unknown client":  func(r *provider.InspectTarget, _ *provider.Profile, _ *provider.Observation) { r.Client = "api" },
		"zero revision":   func(r *provider.InspectTarget, _ *provider.Profile, _ *provider.Observation) { r.ProfileRevision = 0 },
		"profile changed": func(_ *provider.InspectTarget, p *provider.Profile, _ *provider.Observation) { p.Revision++ },
		"unknown manager": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) { o.Manager = "magic" },
		"unknown auth": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.AuthClass = "signed-in"
		},
		"email in account": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.PossibleRoutes[0].AccountRef = "private@example.invalid"
		},
		"key in account": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.PossibleRoutes[0].AccountRef = "sk-fixture-secret"
		},
		"raw service URL": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.PossibleRoutes[0].Service = "https://user:password@service.invalid"
		},
		"signed evidence URL": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.EvidenceRef = "https://logs.invalid/?token=private"
		},
		"raw evidence path": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.EvidenceRef = `C:\Users\private\auth.json`
		},
		"raw version output": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.ClientVersion = "0.177.1\nBearer private"
		},
		"invalid billing": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.PossibleRoutes[0].Billing = "free"
		},
		"invalid UTF8": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) { o.ProfileID = "\xff" },
		"unbounded routes": func(_ *provider.InspectTarget, _ *provider.Profile, o *provider.Observation) {
			o.PossibleRoutes = make([]provider.Route, 257)
		},
	} {
		t.Run(name, func(t *testing.T) {
			target, profile, obs := inspectionFixture()
			change(&target, &profile, &obs)
			got, err := provider.Inspect(target, profile, &obs)
			if err == nil || !reflect.DeepEqual(got, provider.Inspection{}) {
				t.Fatal("无效或敏感元数据未被拒绝")
			}
			for _, private := range []string{"private", "password", "sk-fixture", "https://", "Bearer", "signed-in"} {
				if strings.Contains(err.Error(), private) {
					t.Fatal("错误文本回显原输入")
				}
			}
		})
	}
}

func TestInspectTrustCannotComeFromPayload(t *testing.T) {
	target, profile, original := inspectionFixture()
	b, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(b, &raw); err != nil {
		t.Fatal(err)
	}
	raw["Trusted"], raw["trusted"] = true, true
	b, _ = json.Marshal(raw)
	var obs provider.Observation
	if err := json.Unmarshal(b, &obs); err != nil {
		t.Fatal(err)
	}
	got, err := provider.Inspect(target, profile, &obs)
	if obs.Trusted || err == nil || !reflect.DeepEqual(got, provider.Inspection{}) {
		t.Fatal("自报的受信标志不能代替 Runner 身份核验")
	}
}

func TestInspectCopiesItsView(t *testing.T) {
	target, profile, obs := inspectionFixture()
	got, err := provider.Inspect(target, profile, &obs)
	if err != nil {
		t.Fatal(err)
	}
	profile.Routes[0].AccountRef = "acct-mutated"
	*profile.Forwarded = true
	obs.PossibleRoutes[0].AccountRef = "acct-mutated"
	*obs.Forwarded = true
	if got.Expected.Routes[0].AccountRef != "acct-7" || *got.Expected.Forwarded || got.Observed.PossibleRoutes[0].AccountRef != "acct-7" || *got.Observed.Forwarded {
		t.Fatal("后续配置变化改写了既有观测视图")
	}
	got.Expected.Routes[0].AccountRef, got.Observed.PossibleRoutes[0].AccountRef = "acct-view", "acct-view"
	*got.Expected.Forwarded, *got.Observed.Forwarded = false, false
	if profile.Routes[0].AccountRef != "acct-mutated" || obs.PossibleRoutes[0].AccountRef != "acct-mutated" || !*profile.Forwarded || !*obs.Forwarded {
		t.Fatal("修改展示结果反向改变了外部配置")
	}
}

func TestInspectConcurrentReadOnlyViews(t *testing.T) {
	target, profile, obs := inspectionFixture()
	beforeProfile, _ := json.Marshal(profile)
	beforeObservation, _ := json.Marshal(obs)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 50 {
				got, err := provider.Inspect(target, profile, &obs)
				if err != nil || got.Status != "observed" || got.Usage != "not_called" {
					t.Error("并发读取产生了不同事实")
					return
				}
				got.Expected.Routes[0].AccountRef = "view-only"
				got.Observed.PossibleRoutes[0].AccountRef = "view-only"
				*got.Expected.Forwarded = true
				*got.Observed.Forwarded = true
			}
		})
	}
	wg.Wait()
	afterProfile, _ := json.Marshal(profile)
	afterObservation, _ := json.Marshal(obs)
	if string(beforeProfile) != string(afterProfile) || string(beforeObservation) != string(afterObservation) {
		t.Fatal("诊断检查修改了共享的配置或观测")
	}
}
