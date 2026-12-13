package provider_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/provider"
)

func usageRequest(t *testing.T) provider.UsageRequest {
	t.Helper()
	in, obs := choice("profile-a", "codex")
	b := selected(t, provider.SelectionInput{RunnerID: "local-1", Role: "router", External: &in}, nil, &obs).Binding
	return provider.UsageRequest{Binding: b, Target: provider.UsageTarget{
		RequestID: "request-1", WorkID: b.WorkID, Role: b.Role, OperationID: "assess-1", Fingerprint: strings.Repeat("a", 64),
		BindingRevision: b.Revision, RunnerID: b.RunnerID, Client: b.Profile.Client, ProfileID: b.Profile.ID, ProfileRevision: b.Profile.Revision,
	}}
}

// 仅测试显式注入合成事实；此函数没有模型出口，也不证明真实请求已经发送。
func usageEvidence(r provider.UsageRequest, id, kind string) provider.UsageEvidence {
	return provider.UsageEvidence{Trusted: true, Source: "synthetic-collector", ID: id, Target: r.Target, Kind: kind,
		Time: time.Date(2026, 12, 13, 9, 0, 0, 0, time.FixedZone("fixture", 8*60*60)), Ref: "synthetic-proof-" + id}
}

func reconciled(t *testing.T, r provider.UsageRequest, prior *provider.Usage, e *provider.UsageEvidence) provider.Usage {
	t.Helper()
	got, err := provider.Reconcile(r, prior, e)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sentUsage(t *testing.T, r provider.UsageRequest) provider.Usage {
	t.Helper()
	e := usageEvidence(r, "delivery-1", "delivery")
	e.Delivery = "sent"
	return reconciled(t, r, nil, &e)
}

func usageHas(got provider.Usage, code string) bool {
	for _, d := range got.Differences {
		if d.Code == code && d.Evidence.Ref != "" {
			return true
		}
	}
	return false
}

func TestReconcileDoesNotInventSending(t *testing.T) {
	r := usageRequest(t)
	initial := reconciled(t, r, nil, nil)
	if initial.State != "not_called" || initial.Delivery != "not_called" || initial.Business != "unknown" || initial.Amount != nil || initial.Frozen {
		t.Fatal("登记或配置检查不能冒充发送", initial)
	}
	result := usageEvidence(r, "result-1", "result")
	result.Business = "completed"
	completed := reconciled(t, r, &initial, &result)
	if completed.Business != "completed" || completed.Delivery != "not_called" || completed.SourceState == "verified" {
		t.Fatal("业务完成伪造了实际调用", completed)
	}
	e := usageEvidence(r, "usage-1", "usage")
	e.Scope, e.ActualRoute = "request", &r.Binding.Profile.Routes[0]
	e.Amount = &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"}
	got := reconciled(t, r, &completed, &e)
	if got.State != "pending" || got.Delivery != "not_called" || got.SourceState != "pending" || got.AmountState == "settled" || got.Amount != nil {
		t.Fatal("用量声明不能代替独立发送事实", got)
	}
	delivery := usageEvidence(r, "delivery-1", "delivery")
	delivery.Delivery = "possible"
	possible := reconciled(t, r, &got, &delivery)
	if possible.Delivery != "possible" || possible.State != "pending" || possible.Amount != nil {
		t.Fatal("可能发出不能报为已核实", possible)
	}
	delivery.ID, delivery.Ref, delivery.Delivery = "delivery-2", "synthetic-proof-delivery-2", "sent"
	confirmed := reconciled(t, r, &possible, &delivery)
	if confirmed.Delivery != "sent" || confirmed.State != "verified" || confirmed.AmountState != "settled" || confirmed.Amount.Units != 50 {
		t.Fatal("独立发送事实没有核对原请求上的待核证据", confirmed)
	}
}

func TestReconcileMissingDelayedAndIndependentDimensions(t *testing.T) {
	r := usageRequest(t)
	prior := sentUsage(t, r)
	if prior.State != "pending" || prior.SourceState != "pending" || prior.Amount != nil {
		t.Fatal(prior)
	}
	delayed := usageEvidence(r, "delayed", "usage")
	delayed.Scope = "request"
	got := reconciled(t, r, &prior, &delayed)
	if got.State != "pending" || got.ActualRoute != nil || got.Amount != nil || got.AmountState != "pending" {
		t.Fatal("延迟和缺失不是免费或核实成功", got)
	}
	result := usageEvidence(r, "result", "result")
	result.Business = "completed"
	got = reconciled(t, r, &got, &result)
	known := usageEvidence(r, "known-origin", "usage")
	known.Scope, known.ActualRoute = "request", &r.Binding.Profile.Routes[0]
	got = reconciled(t, r, &got, &known)
	if got.State != "verified" || got.Business != "completed" || got.SourceState != "verified" || got.AmountState != "pending" || got.Amount != nil {
		t.Fatal("来源核实不等于金额结算", got)
	}
	again := reconciled(t, r, &got, &delayed)
	if again.State != "verified" || !reflect.DeepEqual(again.ActualRoute, got.ActualRoute) || again.Amount != nil {
		t.Fatal("后来缺失的凭据覆盖了原结论", again)
	}
	amountOnly := usageEvidence(r, "amount-only", "usage")
	amountOnly.Scope = "request"
	amountOnly.Amount = &provider.UsageAmount{Units: 0, Currency: "USD", Precision: 2, Basis: "settled"}
	other := reconciled(t, r, &prior, &amountOnly)
	if other.State != "pending" || other.AmountState != "settled" || other.Amount == nil || other.Amount.Units != 0 || other.SourceState != "pending" {
		t.Fatal("请求级实付与来源不能混为一维", other)
	}
}

func TestReconcileFullTupleAndLateContradiction(t *testing.T) {
	r := usageRequest(t)
	a := r.Binding.Profile.Routes[0]
	b := provider.Route{Service: "service-b", AccountRef: "account-b", Billing: "metered"}
	r.Binding.Profile.Routes = append(r.Binding.Profile.Routes, b)
	for _, route := range []provider.Route{
		{Service: a.Service, AccountRef: b.AccountRef, Billing: b.Billing},
		{Service: b.Service, AccountRef: a.AccountRef, Billing: a.Billing},
		{Service: a.Service, AccountRef: a.AccountRef, Billing: "extra_paid"},
		{Service: "service-new", AccountRef: "account-new", Billing: "subscription"},
	} {
		prior := sentUsage(t, r)
		e := usageEvidence(r, "spliced", "usage")
		e.Scope, e.ActualRoute = "request", &route
		got := reconciled(t, r, &prior, &e)
		if got.State != "mismatch" || !got.Frozen || !usageHas(got, "route_unapproved") {
			t.Fatal("拆列拼接或扩容得到核实", got)
		}
	}
	prior := sentUsage(t, r)
	first := usageEvidence(r, "first-origin", "usage")
	first.Scope, first.ActualRoute = "request", &a
	verified := reconciled(t, r, &prior, &first)
	late := usageEvidence(r, "late-origin", "usage")
	late.Scope, late.ActualRoute = "request", &b
	conflict := reconciled(t, r, &verified, &late)
	if conflict.State != "mismatch" || !conflict.Frozen || !usageHas(conflict, "route_conflict") || !reflect.DeepEqual(conflict.ActualRoute, &a) {
		t.Fatal("后来矛盾覆盖原来源", conflict)
	}
	again := reconciled(t, r, &conflict, &first)
	if !again.Frozen || again.State != "mismatch" || !usageHas(again, "route_conflict") || verified.Frozen {
		t.Fatal("重投或匹配证据自动解冻，或改写旧结论", again)
	}
}

func TestReconcilePoolEvidenceDoesNotGuessAccountOrAmount(t *testing.T) {
	r := usageRequest(t)
	r.Binding.Profile.Manager, r.Binding.Profile.Forwarded = "magpie", flag(true)
	r.Binding.Profile.Routes = append(r.Binding.Profile.Routes, provider.Route{Service: "openai", AccountRef: "acct-b", Billing: "subscription"})
	for _, candidates := range [][]provider.Route{r.Binding.Profile.Routes, r.Binding.Profile.Routes[:1]} {
		prior := sentUsage(t, r)
		e := usageEvidence(r, "pool", "usage")
		e.Scope, e.PoolRoutes = "pool", candidates
		e.ActualRoute = &provider.Route{Service: "openai", Billing: "subscription"}
		e.Amount = &provider.UsageAmount{Units: 900, Currency: "USD", Precision: 2, Basis: "settled"}
		got := reconciled(t, r, &prior, &e)
		if got.State != "pending" || got.SourceState != "pool_verified" || got.ActualRoute.AccountRef != "" || got.Amount != nil || got.AmountState == "settled" || got.Frozen {
			t.Fatal("池级证据猜测了具体账户或本请求金额", got)
		}
	}
	prior := sentUsage(t, r)
	e := usageEvidence(r, "expanded-pool", "usage")
	e.Scope, e.PoolRoutes = "pool", append(append([]provider.Route(nil), r.Binding.Profile.Routes...), provider.Route{Service: "other", AccountRef: "other", Billing: "metered"})
	got := reconciled(t, r, &prior, &e)
	if !got.Frozen || !usageHas(got, "pool_unapproved") {
		t.Fatal("池证据扩大原绑定", got)
	}
}

func TestReconcilePartialRoutesNeverCombineColumns(t *testing.T) {
	r := usageRequest(t)
	prior := sentUsage(t, r)
	for i, route := range []provider.Route{{Service: "openai", Billing: "unknown"}, {AccountRef: "acct-7", Billing: "subscription"}} {
		e := usageEvidence(r, []string{"partial-a", "partial-b"}[i], "usage")
		e.Scope, e.ActualRoute = "request", &route
		prior = reconciled(t, r, &prior, &e)
		if prior.State != "pending" || prior.SourceState != "pending" || prior.Frozen || prior.ActualRoute.Service != "" && prior.ActualRoute.AccountRef != "" {
			t.Fatal("不同凭据的各列被拼成核实路径", prior)
		}
	}
	// 两份部分证据各自落在原池中，但没有任何一个完整 tuple 能同时满足它们。
	// 只判定证据矛盾，不拼接一条实际上没有证据的完整来源。
	r = usageRequest(t)
	r.Binding.Profile.Routes = []provider.Route{{Service: "service-a", AccountRef: "account-a", Billing: "subscription"}, {Service: "service-b", AccountRef: "account-b", Billing: "metered"}}
	prior = sentUsage(t, r)
	first := usageEvidence(r, "split-service", "usage")
	first.Scope, first.ActualRoute = "request", &provider.Route{Service: "service-a", Billing: "unknown"}
	prior = reconciled(t, r, &prior, &first)
	second := usageEvidence(r, "split-account", "usage")
	second.Scope, second.ActualRoute = "request", &provider.Route{AccountRef: "account-b", Billing: "metered"}
	got := reconciled(t, r, &prior, &second)
	if !got.Frozen || !usageHas(got, "route_conflict") || got.ActualRoute.Service != "" && got.ActualRoute.AccountRef != "" {
		t.Fatal("部分证据绕过完整 tuple 范围", got)
	}
}

func TestReconcileEstimatesAndSettlementConflicts(t *testing.T) {
	r := usageRequest(t)
	prior := sentUsage(t, r)
	e := usageEvidence(r, "estimate", "usage")
	e.Scope, e.ActualRoute = "request", &r.Binding.Profile.Routes[0]
	e.Amount = &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "estimate"}
	got := reconciled(t, r, &prior, &e)
	if got.Amount != nil || got.Estimate == nil || got.AmountState != "estimated" || got.State != "verified" {
		t.Fatal("估算被当作实付", got)
	}
	e.ID, e.Ref, e.Amount.Basis = "settled", "synthetic-proof-settled", "settled"
	settled := reconciled(t, r, &got, &e)
	if settled.AmountState != "settled" || settled.Amount.Units != 50 || got.Amount != nil {
		t.Fatal(settled)
	}
	for _, amount := range []provider.UsageAmount{
		{Units: 60, Currency: "USD", Precision: 2, Basis: "settled"},
		{Units: 50, Currency: "EUR", Precision: 2, Basis: "settled"},
		{Units: 50, Currency: "USD", Precision: 3, Basis: "settled"},
	} {
		late := usageEvidence(r, "later-bill", "usage")
		late.Scope, late.Amount = "request", &amount
		conflict := reconciled(t, r, &settled, &late)
		if !conflict.Frozen || conflict.State != "mismatch" || !usageHas(conflict, "amount_conflict") || conflict.Amount.Units != 50 || conflict.Amount.Currency != "USD" || conflict.Amount.Precision != 2 {
			t.Fatal("差异金额被覆盖、截断或相加", conflict)
		}
	}
}

