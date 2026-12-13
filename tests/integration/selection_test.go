package integration_test

import (
	"encoding/json"
	"errors"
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

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 只有测试显式生成观测和允许读取的临时文件；生产入口没有样例或默认目录。
func selectionConfig(device, id, client, manager string, forwarded bool) (provider.Profile, provider.Observation) {
	p := provider.Profile{ID: id, Revision: 1, Client: client, Manager: manager, Forwarded: &forwarded,
		Routes: []provider.Route{{Service: "service-" + client, AccountRef: "account-" + device + "-" + id, Billing: "subscription"}}}
	f := forwarded
	o := provider.Observation{RunnerID: device, ProfileID: id, ProfileRevision: 1, Client: client,
		ClientVersion: "1.2.3", Manager: manager, Forwarded: &f, AuthClass: "login",
		PossibleRoutes: append([]provider.Route(nil), p.Routes...), Constrained: true,
		EvidenceRef: "evidence-" + device + "-" + id, ObservedAt: time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)}
	if forwarded {
		o.AuthClass = "gateway"
	}
	return p, o
}

func observationFile(t *testing.T, dir string, p provider.Profile, o provider.Observation) (string, runner.ConfigFile) {
	t.Helper()
	path := filepath.Join(dir, p.ID+".json")
	writeObservation(t, path, o)
	ref, err := runner.AllowConfigFile(p, path)
	must(t, err)
	return path, ref
}

func writeObservation(t *testing.T, path string, o provider.Observation) {
	t.Helper()
	data, err := json.Marshal(o)
	must(t, err)
	must(t, os.WriteFile(path, data, 0600))
}

func configObserver(t *testing.T, device string, files ...runner.ConfigFile) *runner.ConfigObserver {
	t.Helper()
	observer, err := runner.NewConfigObserver(device, files...)
	must(t, err)
	return observer
}

func selectionWork(t *testing.T, s *store.Store, n int64) store.WorkRef {
	t.Helper()
	i := issue()
	i.Number += n
	i.EventID = fmt.Sprintf("selection:%d", n)
	return store.WorkRef{TriggerID: record(t, s, i, n).ID}
}

func selectionHas(got provider.Selection, code string) bool {
	for _, d := range got.Inspection.Diagnostics {
		if d.Code == code && d.NextAction != "" {
			return true
		}
	}
	return false
}

func checkedSelection(t *testing.T, got provider.Selection, id, layer, state string) {
	t.Helper()
	if got.Binding.Profile.ID != id || got.Binding.Layer != layer || got.Binding.State != state ||
		got.Binding.Revision != 1 || got.Inspection.Usage != "not_called" {
		t.Fatalf("配置选择或未调用边界不符: %+v", got)
	}
}

func TestSelectionDevicesAndFourPairs(t *testing.T) {
	for _, rc := range []string{"codex", "claude"} {
		for _, wc := range []string{"codex", "claude"} {
			t.Run(rc+"-"+wc, func(t *testing.T) {
				loc, s := setup(t)
				for i, device := range []string{"device-local", "device-cloud"} {
					dir := t.TempDir()
					rp, ro := selectionConfig(device, "native-router", rc, "native", false)
					wp, wo := selectionConfig(device, "native-worker", wc, "native", false)
					_, rf := observationFile(t, dir, rp, ro)
					_, wf := observationFile(t, dir, wp, wo)
					observer := configObserver(t, device, rf, wf)
					work := selectionWork(t, s, int64(i+1))
					client := rc
					if rc == "codex" {
						client = "" // 首次 Router 无偏好，复用 T024 的 Codex 默认。
					}
					router, err := observer.Bind(t.Context(), s, work, provider.SelectionInput{RunnerID: device, Role: "router", Client: client, Native: &rp})
					must(t, err)
					worker, err := observer.Bind(t.Context(), s, work, provider.SelectionInput{RunnerID: device, Role: "worker", Client: wc, Native: &wp})
					must(t, err)
					checkedSelection(t, router, rp.ID, "native", "bound")
					checkedSelection(t, worker, wp.ID, "native", "bound")
					for _, got := range []provider.Selection{router, worker} {
						if got.Binding.RunnerID != device || got.Inspection.Observed.RunnerID != device ||
							!strings.Contains(got.Inspection.Observed.PossibleRoutes[0].AccountRef, device) {
							t.Fatal("同名配置借用了另一设备身份", got)
						}
					}
					if router.Binding.WorkID != worker.Binding.WorkID || router.Binding.Profile.Client != rc || worker.Binding.Profile.Client != wc {
						t.Fatal("角色、客户端或原工作串用")
					}
				}
				db := inspect(t, loc)
				count(t, db, "provider_bindings", 4)
				assertBundle(t, db, 0)
				count(t, db, "assignments", 0)
				count(t, db, "outbox", 0)
			})
		}
	}
}

