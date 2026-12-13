package integration_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

func paidProfile(client string) (provider.Profile, provider.Observation) {
	in, o := bindingFixture("paid-profile")
	p := *in.External
	p.Client, o.Client = client, client
	p.Routes = []provider.Route{
		{Service: "service-a", AccountRef: "account-a", Billing: "metered"},
		{Service: "service-b", AccountRef: "account-b", Billing: "extra_paid"},
	}
	o.PossibleRoutes, o.AuthClass = slices.Clone(p.Routes), "api_key"
	if client == "claude" {
		o.ClientVersion = provider.ClaudeProtocolVersion
	}
	return p, o
}

func paidManagement(t *testing.T) context.Context {
	t.Helper()
	id, err := provider.TrustManagementIdentity("maintainer-1", true)
	must(t, err)
	return provider.WithManagementIdentity(t.Context(), id)
}

func paidChange(p provider.Profile) provider.GrantChange {
	return provider.GrantChange{OperationID: "grant-original", Action: "grant", GrantID: "grant-1", ProfileID: p.ID,
		Routes: slices.Clone(p.Routes), Scope: []provider.GrantScope{{Role: "worker", Project: issue().Repository, Purpose: "repair"}}}
}

func paidBudget(p provider.Profile, op, mode string, expected int64) provider.BudgetChange {
	limit, precision := int64(300), 2
	return provider.BudgetChange{OperationID: op, ProfileID: p.ID, ExpectedRevision: expected,
		Rule: provider.BudgetRule{Mode: mode, Limit: &limit, Currency: "USD", Precision: &precision,
			Period: "day", Timezone: "UTC", AdvisoryChosen: mode == "advisory"}}
}

func paidWork(t *testing.T, s *store.Store, p provider.Profile, o provider.Observation, pos int64) store.WorkRef {
	t.Helper()
	i := issue()
	i.EventID, i.Number = fmt.Sprintf("paid-work-%d", pos), i.Number+pos
	r := record(t, s, i, pos)
	initial := store.WorkRef{TriggerID: r.ID}
	in := provider.SelectionInput{RunnerID: o.RunnerID, Role: "worker", Client: p.Client, External: &p}
	first, err := s.Bind(t.Context(), initial, in, &o)
	must(t, err)
	outcome, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), r.ID)
	must(t, err)
	if outcome.State != "accepted" || outcome.TicketID == 0 {
		t.Fatal(outcome)
	}
	ref := store.WorkRef{TicketID: outcome.TicketID}
	current, err := s.Bind(t.Context(), ref, in, &o)
	must(t, err)
	if !reflect.DeepEqual(current.Binding, first.Binding) {
		t.Fatal("转单改变原配置", current)
	}
	return ref
}

type paidTestSink struct {
	server   *httptest.Server
	received atomic.Int64
}

func paidSink(t *testing.T) *paidTestSink {
	t.Helper()
	sink := new(paidTestSink)
	sink.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sink.received.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(sink.server.Close)
	return sink
}

func (sink *paidTestSink) deliver(ctx context.Context, s *store.Store, ref store.WorkRef, role, purpose string) (provider.GrantMatch, error) {
	match, err := s.CheckPaidGrant(ctx, ref, role, purpose)
	if err != nil {
		return provider.GrantMatch{}, err
	}
	// 发送只存在于测试中，接收端是独立回环服务，没有账号或模型。
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, sink.server.URL, strings.NewReader("synthetic accepted work"))
	if err != nil {
		return provider.GrantMatch{}, err
	}
	response, err := sink.server.Client().Do(request)
	if err == nil {
		err = response.Body.Close()
	}
	return match, err
}

