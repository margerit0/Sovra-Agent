package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/provider"
	"sovra/internal/store/testschema"
)

const dropGrantSchema = dropChargeSchema + "DROP TABLE provider_paid_grant_history; DROP TABLE provider_budget_history; DROP TABLE provider_paid_grants; DROP TABLE provider_budget_policies; DROP TABLE provider_management_operations;"

func management(t *testing.T, actor string) context.Context {
	t.Helper()
	id, err := provider.TrustManagementIdentity(actor, true)
	if err != nil {
		t.Fatal(err)
	}
	return provider.WithManagementIdentity(t.Context(), id)
}

func grantStoreFixture(t *testing.T) (*Store, Location, WorkRef, provider.Profile, provider.GrantChange) {
	t.Helper()
	loc := location(t)
	s := mustOpen(t, loc)
	r, err := s.Record(t.Context(), event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	in, obs := bindingInput("paid-profile")
	in.Role, in.Client = "worker", "codex"
	in.External.Routes = []provider.Route{
		{Service: "service-a", AccountRef: "account-a", Billing: "metered"},
		{Service: "service-b", AccountRef: "account-b", Billing: "extra_paid"},
	}
	obs.AuthClass, obs.PossibleRoutes = "api_key", slices.Clone(in.External.Routes)
	b, err := s.Bind(t.Context(), ref, in, &obs)
	if err != nil || b.Binding.State != "bound" {
		t.Fatal(b, err)
	}
	c := provider.GrantChange{OperationID: "grant-original", Action: "grant", GrantID: "grant-1", ProfileID: in.External.ID,
		Routes: slices.Clone(in.External.Routes), Scope: []provider.GrantScope{{Role: "worker", Project: event().Key.Repository, Purpose: "repair"}}}
	return s, loc, ref, *in.External, c
}

func grantBudget(profile string, expected int64, op, mode string) provider.BudgetChange {
	limit, precision := int64(300), 2
	return provider.BudgetChange{OperationID: op, ProfileID: profile, ExpectedRevision: expected,
		Rule: provider.BudgetRule{Mode: mode, Limit: &limit, Currency: "USD", Precision: &precision, Period: "day", Timezone: "UTC",
			AdvisoryChosen: mode == "advisory"}}
}

func grantMust(t *testing.T, s *Store, p provider.Profile, c provider.GrantChange) provider.PaidGrant {
	t.Helper()
	g, err := s.ChangePaidGrant(management(t, "maintainer-1"), p, c)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestPaidGrantStoreOperationIdentityAndCurrentReplay(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	ctx := management(t, "maintainer-1")
	first := grantMust(t, s, p, c)
	for range 3 {
		again, err := s.ChangePaidGrant(ctx, p, c)
		if err != nil || !reflect.DeepEqual(again, first) {
			t.Fatal(again, err)
		}
	}
	for _, mutate := range []func(*provider.GrantChange){
		func(c *provider.GrantChange) { c.GrantID = "other-grant" },
		func(c *provider.GrantChange) { c.Routes = c.Routes[:1] },
		func(c *provider.GrantChange) { c.ExpectedRevision = 1 },
	} {
		bad := c
		mutate(&bad)
		if _, err := s.ChangePaidGrant(ctx, p, bad); !errors.Is(err, provider.ErrIDConflict) {
			t.Fatal("同键异义未拒绝", err)
		}
	}
	if _, err := s.ChangePaidGrant(management(t, "maintainer-2"), p, c); !errors.Is(err, provider.ErrIDConflict) {
		t.Fatal("换主体重投", err)
	}
	budget := grantBudget(p.ID, 0, c.OperationID, "")
	if _, err := s.SetBudgetPolicy(ctx, p, budget); !errors.Is(err, provider.ErrIDConflict) {
		t.Fatal("许可和预算未共用操作去重空间", err)
	}
	narrow := provider.GrantChange{OperationID: "narrow", Action: "narrow", GrantID: c.GrantID, ProfileID: p.ID,
		ExpectedRevision: 1, Routes: p.Routes[:1], Scope: c.Scope}
	ng := grantMust(t, s, p, narrow)
	again, err := s.ChangePaidGrant(ctx, p, c)
	if err != nil || !reflect.DeepEqual(again, ng) || again.Revision != 2 {
		t.Fatal("重投返回了旧有效修订", again, err)
	}
	stale := narrow
	stale.OperationID = "new-stale"
	if _, err := s.ChangePaidGrant(ctx, p, stale); !errors.Is(err, provider.ErrStaleRevision) {
		t.Fatal(err)
	}
	rg := grantMust(t, s, p, provider.GrantChange{OperationID: "revoke", Action: "revoke", GrantID: c.GrantID,
		ProfileID: p.ID, ExpectedRevision: 2})
	for _, prior := range []provider.GrantChange{c, narrow} {
		again, err := s.ChangePaidGrant(ctx, p, prior)
		if err != nil || !reflect.DeepEqual(again, rg) || again.State != "revoked" {
			t.Fatal("重投复活已撤销许可", again, err)
		}
	}
	history, err := s.PaidGrantHistory(t.Context(), c.GrantID, 0, 100)
	if err != nil || len(history) != 3 || history[0].Grant.State != "active" || history[2].Grant.State != "revoked" ||
		history[0].OperationID != c.OperationID || history[1].Action != "narrow" {
		t.Fatal(history, err)
	}
	usageCount(t, s, "provider_management_operations", 3)
	usageCount(t, s, "provider_paid_grants", 1)
	usageCount(t, s, "provider_budget_policies", 0)
}

func TestPaidGrantStoreRequiresTrustedMaintainerContext(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	id, err := provider.TrustManagementIdentity("requester-1", false)
	if err != nil {
		t.Fatal(err)
	}
	var forged provider.ManagementIdentity
	if err = json.Unmarshal([]byte("{\"actor\":\"maintainer-1\",\"maintainer\":true}"), &forged); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{t.Context(), provider.WithManagementIdentity(t.Context(), id),
		provider.WithManagementIdentity(t.Context(), forged), context.WithValue(t.Context(), "actor", "maintainer-1")} {
		if _, err = s.ChangePaidGrant(ctx, p, c); !errors.Is(err, provider.ErrManagementDenied) {
			t.Fatal("未授权主体能授予费用", err)
		}
		if _, err = s.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 0, "budget", "")); !errors.Is(err, provider.ErrManagementDenied) {
			t.Fatal("未授权主体能改预算", err)
		}
	}
	for _, table := range []string{"provider_paid_grants", "provider_budget_policies", "provider_management_operations"} {
		usageCount(t, s, table, 0)
	}
}

