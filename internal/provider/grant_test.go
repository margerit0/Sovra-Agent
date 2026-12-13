package provider_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/provider"
)

var grantTime = time.Date(2026, 12, 14, 1, 0, 0, 0, time.UTC)

func grantFixture() (provider.Profile, provider.GrantChange, provider.PaidUse) {
	p, _ := choice("paid-profile", "codex")
	p.Routes = []provider.Route{
		{Service: "service-a", AccountRef: "account-a", Billing: "metered"},
		{Service: "service-b", AccountRef: "account-b", Billing: "extra_paid"},
	}
	scope := provider.GrantScope{Role: "worker", Project: "org/repo", Purpose: "repair"}
	change := provider.GrantChange{OperationID: "grant-original", Action: "grant", GrantID: "grant-1",
		ProfileID: p.ID, Routes: slices.Clone(p.Routes), Scope: []provider.GrantScope{scope}}
	use := provider.PaidUse{ProfileID: p.ID, Scope: scope, Routes: slices.Clone(p.Routes)}
	return p, change, use
}

func newGrant(t *testing.T, p provider.Profile, change provider.GrantChange) provider.PaidGrant {
	t.Helper()
	g, err := provider.RevisePaidGrant(p, change, nil, "maintainer-1", grantTime)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func grantReceiver(t *testing.T) (func(provider.PaidUse, []provider.PaidGrant) error, *atomic.Int64) {
	t.Helper()
	var received atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	return func(use provider.PaidUse, grants []provider.PaidGrant) error {
		if _, err := provider.MatchPaidGrant(use, grants, grantTime.Add(time.Hour)); err != nil {
			return err
		}
		// 仅测试中的独立回环接收端；生产费用检查没有发送能力。
		response, err := server.Client().Post(server.URL, "text/plain", strings.NewReader("synthetic work"))
		if err == nil {
			err = response.Body.Close()
		}
		return err
	}, &received
}

func TestPaidGrantDefaultOffAndTwoWorksReuse(t *testing.T) {
	p, change, use := grantFixture()
	deliver, received := grantReceiver(t)
	if err := deliver(use, nil); !errors.Is(err, provider.ErrGrantDenied) || received.Load() != 0 {
		t.Fatal("没有许可仍交付给受控接收端", err, received.Load())
	}
	g := newGrant(t, p, change)
	for _, work := range []string{"work-a", "work-b"} {
		match, err := provider.MatchPaidGrant(use, []provider.PaidGrant{g}, grantTime)
		if err != nil || !match.Required || match.GrantID != g.ID || match.Revision != 1 {
			t.Fatal(work, match, err)
		}
		if err = deliver(use, []provider.PaidGrant{g}); err != nil {
			t.Fatal(err)
		}
	}
	if received.Load() != 2 || g.Revision != 1 || g.Actor != "maintainer-1" || !g.EffectiveAt.Equal(grantTime) {
		t.Fatal("两单未复用同一份许可", received.Load(), g)
	}
	use.Routes = []provider.Route{{Service: "service-a", AccountRef: "account-a", Billing: "subscription"}}
	match, err := provider.MatchPaidGrant(use, nil, grantTime)
	if err != nil || match.Required || match.GrantID != "" {
		t.Fatal("订阅路径不能虚构额外付费许可", match, err)
	}
}

func TestPaidGrantCrossScopeProfileAccountAndTupleDenied(t *testing.T) {
	p, change, original := grantFixture()
	g := newGrant(t, p, change)
	for name, mutate := range map[string]func(*provider.PaidUse){
		"role":       func(u *provider.PaidUse) { u.Scope.Role = "router" },
		"project":    func(u *provider.PaidUse) { u.Scope.Project = "org/other" },
		"purpose":    func(u *provider.PaidUse) { u.Scope.Purpose = "publish" },
		"profile":    func(u *provider.PaidUse) { u.ProfileID = "same-name-other-profile" },
		"account":    func(u *provider.PaidUse) { u.Routes[0].AccountRef = "account-c" },
		"service":    func(u *provider.PaidUse) { u.Routes[0].Service = "service-c" },
		"billing":    func(u *provider.PaidUse) { u.Routes[0].Billing = "extra_paid" },
		"tuple":      func(u *provider.PaidUse) { u.Routes[0].AccountRef = "account-b" },
		"unknown":    func(u *provider.PaidUse) { u.Routes[0].Billing = "unknown" },
		"incomplete": func(u *provider.PaidUse) { u.Routes[0].Service = "" },
		"empty":      func(u *provider.PaidUse) { u.Routes = nil },
	} {
		t.Run(name, func(t *testing.T) {
			use := original
			use.Routes = slices.Clone(original.Routes)
			mutate(&use)
			deliver, received := grantReceiver(t)
			if err := deliver(use, []provider.PaidGrant{g}); err == nil || received.Load() != 0 {
				t.Fatal("越权路径到达了受控接收端", err, received.Load())
			}
		})
	}
}

func TestPaidGrantCannotSpliceGrantsOrScopeColumns(t *testing.T) {
	p, change, use := grantFixture()
	a := change
	a.Routes = p.Routes[:1]
	ga := newGrant(t, p, a)
	b := change
	b.GrantID, b.OperationID, b.Routes = "grant-2", "grant-second", p.Routes[1:]
	gb := newGrant(t, p, b)
	deliver, received := grantReceiver(t)
	if err := deliver(use, []provider.PaidGrant{ga, gb}); !errors.Is(err, provider.ErrGrantDenied) || received.Load() != 0 {
		t.Fatal("拼接两条不完整许可", err, received.Load())
	}
	change.Scope = []provider.GrantScope{
		{Role: "worker", Project: "org/other", Purpose: "repair"},
		{Role: "router", Project: "org/repo", Purpose: "repair"},
	}
	g := newGrant(t, p, change)
	if err := deliver(use, []provider.PaidGrant{g}); !errors.Is(err, provider.ErrGrantDenied) || received.Load() != 0 {
		t.Fatal("范围各列被拼接", err, received.Load())
	}
	full := newGrant(t, p, provider.GrantChange{OperationID: "full", Action: "grant", GrantID: "grant-full",
		ProfileID: p.ID, Routes: p.Routes, Scope: []provider.GrantScope{use.Scope}})
	if err := deliver(use, []provider.PaidGrant{ga, full, gb}); err != nil || received.Load() != 1 {
		t.Fatal("一条完整许可应可匹配", err, received.Load())
	}
}

func TestPaidGrantNarrowRevokeAndLatestHistoricalHead(t *testing.T) {
	p, change, use := grantFixture()
	change.Scope = append(change.Scope, provider.GrantScope{Role: "router", Project: "org/repo", Purpose: "repair"})
	g := newGrant(t, p, change)
	narrow := provider.GrantChange{OperationID: "narrow-original", Action: "narrow", GrantID: g.ID,
		ProfileID: p.ID, ExpectedRevision: 1, Routes: p.Routes[:1], Scope: change.Scope[:1]}
	ng, err := provider.RevisePaidGrant(p, narrow, &g, "maintainer-1", grantTime.Add(time.Second))
	if err != nil || ng.ID != g.ID || ng.ProfileID != g.ProfileID || ng.Revision != 2 || len(ng.Routes) != 1 {
		t.Fatal(ng, err)
	}
	deliver, received := grantReceiver(t)
	if err := deliver(use, []provider.PaidGrant{ng, g}); !errors.Is(err, provider.ErrGrantDenied) || received.Load() != 0 {
		t.Fatal("旧修订覆盖了收窄", err, received.Load())
	}
	use.Routes = p.Routes[:1]
	if _, err = provider.MatchPaidGrant(use, []provider.PaidGrant{g, ng}, grantTime.Add(time.Hour)); err != nil {
		t.Fatal("保留的范围不应丢失", err)
	}
	revoke := provider.GrantChange{OperationID: "revoke-original", Action: "revoke", GrantID: g.ID,
		ProfileID: p.ID, ExpectedRevision: 2}
	rg, err := provider.RevisePaidGrant(p, revoke, &ng, "maintainer-1", grantTime.Add(2*time.Second))
	if err != nil || rg.State != "revoked" || rg.Revision != 3 || !reflect.DeepEqual(rg.Routes, ng.Routes) {
		t.Fatal(rg, err)
	}
	if err := deliver(use, []provider.PaidGrant{g, rg, ng}); !errors.Is(err, provider.ErrGrantDenied) || received.Load() != 0 {
		t.Fatal("旧历史复活了已撤销许可", err, received.Load())
	}
	narrow.ExpectedRevision = 3
	if _, err = provider.RevisePaidGrant(p, narrow, &rg, "maintainer-1", grantTime.Add(3*time.Second)); err == nil {
		t.Fatal("撤销后收窄重新授权")
	}
}

func TestPaidGrantRejectsInvalidChangesAndExpansion(t *testing.T) {
	p, change, _ := grantFixture()
	g := newGrant(t, p, change)
	for name, mutate := range map[string]func(*provider.GrantChange){
		"missing operation": func(c *provider.GrantChange) { c.OperationID = "" },
		"unsafe id":         func(c *provider.GrantChange) { c.GrantID = "sk-private-fixture" },
		"unknown action":    func(c *provider.GrantChange) { c.Action = "allow" },
		"wrong profile":     func(c *provider.GrantChange) { c.ProfileID = "other" },
		"stale":             func(c *provider.GrantChange) { c.ExpectedRevision = 2 },
		"negative revision": func(c *provider.GrantChange) { c.ExpectedRevision = -1 },
		"unknown role":      func(c *provider.GrantChange) { c.Scope[0].Role = "maintainer" },
		"wildcard project":  func(c *provider.GrantChange) { c.Scope[0].Project = "*" },
		"private project":   func(c *provider.GrantChange) { c.Scope[0].Project = "../private" },
		"empty purpose":     func(c *provider.GrantChange) { c.Scope[0].Purpose = "" },
		"unknown route":     func(c *provider.GrantChange) { c.Routes[0].AccountRef = "" },
		"subscription":      func(c *provider.GrantChange) { c.Routes[0].Billing = "subscription" },
		"not in profile":    func(c *provider.GrantChange) { c.Routes[0].AccountRef = "account-c" },
		"empty scope":       func(c *provider.GrantChange) { c.Scope = nil },
		"empty routes":      func(c *provider.GrantChange) { c.Routes = nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := change
			c.Scope, c.Routes = slices.Clone(change.Scope), slices.Clone(change.Routes)
			mutate(&c)
			if got, err := provider.RevisePaidGrant(p, c, nil, "maintainer-1", grantTime); err == nil || got.ID != "" || strings.Contains(err.Error(), "private") {
				t.Fatal("无效变更不能留下有效记录或回显", got, err)
			}
		})
	}
	for _, c := range []provider.GrantChange{
		{Action: "narrow", Routes: p.Routes, Scope: change.Scope},
		{Action: "narrow", Routes: p.Routes, Scope: append(slices.Clone(change.Scope), provider.GrantScope{Role: "router", Project: "org/repo", Purpose: "repair"})},
		{Action: "revoke", Routes: p.Routes},
	} {
		c.OperationID, c.GrantID, c.ProfileID, c.ExpectedRevision = "change", g.ID, g.ProfileID, 1
		if _, err := provider.RevisePaidGrant(p, c, &g, "maintainer-1", grantTime.Add(time.Second)); err == nil {
			t.Fatal("不变、扩容或混合撤销意图仍变更", c)
		}
	}
	if _, err := provider.RevisePaidGrant(p, change, &g, "maintainer-1", grantTime); err == nil {
		t.Fatal("已有身份被新授权覆盖")
	}
	if _, err := provider.RevisePaidGrant(p, change, nil, "", grantTime); err == nil {
		t.Fatal("未知操作者")
	}
	if _, err := provider.RevisePaidGrant(p, change, nil, "maintainer-1", time.Time{}); err == nil {
		t.Fatal("未知生效时间")
	}
}