func TestSelectionManagedABCParallel(t *testing.T) {
	for _, manager := range []string{"cc_switch", "magpie"} {
		for _, forwarded := range []bool{false, true} {
			for _, rc := range []string{"codex", "claude"} {
				for _, wc := range []string{"codex", "claude"} {
					t.Run(fmt.Sprintf("%s-%t-%s-%s", manager, forwarded, rc, wc), func(t *testing.T) {
						loc, s := setup(t)
						var position int64
						for _, device := range []string{"device-local", "device-cloud"} {
							dir := t.TempDir()
							a, ao := selectionConfig(device, "external-a", rc, manager, forwarded)
							b, bo := selectionConfig(device, "role-b", wc, manager, forwarded)
							c, co := selectionConfig(device, "task-c", wc, manager, forwarded)
							// Worker 的外部配置按自己的客户端核对，不借用 Router 的 A。
							wa, wao := selectionConfig(device, "worker-external-a", wc, manager, forwarded)
							ap, af := observationFile(t, dir, a, ao)
							bp, bf := observationFile(t, dir, b, bo)
							cp, cf := observationFile(t, dir, c, co)
							wap, waf := observationFile(t, dir, wa, wao)
							before := map[string][]byte{}
							for _, path := range []string{ap, bp, cp, wap} {
								data, err := os.ReadFile(path)
								must(t, err)
								before[path] = data
							}
							observer := configObserver(t, device, af, bf, cf, waf)
							refs := make([]store.WorkRef, 3)
							for i := range refs {
								position++
								refs[i] = selectionWork(t, s, position)
							}
							routerIn := provider.SelectionInput{RunnerID: device, Role: "router", Client: rc, External: &a}
							workerIn := provider.SelectionInput{RunnerID: device, Role: "worker", Client: wc, RoleDefault: &b, External: &wa}
							inputs := []provider.SelectionInput{routerIn, workerIn, routerIn, workerIn}
							inputs[3].Task = &c
							var wg sync.WaitGroup
							start := make(chan struct{})
							results := make([]provider.Selection, 4)
							for i := range inputs {
								wg.Go(func() {
									<-start
									got, err := observer.Bind(t.Context(), s, refs[i/2], inputs[i])
									if err != nil {
										t.Error(err)
									}
									results[i] = got
								})
							}
							close(start)
							wg.Wait()
							for i, got := range results {
								want, layer := a.ID, "external"
								if i == 1 {
									want, layer = b.ID, "role"
								} else if i == 3 {
									want, layer = c.ID, "task"
								}
								checkedSelection(t, got, want, layer, "bound")
								if got.Inspection.Observed.Manager != manager || *got.Inspection.Observed.Forwarded != forwarded ||
									got.Inspection.Observed.PossibleRoutes[0].AccountRef != "account-"+device+"-"+want {
									t.Fatal("管理来源、转发或有效账户混用", got)
								}
							}
							following, err := observer.Bind(t.Context(), s, refs[2], workerIn)
							must(t, err)
							checkedSelection(t, following, b.ID, "role", "bound")
							for path, data := range before {
								after, err := os.ReadFile(path)
								must(t, err)
								if string(after) != string(data) {
									t.Fatal("并行指定改写了设备配置")
								}
							}
						}
						db := inspect(t, loc)
						count(t, db, "provider_bindings", 10)
						assertBundle(t, db, 0)
						count(t, db, "assignments", 0)
						count(t, db, "outbox", 0)
					})
				}
			}
		}
	}
}

