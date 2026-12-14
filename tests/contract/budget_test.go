package contract_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/provider"
	"sovra/internal/store"
)

const budgetPeriod = "period-1"

type budgetCase struct {
	request provider.UsageRequest
	policy  provider.BudgetPolicy
	facts   provider.BudgetFacts
}

func (c budgetCase) decide(t *testing.T) provider.BudgetDecision {
	t.Helper()
	d, err := provider.DecideBudget(c.request, c.policy, budgetPeriod, c.facts)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func (c budgetCase) check(t *testing.T, decision, reason string, reserved int64) provider.BudgetDecision {
	t.Helper()
	d := c.decide(t)
	if decision == "paused" && (d.NextAction == "" || d.Reserved != 0) {
		t.Fatalf("暂停未给出核对建议或错误增加预留 %+v", d)
	}
	if d.Decision != decision || d.Reason != reason || d.Reserved != reserved {
		t.Fatalf("得到 %+v，期望 %s/%s/%d", d, decision, reason, reserved)
	}
	return d
}

func budgetFixture(t *testing.T, mode string, limit *int64) budgetCase {
	t.Helper()
	p := provider.Profile{ID: "profile-a", Revision: 3, Client: "codex", Manager: "native", Forwarded: new(bool), Routes: []provider.Route{
		{Service: "first", AccountRef: "account-a", Billing: "metered"},
		{Service: "backup", AccountRef: "account-b", Billing: "extra_paid"},
	}}
	r := provider.UsageRequest{
		Target:  provider.UsageTarget{RequestID: "req-1", WorkID: "work-1", Role: "worker", OperationID: "op-1", Fingerprint: strings.Repeat("a", 64), BindingRevision: 1, RunnerID: "runner", Client: p.Client, ProfileID: p.ID, ProfileRevision: p.Revision},
		Binding: provider.Binding{WorkID: "work-1", Role: "worker", Revision: 1, RunnerID: "runner", Layer: "task", Profile: p, State: "bound"},
	}
	policy := provider.BudgetPolicy{ProfileID: p.ID, BudgetRule: provider.BudgetRule{Mode: "off"}}
	if limit != nil || mode != "" {
		rule := provider.BudgetRule{Mode: mode}
		if limit != nil {
			rule = provider.BudgetRule{Mode: mode, Limit: limit, Currency: "USD", Precision: new(2), Period: "day", Timezone: "UTC", AdvisoryChosen: mode == "advisory"}
		}
		var err error
		policy, err = provider.ReviseBudgetPolicy(p, provider.BudgetChange{OperationID: "set-budget", ProfileID: p.ID, Rule: rule}, nil, "owner", time.Unix(1, 0))
		if err != nil {
			t.Fatal(err)
		}
	}
	e := provider.BudgetEvidence{Target: r.Target, PolicyRevision: policy.Revision, PeriodID: budgetPeriod, Period: "day", Timezone: "UTC", Currency: "USD", Precision: new(2),
		Proof: provider.UsageProof{Source: "ledger", ID: "totals", Ref: "reported"}}
	facts := provider.BudgetFacts{BudgetEvidence: e, Spent: new(int64(50)), Held: new(int64(30)), HistoryComplete: true}
	return budgetCase{r, policy, facts}
}

func (c *budgetCase) local(upper *int64) {
	e := c.facts.BudgetEvidence
	e.Precision = new(2)
	e.Proof = provider.UsageProof{Source: "pricing", ID: "bound", Ref: "bound-ref"}
	c.facts.Bound = &provider.CallBound{BudgetEvidence: e, Routes: slices.Clone(c.request.Binding.Profile.Routes), Upper: upper,
		Input: true, Output: true, InternalCalls: true, Retries: true, Fallbacks: true, Surcharges: true}
}

func (c *budgetCase) hard() {
	e := c.facts.BudgetEvidence
	e.Precision = new(2)
	e.Proof = provider.UsageProof{Source: "enforcer", ID: "cap", Ref: "cap-ref"}
	c.facts.HardLimit = &provider.HardLimit{BudgetEvidence: e, Routes: slices.Clone(c.request.Binding.Profile.Routes),
		Limit: new(int64(270)), Spent: new(int64(60)), Held: new(int64(40)), AllExits: true, IncludesPrior: true, IncludesConcurrent: true, RejectsExcess: true, NonBypassable: true}
}

func TestBudgetContractVectors(t *testing.T) {
	data, err := os.ReadFile("../../specs/002-provider-subscription/contracts/budget-cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		ID, Gate                            string
		Mode                                *string
		Limit, Spent, Held, Upper, Forecast *int64
		Expected                            json.RawMessage
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&rows); err != nil || !json.Valid(data) || len(rows) != 16 {
		t.Fatalf("预算向量 %d，%v", len(rows), err)
	}
	ids := map[string]bool{}
	for _, row := range rows {
		if strings.TrimSpace(row.ID) == "" || ids[row.ID] {
			t.Fatalf("空或重复的契约编号 %q", row.ID)
		}
		ids[row.ID] = true
		t.Run(row.ID, func(t *testing.T) {
			var decision, reason string
			var reserved int64
			// gate 只表示此向量的模拟前序检查，生产没有自报放行字段。
			switch row.Gate {
			case "grant_denied", "route_unapproved", "work_denied":
				decision, reason = "paused", row.Gate
			case "ok":
				mode := ""
				if row.Mode != nil {
					mode = *row.Mode
				}
				c := budgetFixture(t, mode, row.Limit)
				c.facts.Spent, c.facts.Held, c.facts.Forecast = row.Spent, row.Held, row.Forecast
				if row.Upper != nil {
					c.local(row.Upper)
				}
				d := c.decide(t)
				decision, reason, reserved = d.Decision, d.Reason, d.Reserved
			default:
				t.Fatalf("未知夹具 gate %q", row.Gate)
			}
			var code any
			if reason != "" {
				code = reason
			}
			got, err := json.Marshal([3]any{decision, code, reserved})
			var want bytes.Buffer
			if err != nil || json.Compact(&want, row.Expected) != nil || !bytes.Equal(got, want.Bytes()) {
				t.Fatalf("得到 %s，期望 %s", got, row.Expected)
			}
		})
	}
}

func TestBudgetStrictIntegerEdges(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		limit, spent, held, upper int64
		exhausted                 bool
	}{
		{"zero limit", 0, 0, 0, 0, true},
		{"zero upper", 1, 0, 0, 0, false},
		{"held at threshold", 300, 250, 50, 0, true},
		{"held over", 300, 0, 301, 0, true},
		{"max exact", math.MaxInt64, 1, 1, math.MaxInt64 - 2, false},
		{"spent plus held overflow", math.MaxInt64, math.MaxInt64 - 1, 2, 0, true},
		{"upper overflow", math.MaxInt64, 1, 0, math.MaxInt64, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := budgetFixture(t, "", &tc.limit)
			c.facts.Spent, c.facts.Held = &tc.spent, &tc.held
			c.local(&tc.upper)
			if tc.exhausted {
				c.check(t, "paused", "budget_exhausted", 0)
				return
			}
			if d := c.check(t, "prepared", "", tc.upper); d.Basis != "local" {
				t.Fatal(d)
			}
		})
	}
}