func TestPaidGrantNormalizationSnapshotsAndLimits(t *testing.T) {
	p, change, use := grantFixture()
	change.Routes = append(slices.Clone(change.Routes), change.Routes[0])
	change.Scope = append(slices.Clone(change.Scope), change.Scope[0])
	g := newGrant(t, p, change)
	if len(g.Routes) != 2 || len(g.Scope) != 1 {
		t.Fatal("许可集合未规范化", g)
	}
	change.Routes[0].AccountRef = "changed-input"
	change.Scope[0].Project = "org/changed"
	copy := g.Clone()
	copy.Routes[0].AccountRef, copy.Scope[0].Project = "changed-output", "org/changed"
	if _, err := provider.MatchPaidGrant(use, []provider.PaidGrant{g}, grantTime); err != nil {
		t.Fatal("共享切片污染原许可", err)
	}
	other := g.Clone()
	other.Routes = other.Routes[:1]
	if _, err := provider.MatchPaidGrant(use, []provider.PaidGrant{g, other}, grantTime); err == nil {
		t.Fatal("同一修订异义被静默选取")
	}
	for _, kind := range []string{"routes", "scope", "grants"} {
		p, c, u := grantFixture()
		switch kind {
		case "routes":
			c.Routes = make([]provider.Route, 257)
		case "scope":
			c.Scope = make([]provider.GrantScope, 257)
		case "grants":
			if _, err := provider.MatchPaidGrant(u, make([]provider.PaidGrant, 257), grantTime); err == nil {
				t.Fatal("超限许可集合")
			}
			continue
		}
		if _, err := provider.RevisePaidGrant(p, c, nil, "maintainer-1", grantTime); err == nil {
			t.Fatal("超限输入", kind)
		}
	}
	if _, err := provider.MatchPaidGrant(use, []provider.PaidGrant{g}, grantTime.Add(-time.Second)); !errors.Is(err, provider.ErrGrantDenied) {
		t.Fatal("未生效许可被使用", err)
	}
}