func TestPaidGrantStoreConcurrentCASAndIndependentSnapshots(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	ctx := management(t, "maintainer-1")
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 24 {
		wg.Go(func() {
			<-start
			g, err := s.ChangePaidGrant(ctx, p, c)
			if err != nil || g.Revision != 1 {
				t.Error(g, err)
			}
		})
	}
	close(start)
	wg.Wait()
	usageCount(t, s, "provider_paid_grant_history", 1)
	var passed atomic.Int64
	for i := range 16 {
		wg.Go(func() {
			n := provider.GrantChange{OperationID: "narrow-" + string(rune('a'+i)), Action: "narrow", GrantID: c.GrantID,
				ProfileID: p.ID, ExpectedRevision: 1, Routes: p.Routes[:1], Scope: c.Scope}
			_, err := s.ChangePaidGrant(ctx, p, n)
			if err == nil {
				passed.Add(1)
			} else if !errors.Is(err, provider.ErrStaleRevision) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 1 {
		t.Fatal("多条旧修订同时生效", passed.Load())
	}
	current, err := s.PaidGrant(t.Context(), c.GrantID)
	if err != nil || current.Revision != 2 {
		t.Fatal(current, err)
	}
	current.Routes[0].AccountRef, current.Scope[0].Purpose = "caller-mutated", "publish"
	saved, err := s.PaidGrant(t.Context(), c.GrantID)
	if err != nil || saved.Routes[0].AccountRef != "account-a" || saved.Scope[0].Purpose != "repair" {
		t.Fatal("返回切片改写账本", saved, err)
	}
	page, err := s.PaidGrantHistory(t.Context(), c.GrantID, 1, 1)
	if err != nil || len(page) != 1 || page[0].Grant.Revision != 2 {
		t.Fatal(page, err)
	}
	page[0].Grant.Scope[0].Project = "other"
	again, err := s.PaidGrantHistory(t.Context(), c.GrantID, 0, 100)
	if err != nil || len(again) != 2 || again[1].Grant.Scope[0].Project != event().Key.Repository {
		t.Fatal(again, err)
	}
}

func TestPaidGrantStoreAtomicRollbackIncludesOperationAndHistory(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	ctx := management(t, "maintainer-1")
	if _, err := s.writer.Exec("CREATE TRIGGER fail_grant AFTER INSERT ON provider_paid_grant_history BEGIN SELECT RAISE(ABORT,'synthetic history failure'); END"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ChangePaidGrant(ctx, p, c); err == nil || got.ID != "" {
		t.Fatal(got, err)
	}
	for _, table := range []string{"provider_paid_grants", "provider_paid_grant_history", "provider_management_operations"} {
		usageCount(t, s, table, 0)
	}
	if _, err := s.writer.Exec("DROP TRIGGER fail_grant"); err != nil {
		t.Fatal(err)
	}
	first := grantMust(t, s, p, c)
	if _, err := s.writer.Exec("CREATE TRIGGER fail_operation AFTER INSERT ON provider_management_operations BEGIN SELECT RAISE(ABORT,'synthetic operation failure'); END"); err != nil {
		t.Fatal(err)
	}
	n := provider.GrantChange{OperationID: "narrow", Action: "narrow", GrantID: c.GrantID, ProfileID: p.ID,
		ExpectedRevision: 1, Routes: p.Routes[:1], Scope: c.Scope}
	if got, err := s.ChangePaidGrant(ctx, p, n); err == nil || got.ID != "" {
		t.Fatal(got, err)
	}
	current, err := s.PaidGrant(t.Context(), c.GrantID)
	if err != nil || !reflect.DeepEqual(current, first) {
		t.Fatal("失败收窄留下半记录", current, err)
	}
	if _, err = s.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 0, "budget", "")); err == nil {
		t.Fatal("预算操作写失败仍提交")
	}
	usageCount(t, s, "provider_budget_policies", 0)
	usageCount(t, s, "provider_budget_history", 0)
	usageCount(t, s, "provider_management_operations", 1)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.ChangePaidGrant(cancelled, p, n); err == nil {
		t.Fatal("已取消的变更仍提交")
	}
}

func TestPaidGrantStoreBudgetRuleRevisionsDoNotAuthorizeFees(t *testing.T) {
	s, _, ref, p, _ := grantStoreFixture(t)
	ctx := management(t, "maintainer-1")
	unset, err := s.BudgetPolicy(t.Context(), p.ID)
	if err != nil || unset.Revision != 0 || unset.Mode != "off" || unset.Limit != nil || unset.Precision != nil {
		t.Fatal("未设置被当成零预算", unset, err)
	}
	c := grantBudget(p.ID, 0, "budget-first", "")
	first, err := s.SetBudgetPolicy(ctx, p, c)
	if err != nil || first.Mode != "strict" || first.AdvisoryChosen || first.Revision != 1 {
		t.Fatal(first, err)
	}
	if _, err = s.CheckPaidGrant(t.Context(), ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
		t.Fatal("设置预算授予了付费许可", err)
	}
	c = grantBudget(p.ID, 1, "budget-advisory", "advisory")
	c.Rule.AdvisoryChosen = false
	if _, err = s.SetBudgetPolicy(ctx, p, c); !errors.Is(err, provider.ErrBudgetRule) {
		t.Fatal("未经主动选择变成仅提醒", err)
	}
	c.Rule.AdvisoryChosen = true
	second, err := s.SetBudgetPolicy(ctx, p, c)
	if err != nil || second.Mode != "advisory" || !second.AdvisoryChosen || second.Revision != 2 {
		t.Fatal(second, err)
	}
	p2 := p
	p2.ID = "another-profile"
	if _, err = s.SetBudgetPolicy(ctx, p2, grantBudget(p2.ID, 0, "other-budget", "")); err != nil {
		t.Fatal(err)
	}
	off := provider.BudgetChange{OperationID: "budget-off", ProfileID: p.ID, ExpectedRevision: 2}
	third, err := s.SetBudgetPolicy(ctx, p, off)
	if err != nil || third.Revision != 3 || third.Mode != "off" || third.Limit != nil || third.Precision != nil {
		t.Fatal(third, err)
	}
	again, err := s.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 0, "budget-first", ""))
	if err != nil || !reflect.DeepEqual(again, third) {
		t.Fatal("重投复活了旧预算", again, err)
	}
	history, err := s.BudgetPolicyHistory(t.Context(), p.ID, 0, 100)
	if err != nil || len(history) != 3 || history[0].Policy.Mode != "strict" || history[1].Policy.Mode != "advisory" ||
		history[2].Policy.Mode != "off" {
		t.Fatal(history, err)
	}
	*history[0].Policy.Limit = 999
	other, err := s.BudgetPolicy(t.Context(), p2.ID)
	if err != nil || other.Mode != "strict" || *other.Limit != 300 {
		t.Fatal("预算跨配置或历史修改串用", other, err)
	}
	for _, role := range []string{"worker", "router"} {
		if _, err := s.CheckPaidGrant(t.Context(), ref, role, "repair"); err == nil {
			t.Fatal("预算模式替代许可", role)
		}
	}
	usageCount(t, s, "provider_paid_grants", 0)
}

