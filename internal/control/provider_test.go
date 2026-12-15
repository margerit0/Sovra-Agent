package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type fixture struct {
	server, person Credentials
	loc            store.Location
	admin          ProviderAdmin
	checks         atomic.Int32
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func profile(id string) provider.Profile {
	billing := "subscription"
	if id == "paid" {
		billing = "metered"
	}
	return provider.Profile{ID: id, Revision: 1, Client: "codex", Manager: "native", Forwarded: new(false), Routes: []provider.Route{{Service: "service", AccountRef: "account-" + id, Billing: billing}}}
}
func observe(p provider.Profile) *provider.Observation {
	auth := "login"
	if p.ID == "paid" {
		auth = "api_key"
	}
	return &provider.Observation{Trusted: true, RunnerID: "runner", ProfileID: p.ID, ProfileRevision: p.Revision, Client: p.Client, ClientVersion: "1.2.3", Manager: p.Manager, Forwarded: p.Forwarded, AuthClass: auth, PossibleRoutes: p.Routes, Constrained: true, EvidenceRef: "proof", ObservedAt: time.Now(), LocalRef: "private-secret"}
}
func setup(t *testing.T) *fixture {
	f := &fixture{server: certificate(t), person: certificate(t), loc: store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}}
	s, err := store.Open(t.Context(), f.loc)
	must(t, err)
	f.admin = ProviderAdmin{Ledger: s, Maintainer: "owner",
		Resolve: func(ctx context.Context, id string) (provider.Profile, error) {
			if id != "A" && id != "B" && id != "paid" {
				return provider.Profile{}, ErrDenied
			}
			return profile(id), nil
		},
		Check: func(ctx context.Context, target provider.InspectTarget) (store.SwitchCheck, error) {
			if _, err := provider.ManagementActor(ctx); err == nil {
				return store.SwitchCheck{}, ErrDenied
			}
			f.checks.Add(1)
			return store.SwitchCheck{Observation: observe(profile(target.ProfileID)), Quota: "available"}, nil
		},
		Allowed: func(_ context.Context, _ store.WorkRef, _ string, t provider.InspectTarget) ([]provider.Route, error) {
			return profile(t.ProfileID).Routes, nil
		},
	}
	t.Cleanup(func() { f.admin.Ledger.Close() })
	return f
}
func writeRequest(id, action string, rev int64, in any) Request {
	data, err := json.Marshal(in)
	if err != nil {
		panic(err)
	}
	return Request{id, action, rev, data}
}
func query(action string, rev int64, in any) Request {
	q, err := ProviderQuery(action, rev, in)
	if err != nil {
		panic(err)
	}
	return q
}
func (f *fixture) send(t *testing.T, actor string, q Request) (Receipt, error) {
	t.Helper()
	return exchange(t, f.server, f.person, registry(t, f.person, actor), f.admin.Routes(), q)
}
func (f *fixture) ok(t *testing.T, q Request) json.RawMessage {
	t.Helper()
	r, err := f.send(t, "owner", q)
	if err != nil || len(r.Data) == 0 || bytes.Contains(r.Data, []byte("private-secret")) {
		t.Fatalf("%s: %v", q.Action, err)
	}
	return r.Data
}
func (f *fixture) deny(t *testing.T, actor string, q Request) {
	t.Helper()
	r, err := f.send(t, actor, q)
	if !errors.Is(err, ErrDenied) || string(r.Data) != "null" {
		t.Fatalf("%s %s: %v %s", actor, q.Action, err, r.State)
	}
}
func grant() GrantArgs {
	return GrantArgs{"g", "paid", profile("paid").Routes, []provider.GrantScope{{Role: "worker", Project: "org/repo", Purpose: "repair"}, {Role: "worker", Project: "org/other", Purpose: "repair"}}}
}
func budget() BudgetArgs {
	return BudgetArgs{"paid", provider.BudgetRule{Limit: new(int64(300)), Currency: "USD", Precision: new(2), Period: "day", Timezone: "UTC"}}
}
func work(t *testing.T, s *store.Store) store.WorkRef {
	ctx := t.Context()
	p := domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "file", MaxStrength: domain.Patch}
	_, err := s.SetPolicy(ctx, 0, p)
	must(t, err)
	e := domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "42", AuthorID: p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: p.Scope, Strength: domain.Patch, Body: "合成请求"}
	r, err := s.Record(ctx, e, 1)
	must(t, err)
	a, _, err := s.BeginEval(ctx, r.ID)
	must(t, err)
	o, err := s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	must(t, err)
	must(t, s.SetControls(ctx, human("owner"), 0, []domain.ControlGrant{{Actor: "pauseOnly", Ticket: o.TicketID, Action: "pause"}}))
	return store.WorkRef{TicketID: o.TicketID}
}