func TestManagementIdentityCannotComeFromJSONOrWorkAuthority(t *testing.T) {
	for _, maintainer := range []bool{false, true} {
		id, err := provider.TrustManagementIdentity("operator-1", maintainer)
		if err != nil {
			t.Fatal(err)
		}
		ctx := provider.WithManagementIdentity(t.Context(), id)
		actor, err := provider.ManagementActor(ctx)
		if maintainer && (err != nil || actor != "operator-1") || !maintainer && !errors.Is(err, provider.ErrManagementDenied) {
			t.Fatal(actor, err)
		}
	}
	var forged provider.ManagementIdentity
	if err := json.Unmarshal([]byte("{\"actor\":\"maintainer-1\",\"maintainer\":true,\"Trusted\":true}"), &forged); err != nil {
		t.Fatal(err)
	}
	for _, ctx := range []context.Context{t.Context(), provider.WithManagementIdentity(t.Context(), forged),
		context.WithValue(t.Context(), "actor", "maintainer-1")} {
		if _, err := provider.ManagementActor(ctx); !errors.Is(err, provider.ErrManagementDenied) {
			t.Fatal("自报身份或普通工单上下文取得管理权限", err)
		}
	}
	if _, err := provider.TrustManagementIdentity("private@example.invalid", true); err == nil {
		t.Fatal("管理身份不是脱敏代号")
	}
}

