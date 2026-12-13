package provider_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"sovra/internal/provider"
)

func choice(id, client string) (provider.Profile, provider.Observation) {
	_, p, o := inspectionFixture()
	p.ID, p.Client = id, client
	o.ProfileID, o.Client = id, client
	return p, o
}

func selected(t *testing.T, in provider.SelectionInput, old *provider.Binding, o *provider.Observation) provider.Selection {
	t.Helper()
	r, err := provider.Select("work-1", in, old, o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Inspection.Usage != "not_called" || r.Binding.Revision != 1 {
		t.Fatalf("选择不能变成发送或改选: %+v", r)
	}
	return r
}

func TestSelectPriorityAndRoleIndependence(t *testing.T) {
	a, _ := choice("external-a", "codex")
	b, _ := choice("role-b", "codex")
	c, _ := choice("task-c", "codex")
	n, _ := choice("native-login", "codex")
	for _, tc := range []struct {
		name, layer, id      string
		task, role, external *provider.Profile
	}{
		{"task wins", "task", c.ID, &c, &b, &a},
		{"role wins", "role", b.ID, nil, &b, &a},
		{"external wins", "external", a.ID, nil, nil, &a},
		{"native only without external", "native", n.ID, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := provider.SelectionInput{RunnerID: "local-1", Role: "router", Task: tc.task, RoleDefault: tc.role, External: tc.external, Native: &n}
			_, o := choice(tc.id, "codex")
			got := selected(t, in, nil, &o)
			if got.Binding.Profile.ID != tc.id || got.Binding.Layer != tc.layer || got.Binding.State != "bound" || got.Binding.Profile.Client != "codex" {
				t.Fatalf("选择层不符: %+v", got)
			}
		})
	}
	for _, routerClient := range []string{"codex", "claude"} {
		for _, workerClient := range []string{"codex", "claude"} {
			rp, ro := choice("router-profile", routerClient)
			wp, wo := choice("worker-profile", workerClient)
			router := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "router", Client: routerClient, Native: &rp}, nil, &ro)
			worker := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "worker", Client: workerClient, Task: &wp}, nil, &wo)
			if router.Binding.Role != "router" || worker.Binding.Role != "worker" || router.Binding.Profile.Client != routerClient || worker.Binding.Profile.Client != workerClient {
				t.Fatal("两角色串用配置")
			}
		}
	}
}

func TestSelectUnavailableNeverFallsThrough(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		change     func(*provider.Observation)
	}{
		{"auth unavailable", "auth_unavailable", func(o *provider.Observation) { o.AuthClass = "unavailable" }},
		{"isolation lost", "isolation_unverified", func(o *provider.Observation) { o.Constrained = false }},
		{"missing evidence", "evidence_missing", func(o *provider.Observation) { o.EvidenceRef = "" }},
		{"unknown account", "route_unknown", func(o *provider.Observation) { o.PossibleRoutes[0].AccountRef = "" }},
		{"other device", "observation_mismatch", func(o *provider.Observation) { o.RunnerID = "cloud-1" }},
		{"other client", "observation_mismatch", func(o *provider.Observation) { o.Client = "claude" }},
		{"other profile", "observation_mismatch", func(o *provider.Observation) { o.ProfileID = "profile-b" }},
		{"other revision", "observation_mismatch", func(o *provider.Observation) { o.ProfileRevision++ }},
		{"untrusted", "observation_untrusted", func(o *provider.Observation) { o.Trusted = false }},
		{"unsafe metadata", "observation_invalid", func(o *provider.Observation) { o.EvidenceRef = "sk-private-secret" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, o := choice("specified-a", "codex")
			b, _ := choice("available-b", "codex")
			tc.change(&o)
			got := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "router", Task: &a, RoleDefault: &b, External: &b, Native: &b}, nil, &o)
			if got.Binding.Profile.ID != a.ID || got.Binding.Layer != "task" || got.Binding.State != "paused" || !diagnostic(got.Inspection, tc.code) {
				t.Fatalf("不可用指定被覆盖或无诊断: %+v", got)
			}
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "private-secret") || strings.Contains(string(data), o.LocalRef) {
				t.Fatal("诊断泄露设备数据")
			}
		})
	}
	for _, layer := range []string{"task", "role", "external", "native"} {
		a, _ := choice("missing-a", "codex")
		b, _ := choice("available-b", "codex")
		in := provider.SelectionInput{RunnerID: "local-1", Role: "router", Native: &b}
		switch layer {
		case "task":
			in.Task, in.RoleDefault = &a, &b
		case "role":
			in.RoleDefault, in.External = &a, &b
		case "external":
			in.External = &a
		case "native":
			in.Native = &a
		}
		got := selected(t, in, nil, nil)
		if got.Binding.State != "paused" || got.Binding.Profile.ID != a.ID || got.Binding.Layer != layer || got.Inspection.Observed != nil || !diagnostic(got.Inspection, "observation_missing") {
			t.Fatal("没有观测时仍须保留原选择", got)
		}
	}
}