func TestProviderMissingGate(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	s := f.admin.Ledger
	w := work(t, s)
	g := writeRequest("one", "grant", 0, grant())
	b := writeRequest("two", "budget", 0, budget())
	i := ProfileRef{"runner", "worker", "paid", 1}
	get := query("showGrant", 1, Lookup{"g"})
	stop := writeRequest("three", "revoke", 1, GrantArgs{GrantID: "g", ProfileID: "paid"})
	f.ok(t, g)
	f.ok(t, b)
	for _, actor := range []string{"stranger", "pauseOnly"} {
		for _, q := range []Request{g, b, get, stop, query("inspect", 1, i), query("showBudget", 1, Lookup{"paid"}), writeRequest("assign", "assign", 0, SelectionArgs{w, i}), writeRequest("role", "preference", 0, i), writeRequest("switch", "switch", 1, SelectionArgs{w, i}), query("usage", 1, UsageArgs{w, "worker", "u"}), query("binding", 1, BindingArgs{w, "worker"})} {
			f.deny(t, actor, q)
		}
	}
	if f.checks.Load() != 0 {
		t.Fatal("unauthorized observation")
	}
	spoof := g
	spoof.Args = json.RawMessage(`{"Actor":"owner","Maintainer":true}`)
	f.deny(t, "owner", spoof)
	f.deny(t, "owner", query("showGrant", 2, Lookup{"g"}))
	other := get
	other.Args = json.RawMessage(`{"ID":"other"}`)
	f.deny(t, "owner", other)
	other = get
	other.ID = g.ID
	f.deny(t, "owner", other)
	stale := stop
	stale.Expected = 0
	f.deny(t, "owner", stale)
	conflict := stop
	conflict.ID = g.ID
	f.deny(t, "owner", conflict)
	conflict = b
	conflict.ID = g.ID
	conflict.Expected = 1
	f.deny(t, "owner", conflict)
	conflict = b
	conflict.ID = "wrong"
	f.deny(t, "owner", conflict)
	if !strings.Contains(string(f.ok(t, get)), "account-paid") || !strings.Contains(string(f.ok(t, query("showBudget", 1, Lookup{"paid"}))), "strict") {
		t.Fatal("missing details")
	}
	if !strings.Contains(string(f.ok(t, query("inspect", 1, i))), "not_called") {
		t.Fatal("inspection")
	}
	narrow := grant()
	narrow.Scope = narrow.Scope[:1]
	f.ok(t, writeRequest("narrow", "narrow", 1, narrow))
	f.deny(t, "owner", stop)
	stop.Expected = 2
	f.ok(t, stop)
	f.ok(t, stop)
	must(t, s.Close())
	var err error
	f.admin.Ledger, err = store.Open(ctx, f.loc)
	must(t, err)
	s = f.admin.Ledger
	if !strings.Contains(string(f.ok(t, g)), "revoked") {
		t.Fatal("old grant revived")
	}
	history, err := s.PaidGrantHistory(ctx, "g", 0, 10)
	must(t, err)
	policies, err := s.BudgetPolicyHistory(ctx, "paid", 0, 10)
	must(t, err)
	if len(history) != 3 || len(policies) != 1 {
		t.Fatal(len(history), len(policies))
	}
}

func TestProviderSelection(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	s := f.admin.Ledger
	w := work(t, s)
	router := ProfileRef{"runner", "router", "A", 1}
	pref := writeRequest("pref", "preference", 0, router)
	f.ok(t, pref)
	f.ok(t, pref)
	f.ok(t, query("showPreference", 1, PreferenceArgs{"runner", "router"}))
	fallback := profile("B")
	b, err := s.Bind(ctx, w, provider.SelectionInput{Role: "router", RunnerID: "runner", External: &fallback}, observe(profile("A")))
	must(t, err)
	if b.Binding.Profile.ID != "A" || b.Binding.Layer != "role" {
		t.Fatal("preference")
	}
	f.ok(t, writeRequest("clear", "preference", 1, ProfileRef{RunnerID: "runner", Role: "router"}))
	f.deny(t, "owner", writeRequest("late", "preference", 1, router))
	a := SelectionArgs{w, ProfileRef{"runner", "worker", "A", 1}}
	assign := writeRequest("assign", "assign", 0, a)
	conflict := assign
	conflict.ID = pref.ID
	f.deny(t, "owner", conflict)
	f.ok(t, assign)
	f.ok(t, assign)
	req, err := s.RecordUsageRequest(ctx, w, provider.UsageRequestInput{RequestID: "u", Role: "worker", OperationID: "op", BindingRevision: 1, RunnerID: "runner", Fingerprint: provider.CodexInputFingerprint("synthetic")})
	must(t, err)
	a.ProfileID = "B"
	sw := writeRequest("switch", "switch", 1, a)
	old := sw
	old.Expected = 2
	f.deny(t, "owner", old)
	old = sw
	old.ID = assign.ID
	f.deny(t, "owner", old)
	before := f.checks.Load()
	var result store.SwitchResult
	must(t, json.Unmarshal(f.ok(t, sw), &result))
	if result.State != "bound" || result.AppliedRevision != 2 {
		t.Fatal(result.State, result.Reason)
	}
	f.ok(t, sw)
	if f.checks.Load() != before+1 {
		t.Fatal("switch checked twice")
	}
	f.deny(t, "owner", query("binding", 1, BindingArgs{w, "worker"}))
	f.ok(t, query("binding", 2, BindingArgs{w, "worker"}))
	f.ok(t, query("binding", 1, BindingArgs{w, "router"}))
	_, err = s.ReconcileUsage(ctx, "u", &provider.UsageEvidence{Trusted: true, Source: "runner", ID: "late", Target: req.Target, Kind: "delivery", Delivery: "sent", Time: time.Now(), Ref: "proof"})
	must(t, err)
	q := query("usage", 1, UsageArgs{w, "worker", "u"})
	if data := string(f.ok(t, q)); !strings.Contains(data, "sent") || strings.Contains(data, "proof") {
		t.Fatal("late usage")
	}
	f.deny(t, "pauseOnly", q)
	f.deny(t, "owner", query("usage", 1, UsageArgs{w, "router", "u"}))
	f.deny(t, "owner", query("usage", 2, UsageArgs{w, "worker", "u"}))
}