func TestReconcileConflictingDeliveryAndResultStayFrozen(t *testing.T) {
	r := usageRequest(t)
	prior := sentUsage(t, r)
	e := usageEvidence(r, "not-sent", "delivery")
	e.Delivery = "not_sent"
	got := reconciled(t, r, &prior, &e)
	if got.Delivery != "sent" || !got.Frozen || !usageHas(got, "delivery_conflict") {
		t.Fatal("后来未发声明覆盖了原发送事实", got)
	}
	complete := usageEvidence(r, "complete", "result")
	complete.Business = "completed"
	got = reconciled(t, r, &got, &complete)
	failed := usageEvidence(r, "failed", "result")
	failed.Business = "failed"
	got = reconciled(t, r, &got, &failed)
	if got.Business != "completed" || !usageHas(got, "business_conflict") || !got.Frozen {
		t.Fatal("终态矛盾未保留", got)
	}
	if again := reconciled(t, r, &got, nil); again.State != "mismatch" || !again.Frozen {
		t.Fatal("缺失或重启清除了冻结", again)
	}
}

func TestReconcileRejectsWrongIdentityUntrustedAndPrivateMetadata(t *testing.T) {
	r := usageRequest(t)
	for _, change := range []func(*provider.UsageEvidence){
		func(e *provider.UsageEvidence) { e.Trusted = false },
		func(e *provider.UsageEvidence) { e.Target.RequestID = "other" },
		func(e *provider.UsageEvidence) { e.Target.WorkID = "other" },
		func(e *provider.UsageEvidence) { e.Target.Role = "worker" },
		func(e *provider.UsageEvidence) { e.Target.OperationID = "other" },
		func(e *provider.UsageEvidence) { e.Target.Fingerprint = strings.Repeat("b", 64) },
		func(e *provider.UsageEvidence) { e.Target.BindingRevision++ },
		func(e *provider.UsageEvidence) { e.Target.RunnerID = "cloud-1" },
		func(e *provider.UsageEvidence) { e.Target.Client = "claude" },
		func(e *provider.UsageEvidence) { e.Target.ProfileID = "other" },
		func(e *provider.UsageEvidence) { e.Target.ProfileRevision++ },
		func(e *provider.UsageEvidence) { e.Source = "https://private.invalid" },
		func(e *provider.UsageEvidence) { e.ID = "sk-private-key" },
		func(e *provider.UsageEvidence) { e.Ref = "C:/private/receipt" },
		func(e *provider.UsageEvidence) { e.Time = time.Time{} },
		func(e *provider.UsageEvidence) { e.Kind = "free" },
		func(e *provider.UsageEvidence) { e.Delivery = "sent" },
		func(e *provider.UsageEvidence) { e.ActualRoute.AccountRef = "private@example.invalid" },
		func(e *provider.UsageEvidence) {
			e.Amount = &provider.UsageAmount{Units: -1, Currency: "USD", Precision: 2, Basis: "settled"}
		},
		func(e *provider.UsageEvidence) {
			e.Amount = &provider.UsageAmount{Currency: "usd", Precision: 2, Basis: "settled"}
		},
		func(e *provider.UsageEvidence) {
			e.Amount = &provider.UsageAmount{Currency: "USD", Precision: 10, Basis: "settled"}
		},
	} {
		e := usageEvidence(r, "receipt", "usage")
		route := r.Binding.Profile.Routes[0]
		e.Scope, e.ActualRoute = "request", &route
		change(&e)
		got, err := provider.Reconcile(r, nil, &e)
		if err == nil || !reflect.DeepEqual(got, provider.Usage{}) || strings.Contains(err.Error(), "private") {
			t.Fatal("错误目标或敏感输入未完整拒绝", got, err)
		}
	}
	e := usageEvidence(r, "json", "usage")
	e.Scope = "request"
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err = json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	raw["Trusted"], raw["trusted"] = true, true
	data, err = json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var forged provider.UsageEvidence
	if err = json.Unmarshal(data, &forged); err != nil {
		t.Fatal(err)
	}
	if got, err := provider.Reconcile(r, nil, &forged); forged.Trusted || err == nil || !reflect.DeepEqual(got, provider.Usage{}) {
		t.Fatal("JSON 自报成为受信用量来源", got, err)
	}
	bad := r
	bad.Target.RunnerID = "cloud-1"
	if _, err := provider.Reconcile(bad, nil, nil); err == nil {
		t.Fatal("原目标与绑定失配")
	}
}

