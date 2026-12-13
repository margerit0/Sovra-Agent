package provider_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"sovra/internal/provider"
)

func managedJSON(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestManagedDecodingCannotGrantTrust(t *testing.T) {
	target, p, original := inspectionFixture()
	data := managedJSON(t, original)
	got, err := provider.DecodeManaged(data)
	if err != nil || got.Trusted || got.LocalRef != "" || got.ReadProblem != "" {
		t.Fatal("解析文件不能自行成为受信来源", got, err)
	}
	if _, err := provider.Inspect(target, p, &got); err == nil {
		t.Fatal("未经过设备接入端便取得信任")
	}
	got.Trusted = true // 仅本用例显式模拟已核实的设备接入上下文。
	check, err := provider.Inspect(target, p, &got)
	if err != nil || check.Status != "observed" || got.ObservedAt.Location() != time.UTC {
		t.Fatal(check, err)
	}
	got.PossibleRoutes[0].Service = "mutated"
	*got.Forwarded = true
	again, err := provider.DecodeManaged(data)
	if err != nil || again.PossibleRoutes[0].Service != original.PossibleRoutes[0].Service || *again.Forwarded {
		t.Fatal("解析结果共享可变字段")
	}
}

func TestManagedMissingFieldsStayUnknown(t *testing.T) {
	target, p, _ := inspectionFixture()
	for _, routes := range []any{nil, []any{}, []any{map[string]any{"account_ref": "acct-7"}}, []any{map[string]any{"service": "openai", "billing": nil}}} {
		raw := map[string]any{"runner_id": target.RunnerID, "profile_id": p.ID, "profile_revision": p.Revision,
			"client": p.Client, "possible_routes": routes}
		o, err := provider.DecodeManaged(managedJSON(t, raw))
		if err != nil || o.Manager != "unknown" || o.AuthClass != "unknown" || o.Forwarded != nil ||
			o.Constrained || o.EvidenceRef != "" || !o.ObservedAt.IsZero() {
			t.Fatal("缺省字段被当作确定事实", o, err)
		}
		for _, route := range o.PossibleRoutes {
			if route.Service != "" && route.AccountRef != "" || route.Billing != "unknown" {
				t.Fatal("拼凑或猜测了完整 tuple", route)
			}
		}
		o.Trusted = true
		check, err := provider.Inspect(target, p, &o)
		if err != nil || check.Status != "unverified" || check.Observed.Constrained ||
			!diagnostic(check, "route_unknown") || !diagnostic(check, "evidence_missing") {
			t.Fatal(check, err)
		}
		if !reflect.DeepEqual(check.Observed.PossibleRoutes, o.PossibleRoutes) {
			t.Fatal("预期配置填充了实际未知路径")
		}
	}
}

func TestManagedRejectsAmbiguousAndPrivateDocuments(t *testing.T) {
	_, _, o := inspectionFixture()
	base := string(managedJSON(t, o))
	with := func(key, raw string) string {
		return "{\"" + key + "\":" + raw + "," + base[1:]
	}
	cases := map[string][]byte{
		"empty":                 {},
		"null":                  []byte("null"),
		"array":                 []byte("[]"),
		"truncated":             []byte(base[:len(base)-1]),
		"trailing_document":     []byte(base + "{}"),
		"trailing_scalar":       []byte(base + "1"),
		"duplicate":             []byte(with("profile_id", "\"profile-other\"")),
		"escaped_duplicate":     []byte(with("profi\\u006ce_id", "\"profile-other\"")),
		"case_alias":            []byte(with("Profile_ID", "\"profile-other\"")),
		"nested_duplicate":      []byte(strings.Replace(base, "\"service\":\"openai\"", "\"service\":\"openai\",\"service\":\"svc-other\"", 1)),
		"nested_case_alias":     []byte(strings.Replace(base, "\"service\":\"openai\"", "\"Service\":\"openai\"", 1)),
		"trusted":               []byte(with("trusted", "true")),
		"Trusted":               []byte(with("Trusted", "true")),
		"private_reference":     []byte(with("LocalRef", "\"C:/private/credential.json\"")),
		"read_problem":          []byte(with("ReadProblem", "\"config_unavailable\"")),
		"api_key":               []byte(with("api_key", "\"sk-synthetic-secret\"")),
		"credential_script":     []byte(with("apiKeyHelper", "\"execute-private-helper\"")),
		"model_name":            []byte(with("model", "\"same-model\"")),
		"proxy":                 []byte(with("base_url", "\"https://private.invalid\"")),
		"secret_account":        []byte(strings.Replace(base, "acct-7", "sk-synthetic-secret", 1)),
		"raw_email":             []byte(strings.Replace(base, "acct-7", "private@example.invalid", 1)),
		"raw_service":           []byte(strings.Replace(base, "\"openai\"", "\"https://private.invalid\"", 1)),
		"unsafe_evidence":       []byte(strings.Replace(base, "obs-41", "C:/private/log", 1)),
		"wrong_type":            []byte(strings.Replace(base, "\"profile_revision\":1", "\"profile_revision\":\"1\"", 1)),
		"zero_revision":         []byte(strings.Replace(base, "\"profile_revision\":1", "\"profile_revision\":0", 1)),
		"missing_identity":      []byte(strings.Replace(base, "\"runner_id\":\"local-1\",", "", 1)),
		"unknown_client":        []byte(strings.Replace(base, "\"client\":\"codex\"", "\"client\":\"api\"", 1)),
		"unknown_manager_value": []byte(strings.Replace(base, "\"manager\":\"native\"", "\"manager\":\"magic\"", 1)),
		"invalid_billing":       []byte(strings.Replace(base, "subscription", "free", 1)),
		"invalid_utf8":          append([]byte(base[:len(base)-1]), 255, '}'),
		"oversized":             []byte(base + strings.Repeat(" ", provider.MaxManagedBytes)),
	}
	excess := o
	excess.PossibleRoutes = make([]provider.Route, 257)
	cases["too_many_routes"] = managedJSON(t, excess)
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := provider.DecodeManaged(data)
			if err == nil || !reflect.DeepEqual(got, provider.Observation{}) {
				t.Fatal("模糊或敏感文档未完整拒绝", got, err)
			}
			for _, raw := range []string{"private", "sk-synthetic", "credential.json", "https:", "execute-"} {
				if strings.Contains(err.Error(), raw) {
					t.Fatal("错误回显原始输入")
				}
			}
		})
	}
}

