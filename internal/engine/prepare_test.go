package engine_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/store"
	"sovra/internal/store/testschema"
)

const prompt = "合成的限定输入"

type preparationCase struct {
	s       *store.Store
	loc     store.Location
	p       domain.Policy
	event   domain.Event
	profile provider.Profile
	in      store.Preparation
}

const dropAttemptSchema = testschema.DropDevice + `DROP TABLE control_limits; DROP TABLE reopen_checks; DROP TABLE policy_notices; DROP TABLE stop_candidates; ALTER TABLE policy_versions DROP COLUMN conditions; DROP TABLE intent_links; DROP TABLE attention_blocks; DROP TABLE attention_wakes; DROP TABLE attention_retries; DROP TABLE question_requests; DROP TABLE attention_requests; DROP TABLE attention_content; DROP TRIGGER stop_questions; DROP TABLE questions; DROP TABLE resume_reviews; DROP VIEW runnable_tickets; DROP TABLE global_hold; DROP TRIGGER stop_pause; DROP TABLE pauses; DROP TABLE provider_preferences; DROP TABLE stop_calls; DROP TABLE control_conflicts; DROP TABLE control_events; DROP TABLE control_rules;
ALTER TABLE tickets DROP COLUMN pause_id; ALTER TABLE tickets DROP COLUMN paused_by;
DROP TABLE redirects; DROP TABLE background_checks; DROP TABLE worker_inputs; DROP TRIGGER ticket_execution_guard; DROP TRIGGER attempt_generation;
ALTER TABLE assignments DROP COLUMN slot;
ALTER TABLE assignments DROP COLUMN runner_id;
ALTER TABLE assignments DROP COLUMN session_ref;`

func checkPrep(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newPrep(t *testing.T, role, billing string) *preparationCase {
	return prepWork(t, role, billing, domain.Patch, "codex")
}

func prepWork(t *testing.T, role, billing string, strength domain.Strength, client string) *preparationCase {
	t.Helper()
	ctx := t.Context()
	x := &preparationCase{loc: store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}}
	x.s = open(t, x.loc)
	x.p = domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	_, err := x.s.SetPolicy(ctx, 0, x.p)
	checkPrep(t, err)
	x.event = domain.Event{Key: domain.EventKey{Source: x.p.Source, Repository: x.p.Repository, EventID: "issue"}, Thread: "42", AuthorID: x.p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: x.p.Scope, Strength: strength, Body: "合成请求"}
	r, err := x.s.Record(ctx, x.event, 1)
	checkPrep(t, err)
	a, _, err := x.s.BeginEval(ctx, r.ID)
	checkPrep(t, err)
	x.in.Ref = store.WorkRef{TriggerID: r.ID}
	if role == "worker" {
		o, err := x.s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
		checkPrep(t, err)
		x.in.Ref.TicketID = o.TicketID
		x.in.Assignment, err = x.s.Assign(ctx, o.TicketID, protocol.Workspace{ID: "ws", Repository: x.p.Repository, Scope: x.p.Scope, Base: "base", Target: "target"})
		checkPrep(t, err)
	} else {
		x.in.Eval = a.Ref
	}
	x.bind(t, role, billing, "req", client)
	return x
}

func (x *preparationCase) bind(t *testing.T, role, billing, id, client string) {
	t.Helper()
	routes := []provider.Route{{Service: "service", AccountRef: "a", Billing: billing}, {Service: "service", AccountRef: "b", Billing: billing}}
	p := provider.Profile{ID: "profile", Revision: 2, Client: client, Manager: "native", Forwarded: new(false), Routes: routes}
	x.profile = p
	o := &provider.Observation{Trusted: true, RunnerID: "runner", Client: p.Client, ClientVersion: "1.2.3", ProfileID: p.ID, ProfileRevision: p.Revision, Manager: p.Manager, Forwarded: p.Forwarded, AuthClass: "login", PossibleRoutes: routes, Constrained: true, EvidenceRef: "proof", ObservedAt: time.Now()}
	b, err := x.s.Bind(t.Context(), x.in.Ref, provider.SelectionInput{Role: role, RunnerID: o.RunnerID, Client: p.Client, External: &p}, o)
	checkPrep(t, err)
	digest := provider.CodexInputFingerprint(prompt)
	if client == "claude" {
		digest = provider.ClaudeInputFingerprint(prompt)
	}
	r, err := x.s.RecordUsageRequest(t.Context(), x.in.Ref, provider.UsageRequestInput{RequestID: id, Role: role, RunnerID: o.RunnerID, BindingRevision: b.Binding.Revision, OperationID: "op-" + id, Fingerprint: digest})
	checkPrep(t, err)
	x.in.Target = r.Target
	x.in.Observation = o
	x.in.Allowed = routes
	x.in.Quota = "available"
}