func TestSelectionSpecifiedFailuresNeverFallThrough(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"missing_file", "config_unavailable"}, {"invalid_json", "config_invalid"},
		{"unapproved", "config_not_approved"}, {"unknown_upstream", "route_unknown"},
		{"missing_evidence", "evidence_missing"}, {"helper_required", "auth_check_required"},
		{"self_reported_trust", "config_invalid"}, {"wrong_device", "observation_mismatch"},
		{"wrong_revision", "observation_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loc, s := setup(t)
			p, o := selectionConfig("device-local", "task-c", "codex", "magpie", true)
			lower, lo := selectionConfig("device-local", "lower-b", "codex", "native", false)
			dir := t.TempDir()
			path, file := observationFile(t, dir, p, o)
			_, lowFile := observationFile(t, dir, lower, lo)
			files := []runner.ConfigFile{file, lowFile}
			switch tc.name {
			case "missing_file":
				must(t, os.Remove(path))
			case "invalid_json":
				must(t, os.WriteFile(path, []byte("{broken"), 0600))
			case "unapproved":
				files = files[1:]
			case "unknown_upstream":
				o.PossibleRoutes[0].Service = ""
				writeObservation(t, path, o)
			case "missing_evidence":
				o.EvidenceRef = ""
				writeObservation(t, path, o)
			case "helper_required":
				o.AuthClass = "helper_required"
				writeObservation(t, path, o)
			case "self_reported_trust":
				data, err := os.ReadFile(path)
				must(t, err)
				data = append([]byte("{\"trusted\":true,"), data[1:]...)
				must(t, os.WriteFile(path, data, 0600))
			case "wrong_device":
				o.RunnerID = "device-cloud"
				writeObservation(t, path, o)
			case "wrong_revision":
				o.ProfileRevision++
				writeObservation(t, path, o)
			}
			observer := configObserver(t, "device-local", files...)
			ref := selectionWork(t, s, 1)
			input := provider.SelectionInput{RunnerID: "device-local", Role: "router", Task: &p, RoleDefault: &lower, External: &lower, Native: &lower}
			got, err := observer.Bind(t.Context(), s, ref, input)
			must(t, err)
			checkedSelection(t, got, p.ID, "task", "paused")
			if !selectionHas(got, tc.code) {
				t.Fatalf("没有保存具体失败原因 %s: %+v", tc.code, got)
			}
			if tc.name == "unknown_upstream" && got.Inspection.Observed.PossibleRoutes[0].Service != "" {
				t.Fatal("从预期配置补齐了未知上游")
			}
			saved, err := s.Binding(t.Context(), ref, "router")
			must(t, err)
			if !reflect.DeepEqual(saved, got) {
				t.Fatal("失败诊断没有与原选择一起落账")
			}
			// 只有新工作的确定未指定才能检查下一层。
			input.Task = nil
			next, err := observer.Bind(t.Context(), s, selectionWork(t, s, 2), input)
			must(t, err)
			checkedSelection(t, next, lower.ID, "role", "bound")
			old, err := observer.Bind(t.Context(), s, ref, input)
			must(t, err)
			checkedSelection(t, old, p.ID, "task", "paused")
			assertBundle(t, inspect(t, loc), 0)
		})
	}
}