func TestReconcileDuplicateAndIndependentConcurrentViews(t *testing.T) {
	r := usageRequest(t)
	prior := sentUsage(t, r)
	e := usageEvidence(r, "receipt", "usage")
	e.Scope, e.ActualRoute = "request", &r.Binding.Profile.Routes[0]
	e.Amount = &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"}
	got := reconciled(t, r, &prior, &e)
	if again := reconciled(t, r, &got, &e); !reflect.DeepEqual(got, again) {
		t.Fatal("重复证据改变结论或重复结算", got, again)
	}
	before, err := json.Marshal([]any{r, got, e})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			for range 30 {
				view, err := provider.Reconcile(r, &got, &e)
				if err != nil {
					t.Error(err)
					return
				}
				view.ActualRoute.AccountRef = "view-only"
				view.Amount.Units++
				view.Request.Binding.Profile.Routes[0].AccountRef = "view-only"
				*view.Request.Binding.Profile.Forwarded = true
			}
		})
	}
	wg.Wait()
	after, err := json.Marshal([]any{r, got, e})
	if err != nil || string(before) != string(after) {
		t.Fatal("核对共享或改写了可变状态", err)
	}
}

func TestReconcilePoolGapsAndPartialContradictions(t *testing.T) {
	r := usageRequest(t)
	r.Binding.Profile.Routes = append(r.Binding.Profile.Routes, provider.Route{Service: "service-b", AccountRef: "account-b", Billing: "metered"})
	prior := sentUsage(t, r)
	e := usageEvidence(r, "pool-gap", "usage")
	e.Scope = "pool"
	e.PoolRoutes = []provider.Route{{Service: "openai", Billing: "unknown"}}
	got := reconciled(t, r, &prior, &e)
	if got.State != "pending" || got.SourceState != "pending" || got.Frozen {
		t.Fatal("未知池字段被当作矛盾或补齐", got)
	}
	e = usageEvidence(r, "contradictory-pool", "usage")
	e.Scope, e.PoolRoutes = "pool", r.Binding.Profile.Routes[:1]
	e.ActualRoute = &provider.Route{Service: "service-b", Billing: "metered"}
	got = reconciled(t, r, &prior, &e)
	if !got.Frozen || !usageHas(got, "pool_conflict") {
		t.Fatal("部分 tuple 与同份池证据矛盾仍核实", got)
	}
	partial := usageEvidence(r, "partial-before-pool", "usage")
	partial.Scope, partial.ActualRoute = "request", &provider.Route{Service: "openai", Billing: "unknown"}
	before := reconciled(t, r, &prior, &partial)
	e.ActualRoute, e.PoolRoutes = nil, r.Binding.Profile.Routes[1:]
	got = reconciled(t, r, &before, &e)
	if !got.Frozen || !usageHas(got, "pool_conflict") {
		t.Fatal("后来池证据覆盖旧的已知字段", got)
	}
}