func TestPaidGrantIntegrationTwoTicketsAndZeroDeniedReceivers(t *testing.T) {
	loc, s := setup(t)
	p, obs := paidProfile("codex")
	a, b := paidWork(t, s, p, obs, 1), paidWork(t, s, p, obs, 2)
	sink := paidSink(t)
	for _, ref := range []store.WorkRef{a, b} {
		if _, err := sink.deliver(t.Context(), s, ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
			t.Fatal("默认付费没有关闭", err)
		}
	}
	ctx := paidManagement(t)
	_, err := s.SetBudgetPolicy(ctx, p, paidBudget(p, "strict-budget", "", 0))
	must(t, err)
	if _, err := sink.deliver(t.Context(), s, a, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) || sink.received.Load() != 0 {
		t.Fatal("预算授予了许可", err, sink.received.Load())
	}
	g, err := s.ChangePaidGrant(ctx, p, paidChange(p))
	must(t, err)
	for _, ref := range []store.WorkRef{a, b} {
		match, err := sink.deliver(t.Context(), s, ref, "worker", "repair")
		must(t, err)
		if match.GrantID != g.ID || match.Revision != 1 {
			t.Fatal("两单没有复用同一许可", match)
		}
	}
	in := provider.SelectionInput{RunnerID: obs.RunnerID, Role: "router", Client: p.Client, External: &p}
	_, err = s.Bind(t.Context(), a, in, &obs)
	must(t, err)
	for _, scope := range [][2]string{{"router", "repair"}, {"worker", "publish"}} {
		if _, err := sink.deliver(t.Context(), s, a, scope[0], scope[1]); !errors.Is(err, provider.ErrGrantDenied) {
			t.Fatal("跨角色或用途复用", err)
		}
	}
	for pos, change := range []string{"profile", "account"} {
		other, o := paidProfile("codex")
		if change == "profile" {
			other.ID, o.ProfileID = "same-name-other-profile", "same-name-other-profile"
		} else {
			other.Revision, o.ProfileRevision = 2, 2
			other.Routes[0].AccountRef = "same-name-other-account"
			o.PossibleRoutes = slices.Clone(other.Routes)
		}
		ref := paidWork(t, s, other, o, int64(pos+3))
		if _, err := sink.deliver(t.Context(), s, ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
			t.Fatal("跨配置或账户复用", change, err)
		}
	}
	// 原项目来自原工作，不能通过选择同一配置将许可转移给另一项目。
	otherPolicy := policy()
	otherPolicy.Repository = "owner/other"
	_, err = s.SetPolicy(t.Context(), 1, otherPolicy)
	must(t, err)
	i := issue()
	i.Repository, i.EventID = otherPolicy.Repository, "other-project"
	r := record(t, s, i, 1)
	_, err = (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), r.ID)
	must(t, err)
	ref := store.WorkRef{TriggerID: r.ID}
	in.Role = "worker"
	_, err = s.Bind(t.Context(), ref, in, &obs)
	must(t, err)
	if _, err := sink.deliver(t.Context(), s, ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) || sink.received.Load() != 2 {
		t.Fatal("未批准目标收到请求", err, sink.received.Load())
	}
	count(t, inspect(t, loc), "provider_paid_grant_history", 1)
	count(t, inspect(t, loc), "assignments", 0)
	count(t, inspect(t, loc), "tool_calls", 0)
	count(t, inspect(t, loc), "outbox", 0)
}

func TestPaidGrantIntegrationNarrowRevokeRestartAndOriginalFacts(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			loc, s := setup(t)
			p, obs := paidProfile(client)
			a, b := paidWork(t, s, p, obs, 1), paidWork(t, s, p, obs, 2)
			req := usageRegister(t, s, a, "worker", "original-request")
			fact := usageSynthetic(req, "possible-original", "delivery")
			fact.Delivery = "possible"
			before := usagePost(t, s, req, fact)
			history, err := s.UsageHistory(t.Context(), req.Target.RequestID, 0, 100)
			must(t, err)
			ctx := paidManagement(t)
			original := paidChange(p)
			g, err := s.ChangePaidGrant(ctx, p, original)
			must(t, err)
			_, err = s.SetBudgetPolicy(ctx, p, paidBudget(p, "advisory", "advisory", 0))
			must(t, err)
			n := provider.GrantChange{OperationID: "narrow", Action: "narrow", GrantID: g.ID, ProfileID: p.ID,
				ExpectedRevision: 1, Routes: p.Routes[:1], Scope: original.Scope}
			_, err = s.ChangePaidGrant(ctx, p, n)
			must(t, err)
			sink := paidSink(t)
			if _, err := sink.deliver(t.Context(), s, a, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) || sink.received.Load() != 0 {
				t.Fatal("收窄未阻断旧候选集合", err, sink.received.Load())
			}
			obs.PossibleRoutes = p.Routes[:1]
			in := provider.SelectionInput{RunnerID: obs.RunnerID, Role: "worker", Client: client, External: &p}
			_, err = s.Bind(t.Context(), a, in, &obs)
			must(t, err)
			match, err := sink.deliver(t.Context(), s, a, "worker", "repair")
			must(t, err)
			if match.Revision != 2 || sink.received.Load() != 1 {
				t.Fatal(match, sink.received.Load())
			}
			_, err = s.ChangePaidGrant(ctx, p, provider.GrantChange{OperationID: "revoke", Action: "revoke",
				GrantID: g.ID, ProfileID: p.ID, ExpectedRevision: 2})
			must(t, err)
			must(t, s.Close())
			s = start(t, loc)
			for _, prior := range []provider.GrantChange{original, n} {
				current, err := s.ChangePaidGrant(ctx, p, prior)
				must(t, err)
				if current.State != "revoked" || current.Revision != 3 {
					t.Fatal("重启重投恢复旧许可", current)
				}
			}
			for _, ref := range []store.WorkRef{a, b} {
				if _, err := sink.deliver(t.Context(), s, ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
					t.Fatal("撤销后又收到请求", err)
				}
			}
			after, err := s.Usage(t.Context(), req.Target.RequestID)
			must(t, err)
			afterHistory, err := s.UsageHistory(t.Context(), req.Target.RequestID, 0, 100)
			must(t, err)
			if !reflect.DeepEqual(after, before) || !reflect.DeepEqual(afterHistory, history) || sink.received.Load() != 1 {
				t.Fatal("许可或规则改写原请求事实", after, sink.received.Load())
			}
			db := inspect(t, loc)
			count(t, db, "tickets WHERE phase='queued'", 2)
			count(t, db, "mandates WHERE status='valid'", 2)
			count(t, db, "provider_paid_grant_history", 3)
			count(t, db, "provider_usage_requests", 1)
			count(t, db, "tool_calls", 0)
			count(t, db, "outbox", 0)
		})
	}
}