func TestSelectionOriginalSurvivesUpdatesAndRestart(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	noise := issue()
	noise.Author.ID, noise.EventID = "not-allowed", "noise"
	record(t, s, noise, 1)
	_, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, 1)
	must(t, err)
	ref := selectionWork(t, s, 2)
	p, o := selectionConfig("device-local", "pool-a", "codex", "magpie", true)
	second := provider.Route{Service: "service-b", AccountRef: "account-b", Billing: "metered"}
	p.Routes = append(p.Routes, second)
	o.PossibleRoutes = append(o.PossibleRoutes, second)
	b, bo := selectionConfig("device-local", "external-b", "claude", "cc_switch", false)
	dir := t.TempDir()
	path, file := observationFile(t, dir, p, o)
	_, bf := observationFile(t, dir, b, bo)
	observer := configObserver(t, "device-local", file, bf)
	input := provider.SelectionInput{RunnerID: "device-local", Role: "router", External: &p}
	initial, err := observer.Bind(ctx, s, ref, input)
	must(t, err)
	input.Client, input.External = "claude", &b
	outcome, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, ref.TriggerID)
	must(t, err)
	if outcome.TicketID == ref.TriggerID || outcome.TicketID == 0 {
		t.Fatal("反例必须区分事件与工单数值")
	}
	ticket := store.WorkRef{TicketID: outcome.TicketID}
	for range 3 {
		i := issue()
		i.Number += 2
		i.EventID = "selection:2"
		if replay := record(t, s, i, 2); !replay.Replay || replay.ID != ref.TriggerID {
			t.Fatal(replay)
		}
		got, err := observer.Bind(ctx, s, ticket, input)
		must(t, err)
		if !reflect.DeepEqual(got.Binding, initial.Binding) {
			t.Fatal("转单或外部改选重新继承了配置", got)
		}
	}
	newWork, err := observer.Bind(ctx, s, selectionWork(t, s, 3), input)
	must(t, err)
	checkedSelection(t, newWork, b.ID, "external", "bound")
	must(t, s.Close())
	s = start(t, loc)
	observer = configObserver(t, "device-local", file, bf)
	// 原完整池内轮换可核对，同名新修订、扩容与拆列拼接均不能扩大旧快照。
	for _, tc := range []struct {
		name     string
		revision int64
		routes   []provider.Route
		code     string
	}{
		{"rotation", 1, []provider.Route{second}, ""},
		{"new_revision", 2, p.Routes, "observation_mismatch"},
		{"expanded", 1, append(append([]provider.Route(nil), p.Routes...), provider.Route{Service: "service-c", AccountRef: "account-c", Billing: "extra_paid"}), "route_mismatch"},
		{"spliced", 1, []provider.Route{{Service: p.Routes[0].Service, AccountRef: second.AccountRef, Billing: second.Billing}}, "route_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := o
			current.ProfileRevision, current.PossibleRoutes = tc.revision, tc.routes
			writeObservation(t, path, current)
			got, err := observer.Bind(ctx, s, ticket, input)
			must(t, err)
			want := "bound"
			if tc.code != "" {
				want = "paused"
				if !selectionHas(got, tc.code) {
					t.Fatal(got)
				}
			}
			checkedSelection(t, got, p.ID, "external", want)
			if got.Binding.WorkID != initial.Binding.WorkID || !reflect.DeepEqual(got.Binding.Profile, initial.Binding.Profile) {
				t.Fatal("重启后丢失原配置修订或完整路径集合")
			}
		})
	}
	writeObservation(t, path, o)
	recovered, err := observer.Bind(ctx, s, ticket, input)
	must(t, err)
	if !reflect.DeepEqual(recovered.Binding, initial.Binding) {
		t.Fatal("恢复原观测未保持原工作")
	}
	cloudP, cloudO := selectionConfig("device-cloud", p.ID, p.Client, p.Manager, true)
	_, cloudFile := observationFile(t, t.TempDir(), cloudP, cloudO)
	cloud := configObserver(t, "device-cloud", cloudFile)
	input.RunnerID = "device-cloud"
	moved, err := cloud.Bind(ctx, s, ticket, input)
	must(t, err)
	if !selectionHas(moved, "runner_changed") || moved.Binding.RunnerID != initial.Binding.RunnerID || moved.Binding.WorkID != initial.Binding.WorkID {
		t.Fatal("同名配置跨设备接管原工作", moved)
	}
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "provider_bindings", 2)
	count(t, db, "assignments", 0)
	count(t, db, "outbox", 0)
}