func TestBudgetStrictNeedsAllCostsAndRoutes(t *testing.T) {
	for name, change := range map[string]func(*provider.BudgetFacts){
		"spent unknown":            func(f *provider.BudgetFacts) { f.Spent = nil },
		"held unknown":             func(f *provider.BudgetFacts) { f.Held = nil },
		"negative spent":           func(f *provider.BudgetFacts) { f.Spent = new(int64(-1)) },
		"negative held":            func(f *provider.BudgetFacts) { f.Held = new(int64(-1)) },
		"past uncovered":           func(f *provider.BudgetFacts) { f.HistoryComplete = false },
		"different ledger profile": func(f *provider.BudgetFacts) { f.Target.ProfileID = "another" },
		"different period":         func(f *provider.BudgetFacts) { f.PeriodID = "period-2" },
		"different currency":       func(f *provider.BudgetFacts) { f.Currency = "EUR" },
		"precision unknown":        func(f *provider.BudgetFacts) { f.Precision = nil },
		"estimate only":            func(f *provider.BudgetFacts) { f.Bound = nil; f.Forecast = new(int64(100)) },
		"upper unknown":            func(f *provider.BudgetFacts) { f.Bound.Upper = nil },
		"negative upper":           func(f *provider.BudgetFacts) { f.Bound.Upper = new(int64(-1)) },
		"input":                    func(f *provider.BudgetFacts) { f.Bound.Input = false },
		"output":                   func(f *provider.BudgetFacts) { f.Bound.Output = false },
		"internal":                 func(f *provider.BudgetFacts) { f.Bound.InternalCalls = false },
		"retry":                    func(f *provider.BudgetFacts) { f.Bound.Retries = false },
		"fallbacks":                func(f *provider.BudgetFacts) { f.Bound.Fallbacks = false },
		"surcharge":                func(f *provider.BudgetFacts) { f.Bound.Surcharges = false },
		"only primary":             func(f *provider.BudgetFacts) { f.Bound.Routes = f.Bound.Routes[:1] },
		"spliced": func(f *provider.BudgetFacts) {
			f.Bound.Routes[0].Service, f.Bound.Routes[1].Service = "backup", "first"
		},
		"partial tuple":    func(f *provider.BudgetFacts) { f.Bound.Routes[1].AccountRef = "" },
		"repeated primary": func(f *provider.BudgetFacts) { f.Bound.Routes[1] = f.Bound.Routes[0] },
		"more than 256":    func(f *provider.BudgetFacts) { f.Bound.Routes = slices.Repeat(f.Bound.Routes, 129) },
		"unknown proof":    func(f *provider.BudgetFacts) { f.Bound.Proof.Ref = "" },
		"wrong request":    func(f *provider.BudgetFacts) { f.Bound.Target.RequestID = "other" },
		"wrong content":    func(f *provider.BudgetFacts) { f.Bound.Target.Fingerprint = strings.Repeat("f", 64) },
		"wrong profile":    func(f *provider.BudgetFacts) { f.Bound.Target.ProfileID = "other" },
		"wrong binding":    func(f *provider.BudgetFacts) { f.Bound.Target.BindingRevision++ },
		"wrong currency":   func(f *provider.BudgetFacts) { f.Bound.Currency = "EUR" },
		"wrong precision":  func(f *provider.BudgetFacts) { f.Bound.Precision = new(0) },
		"old rule":         func(f *provider.BudgetFacts) { f.Bound.PolicyRevision++ },
	} {
		t.Run(name, func(t *testing.T) {
			c := budgetFixture(t, "strict", new(int64(300)))
			c.local(new(int64(120)))
			change(&c.facts)
			c.check(t, "paused", "bound_unknown", 0)
		})
	}
	c := budgetFixture(t, "strict", new(int64(300)))
	c.local(new(int64(120)))
	slices.Reverse(c.facts.Bound.Routes)
	before := slices.Clone(c.facts.Bound.Routes)
	c.check(t, "prepared", "", 120)
	if !slices.Equal(c.facts.Bound.Routes, before) {
		t.Fatal("判定改写了证据")
	}
	c.request.Binding.Profile.Routes[1].Billing = "unknown"
	c.facts.Bound.Routes[0].Billing = "unknown"
	c.check(t, "paused", "bound_unknown", 0)
}

