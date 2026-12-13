package integration_test

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

func usageRegister(t *testing.T, s *store.Store, ref store.WorkRef, role, id string) provider.UsageRequest {
	t.Helper()
	b, err := s.Binding(t.Context(), ref, role)
	must(t, err)
	r, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: id, Role: role,
		RunnerID: b.Binding.RunnerID, BindingRevision: b.Binding.Revision, OperationID: "model-" + id, Fingerprint: strings.Repeat("a", 64)})
	must(t, err)
	return r
}

func usageSynthetic(r provider.UsageRequest, id, kind string) provider.UsageEvidence {
	return provider.UsageEvidence{Trusted: true, Source: "synthetic-source", ID: id, Kind: kind, Target: r.Target,
		Time: time.Unix(1000, 0), Ref: "synthetic-proof-" + id}
}

func usagePost(t *testing.T, s *store.Store, r provider.UsageRequest, e provider.UsageEvidence) provider.Usage {
	t.Helper()
	u, err := s.ReconcileUsage(t.Context(), r.Target.RequestID, &e)
	must(t, err)
	return u
}

// 此入口只存在于测试：显式合成原出口、结果和用量凭据，没有实际模型调用。
func usageDelivered(t *testing.T, s *store.Store, r provider.UsageRequest, amount *provider.UsageAmount) provider.Usage {
	t.Helper()
	e := usageSynthetic(r, "delivery-"+r.Target.RequestID, "delivery")
	e.Delivery = "sent"
	usagePost(t, s, r, e)
	e = usageSynthetic(r, "origin-"+r.Target.RequestID, "usage")
	e.Scope, e.ActualRoute, e.Amount = "request", &r.Binding.Profile.Routes[0], amount
	return usagePost(t, s, r, e)
}

func TestUsageEventTicketRestartAndZeroSending(t *testing.T) {
	ctx := t.Context()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1); w.WriteHeader(http.StatusForbidden) }))
	t.Cleanup(server.Close)
	private := filepath.Join(t.TempDir(), "private.json")
	const secret = "sk-synthetic-private"
	data, err := json.Marshal(map[string]any{"api_key": secret, "refresh_url": server.URL, "model_url": server.URL})
	must(t, err)
	must(t, os.WriteFile(private, data, 0600))
	t.Setenv("CODEX_HOME", filepath.Dir(private))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Dir(private))
	t.Setenv("OPENAI_API_KEY", secret)
	t.Setenv("HTTP_PROXY", server.URL)
	beforeEnv := os.Environ()
	loc, s := setup(t)
	noise := issue()
	noise.Author.ID, noise.EventID = "not-allowed", "noise"
	record(t, s, noise, 1)
	_, err = (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, 1)
	must(t, err)
	ref := selectionWork(t, s, 2)
	a, ao := bindingFixture("profile-a")
	b, bo := bindingFixture("profile-b")
	original, err := s.Bind(ctx, ref, a, &ao)
	must(t, err)
	req := usageRegister(t, s, ref, "router", "request-original")
	initial, err := s.Usage(ctx, req.Target.RequestID)
	must(t, err)
	if initial.State != "not_called" || initial.Delivery != "not_called" {
		t.Fatal(initial)
	}
	outcome, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, ref.TriggerID)
	must(t, err)
	if outcome.TicketID == ref.TriggerID || outcome.TicketID == 0 {
		t.Fatal("反例必须区分工单与事件数值")
	}
	ticket := store.WorkRef{TicketID: outcome.TicketID}
	for range 3 {
		i := issue()
		i.Number += 2
		i.EventID = "selection:2"
		if rec := record(t, s, i, 2); !rec.Replay || rec.ID != ref.TriggerID {
			t.Fatal(rec)
		}
		got, err := s.Bind(ctx, ticket, b, &ao)
		must(t, err)
		if !reflect.DeepEqual(got.Binding, original.Binding) {
			t.Fatal("外部 B 覆盖原请求的 A")
		}
		if again := usageRegister(t, s, ticket, "router", req.Target.RequestID); !reflect.DeepEqual(again, req) {
			t.Fatal("转单或重投改变身份")
		}
	}
	newRef := selectionWork(t, s, 3)
	_, err = s.Bind(ctx, newRef, b, &bo)
	must(t, err)
	newReq := usageRegister(t, s, newRef, "router", "request-new")
	if newReq.Binding.Profile.ID != "profile-b" || newReq.Target.WorkID == req.Target.WorkID {
		t.Fatal(newReq)
	}
	must(t, s.Close())
	s = start(t, loc)
	if again := usageRegister(t, s, ticket, "router", req.Target.RequestID); !reflect.DeepEqual(again, req) {
		t.Fatal("重启重新继承")
	}
	u := usageDelivered(t, s, req, nil)
	result := usageSynthetic(req, "result-original", "result")
	result.Business = "completed"
	u = usagePost(t, s, req, result)
	if u.State != "verified" || u.Business != "completed" || u.AmountState == "settled" || u.Amount != nil || u.Request.Binding.Profile.ID != "profile-a" {
		t.Fatal(u)
	}
	encoded, err := json.Marshal(u)
	must(t, err)
	for _, raw := range []string{secret, private, server.URL} {
		if strings.Contains(string(encoded), raw) {
			t.Fatal("私有数据进入核对")
		}
	}
	after, err := os.ReadFile(private)
	must(t, err)
	if string(after) != string(data) || !reflect.DeepEqual(beforeEnv, os.Environ()) || requests.Load() != 0 {
		t.Fatal("核对触发发送、刷新或全局修改")
	}
	db := inspect(t, loc)
	assertBundle(t, db, 1)
	count(t, db, "provider_usage_requests", 2)
	count(t, db, "assignments", 0)
	count(t, db, "tool_calls", 0)
	count(t, db, "outbox", 0)
}