func TestSelectionConcurrentFirstObservation(t *testing.T) {
	loc, s := setup(t)
	ref := selectionWork(t, s, 1)
	a, ao := selectionConfig("device-local", "profile-a", "codex", "cc_switch", false)
	b, bo := selectionConfig("device-local", "profile-b", "codex", "magpie", true)
	dir := t.TempDir()
	_, af := observationFile(t, dir, a, ao)
	_, bf := observationFile(t, dir, b, bo)
	observer := configObserver(t, "device-local", af, bf)
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]provider.Selection, 24)
	for i := range results {
		wg.Go(func() {
			p := &a
			if i%2 != 0 {
				p = &b
			}
			<-start
			got, err := observer.Bind(t.Context(), s, ref, provider.SelectionInput{RunnerID: "device-local", Role: "router", External: p})
			if err != nil {
				t.Error(err)
			}
			results[i] = got
		})
	}
	close(start)
	wg.Wait()
	for _, got := range results {
		if got.Binding.Profile.ID != results[0].Binding.Profile.ID || got.Binding.WorkID != results[0].Binding.WorkID {
			t.Fatal("并发观测替换了已提交的首次选择")
		}
	}
	// 用相反偏好复核也应读取胜出绑定的文件，而非刚选的默认。
	opposite := &a
	if results[0].Binding.Profile.ID == a.ID {
		opposite = &b
	}
	input := provider.SelectionInput{RunnerID: "device-local", Role: "router", Task: opposite}
	got, err := observer.Bind(t.Context(), s, ref, input)
	must(t, err)
	checkedSelection(t, got, results[0].Binding.Profile.ID, "external", "bound")
	db := inspect(t, loc)
	count(t, db, "provider_bindings", 1)
	var n int
	must(t, db.QueryRow("SELECT count(*) FROM provider_binding_checks").Scan(&n))
	for range 3 {
		_, err = observer.Bind(t.Context(), s, ref, input)
		must(t, err)
	}
	count(t, db, "provider_binding_checks", n)
}