func budgetRule(mode string) provider.BudgetRule {
	limit, precision := int64(300), 2
	return provider.BudgetRule{Mode: mode, Limit: &limit, Currency: "USD", Precision: &precision, Period: "day", Timezone: "UTC"}
}

func TestBudgetPolicyDefaultStrictOffAndExplicitAdvisory(t *testing.T) {
	p, _, _ := grantFixture()
	for _, mode := range []string{"", "strict", "advisory"} {
		c := provider.BudgetChange{OperationID: "budget", ProfileID: p.ID, Rule: budgetRule(mode)}
		if mode == "advisory" {
			if _, err := provider.ReviseBudgetPolicy(p, c, nil, "maintainer-1", grantTime); !errors.Is(err, provider.ErrBudgetRule) {
				t.Fatal("仅提醒没有本次主动选择", err)
			}
			c.Rule.AdvisoryChosen = true
		}
		policy, err := provider.ReviseBudgetPolicy(p, c, nil, "maintainer-1", grantTime)
		want := mode
		if want == "" {
			want = "strict"
		}
		if err != nil || policy.Mode != want || policy.Revision != 1 || policy.AdvisoryChosen != (mode == "advisory") ||
			policy.Limit == nil || *policy.Limit != 300 || policy.Actor != "maintainer-1" {
			t.Fatal(policy, err)
		}
	}
	off, err := provider.ReviseBudgetPolicy(p, provider.BudgetChange{OperationID: "off", ProfileID: p.ID}, nil, "maintainer-1", grantTime)
	if err != nil || off.Mode != "off" || off.Limit != nil || off.Precision != nil || off.Revision != 1 {
		t.Fatal("未设金额不能被填成零", off, err)
	}
	zero := provider.BudgetChange{OperationID: "zero", ProfileID: p.ID, Rule: budgetRule("")}
	*zero.Rule.Limit = 0
	got, err := provider.ReviseBudgetPolicy(p, zero, nil, "maintainer-1", grantTime)
	if err != nil || got.Limit == nil || *got.Limit != 0 || got.Mode != "strict" {
		t.Fatal("明确零上限与未知应区分", got, err)
	}
}