func TestUsageBothDevicesFourPairsKeepRolesSeparate(t *testing.T) {
	for _, rc := range []string{"codex", "claude"} {
		for _, wc := range []string{"codex", "claude"} {
			t.Run(rc+"-"+wc, func(t *testing.T) {
				loc, s := setup(t)
				for i, device := range []string{"device-local", "device-cloud"} {
					ref := selectionWork(t, s, int64(i+1))
					rp, ro := selectionConfig(device, "native-router", rc, "native", false)
					wp, wo := selectionConfig(device, "native-worker", wc, "native", false)
					dir := t.TempDir()
					_, rf := observationFile(t, dir, rp, ro)
					_, wf := observationFile(t, dir, wp, wo)
					observer := configObserver(t, device, rf, wf)
					for _, item := range []struct {
						role, client string
						p            *provider.Profile
					}{{"router", rc, &rp}, {"worker", wc, &wp}} {
						_, err := observer.Bind(t.Context(), s, ref, provider.SelectionInput{RunnerID: device, Role: item.role, Client: item.client, Native: item.p})
						must(t, err)
					}
					accepted, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), ref.TriggerID)
					must(t, err)
					ticket := store.WorkRef{TicketID: accepted.TicketID}
					reqs := []provider.UsageRequest{usageRegister(t, s, ticket, "router", fmt.Sprintf("r-%d", i)), usageRegister(t, s, ticket, "worker", fmt.Sprintf("w-%d", i))}
					var wg sync.WaitGroup
					for _, r := range reqs {
						wg.Go(func() {
							e := usageSynthetic(r, "delivery-"+r.Target.RequestID, "delivery")
							e.Delivery = "sent"
							if _, err := s.ReconcileUsage(t.Context(), r.Target.RequestID, &e); err != nil {
								t.Error(err)
								return
							}
							e = usageSynthetic(r, "origin-"+r.Target.RequestID, "usage")
							e.Scope, e.ActualRoute = "request", &r.Binding.Profile.Routes[0]
							u, err := s.ReconcileUsage(t.Context(), r.Target.RequestID, &e)
							if err != nil || u.State != "verified" || u.Request.Target.RunnerID != device || u.ActualRoute.AccountRef != r.Binding.Profile.Routes[0].AccountRef || u.Amount != nil {
								t.Error("角色或设备串账", u, err)
							}
						})
					}
					wg.Wait()
				}
				db := inspect(t, loc)
				assertBundle(t, db, 2)
				count(t, db, "provider_usage_requests", 4)
				count(t, db, "assignments", 0)
				count(t, db, "outbox", 0)
			})
		}
	}
}