func TestSelectKeepsInitialSnapshotAndRecoversOnlyOriginal(t *testing.T) {
	a, ao := choice("external-a", "codex")
	b, bo := choice("external-b", "codex")
	first := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "router", External: &a}, nil, &ao)
	in := provider.SelectionInput{RunnerID: "local-1", Role: "router", Client: "claude", Task: &b, RoleDefault: &b, External: &b}
	paused := selected(t, in, &first.Binding, &bo)
	if paused.Binding.Profile.ID != a.ID || paused.Binding.State != "paused" || paused.Binding.Layer != "external" || !diagnostic(paused.Inspection, "observation_mismatch") {
		t.Fatal("旧工作重新继承外部 B", paused)
	}
	recovered := selected(t, in, &paused.Binding, &ao)
	if !reflect.DeepEqual(recovered.Binding, first.Binding) || recovered.Inspection.Status != "observed" {
		t.Fatal("恢复 A 时改了原配置", recovered)
	}
	in.RunnerID = "cloud-1"
	ao.RunnerID = "cloud-1"
	moved := selected(t, in, &first.Binding, &ao)
	if moved.Binding.RunnerID != "local-1" || moved.Binding.State != "paused" || !diagnostic(moved.Inspection, "runner_changed") {
		t.Fatal("同名配置被跨设备冒用", moved)
	}
}

func TestSelectPoolRotationCannotExpandOrSplice(t *testing.T) {
	a, o := choice("pool-a", "claude")
	a.Manager, o.Manager = "magpie", "magpie"
	a.Forwarded, o.Forwarded = flag(true), flag(true)
	a.Routes = []provider.Route{{Service: "svc-a", AccountRef: "account-a", Billing: "subscription"}, {Service: "svc-b", AccountRef: "account-b", Billing: "subscription"}}
	o.PossibleRoutes = append([]provider.Route(nil), a.Routes...)
	in := provider.SelectionInput{RunnerID: "local-1", Role: "worker", Client: "claude", External: &a}
	first := selected(t, in, nil, &o)
	if first.Binding.State != "bound" {
		t.Fatal(first)
	}
	// 保存的是完整池，当前只观测到 A 或 B 均不改变绑定和修订。
	for _, route := range a.Routes {
		o.PossibleRoutes = []provider.Route{route}
		got := selected(t, in, &first.Binding, &o)
		if !reflect.DeepEqual(got.Binding, first.Binding) {
			t.Fatal("池内轮换改变绑定", got)
		}
	}
	for _, route := range []provider.Route{
		{Service: "svc-a", AccountRef: "account-b", Billing: "subscription"},
		{Service: "svc-b", AccountRef: "account-a", Billing: "subscription"},
		{Service: "svc-a", AccountRef: "account-a", Billing: "metered"},
		{Service: "svc-c", AccountRef: "account-c", Billing: "subscription"},
	} {
		// 连传入的“最新同名配置”也扩容，不能拿它覆盖原快照。
		expanded := a
		expanded.Routes = append(append([]provider.Route(nil), a.Routes...), route)
		in.External = &expanded
		o.PossibleRoutes = []provider.Route{route}
		got := selected(t, in, &first.Binding, &o)
		if got.Binding.State != "paused" || !diagnostic(got.Inspection, "route_mismatch") || !reflect.DeepEqual(got.Binding.Profile.Routes, first.Binding.Profile.Routes) {
			t.Fatal("扩容或拆列组合扩大原集合", got)
		}
	}
}