func TestBudgetHardLimitIndependentEvidence(t *testing.T) {
	c := budgetFixture(t, "strict", new(int64(300)))
	c.hard()
	slices.Reverse(c.facts.HardLimit.Routes)
	// 只有独立强制限额，没有本地 U。建议最多占用限额扣除已用 60、在途 40 后的 170。
	if d := c.check(t, "prepared", "", 170); d.Basis != "hard_limit" {
		t.Fatal(d)
	}
	c.facts.Spent, c.facts.Held = nil, nil
	c.facts.HistoryComplete = false
	c.check(t, "prepared", "", 170)
	c.facts.HardLimit.IncludesPrior = false
	c.check(t, "paused", "bound_unknown", 0)
	c.facts.HardLimit.IncludesPrior = true
	c.facts.HardLimit.Limit = new(int64(100))
	c.check(t, "paused", "budget_exhausted", 0)
	c.facts.HardLimit.Limit = new(int64(300))
	c.facts.HardLimit.Held = new(int64(math.MaxInt64))
	c.check(t, "paused", "budget_exhausted", 0)
}

func TestBudgetHardLimitRejectsGaps(t *testing.T) {
	for name, change := range map[string]func(*provider.HardLimit){
		"different profile":    func(h *provider.HardLimit) { h.Target.ProfileID = "another" },
		"different request":    func(h *provider.HardLimit) { h.Target.RequestID = "another" },
		"different device":     func(h *provider.HardLimit) { h.Target.RunnerID = "cloud" },
		"different account":    func(h *provider.HardLimit) { h.Routes[0].AccountRef = "other" },
		"different billing":    func(h *provider.HardLimit) { h.Routes[0].Billing = "subscription" },
		"only primary":         func(h *provider.HardLimit) { h.Routes = h.Routes[:1] },
		"unknown fallback":     func(h *provider.HardLimit) { h.Routes[1].Billing = "unknown" },
		"spliced":              func(h *provider.HardLimit) { h.Routes[0].AccountRef, h.Routes[1].AccountRef = "account-b", "account-a" },
		"old revision":         func(h *provider.HardLimit) { h.PolicyRevision-- },
		"wrong interval":       func(h *provider.HardLimit) { h.PeriodID = "period-0" },
		"wrong period":         func(h *provider.HardLimit) { h.Period = "month" },
		"wrong timezone":       func(h *provider.HardLimit) { h.Timezone = "Asia/Shanghai" },
		"wrong precision":      func(h *provider.HardLimit) { h.Precision = new(3) },
		"wrong currency":       func(h *provider.HardLimit) { h.Currency = "EUR" },
		"wider":                func(h *provider.HardLimit) { h.Limit = new(int64(301)) },
		"missing limit":        func(h *provider.HardLimit) { h.Limit = nil },
		"missing spent":        func(h *provider.HardLimit) { h.Spent = nil },
		"missing held":         func(h *provider.HardLimit) { h.Held = nil },
		"negative":             func(h *provider.HardLimit) { h.Held = new(int64(-1)) },
		"forgot earlier spend": func(h *provider.HardLimit) { h.Spent = new(int64(49)) },
		"forgot another hold":  func(h *provider.HardLimit) { h.Held = new(int64(29)) },
		"no source":            func(h *provider.HardLimit) { h.Proof.Source = "" },
		"unknown id":           func(h *provider.HardLimit) { h.Proof.ID = "" },
		"no evidence":          func(h *provider.HardLimit) { h.Proof.Ref = "" },
		"one exit":             func(h *provider.HardLimit) { h.AllExits = false },
		"prior excluded":       func(h *provider.HardLimit) { h.IncludesPrior = false },
		"concurrent excluded":  func(h *provider.HardLimit) { h.IncludesConcurrent = false },
		"warning only":         func(h *provider.HardLimit) { h.RejectsExcess = false },
		"bypassable":           func(h *provider.HardLimit) { h.NonBypassable = false },
	} {
		t.Run(name, func(t *testing.T) {
			c := budgetFixture(t, "strict", new(int64(300)))
			c.hard()
			change(c.facts.HardLimit)
			c.check(t, "paused", "bound_unknown", 0)
		})
	}
	c := budgetFixture(t, "strict", new(int64(300)))
	c.hard()
	c.local(new(int64(10)))
	c.check(t, "paused", "bound_unknown", 0)
}