func TestUsagePoolEvidenceAndOriginalRevisionAcrossRestart(t *testing.T) {
	loc, s := setup(t)
	ref := selectionWork(t, s, 1)
	p, obs := selectionConfig("device-local", "pool-a", "claude", "magpie", true)
	p.Routes = append(p.Routes, provider.Route{Service: "service-claude", AccountRef: "account-b", Billing: "subscription"})
	obs.PossibleRoutes = append([]provider.Route(nil), p.Routes...)
	path, file := observationFile(t, t.TempDir(), p, obs)
	observer := configObserver(t, "device-local", file)
	input := provider.SelectionInput{RunnerID: "device-local", Role: "worker", Client: "claude", External: &p}
	_, err := observer.Bind(t.Context(), s, ref, input)
	must(t, err)
	req := usageRegister(t, s, ref, "worker", "pool-request")
	delivery := usageSynthetic(req, "pool-delivery", "delivery")
	delivery.Delivery = "sent"
	usagePost(t, s, req, delivery)
	e := usageSynthetic(req, "pool-only", "usage")
	e.Scope, e.PoolRoutes = "pool", p.Routes
	e.ActualRoute = &provider.Route{Service: "service-claude", Billing: "subscription"}
	e.Amount = &provider.UsageAmount{Units: 900, Currency: "USD", Precision: 2, Basis: "settled"}
	u := usagePost(t, s, req, e)
	if u.State != "pending" || u.SourceState != "pool_verified" || u.ActualRoute.AccountRef != "" || u.Amount != nil {
		t.Fatal("池账猜测账户或归到本请求", u)
	}
	// 集合顺序和重复 tuple 规范化后仍是同一份证据，不累计金额或增记变体。
	e.PoolRoutes = []provider.Route{p.Routes[1], p.Routes[0], p.Routes[0]}
	usagePost(t, s, req, e)
	count(t, inspect(t, loc), "provider_usage_evidence", 2)
	actual := usageSynthetic(req, "account-b", "usage")
	actual.Scope, actual.ActualRoute = "request", &p.Routes[1]
	u = usagePost(t, s, req, actual)
	if u.State != "verified" || u.ActualRoute.AccountRef != "account-b" || u.Amount != nil {
		t.Fatal(u)
	}
	must(t, s.Close())
	s = start(t, loc)
	obs.ProfileRevision++
	writeObservation(t, path, obs)
	b, err := observer.Bind(t.Context(), s, ref, input)
	must(t, err)
	if b.Binding.Profile.Revision != 1 || b.Binding.State != "paused" {
		t.Fatal("同名新修订替换旧事实", b)
	}
	bad := actual
	bad.Target.ProfileRevision++
	if _, err = s.ReconcileUsage(t.Context(), req.Target.RequestID, &bad); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal(err)
	}
	u, err = s.Usage(t.Context(), req.Target.RequestID)
	must(t, err)
	if u.State != "verified" || u.Request.Binding.Profile.Revision != 1 {
		t.Fatal("配置检查覆盖旧用量")
	}
}

func TestUsageStoppedWorkAndRestoredSnapshotRemainBlocked(t *testing.T) {
	ctx := t.Context()
	loc, live := setup(t)
	ref := selectionWork(t, live, 1)
	in, obs := bindingFixture("profile-a")
	_, err := live.Bind(ctx, ref, in, &obs)
	must(t, err)
	req := usageRegister(t, live, ref, "router", "request-1")
	o, err := (engine.Evaluator{Ledger: live, Router: allow}).Eval(ctx, ref.TriggerID)
	must(t, err)
	verified := usageDelivered(t, live, req, &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"})
	snapshot, dst := fresh(t, "用量快照"), fresh(t, "用量恢复")
	must(t, live.Backup(ctx, snapshot))
	db := inspect(t, loc)
	old, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer old.Rollback()
	var historical string
	must(t, old.QueryRow("SELECT usage FROM provider_usage_checks ORDER BY id DESC LIMIT 1").Scan(&historical))
	must(t, live.Revoke(ctx, o.TicketID))
	late := usageSynthetic(req, "late-bill", "usage")
	late.Scope, late.Amount = "request", &provider.UsageAmount{Units: 60, Currency: "USD", Precision: 2, Basis: "settled"}
	u := usagePost(t, live, req, late)
	if !u.Frozen || u.State != "mismatch" || u.Amount.Units != 50 || verified.Frozen {
		t.Fatal("停止后的差异被丢弃或改写", u)
	}
	var unchanged string
	must(t, old.QueryRow("SELECT usage FROM provider_usage_checks ORDER BY id DESC LIMIT 1").Scan(&unchanged))
	if historical != unchanged {
		t.Fatal("旧快照被新事实改写")
	}
	ticket := store.WorkRef{TicketID: o.TicketID}
	b, err := live.Bind(ctx, ticket, in, &obs)
	must(t, err)
	if b.Binding.State != "paused" {
		t.Fatal("迟到证据复活停止工单")
	}
	if oldReq := usageRegister(t, live, ticket, "router", req.Target.RequestID); !reflect.DeepEqual(oldReq, req) {
		t.Fatal("停止后丢失原身份")
	}
	if _, err = live.RecordUsageRequest(ctx, ticket, provider.UsageRequestInput{RequestID: "new-request", Role: "router", RunnerID: "local-1", BindingRevision: 1, OperationID: "new-operation", Fingerprint: strings.Repeat("b", 64)}); !errors.Is(err, store.ErrUsageDenied) {
		t.Fatal("停止后创建新请求", err)
	}
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "mandates WHERE status='revoked'", 1)
	count(t, db, "assignments", 0)
	count(t, db, "outbox", 0)
	must(t, old.Rollback())
	must(t, store.Restore(ctx, snapshot, dst))
	for range 2 {
		s := start(t, dst)
		history, err := s.Usage(ctx, req.Target.RequestID)
		must(t, err)
		if !reflect.DeepEqual(history, verified) {
			t.Fatal("恢复库丢失历史")
		}
		for _, e := range []*provider.UsageEvidence{nil, &late} {
			got, err := s.ReconcileUsage(ctx, req.Target.RequestID, e)
			if !errors.Is(err, store.ErrRestoring) || !reflect.DeepEqual(got, provider.Usage{}) {
				t.Fatal("旧用量解除了恢复阻断", got, err)
			}
		}
		_, err = s.RecordUsageRequest(ctx, ticket, provider.UsageRequestInput{RequestID: req.Target.RequestID, Role: "router", RunnerID: "local-1", BindingRevision: 1, OperationID: req.Target.OperationID, Fingerprint: req.Target.Fingerprint})
		if !errors.Is(err, store.ErrRestoring) {
			t.Fatal("重复登记绕过 write", err)
		}
		count(t, inspect(t, dst), "provider_usage_checks", 3)
		must(t, s.Close())
	}
}

