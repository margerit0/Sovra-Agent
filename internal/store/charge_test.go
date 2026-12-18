package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"sovra/internal/domain"
	"sovra/internal/provider"
	"sovra/internal/store/testschema"
)

type chargeCase struct {
	s       *Store
	loc     Location
	ref     WorkRef
	profile provider.Profile
	rule    provider.BudgetPolicy
	now     time.Time
}

// 父子进程从同一持久许可推导合成账期，不依赖固定年份。
func chargeTestTime(g provider.PaidGrant) time.Time {
	return g.EffectiveAt.UTC().Truncate(24 * time.Hour).Add(36 * time.Hour)
}

func chargeFixture(t *testing.T, mode string) *chargeCase {
	t.Helper()
	s, loc, ref, p, c := grantStoreFixture(t)
	c.Scope = append(c.Scope, provider.GrantScope{Role: "router", Project: event().Key.Repository, Purpose: "repair"})
	g := grantMust(t, s, p, c)
	x := &chargeCase{s: s, loc: loc, ref: ref, profile: p, now: chargeTestTime(g)}
	x.rule = provider.BudgetPolicy{ProfileID: p.ID, BudgetRule: provider.BudgetRule{Mode: "off"}}
	if mode != "off" {
		x.change(t, mode, nil)
	}
	return x
}