func TestManagedReadFailureIsNotActualObservation(t *testing.T) {
	target, profile, _ := inspectionFixture()
	for _, code := range []string{"config_unavailable", "config_not_approved", "config_invalid", "config_changed"} {
		o := provider.Observation{Trusted: true, RunnerID: target.RunnerID, ProfileID: target.ProfileID,
			ProfileRevision: target.ProfileRevision, Client: target.Client, ReadProblem: code}
		got, err := provider.Inspect(target, profile, &o)
		if err != nil || got.Status != "unverified" || got.Usage != "not_called" || got.Observed != nil ||
			len(got.Diagnostics) != 1 || !diagnostic(got, code) {
			t.Fatal("读取失败伪装成缺省配置或实际观测", got, err)
		}
		o.Trusted = false
		if _, err := provider.Inspect(target, profile, &o); err == nil {
			t.Fatal("失败信封跳过了信任核对")
		}
		o.Trusted, o.RunnerID = true, "device-other"
		if _, err := provider.Inspect(target, profile, &o); err == nil {
			t.Fatal("错设备的失败覆盖当前设备")
		}
	}
	o := provider.Observation{Trusted: true, RunnerID: target.RunnerID, ProfileID: target.ProfileID,
		ProfileRevision: target.ProfileRevision, Client: target.Client, ReadProblem: "private-raw-error"}
	if got, err := provider.Inspect(target, profile, &o); err == nil || !reflect.DeepEqual(got, provider.Inspection{}) || strings.Contains(err.Error(), "private") {
		t.Fatal("未限制读取失败码", got, err)
	}
}