func TestBudgetOffAndInvalidAuthority(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		c := budgetFixture(t, mode, nil)
		c.facts = provider.BudgetFacts{Spent: new(int64(-1))}
		if d := c.check(t, "prepared", "", 0); d.Basis != "off" || (c.policy.Revision == 0) != (mode == "") {
			t.Fatal(d)
		}
	}
	for _, change := range []func(*budgetCase){
		func(c *budgetCase) { c.policy.ProfileID = "another" },
		func(c *budgetCase) { c.policy.AdvisoryChosen = false },
		func(c *budgetCase) { c.policy.Mode = "auto" },
		func(c *budgetCase) { c.policy.Revision = 0 },
		func(c *budgetCase) { c.request.Target.RequestID = "" },
		func(c *budgetCase) { c.request.Binding.State = "paused" },
		func(c *budgetCase) { c.request.Binding.Profile.ID = "switched" },
		func(c *budgetCase) { c.facts.Target.ProfileID = "another" },
		func(c *budgetCase) { c.facts.PolicyRevision++ },
		func(c *budgetCase) { c.facts.Proof.ID = "" },
		func(c *budgetCase) { c.facts.Currency = "EUR" },
		func(c *budgetCase) { c.facts.Precision = nil },
		func(c *budgetCase) { c.facts.Forecast = new(int64(-1)) },
		func(c *budgetCase) { c.facts.Spent = new(int64(-1)) },
		func(c *budgetCase) { c.facts.Held = new(int64(-1)) },
	} {
		c := budgetFixture(t, "advisory", new(int64(300)))
		change(&c)
		if d, err := provider.DecideBudget(c.request, c.policy, budgetPeriod, c.facts); err == nil || d.Decision != "" || d.Reserved != 0 {
			t.Fatal("错误目标、规则或金额产生有效结论", d, err)
		}
	}
	for _, dst := range []any{new(provider.BudgetFacts), new(provider.CallBound), new(provider.HardLimit), new(provider.BudgetEvidence)} {
		if json.Unmarshal([]byte(`{"Trusted":true,"AllExits":true,"RejectsExcess":true,"NonBypassable":true}`), dst) == nil {
			t.Fatalf("%T 接受 JSON 自报", dst)
		}
	}
}