func TestReconcileRejectsFabricatedPreviousSummary(t *testing.T) {
	r := usageRequest(t)
	initial := reconciled(t, r, nil, nil)
	for _, change := range []func(*provider.Usage){
		func(u *provider.Usage) { u.State = "verified" },
		func(u *provider.Usage) { u.Delivery = "sent" },
		func(u *provider.Usage) { u.Business = "completed" },
		func(u *provider.Usage) {
			u.Amount = &provider.UsageAmount{Units: 0, Currency: "USD", Precision: 2, Basis: "settled"}
		},
	} {
		forged := initial
		change(&forged)
		if got, err := provider.Reconcile(r, &forged, nil); err == nil || !reflect.DeepEqual(got, provider.Usage{}) {
			t.Fatal("伪造旧摘要取得核实", got, err)
		}
	}
}

func TestReconcileUnknownOriginalRangeDoesNotGuessOrApprove(t *testing.T) {
	r := usageRequest(t)
	r.Binding.Profile.Routes = nil
	r.Binding.State = "paused"
	prior := sentUsage(t, r)
	e := usageEvidence(r, "unknown-original", "usage")
	e.Scope, e.ActualRoute = "request", &provider.Route{Service: "openai", AccountRef: "acct-7", Billing: "subscription"}
	got := reconciled(t, r, &prior, &e)
	if got.State != "pending" || got.SourceState != "pending" || got.Frozen {
		t.Fatal("原范围未知被默认为获准或已证矛盾", got)
	}
}