func TestPaidGrantStoreMigrationFrom012AndFailure(t *testing.T) {
	s, loc, _, _, _, req := usageFixture(t)
	origin := s.origin
	if _, err := s.writer.Exec(dropGrantSchema + "PRAGMA user_version=12"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	var version int
	if err := s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version || s.origin != origin {
		t.Fatal(version, err)
	}
	saved, err := s.Usage(t.Context(), req.Target.RequestID)
	if err != nil || !reflect.DeepEqual(saved.Request, req) || saved.Delivery != "not_called" {
		t.Fatal("迁移改变原请求", saved, err)
	}
	usageCount(t, s, "provider_paid_grants", 0)
	if _, err = s.writer.Exec(dropGrantSchema + "CREATE TABLE provider_paid_grants(collision INTEGER); PRAGMA user_version=12"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if broken, err := Open(t.Context(), loc); err == nil {
		broken.Close()
		t.Fatal("冲突迁移仍启动")
	}
	db, err := openPool(t.Context(), loc.Dir+"/"+ledger, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != 12 {
		t.Fatal("失败迁移改了版本", version, err)
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='provider_management_operations'").Scan(&n); err != nil || n != 0 {
		t.Fatal("失败迁移留下半份结构", n, err)
	}
}

func TestPaidGrantStoreRestartAndRestoredSnapshotNeverReauthorize(t *testing.T) {
	s, loc, ref, p, c := grantStoreFixture(t)
	g := grantMust(t, s, p, c)
	ctx := management(t, "maintainer-1")
	budget, err := s.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 0, "budget", "advisory"))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, dst := location(t), location(t)
	if err = s.Backup(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	revoke := provider.GrantChange{OperationID: "revoke", Action: "revoke", GrantID: g.ID, ProfileID: p.ID, ExpectedRevision: 1}
	grantMust(t, s, p, revoke)
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	again, err := s.ChangePaidGrant(ctx, p, c)
	if err != nil || again.Revision != 2 || again.State != "revoked" {
		t.Fatal("重启重投恢复旧许可", again, err)
	}
	if _, err = s.CheckPaidGrant(t.Context(), ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
		t.Fatal(err)
	}
	if err = Restore(t.Context(), snapshot, dst); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		restored := mustOpen(t, dst)
		old, err := restored.PaidGrant(t.Context(), g.ID)
		if err != nil || old.Revision != 1 || old.State != "active" {
			t.Fatal("旧记录不可审计", old, err)
		}
		oldBudget, err := restored.BudgetPolicy(t.Context(), p.ID)
		if err != nil || !reflect.DeepEqual(oldBudget, budget) {
			t.Fatal(oldBudget, err)
		}
		if _, err = restored.ChangePaidGrant(ctx, p, c); !errors.Is(err, ErrRestoring) {
			t.Fatal("重复变更绕过恢复保护", err)
		}
		if _, err = restored.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 0, "budget", "advisory")); !errors.Is(err, ErrRestoring) {
			t.Fatal("重复预算绕过恢复保护", err)
		}
		if _, err = restored.CheckPaidGrant(t.Context(), ref, "worker", "repair"); !errors.Is(err, ErrRestoring) {
			t.Fatal("旧许可被检查为当前有效", err)
		}
		if err = restored.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPaidGrantStoreHistoryAndCorruptRecordsFailClosed(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	grantMust(t, s, p, c)
	for _, paging := range [][2]int64{{-1, 1}, {0, 0}, {0, 101}} {
		if _, err := s.PaidGrantHistory(t.Context(), c.GrantID, paging[0], int(paging[1])); err == nil {
			t.Fatal("非法历史分页", paging)
		}
		if _, err := s.BudgetPolicyHistory(t.Context(), p.ID, paging[0], int(paging[1])); err == nil {
			t.Fatal("非法预算分页", paging)
		}
	}
	if _, err := s.PaidGrant(t.Context(), "missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if _, err := s.BudgetPolicy(t.Context(), "sk-private"); err == nil {
		t.Fatal("非法配置代号")
	}
	if _, err := s.writer.Exec("UPDATE provider_paid_grants SET record='{}' WHERE grant_id=?", c.GrantID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PaidGrant(t.Context(), c.GrantID); err == nil {
		t.Fatal("损坏记录仍提供许可")
	}
}

func TestPaidGrantStoreReplayKeepsIntentAcrossProfileMetadataChanges(t *testing.T) {
	for _, kind := range []string{"grant", "budget"} {
		t.Run(kind, func(t *testing.T) {
			s, _, _, p, c := grantStoreFixture(t)
			ctx := management(t, "maintainer-1")
			changed := p
			changed.Revision, changed.Client, changed.Manager = 2, "claude", "unknown"
			changed.Forwarded = nil
			changed.Routes = []provider.Route{{Service: "new-service", AccountRef: "new-account", Billing: "metered"}}
			if kind == "grant" {
				g := grantMust(t, s, p, c)
				current := grantMust(t, s, p, provider.GrantChange{OperationID: "revoke", Action: "revoke", GrantID: g.ID,
					ProfileID: p.ID, ExpectedRevision: 1})
				again, err := s.ChangePaidGrant(ctx, changed, c)
				if err != nil || !reflect.DeepEqual(again, current) {
					t.Fatal("重投依据当前配置重新解释原管理意图", again, err)
				}
				c.OperationID, c.GrantID = "new-authorization", "new-grant"
				if _, err := s.ChangePaidGrant(ctx, changed, c); err == nil {
					t.Fatal("新授权不能沿用旧配置中已不匹配的账户")
				}
			} else {
				first := grantBudget(p.ID, 0, "budget-original", "")
				if _, err := s.SetBudgetPolicy(ctx, p, first); err != nil {
					t.Fatal(err)
				}
				current, err := s.SetBudgetPolicy(ctx, p, grantBudget(p.ID, 1, "budget-advisory", "advisory"))
				if err != nil {
					t.Fatal(err)
				}
				again, err := s.SetBudgetPolicy(ctx, changed, first)
				if err != nil || !reflect.DeepEqual(again, current) {
					t.Fatal("配置元数据变化破坏预算原操作核对", again, err)
				}
			}
		})
	}
}

func TestPaidGrantStoreWithdrawalAndRulesNeedOnlyStableTarget(t *testing.T) {
	s, _, _, p, c := grantStoreFixture(t)
	g := grantMust(t, s, p, c)
	ctx := management(t, "maintainer-1")
	target := provider.Profile{ID: p.ID} // 客户端不可用也不能阻止收窄、撤销与规则管理。
	n := provider.GrantChange{OperationID: "narrow", Action: "narrow", GrantID: g.ID, ProfileID: p.ID,
		ExpectedRevision: 1, Routes: p.Routes[:1], Scope: c.Scope}
	narrowed, err := s.ChangePaidGrant(ctx, target, n)
	if err != nil || narrowed.Revision != 2 {
		t.Fatal("收窄依赖不必要的可用配置", narrowed, err)
	}
	rg, err := s.ChangePaidGrant(ctx, target, provider.GrantChange{OperationID: "revoke", Action: "revoke", GrantID: g.ID,
		ProfileID: p.ID, ExpectedRevision: 2})
	if err != nil || rg.State != "revoked" || rg.Revision != 3 {
		t.Fatal("撤销依赖客户端或配置可用性", rg, err)
	}
	budget, err := s.SetBudgetPolicy(ctx, target, grantBudget(p.ID, 0, "budget", ""))
	if err != nil || budget.Mode != "strict" {
		t.Fatal("预算规则管理依赖非身份元数据", budget, err)
	}
	c.OperationID, c.GrantID = "new", "new-grant"
	if _, err := s.ChangePaidGrant(ctx, target, c); err == nil {
		t.Fatal("新增授权仍须完整的明确 Profile")
	}
}

func TestPaidGrantStoreInvalidBudgetReadReturnsNoSnapshot(t *testing.T) {
	s, _, _, _, _ := grantStoreFixture(t)
	p, err := s.BudgetPolicy(t.Context(), "sk-private-fixture")
	if err == nil || !reflect.DeepEqual(p, provider.BudgetPolicy{}) {
		t.Fatal("错误读取回显无效目标或半份规则", p, err)
	}
}

func TestPaidGrantStoreBudgetConcurrentCASAndRuleHistory(t *testing.T) {
	s, _, _, p, _ := grantStoreFixture(t)
	ctx := management(t, "maintainer-1")
	var wg sync.WaitGroup
	var passed atomic.Int64
	for i := range 24 {
		wg.Go(func() {
			c := grantBudget(p.ID, 0, "budget-"+string(rune('a'+i)), "")
			c.Rule.Period, c.Rule.Timezone = "month", "America/New_York"
			_, err := s.SetBudgetPolicy(ctx, p, c)
			if err == nil {
				passed.Add(1)
			} else if !errors.Is(err, provider.ErrStaleRevision) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if passed.Load() != 1 {
		t.Fatal("同配置同时存在多条初始规则", passed.Load())
	}
	history, err := s.BudgetPolicyHistory(t.Context(), p.ID, 0, 100)
	if err != nil || len(history) != 1 || history[0].Policy.Revision != 1 || history[0].Policy.Mode != "strict" {
		t.Fatal(history, err)
	}
	usageCount(t, s, "provider_management_operations", 1)
	usageCount(t, s, "provider_budget_policies", 1)
}

func TestPaidGrantEffectiveBoundary(t *testing.T) {
	s, _, ref, profile, c := grantStoreFixture(t)
	g := grantMust(t, s, profile, c)
	ctx := t.Context()
	err := s.write(ctx, func(tx *sql.Tx) error {
		check := func(at time.Time) error {
			_, e := s.checkPaidGrant(ctx, tx, ref, "worker", "repair", nil, at)
			return e
		}
		if e := check(g.EffectiveAt.Add(-time.Nanosecond)); !errors.Is(e, provider.ErrGrantDenied) {
			return errors.New("许可生效前未阻断")
		}
		return check(g.EffectiveAt)
	})
	if err != nil {
		t.Fatal(err)
	}
	usageCount(t, s, "provider_charges", 0)
	usageCount(t, s, "provider_sends", 0)
}