func TestBudgetAdvisoryBasisAndUnknown(t *testing.T) {
	for _, tc := range []struct {
		name            string
		spent, forecast *int64
		reason          string
	}{
		{"not incremental", new(int64(290)), new(int64(299)), ""},
		{"unknown both amounts", nil, nil, "advisory_unknown"},
		{"spent at limit", new(int64(300)), nil, "advisory_both"},
		{"spent over", new(int64(305)), nil, "advisory_both"},
		{"estimate", new(int64(12)), new(int64(300)), "advisory_threshold"},
		{"confirmed", new(int64(300)), new(int64(320)), "advisory_threshold"},
		{"zero forecast", new(int64(0)), new(int64(0)), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := budgetFixture(t, "advisory", new(int64(300)))
			c.facts.Spent, c.facts.Forecast, c.facts.Held = tc.spent, tc.forecast, nil
			d := c.check(t, "prepared", tc.reason, 0)
			var notices provider.BudgetNotices
			n := notices.Take(d)
			if d.Basis != "advisory" || (n == nil) != (tc.reason == "") {
				t.Fatal(d, n)
			}
			if n == nil {
				return
			}
			if n.Code != tc.reason || !n.MayExceed || n.Limit != 300 || n.Currency != "USD" || n.Precision != 2 ||
				(n.Settled == nil) != (tc.spent == nil) || (n.Forecast == nil) != (tc.forecast == nil) ||
				n.Settled != nil && *n.Settled != *tc.spent || n.Forecast != nil && *n.Forecast != *tc.forecast {
				t.Fatal(n)
			}
		})
	}
}

func TestBudgetAdvisoryRepeatCount(t *testing.T) {
	c := budgetFixture(t, "advisory", new(int64(300)))
	c.facts.Spent = new(int64(301))
	var notices provider.BudgetNotices
	sink := make(chan provider.BudgetNotice, 32)
	collect := func(d provider.BudgetDecision) {
		if n := notices.Take(d); n != nil {
			sink <- *n
		}
	}
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			d, err := provider.DecideBudget(c.request, c.policy, budgetPeriod, c.facts)
			if err != nil || d.Decision != "prepared" || d.Reason != "advisory_both" {
				t.Error(d, err)
				return
			}
			collect(d)
		})
	}
	wg.Wait()
	if len(sink) != 1 {
		t.Fatal("并发重投提醒数", len(sink))
	}
	n := <-sink
	*n.Settled = 0
	if *c.facts.Spent != 301 {
		t.Fatal("共享已用指针")
	}
	c.facts.Proof.Ref = "new-reference"
	collect(c.decide(t))
	if len(sink) != 0 {
		t.Fatal("换引用再次提醒")
	}
	c.facts.Proof.ID = "next-evidence"
	collect(c.decide(t))
	c.facts.Proof.Source = "other-source"
	collect(c.decide(t))
	c.request.Target.RequestID = "next-request"
	c.facts.Target = c.request.Target
	collect(c.decide(t))
	c.policy.Revision++
	c.facts.PolicyRevision++
	collect(c.decide(t))
	if len(sink) != 4 {
		t.Fatal("不同证据、来源、请求或修订被合并", len(sink))
	}
}