func TestBudgetPolicyRejectsUnknownIncompleteAndContradictoryRules(t *testing.T) {
	p, _, _ := grantFixture()
	for name, mutate := range map[string]func(*provider.BudgetChange){
		"operation":          func(c *provider.BudgetChange) { c.OperationID = "" },
		"profile":            func(c *provider.BudgetChange) { c.ProfileID = "other" },
		"revision":           func(c *provider.BudgetChange) { c.ExpectedRevision = -1 },
		"mode":               func(c *provider.BudgetChange) { c.Rule.Mode = "auto" },
		"negative limit":     func(c *provider.BudgetChange) { *c.Rule.Limit = -1 },
		"currency":           func(c *provider.BudgetChange) { c.Rule.Currency = "usd" },
		"unknown currency":   func(c *provider.BudgetChange) { c.Rule.Currency = "" },
		"missing precision":  func(c *provider.BudgetChange) { c.Rule.Precision = nil },
		"negative precision": func(c *provider.BudgetChange) { *c.Rule.Precision = -1 },
		"large precision":    func(c *provider.BudgetChange) { *c.Rule.Precision = 10 },
		"period":             func(c *provider.BudgetChange) { c.Rule.Period = "rolling" },
		"missing timezone":   func(c *provider.BudgetChange) { c.Rule.Timezone = "" },
		"host timezone":      func(c *provider.BudgetChange) { c.Rule.Timezone = "Local" },
		"unknown timezone":   func(c *provider.BudgetChange) { c.Rule.Timezone = "Not/AZone" },
		"unsafe timezone":    func(c *provider.BudgetChange) { c.Rule.Timezone = "../private" },
		"off with limit":     func(c *provider.BudgetChange) { c.Rule.Mode = "off" },
		"strict no limit":    func(c *provider.BudgetChange) { c.Rule.Mode, c.Rule.Limit = "strict", nil },
		"stray selection":    func(c *provider.BudgetChange) { c.Rule.AdvisoryChosen = true },
		"stray off fields":   func(c *provider.BudgetChange) { c.Rule.Mode, c.Rule.Limit = "off", nil },
	} {
		t.Run(name, func(t *testing.T) {
			c := provider.BudgetChange{OperationID: "budget", ProfileID: p.ID, Rule: budgetRule("")}
			mutate(&c)
			if got, err := provider.ReviseBudgetPolicy(p, c, nil, "maintainer-1", grantTime); err == nil || got.Revision != 0 || strings.Contains(err.Error(), "private") {
				t.Fatal("非法规则不应落成有效修订", got, err)
			}
		})
	}
	for _, zone := range []string{"UTC", "Asia/Shanghai", "America/New_York", "Etc/GMT+8"} {
		for _, period := range []string{"day", "week", "month"} {
			c := provider.BudgetChange{OperationID: "budget", ProfileID: p.ID, Rule: budgetRule("strict")}
			c.Rule.Timezone, c.Rule.Period = zone, period
			if _, err := provider.ReviseBudgetPolicy(p, c, nil, "maintainer-1", grantTime); err != nil {
				t.Fatal(zone, period, err)
			}
		}
	}
}

func TestBudgetPolicyRevisionsDoNotInheritModeOrShareSnapshots(t *testing.T) {
	p, _, _ := grantFixture()
	c := provider.BudgetChange{OperationID: "first", ProfileID: p.ID, Rule: budgetRule("advisory")}
	c.Rule.AdvisoryChosen = true
	first, err := provider.ReviseBudgetPolicy(p, c, nil, "maintainer-1", grantTime)
	if err != nil {
		t.Fatal(err)
	}
	c.OperationID, c.ExpectedRevision, c.Rule = "second", 1, budgetRule("")
	second, err := provider.ReviseBudgetPolicy(p, c, &first, "maintainer-2", grantTime.Add(time.Second))
	if err != nil || second.Mode != "strict" || second.AdvisoryChosen || second.Revision != 2 || second.Actor != "maintainer-2" {
		t.Fatal("规则修订继承了旧仅提醒", second, err)
	}
	*c.Rule.Limit, *c.Rule.Precision = 900, 9
	copy := second.Clone()
	*copy.Limit, *copy.Precision = 100, 0
	if *first.Limit != 300 || *second.Limit != 300 || *second.Precision != 2 {
		t.Fatal("预算快照共享指针")
	}
	if _, err := provider.ReviseBudgetPolicy(p, c, &second, "maintainer-1", grantTime.Add(2*time.Second)); !errors.Is(err, provider.ErrStaleRevision) {
		t.Fatal("旧修订被接受", err)
	}
	first.AdvisoryChosen = false
	if first.Validate() == nil {
		t.Fatal("损坏的仅提醒记录仍有效")
	}
}

func TestGrantManagementChangesCannotBeConstructedFromJSON(t *testing.T) {
	for _, target := range []any{new(provider.GrantChange), new(provider.BudgetChange)} {
		err := json.Unmarshal([]byte("{\"operation_id\":\"forged\",\"actor\":\"maintainer-1\",\"state\":\"active\",\"effective_at\":\"2026-12-14T01:00:00Z\"}"), target)
		if err == nil {
			t.Fatal("领域意图被当成不受信消息 DTO", target)
		}
	}
}