func TestSelectionReadOnlyAndPrivateReferences(t *testing.T) {
	const secret = "sk-synthetic-never-return"
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	privateDir := t.TempDir()
	marker := filepath.Join(privateDir, "helper-ran")
	private := filepath.Join(privateDir, "private.json")
	data, err := json.Marshal(map[string]any{"api_key": secret, "apiKeyHelper": "write " + marker, "model_url": server.URL, "refresh_url": server.URL})
	must(t, err)
	must(t, os.WriteFile(private, data, 0600))
	for _, key := range []string{"CODEX_HOME", "CLAUDE_CONFIG_DIR", "CC_SWITCH_HOME", "MAGPIE_HOME"} {
		t.Setenv(key, privateDir)
	}
	t.Setenv("OPENAI_API_KEY", secret)
	t.Setenv("ANTHROPIC_API_KEY", secret)
	t.Setenv("HTTP_PROXY", server.URL)
	t.Setenv("HTTPS_PROXY", server.URL)
	beforeEnv := os.Environ()
	loc, s := setup(t)
	p, o := selectionConfig("device-local", "approved-c", "codex", "unknown", false)
	p.Routes[0].Billing, o.PossibleRoutes[0].Billing = "metered", "metered"
	o.AuthClass = "api_key" // 名称和直连都不证明使用订阅。
	path, file := observationFile(t, t.TempDir(), p, o)
	before, err := os.ReadFile(path)
	must(t, err)
	observer := configObserver(t, "device-local", file)
	ref := selectionWork(t, s, 1)
	input := provider.SelectionInput{RunnerID: "device-local", Role: "router", Task: &p}
	for range 3 {
		got, err := observer.Bind(t.Context(), s, ref, input)
		must(t, err)
		checkedSelection(t, got, p.ID, "task", "bound")
		if got.Inspection.Observed.Manager != "unknown" || *got.Inspection.Observed.Forwarded || got.Inspection.Observed.PossibleRoutes[0].Billing != "metered" {
			t.Fatal("用管理工具、客户端或转发方式推断了服务与计费")
		}
		obs, err := observer.Observe(t.Context(), got.Inspection.Target)
		must(t, err)
		if !obs.Trusted || obs.LocalRef != "" {
			t.Fatal("设备信任或本机引用跨越边界")
		}
		for _, value := range []any{file, observer, obs, got} {
			encoded, err := json.Marshal(value)
			must(t, err)
			for _, text := range []string{string(encoded), fmt.Sprintf("%+v", value), fmt.Sprintf("%#v", value)} {
				for _, sensitive := range []string{secret, path, privateDir, marker, server.URL} {
					if strings.Contains(text, sensitive) {
						t.Fatal("返回值或普通日志暴露了设备内引用")
					}
				}
			}
		}
	}
	after, err := os.ReadFile(path)
	must(t, err)
	privateAfter, err := os.ReadFile(private)
	must(t, err)
	if string(before) != string(after) || string(data) != string(privateAfter) || !reflect.DeepEqual(beforeEnv, os.Environ()) || calls.Load() != 0 {
		t.Fatal("检查访问了网络或改写配置与环境")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("执行了凭据脚本")
	}
	db := inspect(t, loc)
	var saved string
	must(t, db.QueryRow("SELECT inspection FROM provider_binding_checks LIMIT 1").Scan(&saved))
	if strings.Contains(saved, path) || strings.Contains(saved, secret) || strings.Contains(saved, "trusted") {
		t.Fatal("原始设备数据落入账本")
	}
	count(t, db, "provider_binding_checks", 1)
	count(t, db, "outbox", 0)
}

func TestSelectionRestoreAndStoppedWork(t *testing.T) {
	ctx := t.Context()
	loc, live := setup(t)
	ref := selectionWork(t, live, 1)
	p, o := selectionConfig("device-local", "profile-a", "codex", "cc_switch", false)
	_, file := observationFile(t, t.TempDir(), p, o)
	observer := configObserver(t, "device-local", file)
	input := provider.SelectionInput{RunnerID: "device-local", Role: "router", External: &p}
	initial, err := observer.Bind(ctx, live, ref, input)
	must(t, err)
	snapshot, dst := fresh(t, "观测快照"), fresh(t, "观测恢复")
	must(t, live.Backup(ctx, snapshot))
	must(t, store.Restore(ctx, snapshot, dst))
	for range 2 {
		restored := start(t, dst)
		history, err := restored.Binding(ctx, ref, "router")
		must(t, err)
		if !reflect.DeepEqual(history, initial) {
			t.Fatal("快照丢失历史核对")
		}
		for _, role := range []string{"router", "worker"} {
			current := input
			current.Role, current.Client = role, "codex"
			got, err := observer.Bind(ctx, restored, ref, current)
			if !errors.Is(err, store.ErrRestoring) || !reflect.DeepEqual(got, provider.Selection{}) {
				t.Fatal("历史 bound 被当成新放行或绕过 write", got, err)
			}
		}
		count(t, inspect(t, dst), "provider_binding_checks", 1)
		must(t, restored.Close())
	}
	outcome, err := (engine.Evaluator{Ledger: live, Router: allow}).Eval(ctx, ref.TriggerID)
	must(t, err)
	must(t, live.Revoke(ctx, outcome.TicketID))
	got, err := observer.Bind(ctx, live, store.WorkRef{TicketID: outcome.TicketID}, input)
	must(t, err)
	checkedSelection(t, got, p.ID, "external", "paused")
	if !selectionHas(got, "work_denied") {
		t.Fatal("观测复活了已停止工单")
	}
	db := inspect(t, loc)
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "mandates WHERE status='revoked'", 1)
	count(t, db, "assignments", 0)
	count(t, db, "outbox", 0)
}