func (x *chargeCase) change(t *testing.T, mode string, edit func(*provider.BudgetRule)) {
	t.Helper()
	b := grantBudget(x.profile.ID, x.rule.Revision, fmt.Sprintf("rule-%d", x.rule.Revision), mode)
	if mode == "off" {
		b.Rule = provider.BudgetRule{Mode: "off"}
	}
	if edit != nil {
		edit(&b.Rule)
	}
	var err error
	// 首版沿用公开入口，后续模式变更在同一合成时序推进，不依赖宿主跨事务校时。
	if x.rule.Revision == 0 {
		x.rule, err = x.s.SetBudgetPolicy(management(t, "owner"), x.profile, b)
	} else {
		next := x.rule.EffectiveAt.Add(time.Nanosecond)
		x.rule, err = x.s.setBudgetPolicy(management(t, "owner"), x.profile, b, func() time.Time { return next })
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (x *chargeCase) request(t *testing.T, id string) provider.UsageRequest {
	t.Helper()
	r, err := x.s.RecordUsageRequest(t.Context(), x.ref, provider.UsageRequestInput{RequestID: id, OperationID: "op-" + id,
		Fingerprint: strings.Repeat("a", 64), Role: "worker", RunnerID: "local-1", BindingRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (x *chargeCase) facts(t *testing.T, r provider.UsageRequest, n int64) provider.BudgetFacts {
	t.Helper()
	p := x.rule
	w, err := BudgetWindow(p, x.now)
	if err != nil {
		t.Fatal(err)
	}
	e := provider.BudgetEvidence{Target: r.Target, PolicyRevision: p.Revision, Currency: p.Currency, Precision: p.Precision,
		Period: p.Period, Timezone: p.Timezone, PeriodID: w.ID(), Proof: provider.UsageProof{Source: "test", ID: "cost-" + r.Target.RequestID, Ref: "bound"}}
	f := provider.BudgetFacts{BudgetEvidence: e, HistoryComplete: true, Spent: new(int64(0)), Held: new(int64(0))}
	if p.Mode == "strict" {
		f.Bound = &provider.CallBound{BudgetEvidence: e, Routes: x.profile.Routes, Upper: &n, Input: true, Output: true, InternalCalls: true, Retries: true, Fallbacks: true, Surcharges: true}
	}
	return f
}

func (x *chargeCase) reserve(ctx context.Context, f provider.BudgetFacts) (provider.BudgetDecision, error) {
	var d provider.BudgetDecision
	err := x.s.write(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = x.s.reserveCharge(ctx, tx, x.ref, "repair", f, x.now)
		return err
	})
	return d, err
}

func (x *chargeCase) check(t *testing.T, f provider.BudgetFacts, want string, n int64) {
	t.Helper()
	d, err := x.reserve(t.Context(), f)
	if err != nil || d.Decision != want || d.Reserved != n || want == "paused" && d.NextAction == "" {
		t.Fatalf("want %s %d, got %+v %v", want, n, d, err)
	}
}

func (x *chargeCase) restart(t *testing.T) {
	t.Helper()
	if err := x.s.Close(); err != nil {
		t.Fatal(err)
	}
	x.s = mustOpen(t, x.loc)
}

func (x *chargeCase) delivery(t *testing.T, r provider.UsageRequest, state string) provider.Usage {
	t.Helper()
	e := usageFact(r, r.Target.RequestID+"-"+state, "delivery")
	e.Delivery, e.Time = state, x.now
	return usageApply(t, x.s, r, e)
}

func (x *chargeCase) payment(r provider.UsageRequest, n int64) provider.UsageEvidence {
	e := usageFact(r, r.Target.RequestID+"-bill", "usage")
	e.Time, e.Scope = x.now, "request"
	e.Amount = &provider.UsageAmount{Units: n, Currency: "USD", Precision: 2, Basis: "settled"}
	return e
}

func TestChargeRaceAcrossRolesAndRestart(t *testing.T) {
	x := chargeFixture(t, "strict")
	a := x.facts(t, x.request(t, "a"), 200)
	y := *x
	e := event()
	e.Key.EventID = "issue:102:opened"
	receipt, err := x.s.Record(t.Context(), e, 2)
	if err != nil {
		t.Fatal(err)
	}
	y.ref = WorkRef{TriggerID: receipt.ID}
	in, obs := bindingInput(x.profile.ID)
	in.External = &x.profile
	in.RunnerID, obs.RunnerID, obs.AuthClass, obs.PossibleRoutes = "cloud-1", "cloud-1", "api_key", x.profile.Routes
	if _, err = x.s.Bind(t.Context(), y.ref, in, &obs); err != nil {
		t.Fatal(err)
	}
	r, err := x.s.RecordUsageRequest(t.Context(), y.ref, provider.UsageRequestInput{RequestID: "b", OperationID: "op-b", Role: "router",
		RunnerID: "cloud-1", BindingRevision: 1, Fingerprint: strings.Repeat("b", 64)})
	if err != nil {
		t.Fatal(err)
	}
	b := y.facts(t, r, 200)
	start := make(chan struct{})
	var wg sync.WaitGroup
	ds := make([]provider.BudgetDecision, 2)
	for i, c := range []*chargeCase{x, &y} {
		wg.Go(func() {
			<-start
			d, err := c.reserve(t.Context(), []provider.BudgetFacts{a, b}[i])
			if err != nil {
				t.Error(err)
			}
			ds[i] = d
		})
	}
	close(start)
	wg.Wait()
	if ds[1].Decision == "prepared" {
		x.ref, y.ref = y.ref, x.ref
		a, b = b, a
		ds[0], ds[1] = ds[1], ds[0]
	}
	if ds[0].Reserved != 200 || ds[1].Reason != "budget_exhausted" {
		t.Fatal(ds)
	}
	x.restart(t)
	y.s = x.s
	x.check(t, a, "prepared", 0)
	y.check(t, b, "paused", 0)
	usageCount(t, x.s, "provider_charges", 1)
	usageCount(t, x.s, "provider_budget_windows", 1)
	bad := a
	bad.Target.Fingerprint = strings.Repeat("c", 64)
	if _, err = x.reserve(t.Context(), bad); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal(err)
	}
}

func TestChargeCalendar(t *testing.T) {
	x := chargeFixture(t, "strict")
	for _, v := range []struct{ period, zone, at, start, end string }{
		{"day", "America/New_York", "2026-03-08T05:00Z", "2026-03-08T05:00Z", "2026-03-09T04:00Z"},
		{"day", "America/New_York", "2026-11-02T04:59Z", "2026-11-01T04:00Z", "2026-11-02T05:00Z"},
		{"week", "Europe/Amsterdam", "2026-03-29T12:00Z", "2026-03-22T23:00Z", "2026-03-29T22:00Z"},
		{"month", "Asia/Shanghai", "2028-02-29T15:59Z", "2028-01-31T16:00Z", "2028-02-29T16:00Z"},
	} {
		p := x.rule
		p.Period, p.Timezone = v.period, v.zone
		parse := func(s string) time.Time {
			at, err := time.Parse("2006-01-02T15:04Z", s)
			if err != nil {
				t.Fatal(err)
			}
			return at
		}
		w, err := BudgetWindow(p, parse(v.at))
		if err != nil || w.Start != parse(v.start) || w.End != parse(v.end) {
			t.Fatal(v, w, err)
		}
		next, err := BudgetWindow(p, w.End)
		if err != nil || next.Start != w.End || next.ID() == w.ID() {
			t.Fatal(next, err)
		}
	}
}

func TestChargeRolloverLateActualAndUnknown(t *testing.T) {
	x := chargeFixture(t, "strict")
	sent, queued := x.request(t, "sent"), x.request(t, "queued")
	f := x.facts(t, queued, 100)
	x.check(t, x.facts(t, sent, 200), "prepared", 200)
	x.check(t, f, "prepared", 100)
	x.delivery(t, sent, "possible")
	x.restart(t)
	x.check(t, x.facts(t, x.request(t, "blocked"), 0), "paused", 0)
	if _, err := x.reserve(t.Context(), x.facts(t, sent, 200)); err == nil {
		t.Fatal("未知发送重复预留")
	}
	x.delivery(t, sent, "sent")
	x.now = x.now.AddDate(0, 0, 1)
	x.check(t, f, "paused", 0)
	x.check(t, x.facts(t, queued, 100), "prepared", 100)
	e := x.payment(sent, 180)
	usageApply(t, x.s, sent, e)
	x.restart(t)
	usageApply(t, x.s, sent, e)
	x.check(t, x.facts(t, x.request(t, "next"), 200), "prepared", 200)
	var start, actual int64
	if err := x.s.reader.QueryRow("SELECT start_utc,actual FROM provider_charges WHERE request_id='sent'").Scan(&start, &actual); err != nil || start != x.now.Truncate(24*time.Hour).Add(-24*time.Hour).Unix() || actual != 180 {
		t.Fatal(start, actual, err)
	}
	usageCount(t, x.s, "provider_charges", 3)
}

func TestChargeOverlapAndDimensions(t *testing.T) {
	x := chargeFixture(t, "strict")
	a, b := x.request(t, "a"), x.request(t, "b")
	x.check(t, x.facts(t, a, 200), "prepared", 200)
	x.delivery(t, a, "sent")
	for _, edit := range []func(*provider.BudgetRule){
		func(p *provider.BudgetRule) { p.Currency = "EUR" },
		func(p *provider.BudgetRule) { p.Precision = new(3) },
		func(p *provider.BudgetRule) { p.Timezone = "Asia/Tokyo" },
		func(p *provider.BudgetRule) { p.Period = "month" },
	} {
		x.change(t, "strict", edit)
		x.check(t, x.facts(t, b, 101), "paused", 0)
	}
	usageApply(t, x.s, a, x.payment(a, 190))
	x.check(t, x.facts(t, b, 110), "prepared", 110)
	x.change(t, "strict", func(p *provider.BudgetRule) { p.Precision = new(3) })
	x.check(t, x.facts(t, x.request(t, "c"), 1), "paused", 0)
}

func TestChargeModeChangeAndRelease(t *testing.T) {
	for _, mode := range []string{"off", "advisory"} {
		t.Run(mode, func(t *testing.T) {
			x := chargeFixture(t, mode)
			a, b := x.request(t, "a"), x.request(t, "b")
			x.check(t, x.facts(t, a, 0), "prepared", 0)
			x.delivery(t, a, "possible")
			x.change(t, "strict", nil)
			x.check(t, x.facts(t, b, 1), "paused", 0)
			x.delivery(t, a, "not_sent")
			x.restart(t)
			x.delivery(t, a, "not_sent")
			x.check(t, x.facts(t, b, 300), "prepared", 300)
			// 独立验证跨事务回拨：重启后不能以更早的时刻关闭严格预算。
			off := provider.BudgetChange{OperationID: "backward", ProfileID: x.profile.ID, ExpectedRevision: x.rule.Revision, Rule: provider.BudgetRule{Mode: "off"}}
			at := x.rule.EffectiveAt.Add(-time.Nanosecond)
			_, err := x.s.setBudgetPolicy(management(t, "owner"), x.profile, off, func() time.Time { return at })
			if !errors.Is(err, provider.ErrBudgetRule) {
				t.Fatal("回拨时未拒绝", err)
			}
			current, err := x.s.BudgetPolicy(t.Context(), x.profile.ID)
			if err != nil || !reflect.DeepEqual(current, x.rule) {
				t.Fatal("回拨改变当前预算", err)
			}
			usageCount(t, x.s, "provider_budget_history", int(x.rule.Revision))
			usageCount(t, x.s, "provider_management_operations", int(x.rule.Revision)+1)
			x.change(t, "off", nil)
			x.change(t, "strict", nil)
			x.check(t, x.facts(t, x.request(t, "c"), 0), "paused", 0)
		})
	}
}

func TestChargeGrantEffectiveAtRestart(t *testing.T) {
	x := chargeFixture(t, "strict")
	r := x.request(t, "b")
	x.restart(t)
	g, err := x.s.PaidGrant(t.Context(), "grant-1")
	if err != nil {
		t.Fatal(err)
	}
	x.now = g.EffectiveAt.Add(-time.Nanosecond)
	if d, err := x.reserve(t.Context(), x.facts(t, r, 300)); !errors.Is(err, provider.ErrGrantDenied) || d.Reserved != 0 {
		t.Fatalf("许可生效前必须拒绝且不占额度，得到 %+v %v", d, err)
	}
	usageCount(t, x.s, "provider_charges", 0)
	usageCount(t, x.s, "provider_budget_windows", 0)
	x.now = g.EffectiveAt
	x.check(t, x.facts(t, r, 300), "prepared", 300)
	usageCount(t, x.s, "provider_charges", 1)
}

func TestChargeHardLimitCannotMintBalance(t *testing.T) {
	x := chargeFixture(t, "strict")
	a, b := x.request(t, "a"), x.request(t, "b")
	f := x.facts(t, a, 0)
	f.Bound = nil
	f.HardLimit = &provider.HardLimit{BudgetEvidence: f.BudgetEvidence, Routes: x.profile.Routes, Limit: new(int64(300)), Spent: new(int64(70)), Held: new(int64(0)),
		AllExits: true, IncludesPrior: true, IncludesConcurrent: true, RejectsExcess: true, NonBypassable: true}
	x.check(t, f, "prepared", 230)
	x.check(t, x.facts(t, b, 1), "paused", 0)
	x.delivery(t, a, "sent")
	usageApply(t, x.s, a, x.payment(a, 120))
	x.restart(t)
	x.check(t, x.facts(t, b, 111), "paused", 0)
}

func TestChargeOverrunRollbackAndFreeze(t *testing.T) {
	x := chargeFixture(t, "strict")
	a := x.request(t, "a")
	x.check(t, x.facts(t, a, 200), "prepared", 200)
	x.delivery(t, a, "sent")
	e := x.payment(a, math.MaxInt64)
	if _, err := x.s.writer.Exec("CREATE TRIGGER fail_freeze BEFORE INSERT ON provider_usage_freezes BEGIN SELECT RAISE(ABORT,'rollback'); END"); err != nil {
		t.Fatal(err)
	}
	if _, err := x.s.ReconcileUsage(t.Context(), "a", &e); err == nil {
		t.Fatal("未原子回滚")
	}
	usageCount(t, x.s, "provider_usage_evidence", 1)
	if _, err := x.s.writer.Exec("DROP TRIGGER fail_freeze"); err != nil {
		t.Fatal(err)
	}
	u := usageApply(t, x.s, a, e)
	if u.Amount.Units != math.MaxInt64 || !u.Frozen || u.Differences[0].Code != "charge_overrun" || u.Differences[0].Previous.ID != "cost-a" {
		t.Fatal(u)
	}
	x.restart(t)
	usageApply(t, x.s, a, e)
	if _, err := x.s.CheckPaidGrant(t.Context(), x.ref, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
		t.Fatal(err)
	}
	usageCount(t, x.s, "provider_usage_freezes", 1)
}

func TestChargeStopRevokeRestoreAndLateProof(t *testing.T) {
	// 该旅程核停止、恢复及迟到费用；按合成稳定时序推进，不依赖宿主校时。
	synctest.Test(t, func(t *testing.T) {
		x := chargeFixture(t, "strict")
		a := x.request(t, "a")
		f := x.facts(t, a, 300)
		x.check(t, f, "prepared", 300)
		x.delivery(t, a, "possible")
		ctx := t.Context()
		snapshot, dst := location(t), location(t)
		if err := x.s.Backup(ctx, snapshot); err != nil {
			t.Fatal(err)
		}
		if err := Restore(ctx, snapshot, dst); err != nil {
			t.Fatal(err)
		}
		restored := mustOpen(t, dst)
		if _, err := restored.ReserveCharge(ctx, x.ref, "repair", f); !errors.Is(err, ErrRestoring) {
			t.Fatal(err)
		}
		e := x.payment(a, 123)
		if _, err := restored.ReconcileUsage(ctx, "a", &e); !errors.Is(err, ErrRestoring) {
			t.Fatal(err)
		}
		ev := event()
		if _, err := x.s.SetPolicy(ctx, 0, domain.Policy{RuleID: "charge", Enabled: true, Source: ev.Key.Source, AgentID: "sovra-agent",
			Requester: ev.AuthorID, Repository: ev.Key.Repository, Scope: ev.Scope, MaxStrength: ev.Strength}); err != nil {
			t.Fatal(err)
		}
		assessment, _, err := x.s.BeginEval(ctx, x.ref.TriggerID)
		if err != nil || assessment == nil {
			t.Fatal(err)
		}
		out, err := x.s.FinishEval(ctx, Proposal{Ref: assessment.Ref, Action: Accept})
		if err != nil {
			t.Fatal(err)
		}
		if err = x.s.Revoke(ctx, out.TicketID); err != nil {
			t.Fatal(err)
		}
		grantMust(t, x.s, x.profile, provider.GrantChange{GrantID: "grant-1", OperationID: "revoke", Action: "revoke", ProfileID: x.profile.ID, ExpectedRevision: 1})
		x.restart(t)
		var held int64
		if err = x.s.reader.QueryRow("SELECT hold FROM provider_charges WHERE request_id='a'").Scan(&held); err != nil || held != 300 {
			t.Fatal(held, err)
		}
		if u := usageApply(t, x.s, a, e); u.Amount != nil {
			t.Fatal(u)
		}
		x.delivery(t, a, "sent")
		if err = x.s.reader.QueryRow("SELECT actual FROM provider_charges WHERE request_id='a' AND hold IS NULL").Scan(&held); err != nil || held != 123 {
			t.Fatal(held, err)
		}
		if _, err = x.reserve(ctx, f); err == nil {
			t.Fatal("已撤权仍预留")
		}
		usageCount(t, x.s, "assignments", 0)
	})
}

// B16 的 WSL 实测有墙钟回拨。生产拒绝倒序费用变更，合成回放必须保留此边界。
func TestB16ChargeClockGuard(t *testing.T) {
	x := chargeFixture(t, "strict")
	previous, err := x.s.PaidGrant(t.Context(), "grant-1")
	if err != nil {
		t.Fatal(err)
	}
	change := provider.GrantChange{GrantID: "grant-1", OperationID: "clock-revoke", Action: "revoke", ProfileID: x.profile.ID, ExpectedRevision: 1}
	for _, offset := range []time.Duration{-time.Nanosecond, 0, time.Nanosecond} {
		next, err := provider.RevisePaidGrant(x.profile, change, &previous, "owner", previous.EffectiveAt.Add(offset))
		if offset < 0 {
			if !errors.Is(err, provider.ErrGrantChange) {
				t.Fatal("回拨费用变更没有拒绝", next, err)
			}
		} else if err != nil || next.State != "revoked" || next.Revision != previous.Revision+1 {
			t.Fatal("按序撤销没有生效", next, err)
		}
		if previous.State != "active" || previous.Revision != 1 {
			t.Fatal("反例修改原许可")
		}
	}
}

func TestChargeProcessBoundaries(t *testing.T) {
	if dir := os.Getenv("SOVRA_CHARGE_DIR"); dir != "" {
		s := mustOpen(t, Location{Dir: dir})
		u, err := s.Usage(t.Context(), "a")
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.BudgetPolicy(t.Context(), u.Request.Target.ProfileID)
		if err != nil {
			t.Fatal(err)
		}
		g, err := s.PaidGrant(t.Context(), "grant-1")
		if err != nil {
			t.Fatal(err)
		}
		x := chargeCase{s: s, ref: WorkRef{TriggerID: 1}, profile: u.Request.Binding.Profile, rule: p, now: chargeTestTime(g)}
		f := x.facts(t, u.Request, 200)
		err = s.write(t.Context(), func(tx *sql.Tx) error {
			d, err := s.reserveCharge(t.Context(), tx, x.ref, "repair", f, x.now)
			if err != nil || d.Reserved != 200 {
				t.Fatal(d, err)
			}
			if os.Getenv("SOVRA_CHARGE_STAGE") == "before" {
				os.Exit(41)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		os.Exit(42)
	}
	x := chargeFixture(t, "strict")
	a := x.request(t, "a")
	for i, stage := range []string{"before", "after"} {
		if err := x.s.Close(); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestChargeProcessBoundaries$")
		cmd.Env = append(os.Environ(), "SOVRA_CHARGE_DIR="+x.loc.Dir, "SOVRA_CHARGE_STAGE="+stage)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 41+i {
			t.Fatal(string(out), err)
		}
		x.s = mustOpen(t, x.loc)
		usageCount(t, x.s, "provider_charges", i)
		usageCount(t, x.s, "provider_budget_windows", i)
	}
	x.check(t, x.facts(t, a, 200), "prepared", 0)
	x.check(t, x.facts(t, x.request(t, "b"), 200), "paused", 0)
}

const dropAttemptSchema = testschema.DropDevice + `DROP TABLE control_limits; DROP TABLE reopen_checks; DROP TABLE policy_notices; DROP TABLE stop_candidates; ALTER TABLE policy_versions DROP COLUMN conditions; DROP TABLE intent_links; DROP TABLE attention_blocks; DROP TABLE attention_wakes; DROP TABLE attention_retries; DROP TABLE question_requests; DROP TABLE attention_requests; DROP TABLE attention_content; DROP TRIGGER stop_questions; DROP TABLE questions; DROP TABLE resume_reviews; DROP VIEW runnable_tickets; DROP TABLE global_hold; DROP TRIGGER stop_pause; DROP TABLE pauses; DROP TABLE provider_preferences; DROP TABLE stop_calls; DROP TABLE control_conflicts; DROP TABLE control_events; DROP TABLE control_rules;
ALTER TABLE tickets DROP COLUMN pause_id; ALTER TABLE tickets DROP COLUMN paused_by;
DROP TABLE redirects; DROP TABLE background_checks; DROP TABLE worker_inputs; DROP TRIGGER ticket_execution_guard; DROP TRIGGER attempt_generation;
ALTER TABLE assignments DROP COLUMN slot;
ALTER TABLE assignments DROP COLUMN runner_id;
ALTER TABLE assignments DROP COLUMN session_ref;`

const dropChargeSchema = dropAttemptSchema + "DROP TABLE provider_binding_holds; DROP TABLE provider_switches; DROP TABLE provider_sends; DROP TABLE provider_dispatches; DROP TABLE provider_charges; DROP TABLE provider_budget_windows; DROP TABLE provider_charge_gaps;"

func TestChargeConcurrentDuplicateAndProof(t *testing.T) {
	x := chargeFixture(t, "strict")
	a := x.request(t, "a")
	f := x.facts(t, a, 300)
	run := func(fn func() int64) int64 {
		var wg sync.WaitGroup
		sums := make([]int64, 12)
		for i := range sums {
			wg.Go(func() { sums[i] = fn() })
		}
		wg.Wait()
		var total int64
		for _, n := range sums {
			total += n
		}
		return total
	}
	if n := run(func() int64 {
		d, err := x.reserve(t.Context(), f)
		if err != nil || d.Decision != "prepared" {
			t.Error(err, d)
		}
		return d.Reserved
	}); n != 300 {
		t.Fatal(n)
	}
	x.delivery(t, a, "sent")
	e := x.payment(a, 123)
	run(func() int64 {
		if _, err := x.s.ReconcileUsage(t.Context(), "a", &e); err != nil {
			t.Error(err)
		}
		return 0
	})
	usageCount(t, x.s, "provider_usage_evidence", 2)
	x.check(t, x.facts(t, x.request(t, "b"), 177), "prepared", 177)
}

func TestChargeNoImplicitZero(t *testing.T) {
	x := chargeFixture(t, "strict")
	a := x.request(t, "a")
	f := x.facts(t, a, 1)
	f.Spent = new(int64(-1))
	if d, err := x.reserve(t.Context(), f); err == nil && d.Decision == "prepared" {
		t.Fatal("负数被当作零")
	}
	f = x.facts(t, a, 1)
	f.HistoryComplete = false
	x.check(t, f, "paused", 0)
	f = x.facts(t, a, 1)
	f.Precision = nil
	x.check(t, f, "paused", 0)
	f = x.facts(t, a, 1)
	f.Spent = new(int64(250))
	f.Bound = nil
	f.HardLimit = &provider.HardLimit{BudgetEvidence: f.BudgetEvidence, Routes: x.profile.Routes, Limit: new(int64(300)), Spent: new(int64(50)), Held: new(int64(0)),
		AllExits: true, IncludesPrior: true, IncludesConcurrent: true, RejectsExcess: true, NonBypassable: true}
	x.check(t, f, "paused", 0)
	usageCount(t, x.s, "provider_charges", 0)
}

func TestChargeMigrationFrom013KeepsUnknown(t *testing.T) {
	x := chargeFixture(t, "strict")
	a := x.request(t, "a")
	x.delivery(t, a, "possible")
	if _, err := x.s.writer.Exec(dropChargeSchema + "PRAGMA user_version=13"); err != nil {
		t.Fatal(err)
	}
	x.restart(t)
	usageCount(t, x.s, "provider_charge_gaps", 1)
	b := x.request(t, "b")
	x.check(t, x.facts(t, b, 1), "paused", 0)
	x.delivery(t, a, "not_sent")
	x.check(t, x.facts(t, b, 300), "prepared", 300)
}

func TestChargeAdvisoryAndOffSettledHistory(t *testing.T) {
	for _, mode := range []string{"off", "advisory"} {
		t.Run(mode, func(t *testing.T) {
			x := chargeFixture(t, mode)
			a := x.request(t, "a")
			x.check(t, x.facts(t, a, 0), "prepared", 0)
			x.delivery(t, a, "sent")
			usageApply(t, x.s, a, x.payment(a, 250))
			x.change(t, "strict", nil)
			b := x.request(t, "b")
			x.check(t, x.facts(t, b, 51), "paused", 0)
			x.check(t, x.facts(t, b, 50), "prepared", 50)
		})
	}
}

func TestChargeOverflowAndEstimate(t *testing.T) {
	x := chargeFixture(t, "advisory")
	for i, n := range []int64{math.MaxInt64, 1} {
		r := x.request(t, fmt.Sprintf("a-%d", i))
		d, err := x.reserve(t.Context(), x.facts(t, r, 0))
		if err != nil || d.Decision != "prepared" || i == 1 && d.Reason != "advisory_both" {
			t.Fatal(d, err)
		}
		x.delivery(t, r, "sent")
		usageApply(t, x.s, r, x.payment(r, n))
	}
	x.change(t, "strict", nil)
	x.check(t, x.facts(t, x.request(t, "b"), 0), "paused", 0)
}

func TestChargeCrossedPeriodOrCurrency(t *testing.T) {
	for _, code := range []string{"charge_period", "charge_unit"} {
		t.Run(code, func(t *testing.T) {
			x := chargeFixture(t, "strict")
			r := x.request(t, "a")
			x.check(t, x.facts(t, r, 100), "prepared", 100)
			if code == "charge_period" {
				x.now = x.now.Add(24 * time.Hour)
			}
			x.delivery(t, r, "sent")
			e := x.payment(r, 20)
			if code == "charge_unit" {
				e.Amount.Currency = "EUR"
			}
			u := usageApply(t, x.s, r, e)
			if !u.Frozen || u.Differences[0].Code != code || u.Amount.Units != 20 {
				t.Fatal(u)
			}
		})
	}
}

func TestChargeMidnightDST(t *testing.T) {
	x := chargeFixture(t, "strict")
	p := x.rule
	p.Timezone = "America/Sao_Paulo"
	at := time.Date(2018, 11, 4, 12, 0, 0, 0, time.UTC)
	w, err := BudgetWindow(p, at)
	if err != nil || w.Start != time.Date(2018, 11, 4, 3, 0, 0, 0, time.UTC) || w.End.Sub(w.Start) != 23*time.Hour {
		t.Fatal(w, err)
	}
}

func TestChargePublicReservationAndRevoke(t *testing.T) {
	x := chargeFixture(t, "strict")
	r := x.request(t, "a")
	x.now = time.Now()
	f := x.facts(t, r, 300)
	ctx := t.Context()
	if d, err := x.s.ReserveCharge(ctx, x.ref, "repair", f); err != nil || d.Reserved != 300 {
		t.Fatal(d, err)
	}
	grantMust(t, x.s, x.profile, provider.GrantChange{GrantID: "grant-1", OperationID: "revoke", Action: "revoke", ProfileID: x.profile.ID, ExpectedRevision: 1})
	if _, err := x.s.ReserveCharge(ctx, x.ref, "repair", f); !errors.Is(err, provider.ErrGrantDenied) {
		t.Fatal(err)
	}
	usageCount(t, x.s, "provider_charges", 1)
}

func TestChargePoolEstimateAndConflictingDeliveryNeverRelease(t *testing.T) {
	x := chargeFixture(t, "strict")
	a, b := x.request(t, "a"), x.request(t, "b")
	x.check(t, x.facts(t, a, 300), "prepared", 300)
	x.delivery(t, a, "sent")
	pool := x.payment(a, 1)
	pool.Scope, pool.ID = "pool", "pool"
	usageApply(t, x.s, a, pool)
	estimate := x.payment(a, 0)
	estimate.Amount.Basis, estimate.ID = "estimate", "estimate"
	usageApply(t, x.s, a, estimate)
	x.restart(t)
	x.check(t, x.facts(t, b, 1), "paused", 0)
	u := x.delivery(t, a, "not_sent")
	if !u.Frozen || u.Estimate.Units != 0 || u.Amount != nil {
		t.Fatal(u)
	}
	var hold int64
	if err := x.s.reader.QueryRow("SELECT hold FROM provider_charges WHERE request_id='a' AND released=0 AND actual IS NULL").Scan(&hold); err != nil || hold != 300 {
		t.Fatal(hold, err)
	}
}

func TestChargeLocalThenHardAndRelease(t *testing.T) {
	x := chargeFixture(t, "strict")
	a, b := x.request(t, "a"), x.request(t, "b")
	x.check(t, x.facts(t, a, 200), "prepared", 200)
	f := x.facts(t, b, 0)
	f.Bound = nil
	f.HardLimit = &provider.HardLimit{BudgetEvidence: f.BudgetEvidence, Routes: x.profile.Routes, Limit: new(int64(300)), Spent: new(int64(0)), Held: new(int64(199)),
		AllExits: true, IncludesPrior: true, IncludesConcurrent: true, RejectsExcess: true, NonBypassable: true}
	x.check(t, f, "paused", 0)
	*f.HardLimit.Held = 200
	x.check(t, f, "prepared", 100)
	x.check(t, f, "prepared", 0)
	x.delivery(t, b, "not_sent")
	x.restart(t)
	x.check(t, x.facts(t, x.request(t, "c"), 100), "prepared", 100)
}