func TestSelectRejectsInvalidIdentityWithoutInventingDefaults(t *testing.T) {
	p, o := choice("profile-a", "codex")
	valid := provider.SelectionInput{RunnerID: "local-1", Role: "router", Native: &p}
	for _, change := range []func(*provider.SelectionInput){
		func(in *provider.SelectionInput) { in.Role = "admin" },
		func(in *provider.SelectionInput) { in.RunnerID = "" },
		func(in *provider.SelectionInput) { in.Client = "api" },
		func(in *provider.SelectionInput) { in.Role = "worker" },
		func(in *provider.SelectionInput) { in.Native = nil },
		func(in *provider.SelectionInput) { in.Task = &provider.Profile{} },
		func(in *provider.SelectionInput) { q := p; q.ID = "sk-not-a-profile"; in.Task = &q },
		func(in *provider.SelectionInput) { q := p; q.Client = "claude"; in.Task = &q },
	} {
		in := valid
		change(&in)
		got, err := provider.Select("work-1", in, nil, &o)
		if err == nil || !reflect.DeepEqual(got, provider.Selection{}) {
			t.Fatal("无效选择应安全拒绝", got, err)
		}
	}
	first := selected(t, valid, nil, &o)
	for _, change := range []func(*provider.Binding){
		func(b *provider.Binding) { b.WorkID = "work-2" },
		func(b *provider.Binding) { b.Role = "worker" },
		func(b *provider.Binding) { b.Revision = 0 },
		func(b *provider.Binding) { b.Layer = "fallback" },
		func(b *provider.Binding) { b.State = "sending" },
	} {
		b := first.Binding
		change(&b)
		if _, err := provider.Select("work-1", valid, &b, &o); err == nil {
			t.Fatal("不能复用错工作或损坏的绑定")
		}
	}
	if _, err := provider.Select("../session", valid, nil, &o); err == nil {
		t.Fatal("工作键不能是会话路径")
	}
}

func TestSelectDoesNotShareMutableStateOrTrustJSON(t *testing.T) {
	p, o := choice("profile-a", "codex")
	in := provider.SelectionInput{RunnerID: "local-1", Role: "router", Task: &p}
	first := selected(t, in, nil, &o)
	p.Routes[0].AccountRef = "changed-input"
	*p.Forwarded = true
	if first.Binding.Profile.Routes[0].AccountRef != "acct-7" || *first.Binding.Profile.Forwarded {
		t.Fatal("原绑定随输入被改写")
	}
	first.Inspection.Expected.Routes[0].AccountRef = "changed-view"
	*first.Inspection.Expected.Forwarded = true
	if first.Binding.Profile.Routes[0].AccountRef != "acct-7" || *first.Binding.Profile.Forwarded {
		t.Fatal("视图改写固定配置")
	}
	again := selected(t, in, &first.Binding, &o)
	again.Binding.Profile.Routes[0].AccountRef = "changed-output"
	*again.Binding.Profile.Forwarded = true
	if first.Binding.Profile.Routes[0].AccountRef != "acct-7" || *first.Binding.Profile.Forwarded {
		t.Fatal("两次绑定共享可变字段")
	}
	data, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var forged provider.Observation
	data = append([]byte(`{"Trusted":true,`), data[1:]...)
	if err = json.Unmarshal(data, &forged); err != nil {
		t.Fatal(err)
	}
	got := selected(t, in, &first.Binding, &forged)
	if got.Binding.State != "paused" || !diagnostic(got.Inspection, "observation_untrusted") {
		t.Fatal("JSON 自报取得信任", got)
	}
}

func TestSelectUnknownSnapshotCannotBeFilledFromNewSettings(t *testing.T) {
	p, obs := choice("unresolved-profile", "codex")
	p.Routes = nil
	in := provider.SelectionInput{RunnerID: "local-1", Role: "router", External: &p}
	first := selected(t, in, nil, nil)
	if first.Binding.State != "paused" || len(first.Binding.Profile.Routes) != 0 {
		t.Fatal(first)
	}
	p.Routes = append([]provider.Route(nil), obs.PossibleRoutes...)
	again := selected(t, in, &first.Binding, &obs)
	if again.Binding.State != "paused" || len(again.Binding.Profile.Routes) != 0 || !diagnostic(again.Inspection, "expected_route_unknown") || !diagnostic(again.Inspection, "route_mismatch") {
		t.Fatal("新设置填充了原先未知的范围", again)
	}
	// 真正可用的原绑定也不能被同名配置的新修订或新账户替换。
	valid := selected(t, in, nil, &obs)
	p.Revision++
	obs.ProfileRevision++
	next := selected(t, in, &valid.Binding, &obs)
	if next.Binding.Profile.Revision != 1 || next.Binding.State != "paused" || !diagnostic(next.Inspection, "observation_mismatch") {
		t.Fatal(next)
	}
}