// 只在测试里串起真实账本的原工作、许可与预算检查，计数端不模拟收费或发送协议。
func TestBudgetModesCannotReplaceAuthority(t *testing.T) {
	for _, mode := range []string{"off", "strict", "advisory"} {
		t.Run(mode, func(t *testing.T) {
			s, _, ticket := accepted(t, domain.Patch)
			ref := store.WorkRef{TicketID: ticket}
			ctx := t.Context()
			c := budgetFixture(t, "strict", new(int64(300)))
			p := c.request.Binding.Profile
			ob := provider.Observation{Trusted: true, RunnerID: "runner", ProfileID: p.ID, ProfileRevision: p.Revision, Client: p.Client, ClientVersion: "0.177.1",
				Manager: p.Manager, Forwarded: p.Forwarded, AuthClass: "api_key", PossibleRoutes: slices.Clone(p.Routes), Constrained: true, EvidenceRef: "fixture", ObservedAt: time.Unix(1, 0)}
			in := provider.SelectionInput{RunnerID: ob.RunnerID, Role: "worker", Client: p.Client, Task: &p}
			b, err := s.Bind(ctx, ref, in, &ob)
			if err != nil || b.Binding.State != "bound" {
				t.Fatal(b, err)
			}
			c.request, err = s.RecordUsageRequest(ctx, ref, provider.UsageRequestInput{RequestID: "req-1", Role: "worker", OperationID: "op-1", Fingerprint: c.request.Target.Fingerprint, RunnerID: ob.RunnerID, BindingRevision: b.Binding.Revision})
			if err != nil {
				t.Fatal(err)
			}
			id, err := provider.TrustManagementIdentity("owner", true)
			if err != nil {
				t.Fatal(err)
			}
			owner := provider.WithManagementIdentity(ctx, id)
			if mode != "off" {
				rule := c.policy.BudgetRule
				rule.Mode, rule.AdvisoryChosen = mode, mode == "advisory"
				if _, err = s.SetBudgetPolicy(owner, p, provider.BudgetChange{OperationID: "set", ProfileID: p.ID, Rule: rule}); err != nil {
					t.Fatal(err)
				}
			}
			c.policy, err = s.BudgetPolicy(ctx, p.ID)
			if err != nil {
				t.Fatal(err)
			}
			c.facts.Target, c.facts.PolicyRevision = c.request.Target, c.policy.Revision
			if mode == "strict" {
				c.local(new(int64(100)))
			}
			if mode == "advisory" {
				c.facts.Forecast = new(int64(500))
			}
			received := make(chan string, 8)
			attempt := func(want int) {
				t.Helper()
				d := c.decide(t)
				match, err := s.CheckPaidGrant(ctx, ref, "worker", "repair")
				if err != nil && !errors.Is(err, provider.ErrGrantDenied) {
					t.Fatal(err)
				}
				if err == nil && match.Required && d.Decision == "prepared" {
					received <- c.request.Target.RequestID
				}
				if len(received) != want {
					t.Fatalf("接收 %d 次，期望 %d 次，%+v，%v", len(received), want, d, err)
				}
			}
			change := provider.GrantChange{OperationID: "primary", Action: "grant", GrantID: "partial", ProfileID: p.ID, Routes: p.Routes[:1],
				Scope: []provider.GrantScope{{Role: "worker", Project: "org/repo", Purpose: "repair"}}}
			apply := func(change provider.GrantChange) {
				t.Helper()
				if _, err := s.ChangePaidGrant(owner, p, change); err != nil {
					t.Fatal(err)
				}
			}
			attempt(0)
			apply(change)
			attempt(0) // 备用未授权
			change.OperationID, change.GrantID, change.Routes = "both", "full", p.Routes
			apply(change)
			if mode == "strict" {
				c.facts.HistoryComplete = false
				attempt(0)
				c.facts.HistoryComplete = true
			}
			attempt(1)
			apply(provider.GrantChange{OperationID: "withdraw", Action: "revoke", GrantID: "full", ProfileID: p.ID, ExpectedRevision: 1})
			attempt(1)
			change.OperationID, change.GrantID = "again", "new"
			apply(change)
			if _, err := s.CheckPaidGrant(ctx, ref, "worker", "repair"); err != nil {
				t.Fatal(err)
			}
			if err := s.Revoke(ctx, ticket); err != nil {
				t.Fatal(err)
			}
			attempt(1)
			u, err := s.Usage(ctx, c.request.Target.RequestID)
			if err != nil || u.Delivery != "not_called" || u.Amount != nil {
				t.Fatal("判定改变原用量", u, err)
			}
		})
	}
}