func TestUsageProcessRecovery(t *testing.T) {
	ctx := t.Context()
	if dir := os.Getenv("SOVRA_T026_CRASH_DB"); dir != "" {
		if os.Getenv("SOVRA_T026_CRASH_POINT") == "before" {
			sqlite.MustRegisterScalarFunction("usage_crash", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) { os.Exit(61); return nil, nil })
			sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
				if !strings.Contains(dsn, "_txlock=immediate") {
					return nil
				}
				_, err := c.ExecContext(ctx, "CREATE TEMP TRIGGER usage_crash_before_commit AFTER INSERT ON provider_usage_freezes BEGIN SELECT usage_crash(); END", nil)
				return err
			})
		}
		s := start(t, store.Location{Dir: dir})
		u, err := s.Usage(ctx, "crash-request")
		must(t, err)
		late := usageSynthetic(u.Request, "late-bill", "usage")
		late.Scope, late.Amount = "request", &provider.UsageAmount{Units: 60, Currency: "USD", Precision: 2, Basis: "settled"}
		got := usagePost(t, s, u.Request, late)
		if !got.Frozen {
			t.Fatal("没有提交冻结")
		}
		os.Exit(62)
	}
	for _, point := range []string{"before", "after"} {
		t.Run(point, func(t *testing.T) {
			loc, s := setup(t)
			ref := selectionWork(t, s, 1)
			in, obs := bindingFixture("profile-a")
			_, err := s.Bind(t.Context(), ref, in, &obs)
			must(t, err)
			r := usageRegister(t, s, ref, "router", "crash-request")
			usageDelivered(t, s, r, &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"})
			must(t, s.Close())
			cmd := exec.Command(os.Args[0], "-test.run=^TestUsageProcessRecovery$")
			cmd.Env = append(os.Environ(), "SOVRA_T026_CRASH_DB="+loc.Dir, "SOVRA_T026_CRASH_POINT="+point)
			out, err := cmd.CombinedOutput()
			want := 61
			if point == "after" {
				want = 62
			}
			if err == nil || cmd.ProcessState.ExitCode() != want {
				t.Fatalf("%v: %s", err, out)
			}
			s = start(t, loc)
			u, err := s.Usage(t.Context(), r.Target.RequestID)
			must(t, err)
			n, freezes := 3, 0
			if point == "after" {
				n, freezes = 4, 1
			}
			db := inspect(t, loc)
			count(t, db, "provider_usage_checks", n)
			count(t, db, "provider_usage_evidence", n-1)
			count(t, db, "provider_usage_freezes", freezes)
			if u.Frozen != (point == "after") || u.Amount.Units != 50 {
				t.Fatal("崩溃留下半份事实", u)
			}
			late := usageSynthetic(r, "late-bill", "usage")
			late.Scope, late.Amount = "request", &provider.UsageAmount{Units: 60, Currency: "USD", Precision: 2, Basis: "settled"}
			for range 3 {
				if got := usagePost(t, s, r, late); !got.Frozen || got.Amount.Units != 50 {
					t.Fatal(got)
				}
			}
			count(t, db, "provider_usage_checks", 4)
			count(t, db, "provider_usage_evidence", 3)
			count(t, db, "provider_usage_freezes", 1)
			count(t, db, "assignments", 0)
			count(t, db, "outbox", 0)
		})
	}
}