func TestProviderRace(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.ok(t, writeRequest("grant", "grant", 0, grant()))
	rule := budget()
	rule.Rule.Mode = "advisory"
	f.deny(t, "owner", writeRequest("bad", "budget", 0, rule))
	rule.Rule.AdvisoryChosen = true
	f.ok(t, writeRequest("policy", "budget", 0, rule))
	// 两条已认证的独立连接在同一旧修订上竞争。
	gate := make(chan struct{})
	result := make(chan error, 2)
	for _, id := range []string{"left", "right"} {
		name := address(t)
		done := start(t, name, f.server, registry(t, f.person, "owner"), f.admin.Routes())
		go func() {
			<-gate
			_, err := Send(ctx, name, f.person, f.server.Certificate.Leaf, writeRequest(id, "revoke", 1, GrantArgs{GrantID: "g", ProfileID: "paid"}))
			if serverErr := <-done; serverErr != nil {
				err = serverErr
			}
			result <- err
		}()
	}
	close(gate)
	a, b := <-result, <-result
	if !(a == nil && errors.Is(b, ErrDenied) || b == nil && errors.Is(a, ErrDenied)) {
		t.Fatal(a, b)
	}
	g, err := f.admin.Ledger.PaidGrant(ctx, "g")
	must(t, err)
	if g.Actor != "owner" || g.State != "revoked" || g.Revision != 2 {
		t.Fatal("incorrect CAS")
	}
}
func TestProviderPaidBoundary(t *testing.T) {
	f := setup(t)
	s := f.admin.Ledger
	ctx := t.Context()
	w := work(t, s)
	i := ProfileRef{"runner", "worker", "paid", 1}
	f.ok(t, writeRequest("assign", "assign", 0, SelectionArgs{w, i}))
	f.ok(t, writeRequest("budget", "budget", 0, budget()))
	denied := func() {
		t.Helper()
		if _, err := s.CheckPaidGrant(ctx, w, "worker", "repair"); !errors.Is(err, provider.ErrGrantDenied) {
			t.Fatal("unexpected permission", err)
		}
	}
	denied()
	grantReq := writeRequest("one", "grant", 0, grant())
	f.ok(t, grantReq)
	m, err := s.CheckPaidGrant(ctx, w, "worker", "repair")
	must(t, err)
	if !m.Required || m.Revision != 1 {
		t.Fatal(m)
	}
	f.admin.Resolve = nil
	f.ok(t, writeRequest("remove", "revoke", 1, GrantArgs{GrantID: "g", ProfileID: "paid"}))
	denied()
	f.deny(t, "owner", grantReq)
	denied()
}

func TestProviderPreferenceObserver(t *testing.T) {
	f := setup(t)
	s := f.admin.Ledger
	ctx := t.Context()
	w := work(t, s)
	i := ProfileRef{"runner", "worker", "B", 1}
	f.ok(t, writeRequest("pref", "preference", 0, i))
	o, err := runner.NewConfigObserver("runner")
	must(t, err)
	// 没有登记任何文件，须固定本次明确偏好并暂停，不能挑选其他来源。
	b, err := o.Bind(ctx, s, w, provider.SelectionInput{Role: "worker", RunnerID: "runner"})
	must(t, err)
	if b.Binding.Profile.ID != "B" || b.Binding.State != "paused" || b.Binding.Layer != "role" {
		t.Fatal("preference fallback")
	}
	i.ProfileID = "A"
	f.ok(t, writeRequest("pref2", "preference", 1, i))
	b, err = o.Bind(ctx, s, w, provider.SelectionInput{Role: "worker", RunnerID: "runner"})
	must(t, err)
	if b.Binding.Profile.ID != "B" || b.Binding.Revision != 1 {
		t.Fatal("replaced existing binding")
	}
}