func TestBudgetRevisionKeepsHistoryAndUnknown(t *testing.T) {
	c := budgetFixture(t, "advisory", new(int64(300)))
	c.facts.HistoryComplete = false
	c.facts.Forecast = new(int64(100)) // 只覆盖部分历史，不能作为全期估计
	var notices provider.BudgetNotices
	d := c.check(t, "prepared", "advisory_unknown", 0)
	if n := notices.Take(d); n == nil || n.Forecast != nil {
		t.Fatal("局部预测被当作全期金额", n)
	}
	c.facts.Proof.ID = "late"
	c.facts.Spent = new(int64(300))
	c.check(t, "prepared", "advisory_both", 0)

	// 沿同一配置切回默认严格，旧规则证据、未核清的历史都不能放行。
	rule := c.policy.Clone().BudgetRule
	rule.Mode, rule.AdvisoryChosen = "", false
	revised, err := provider.ReviseBudgetPolicy(c.request.Binding.Profile, provider.BudgetChange{
		OperationID: "revise", ProfileID: c.policy.ProfileID, ExpectedRevision: c.policy.Revision, Rule: rule}, &c.policy, "owner", time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	c.policy = revised
	c.local(new(int64(0)))
	c.check(t, "paused", "bound_unknown", 0)
	c.facts.PolicyRevision = revised.Revision
	c.local(new(int64(0)))
	c.check(t, "paused", "bound_unknown", 0)
	c.facts.HistoryComplete = true
	c.check(t, "paused", "budget_exhausted", 0)
	c.facts.Spent = new(int64(270))
	c.check(t, "paused", "budget_exhausted", 0) // 原在途 30 仍占用
	c.facts.Spent = new(int64(269))
	c.check(t, "prepared", "", 0)
}

func TestBudgetNoticeSnapshotAndProfileIsolation(t *testing.T) {
	c := budgetFixture(t, "advisory", new(int64(300)))
	c.facts.Forecast = new(int64(300))
	d := c.check(t, "prepared", "advisory_threshold", 0)
	*c.facts.Forecast = 1
	*c.policy.Limit = 2
	var first, second provider.BudgetNotices
	n := first.Take(d)
	if n == nil || n.Limit != 300 || n.Forecast == nil || *n.Forecast != 300 {
		t.Fatal("原判定随调用方变化", n)
	}
	*n.Forecast = 7
	if next := second.Take(d); next == nil || *next.Forecast != 300 || first.Take(d) != nil {
		t.Fatal("本批重复或不同批次共享指针", next)
	}
	c = budgetFixture(t, "advisory", new(int64(300)))
	c.request.Binding.Profile.ID, c.request.Target.ProfileID, c.policy.ProfileID, c.facts.Target.ProfileID = "profile-b", "profile-b", "profile-b", "profile-b"
	c.facts.Forecast = new(int64(300))
	if n := first.Take(c.decide(t)); n == nil || n.ProfileID != "profile-b" {
		t.Fatal("跨配置去重", n)
	}
}