func (x *preparationCase) run(t *testing.T, decision, reason string) store.Dispatch {
	t.Helper()
	d, err := engine.Prepare(t.Context(), x.s, x.in, prompt)
	checkPrep(t, err)
	if d.Decision != decision || d.Reason != reason || d.Target != x.in.Target || decision == "paused" && (d.NextAction == "" || d.Reserved != 0) {
		t.Fatalf("准备结果 %+v", d)
	}
	return d
}

func (x *preparationCase) db(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(x.loc.Dir, "engine.sqlite")))
	checkPrep(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}

func prepCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	var n int
	checkPrep(t, db.QueryRow(query).Scan(&n))
	if n != want {
		t.Fatalf("%s = %d, want %d", query, n, want)
	}
}

func TestPrepareUnavailableAndRecovery(t *testing.T) {
	var calls atomic.Int64
	trap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); w.WriteHeader(403) }))
	defer trap.Close()
	for _, key := range []string{"OPENAI_BASE_URL", "ANTHROPIC_BASE_URL", "HTTP_PROXY", "HTTPS_PROXY"} {
		t.Setenv(key, trap.URL)
	}
	x := newPrep(t, "router", "subscription")
	ctx := t.Context()
	obs := x.in.Observation
	x.in.Observation = nil
	for i := range 3 {
		r, err := x.s.Record(ctx, x.event, int64(i+2))
		checkPrep(t, err)
		if r.ID != x.in.Ref.TriggerID {
			t.Fatal(r)
		}
		x.run(t, "paused", "observation_missing")
	}
	db := x.db(t)
	prepCount(t, db, "SELECT count(*) FROM provider_dispatches WHERE decision='paused'", 1)
	prepCount(t, db, "SELECT count(*) FROM tickets", 0)
	x.in.Observation = obs
	obs.AuthClass = "unavailable"
	x.run(t, "paused", "auth_unavailable")
	obs.AuthClass = "login"
	x.in.Quota = "exhausted"
	x.run(t, "paused", "quota_exhausted")
	x.in.Quota = "available"
	d := x.run(t, "prepared", "")
	if d.PolicyRevision != 1 || d.MandateID != 0 || d.Purpose != "assess" || d.AttemptID != x.in.Eval.AttemptID {
		t.Fatal(d)
	}
	o, err := x.s.FinishEval(ctx, store.Proposal{Ref: x.in.Eval, Action: store.Accept})
	checkPrep(t, err)
	x.run(t, "paused", "work_denied")
	x.in.Ref.TicketID = o.TicketID
	x.in.Eval = store.EvalRef{}
	if _, err = engine.Prepare(ctx, x.s, x.in, prompt); !errors.Is(err, store.ErrUsageConflict) {
		t.Fatal(err)
	}
	prepCount(t, db, "SELECT count(*) FROM tickets", 1)
	prepCount(t, db, "SELECT count(*) FROM decisions", 1)
	prepCount(t, db, "SELECT count(*) FROM provider_charges", 0)
	u, err := x.s.Usage(ctx, "req")
	checkPrep(t, err)
	if u.Delivery != "not_called" || calls.Load() != 0 {
		t.Fatal(u, calls.Load())
	}
}

func TestPrepareIdentityAndPolicy(t *testing.T) {
	ctx := t.Context()
	x := newPrep(t, "router", "subscription")
	if json.Unmarshal([]byte("{}"), &store.Preparation{}) == nil {
		t.Fatal("不能由模型 JSON 指定目标")
	}
	x.run(t, "prepared", "")
	for _, change := range []func(*provider.UsageTarget){
		func(v *provider.UsageTarget) { v.OperationID = "other" },
		func(v *provider.UsageTarget) { v.WorkID = "other" },
		func(v *provider.UsageTarget) { v.BindingRevision++ },
		func(v *provider.UsageTarget) { v.Fingerprint = provider.CodexInputFingerprint("异文") },
		func(v *provider.UsageTarget) { v.RequestID = "other" },
	} {
		in := x.in
		change(&in.Target)
		if _, err := engine.Prepare(ctx, x.s, in, prompt); !errors.Is(err, store.ErrUsageConflict) {
			t.Fatal(err)
		}
	}
	if _, err := engine.Prepare(ctx, x.s, x.in, "异文"); !errors.Is(err, store.ErrUsageConflict) {
		t.Fatal(err)
	}
	prepCount(t, x.db(t), "SELECT count(*) FROM provider_dispatches", 1)
	x.p.Enabled = false
	_, err := x.s.SetPolicy(ctx, 1, x.p)
	checkPrep(t, err)
	x.run(t, "paused", "work_denied")
	o, err := x.s.Outcome(ctx, 1)
	checkPrep(t, err)
	if o.State != "pending" || o.TicketID != 0 {
		t.Fatal(o)
	}
}