func TestPaidGrantIntegrationStopFreezeAndRestoreDenyReceivers(t *testing.T) {
	for _, reason := range []string{"stop", "freeze", "restore"} {
		t.Run(reason, func(t *testing.T) {
			_, s := setup(t)
			p, obs := paidProfile("codex")
			ref := paidWork(t, s, p, obs, 1)
			g, err := s.ChangePaidGrant(paidManagement(t), p, paidChange(p))
			must(t, err)
			want := provider.ErrGrantDenied
			switch reason {
			case "stop":
				must(t, s.Revoke(t.Context(), ref.TicketID))
			case "freeze":
				req := usageRegister(t, s, ref, "worker", "original-request")
				fact := usageSynthetic(req, "outside", "usage")
				fact.Scope, fact.ActualRoute = "request", &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
				if !usagePost(t, s, req, fact).Frozen {
					t.Fatal("冻结夹具失败")
				}
			case "restore":
				snap, dst := fresh(t, "费用 快照"), fresh(t, "费用 恢复")
				must(t, s.Backup(t.Context(), snap))
				_, err := s.ChangePaidGrant(paidManagement(t), p, provider.GrantChange{OperationID: "revoke", Action: "revoke",
					GrantID: g.ID, ProfileID: p.ID, ExpectedRevision: 1})
				must(t, err)
				must(t, store.Restore(t.Context(), snap, dst))
				s = start(t, dst)
				old, err := s.PaidGrant(t.Context(), g.ID)
				must(t, err)
				if old.State != "active" {
					t.Fatal("旧许可必须可审计")
				}
				want = store.ErrRestoring
			}
			sink := paidSink(t)
			if _, err := sink.deliver(t.Context(), s, ref, "worker", "repair"); !errors.Is(err, want) || sink.received.Load() != 0 {
				t.Fatal("停止、冻结或旧快照被兑现", err, sink.received.Load())
			}
		})
	}
}

func TestPaidGrantIntegrationManagementHasZeroExternalEffects(t *testing.T) {
	loc, s := setup(t)
	p, obs := paidProfile("codex")
	ref := paidWork(t, s, p, obs, 1)
	sink := paidSink(t)
	private := filepath.Join(t.TempDir(), "仅合成 配置")
	must(t, os.Mkdir(private, 0700))
	config, marker := filepath.Join(private, "fixture.json"), filepath.Join(private, "hook-ran")
	const contents = "{\"api_key\":\"sk-synthetic-only\",\"apiKeyHelper\":\"never execute\",\"hooks\":[\"never execute\"]}"
	must(t, os.WriteFile(config, []byte(contents), 0600))
	for key, value := range map[string]string{"CODEX_HOME": private, "CLAUDE_CONFIG_DIR": private, "OPENAI_API_KEY": "sk-synthetic-only",
		"ANTHROPIC_API_KEY": "sk-synthetic-only", "HTTP_PROXY": sink.server.URL, "HTTPS_PROXY": sink.server.URL} {
		t.Setenv(key, value)
	}
	ctx := paidManagement(t)
	_, err := s.ChangePaidGrant(ctx, p, paidChange(p))
	must(t, err)
	_, err = s.SetBudgetPolicy(ctx, p, paidBudget(p, "budget", "", 0))
	must(t, err)
	for range 3 {
		_, err = s.CheckPaidGrant(t.Context(), ref, "worker", "repair")
		must(t, err)
	}
	data, err := os.ReadFile(config)
	must(t, err)
	if string(data) != contents || sink.received.Load() != 0 || os.Getenv("CODEX_HOME") != private {
		t.Fatal("管理或费用检查读取/修改了合成配置或发生外发")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("费用管理启动钩子", err)
	}
	count(t, inspect(t, loc), "provider_usage_requests", 0)
	count(t, inspect(t, loc), "assignments", 0)
	count(t, inspect(t, loc), "tool_calls", 0)
}