func TestPrepareMandateAndRoleIsolation(t *testing.T) {
	x := newPrep(t, "worker", "subscription")
	ctx := t.Context()
	x.p.Enabled = false
	_, err := x.s.SetPolicy(ctx, 1, x.p)
	checkPrep(t, err)
	a := x.in.Assignment
	x.in.Assignment.AttemptID = "stale"
	x.run(t, "paused", "work_denied")
	x.in.Assignment = a
	x.in.Assignment.Instruction++
	x.run(t, "paused", "work_denied")
	x.in.Assignment = a
	d := x.run(t, "prepared", "")
	if d.MandateID == 0 || d.PolicyRevision != 1 || d.Epoch != a.Epoch || d.AttemptID != a.AttemptID {
		t.Fatal(d)
	}
	x.in.Observation = nil
	x.run(t, "paused", "observation_missing")
	router := *x
	router.in.Assignment = protocol.Assignment{}
	router.bind(t, "router", "subscription", "progress", "codex")
	if d := router.run(t, "prepared", ""); d.Purpose != "progress" || d.MandateID == 0 {
		t.Fatal(d)
	}
	checkPrep(t, x.s.Revoke(ctx, a.TicketID))
	x.run(t, "paused", "work_denied")
	router.run(t, "paused", "work_denied")
	prepCount(t, x.db(t), "SELECT count(*) FROM tickets WHERE phase='stopped'", 1)
}

func TestPrepareRoutes(t *testing.T) {
	x := newPrep(t, "worker", "subscription")
	o := x.in.Observation
	o.Trusted = false
	x.run(t, "paused", "observation_untrusted")
	o.Trusted = true
	o.Constrained = false
	x.run(t, "paused", "isolation_lost")
	o.Constrained = true
	x.in.Allowed = x.profile.Routes[:1]
	x.run(t, "paused", "route_unapproved")
	x.in.Allowed = x.profile.Routes
	o.PossibleRoutes = append(o.PossibleRoutes, provider.Route{Service: "service", AccountRef: "a", Billing: "metered"})
	x.run(t, "paused", "route_unapproved")
	o.PossibleRoutes = x.profile.Routes
	o.AuthClass = "conflict"
	x.run(t, "paused", "auth_conflict")
	o.AuthClass = "login"
	o.ProfileRevision++
	x.run(t, "paused", "observation_mismatch")
	o.ProfileRevision--
	x.run(t, "prepared", "")
	_, err := x.s.Bind(t.Context(), x.in.Ref, provider.SelectionInput{Role: "worker", RunnerID: "runner"}, nil)
	checkPrep(t, err)
	x.run(t, "paused", "isolation_lost")
}

func prepManager(t *testing.T) context.Context {
	id, err := provider.TrustManagementIdentity("owner", true)
	checkPrep(t, err)
	return provider.WithManagementIdentity(t.Context(), id)
}

func (x *preparationCase) paid(t *testing.T) provider.GrantChange {
	ctx := prepManager(t)
	scope := provider.GrantScope{Role: x.in.Target.Role, Project: x.p.Repository, Purpose: "repair"}
	if scope.Role == "router" {
		scope.Purpose = "assess"
	}
	g := provider.GrantChange{OperationID: "grant", GrantID: "g", Action: "grant", ProfileID: x.profile.ID, Routes: x.profile.Routes, Scope: []provider.GrantScope{scope}}
	_, err := x.s.ChangePaidGrant(ctx, x.profile, g)
	checkPrep(t, err)
	p, err := x.s.SetBudgetPolicy(ctx, x.profile, provider.BudgetChange{OperationID: "budget", ProfileID: x.profile.ID, Rule: provider.BudgetRule{Limit: new(int64(300)), Currency: "USD", Precision: new(2), Period: "day", Timezone: "UTC"}})
	checkPrep(t, err)
	w, err := store.BudgetWindow(p, time.Now())
	checkPrep(t, err)
	e := provider.BudgetEvidence{Target: x.in.Target, PolicyRevision: p.Revision, PeriodID: w.ID(), Period: p.Period, Timezone: p.Timezone, Currency: p.Currency, Precision: p.Precision, Proof: provider.UsageProof{Source: "test", ID: "cost", Ref: "bound"}}
	x.in.Facts = provider.BudgetFacts{BudgetEvidence: e, HistoryComplete: true, Bound: &provider.CallBound{BudgetEvidence: e, Routes: x.profile.Routes, Upper: new(int64(200)), Input: true, Output: true, InternalCalls: true, Retries: true, Fallbacks: true, Surcharges: true}}
	return g
}

func TestPrepareChargeRollbackAndNarrow(t *testing.T) {
	// 回滚与收窄采用稳定合成时序，生产许可时间检查不变。
	synctest.Test(t, func(t *testing.T) {
		x := newPrep(t, "worker", "metered")
		x.run(t, "paused", "grant_denied")
		g := x.paid(t)
		period := x.in.Facts.PeriodID
		x.in.Facts.PeriodID = "previous"
		x.run(t, "paused", "bound_unknown")
		x.in.Facts.PeriodID = period
		db := x.db(t)
		_, err := db.Exec("CREATE TRIGGER reject_prepare BEFORE INSERT ON provider_dispatches BEGIN SELECT RAISE(ABORT,'rollback'); END")
		checkPrep(t, err)
		if d, err := engine.Prepare(t.Context(), x.s, x.in, prompt); err == nil || d.Decision != "" || d.Reserved != 0 {
			t.Fatal(d, err)
		}
		prepCount(t, db, "SELECT count(*) FROM provider_charges", 0)
		prepCount(t, db, "SELECT count(*) FROM provider_budget_windows", 0)
		_, err = db.Exec("DROP TRIGGER reject_prepare")
		checkPrep(t, err)
		if d := x.run(t, "prepared", ""); d.Reserved != 200 || d.Grant.Revision != 1 || d.BudgetRevision != 1 {
			t.Fatal(d)
		}
		g.OperationID, g.Action, g.ExpectedRevision, g.Routes = "narrow", "narrow", 1, g.Routes[:1]
		_, err = x.s.ChangePaidGrant(prepManager(t), x.profile, g)
		checkPrep(t, err)
		x.run(t, "paused", "grant_denied")
		prepCount(t, db, "SELECT sum(hold) FROM provider_charges", 200)
	})
}