func TestPaidGrantProcessFixture(t *testing.T) {
	if os.Getenv("SOVRA_T030_CHILD") != "1" {
		return
	}
	action, phase := os.Getenv("SOVRA_T030_ACTION"), os.Getenv("SOVRA_T030_PHASE")
	if phase == "before" {
		sqlite.MustRegisterScalarFunction("t030_crash", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
			os.Exit(101)
			return nil, nil
		})
		sqlite.RegisterConnectionHook(func(c sqlite.ExecQuerierContext, dsn string) error {
			if !strings.Contains(dsn, "_txlock=immediate") {
				return nil
			}
			table := "provider_paid_grant_history"
			if action == "budget" {
				table = "provider_budget_history"
			}
			_, err := c.ExecContext(t.Context(), "CREATE TEMP TRIGGER t030_before_commit AFTER INSERT ON "+table+" BEGIN SELECT t030_crash(); END", nil)
			return err
		})
	}
	s := start(t, store.Location{Dir: os.Getenv("SOVRA_T030_DB")})
	p, _ := paidProfile("codex")
	ctx := paidManagement(t)
	if action == "budget" {
		_, err := s.SetBudgetPolicy(ctx, p, paidBudget(p, "budget-change", "advisory", 1))
		must(t, err)
	} else {
		c := paidChange(p)
		if action != "grant" {
			c.OperationID, c.Action, c.ExpectedRevision = action, action, 1
			if action == "narrow" {
				c.Routes = p.Routes[:1]
			} else {
				c.Routes, c.Scope = nil, nil
			}
		}
		_, err := s.ChangePaidGrant(ctx, p, c)
		must(t, err)
	}
	os.Exit(102)
}

func TestPaidGrantIntegrationProcessCommitAndRollback(t *testing.T) {
	for _, action := range []string{"grant", "narrow", "revoke", "budget"} {
		for _, phase := range []string{"before", "after"} {
			t.Run(action+"/"+phase, func(t *testing.T) {
				loc, s := setup(t)
				p, _ := paidProfile("codex")
				ctx := paidManagement(t)
				if action == "budget" {
					_, err := s.SetBudgetPolicy(ctx, p, paidBudget(p, "budget-first", "", 0))
					must(t, err)
				} else if action != "grant" {
					_, err := s.ChangePaidGrant(ctx, p, paidChange(p))
					must(t, err)
				}
				must(t, s.Close())
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestPaidGrantProcessFixture$", "-test.timeout=30s")
				cmd.Env = []string{"SOVRA_T030_CHILD=1", "SOVRA_T030_DB=" + loc.Dir, "SOVRA_T030_ACTION=" + action, "SOVRA_T030_PHASE=" + phase,
					"TEMP=" + t.TempDir(), "TMP=" + t.TempDir(), "TMPDIR=" + t.TempDir()}
				if system := os.Getenv("SystemRoot"); system != "" {
					cmd.Env = append(cmd.Env, "SystemRoot="+system)
				}
				output, err := cmd.CombinedOutput()
				var child *exec.ExitError
				wantExit := 102
				if phase == "before" {
					wantExit = 101
				}
				if !errors.As(err, &child) || child.ExitCode() != wantExit {
					t.Fatalf("无账号故障进程：%v %s", err, output)
				}
				s = start(t, loc)
				want := int64(2)
				if action == "grant" {
					want = 1
				}
				if phase == "before" {
					want--
				}
				if action == "budget" {
					current, err := s.BudgetPolicy(t.Context(), p.ID)
					must(t, err)
					if current.Revision != want {
						t.Fatal("预算提交边界", current)
					}
					_, err = s.SetBudgetPolicy(ctx, p, paidBudget(p, "budget-change", "advisory", 1))
					must(t, err)
					count(t, inspect(t, loc), "provider_budget_history", 2)
				} else {
					current, err := s.PaidGrant(t.Context(), "grant-1")
					if want == 0 {
						if !errors.Is(err, sql.ErrNoRows) {
							t.Fatal("提交前中断留下许可", current, err)
						}
					} else if err != nil || current.Revision != want {
						t.Fatal("许可提交边界", current, err)
					}
					c := paidChange(p)
					if action != "grant" {
						c.OperationID, c.Action, c.ExpectedRevision = action, action, 1
						if action == "narrow" {
							c.Routes = p.Routes[:1]
						} else {
							c.Routes, c.Scope = nil, nil
						}
					}
					again, err := s.ChangePaidGrant(ctx, p, c)
					must(t, err)
					if action == "revoke" && again.State != "revoked" {
						t.Fatal("中断恢复撤销后又授权", again)
					}
					count(t, inspect(t, loc), "provider_paid_grant_history", int(c.ExpectedRevision+1))
				}
			})
		}
	}
}