func TestPrepareConcurrentReplayAndRestart(t *testing.T) {
	x := newPrep(t, "router", "metered")
	x.paid(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	var sum atomic.Int64
	start := make(chan struct{})
	for range 8 {
		wg.Go(func() {
			<-start
			d, err := engine.Prepare(ctx, x.s, x.in, prompt)
			if err != nil || d.Decision != "prepared" {
				t.Error(d, err)
			}
			sum.Add(d.Reserved)
		})
	}
	close(start)
	wg.Wait()
	if sum.Load() != 200 {
		t.Fatal(sum.Load())
	}
	db := x.db(t)
	prepCount(t, db, "SELECT count(*) FROM provider_dispatches", 1)
	checkPrep(t, db.Close())
	checkPrep(t, x.s.Close())
	x.s = open(t, x.loc)
	x.run(t, "paused", "work_denied")
	a, _, err := x.s.BeginEval(ctx, 1)
	checkPrep(t, err)
	x.in.Eval = a.Ref
	if d := x.run(t, "prepared", ""); d.Reserved != 0 {
		t.Fatal(d)
	}
	prepCount(t, x.db(t), "SELECT sum(hold) FROM provider_charges", 200)
}

func TestPrepareRestoreUsageAndFreeze(t *testing.T) {
	x := newPrep(t, "worker", "subscription")
	ctx := t.Context()
	x.run(t, "prepared", "")
	backup := store.Location{Dir: filepath.Join(t.TempDir(), "backup")}
	dst := store.Location{Dir: filepath.Join(t.TempDir(), "copy")}
	checkPrep(t, x.s.Backup(ctx, backup))
	checkPrep(t, store.Restore(ctx, backup, dst))
	if _, err := engine.Prepare(ctx, open(t, dst), x.in, prompt); !errors.Is(err, store.ErrRestoring) {
		t.Fatal(err)
	}
	e := provider.UsageEvidence{Trusted: true, Target: x.in.Target, Source: "fake", ID: "first", Ref: "ref", Time: time.Now(), Kind: "delivery", Delivery: "possible"}
	_, err := x.s.ReconcileUsage(ctx, "req", &e)
	checkPrep(t, err)
	x.run(t, "paused", "outcome_unknown")
	e.ID, e.Kind, e.Scope, e.Delivery = "second", "usage", "request", ""
	e.ActualRoute = &provider.Route{Service: "other", AccountRef: "a", Billing: "subscription"}
	_, err = x.s.ReconcileUsage(ctx, "req", &e)
	checkPrep(t, err)
	x.run(t, "paused", "evidence_mismatch")
}

func TestPrepareReadMandateAndStaleObservation(t *testing.T) {
	x := prepWork(t, "worker", "subscription", domain.Read, "claude")
	d := x.run(t, "prepared", "")
	if d.Purpose != "read" {
		t.Errorf("只读工单不能按修复用途核权 %s", d.Purpose)
	}
	x.in.Observation.ObservedAt = x.in.Observation.ObservedAt.Add(-time.Hour)
	x.run(t, "paused", "isolation_lost")
}

func TestPrepareConcurrentRevocation(t *testing.T) {
	for _, stop := range []bool{false, true} {
		x := newPrep(t, "worker", "extra_paid")
		g := x.paid(t)
		ctx := t.Context()
		start := make(chan struct{})
		var wg sync.WaitGroup
		var sum atomic.Int64
		reason := "grant_denied"
		if stop {
			reason = "work_denied"
		}
		for range 6 {
			wg.Go(func() {
				<-start
				d, err := engine.Prepare(ctx, x.s, x.in, prompt)
				if err != nil || !(d.Decision == "prepared" && d.Grant.Required && d.Grant.Revision == 1 || d.Decision == "paused" && d.Reason == reason && d.Reserved == 0) {
					t.Error(d, err)
				}
				sum.Add(d.Reserved)
			})
		}
		close(start)
		if stop {
			checkPrep(t, x.s.Revoke(ctx, x.in.Ref.TicketID))
		} else {
			_, err := x.s.ChangePaidGrant(prepManager(t), x.profile, provider.GrantChange{OperationID: "revoke", GrantID: g.GrantID, ProfileID: g.ProfileID, Action: "revoke", ExpectedRevision: 1})
			checkPrep(t, err)
		}
		wg.Wait()
		x.run(t, "paused", reason)
		if sum.Load() != 0 && sum.Load() != 200 {
			t.Fatal(sum.Load())
		}
		prepCount(t, x.db(t), "SELECT coalesce(sum(hold),0) FROM provider_charges", int(sum.Load()))
	}
}

func TestPrepareMigrationAndWindow(t *testing.T) {
	// 迁移与跨期预留用稳定合成时序，保留生产许可生效时间检查。
	synctest.Test(t, testPrepareMigrationAndWindow)
}

func testPrepareMigrationAndWindow(t *testing.T) {
	x := newPrep(t, "router", "metered")
	x.paid(t)
	ctx := t.Context()
	d, err := x.s.ReserveCharge(ctx, x.in.Ref, "assess", x.in.Facts)
	checkPrep(t, err)
	if d.Reserved != 200 {
		t.Fatal(d)
	}
	checkPrep(t, x.s.Close())
	db := x.db(t)
	// 模拟 014 的前一天纯预留。升级不能把它直接当作准备记录。
	_, err = db.Exec(dropAttemptSchema + "DROP TABLE provider_binding_holds; DROP TABLE provider_switches; DROP TABLE provider_sends; DROP TABLE provider_dispatches; PRAGMA user_version=14; UPDATE provider_charges SET start_utc=start_utc-86400,end_utc=end_utc-86400,booked_utc=booked_utc-86400; UPDATE provider_budget_windows SET start_utc=start_utc-86400,end_utc=end_utc-86400")
	checkPrep(t, err)
	checkPrep(t, db.Close())
	x.s = open(t, x.loc)
	db = x.db(t)
	prepCount(t, db, "PRAGMA user_version", testschema.Version)
	prepCount(t, db, "SELECT count(*) FROM provider_dispatches", 0)
	a, _, err := x.s.BeginEval(ctx, 1)
	checkPrep(t, err)
	x.in.Eval = a.Ref
	if d := x.run(t, "prepared", ""); d.Reserved != 200 || d.PeriodID != x.in.Facts.PeriodID {
		t.Fatal(d)
	}
	if d := x.run(t, "prepared", ""); d.Reserved != 0 {
		t.Fatal(d)
	}
	prepCount(t, db, "SELECT sum(hold) FROM provider_charges", 200)
}
