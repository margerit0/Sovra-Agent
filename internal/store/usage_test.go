package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/provider"
	"sovra/internal/store/testschema"
)

const dropUsageSchema = dropCodexSchema + "DROP TABLE provider_usage_freezes; DROP TABLE provider_usage_checks; DROP TABLE provider_usage_evidence; DROP TABLE provider_usage_evidence_keys; DROP TABLE provider_usage_requests;"

func usageFixture(t *testing.T) (*Store, Location, WorkRef, provider.SelectionInput, provider.Observation, provider.UsageRequest) {
	t.Helper()
	loc := location(t)
	s := mustOpen(t, loc)
	r, err := s.Record(t.Context(), event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	in, obs := bindingInput("profile-a")
	if _, err = s.Bind(t.Context(), ref, in, &obs); err != nil {
		t.Fatal(err)
	}
	req, err := s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{RequestID: "request-1", Role: in.Role,
		RunnerID: in.RunnerID, BindingRevision: 1, OperationID: "assess-1", Fingerprint: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	return s, loc, ref, in, obs, req
}

func usageFact(r provider.UsageRequest, id, kind string) provider.UsageEvidence {
	return provider.UsageEvidence{Trusted: true, Target: r.Target, Source: "synthetic-source", ID: id, Kind: kind,
		Ref: "synthetic-proof-" + id, Time: time.Unix(1000, 0)}
}

func usageInput(r provider.UsageRequest) provider.UsageRequestInput {
	t := r.Target
	return provider.UsageRequestInput{RequestID: t.RequestID, Role: t.Role, RunnerID: t.RunnerID, BindingRevision: t.BindingRevision,
		OperationID: t.OperationID, Fingerprint: t.Fingerprint}
}

func usageCount(t *testing.T, s *Store, table string, want int) {
	t.Helper()
	var n int
	if err := s.reader.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
		t.Fatal(table, n, want, err)
	}
}

func usageApply(t *testing.T, s *Store, req provider.UsageRequest, e provider.UsageEvidence) provider.Usage {
	t.Helper()
	got, err := s.ReconcileUsage(t.Context(), req.Target.RequestID, &e)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func usageVerified(t *testing.T, s *Store, r provider.UsageRequest) (provider.Usage, provider.UsageEvidence) {
	t.Helper()
	d := usageFact(r, "delivery", "delivery")
	d.Delivery = "sent" // 仅测试注入合成出口事实，未调用模型。
	usageApply(t, s, r, d)
	e := usageFact(r, "bill", "usage")
	e.Scope, e.ActualRoute = "request", &r.Binding.Profile.Routes[0]
	e.Amount = &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"}
	return usageApply(t, s, r, e), e
}

func TestUsageOriginalRequestIdentity(t *testing.T) {
	s, _, ref, _, _, req := usageFixture(t)
	for range 3 {
		got, err := s.RecordUsageRequest(t.Context(), ref, usageInput(req))
		if err != nil || !reflect.DeepEqual(got, req) {
			t.Fatal(got, err)
		}
	}
	u, err := s.Usage(t.Context(), req.Target.RequestID)
	if err != nil || u.State != "not_called" || u.Delivery != "not_called" {
		t.Fatal(u, err)
	}
	for _, change := range []func(*provider.UsageRequestInput){
		func(i *provider.UsageRequestInput) { i.RequestID = "new-id-for-same-operation" },
		func(i *provider.UsageRequestInput) { i.Fingerprint = strings.Repeat("b", 64) },
		func(i *provider.UsageRequestInput) { i.OperationID = "other-operation" },
		func(i *provider.UsageRequestInput) { i.RunnerID = "cloud-1" },
		func(i *provider.UsageRequestInput) { i.BindingRevision++ },
		func(i *provider.UsageRequestInput) { i.RequestID = "sk-private-input" },
	} {
		in := usageInput(req)
		change(&in)
		got, err := s.RecordUsageRequest(t.Context(), ref, in)
		if err == nil || !reflect.DeepEqual(got, provider.UsageRequest{}) || strings.Contains(err.Error(), "private") {
			t.Fatal(got, err)
		}
	}
	for _, bad := range []WorkRef{{}, {TriggerID: 999}, {TicketID: 999}} {
		if _, err = s.RecordUsageRequest(t.Context(), bad, usageInput(req)); err == nil {
			t.Fatal("凭空登记原工作")
		}
	}
	usageCount(t, s, "provider_usage_requests", 1)
	usageCount(t, s, "provider_usage_checks", 1)
	for _, table := range []string{"tickets", "mandates", "assignments", "tool_calls", "outbox"} {
		usageCount(t, s, table, 0)
	}
}

func TestUsagePersistentDedupAndChangedEvidence(t *testing.T) {
	s, loc, _, _, _, req := usageFixture(t)
	verified, e := usageVerified(t, s, req)
	if verified.State != "verified" || verified.Amount.Units != 50 {
		t.Fatal(verified)
	}
	e.Time = e.Time.In(time.FixedZone("other", 8*60*60))
	e.PoolRoutes = []provider.Route{} // 空集合与未提供集合是同一规范化事实。
	for range 3 {
		if got := usageApply(t, s, req, e); !reflect.DeepEqual(got, verified) {
			t.Fatal("重复结算", got)
		}
	}
	usageCount(t, s, "provider_usage_evidence_keys", 2)
	usageCount(t, s, "provider_usage_evidence", 2)
	usageCount(t, s, "provider_usage_checks", 3)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	if got := usageApply(t, s, req, e); !reflect.DeepEqual(got, verified) {
		t.Fatal("重启丢失去重", got)
	}
	e.Amount.Units = 60
	conflict := usageApply(t, s, req, e)
	if !conflict.Frozen || conflict.State != "mismatch" || conflict.Amount.Units != 50 {
		t.Fatal("改写旧金额", conflict)
	}
	usageCount(t, s, "provider_usage_evidence_keys", 2)
	usageCount(t, s, "provider_usage_evidence", 3)
	usageCount(t, s, "provider_usage_checks", 4)
	usageCount(t, s, "provider_usage_freezes", 1)
	page, err := s.UsageHistory(t.Context(), req.Target.RequestID, 0, 100)
	if err != nil || len(page) != 4 || page[2].Usage.State != "verified" || page[2].Usage.Amount.Units != 50 || page[3].Usage.State != "mismatch" {
		t.Fatal("历史被覆盖", page, err)
	}
	if page[2].Evidence.Amount.Units != 50 || page[3].Evidence.Amount.Units != 60 {
		t.Fatal("丢失证据变体")
	}
	last, err := s.UsageHistory(t.Context(), req.Target.RequestID, page[2].ID, 1)
	if err != nil || len(last) != 1 || last[0].ID != page[3].ID {
		t.Fatal(last, err)
	}
	for _, args := range [][2]int64{{-1, 1}, {0, 0}, {0, 101}} {
		if _, err = s.UsageHistory(t.Context(), req.Target.RequestID, args[0], int(args[1])); err == nil {
			t.Fatal("无限或非法分页")
		}
	}
}

func TestUsageFreezePersistsInBindingAndIsolatesRoles(t *testing.T) {
	s, loc, ref, in, obs, req := usageFixture(t)
	_, e := usageVerified(t, s, req)
	e.ID, e.Ref = "mismatch", "synthetic-proof-mismatch"
	route := provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
	e.ActualRoute = &route
	usageApply(t, s, req, e)
	for range 2 {
		b, err := s.Bind(t.Context(), ref, in, &obs)
		if err != nil || b.Binding.State != "paused" || b.Binding.Profile.ID != req.Binding.Profile.ID || b.Inspection.Usage != "not_called" {
			t.Fatal(b, err)
		}
		found := false
		for _, d := range b.Inspection.Diagnostics {
			found = found || d.Code == "evidence_mismatch"
		}
		if !found {
			t.Fatal("原观测恢复自动解冻")
		}
		fresh := usageInput(req)
		fresh.RequestID, fresh.OperationID = "new-request", "new-operation"
		if _, err = s.RecordUsageRequest(t.Context(), ref, fresh); err == nil {
			t.Fatal("冻结路径创建新请求")
		}
		if old, err := s.RecordUsageRequest(t.Context(), ref, usageInput(req)); err != nil || !reflect.DeepEqual(old, req) {
			t.Fatal("无法核对旧身份", err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		s = mustOpen(t, loc)
	}
	in.Role, in.Client = "worker", "codex"
	b, err := s.Bind(t.Context(), ref, in, &obs)
	if err != nil || b.Binding.State != "bound" {
		t.Fatal("冻结串到其他角色", b, err)
	}
	other := event()
	other.Key.EventID, other.Thread = "other-event", "other-thread"
	rec, err := s.Record(t.Context(), other, 2)
	if err != nil {
		t.Fatal(err)
	}
	in.Role = "router"
	b, err = s.Bind(t.Context(), WorkRef{TriggerID: rec.ID}, in, &obs)
	if err != nil || b.Binding.State != "bound" {
		t.Fatal("冻结串到其他工作", b, err)
	}
}

func TestUsageEvidenceAndFreezeAreAtomic(t *testing.T) {
	s, _, ref, _, _, req := usageFixture(t)
	prior, _ := usageVerified(t, s, req)
	e := usageFact(req, "bad-route", "usage")
	e.Scope = "request"
	e.ActualRoute = &provider.Route{Service: "outside", AccountRef: "outside", Billing: "metered"}
	if _, err := s.writer.Exec("CREATE TRIGGER fail_usage_freeze AFTER INSERT ON provider_usage_freezes BEGIN SELECT RAISE(ABORT,'injected failure'); END"); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReconcileUsage(t.Context(), req.Target.RequestID, &e)
	if err == nil || !reflect.DeepEqual(got, provider.Usage{}) {
		t.Fatal(got, err)
	}
	usageCount(t, s, "provider_usage_evidence_keys", 2)
	usageCount(t, s, "provider_usage_evidence", 2)
	usageCount(t, s, "provider_usage_checks", 3)
	usageCount(t, s, "provider_usage_freezes", 0)
	current, err := s.Usage(t.Context(), req.Target.RequestID)
	if err != nil || !reflect.DeepEqual(current, prior) {
		t.Fatal("失败留下半份核对", current, err)
	}
	b, err := s.Binding(t.Context(), ref, "router")
	if err != nil || b.Binding.State != "bound" {
		t.Fatal("失败留下半份暂停", b, err)
	}
	if _, err = s.writer.Exec("DROP TRIGGER fail_usage_freeze"); err != nil {
		t.Fatal(err)
	}
	if got = usageApply(t, s, req, e); !got.Frozen {
		t.Fatal(got)
	}
	usageCount(t, s, "provider_usage_checks", 4)
}

func TestUsageRejectsUntrustedCrossRequestAndCancelledWrites(t *testing.T) {
	s, _, ref, _, _, req := usageFixture(t)
	e := usageFact(req, "receipt", "usage")
	e.Scope = "request"
	e.Trusted = false
	if _, err := s.ReconcileUsage(t.Context(), req.Target.RequestID, &e); !errors.Is(err, provider.ErrUsageUntrusted) {
		t.Fatal(err)
	}
	e.Trusted, e.Target.RunnerID = true, "other-device"
	if _, err := s.ReconcileUsage(t.Context(), req.Target.RequestID, &e); !errors.Is(err, provider.ErrUsageIdentity) {
		t.Fatal(err)
	}
	e.Target = req.Target
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.ReconcileUsage(ctx, req.Target.RequestID, &e); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	usageCount(t, s, "provider_usage_evidence", 0)
	usageApply(t, s, req, e)
	in := usageInput(req)
	in.RequestID, in.OperationID = "request-2", "assess-2"
	other, err := s.RecordUsageRequest(t.Context(), ref, in)
	if err != nil {
		t.Fatal(err)
	}
	e.Target = other.Target
	if _, err = s.ReconcileUsage(t.Context(), other.Target.RequestID, &e); !errors.Is(err, ErrUsageConflict) {
		t.Fatal("跨请求复用证据号", err)
	}
	u, err := s.Usage(t.Context(), other.Target.RequestID)
	if err != nil || u.State != "not_called" || u.Frozen {
		t.Fatal("他单证据污染新请求", u, err)
	}
	usageCount(t, s, "provider_usage_evidence", 1)
}

func TestUsageMigrationFrom009KeepsBindingAndOrigin(t *testing.T) {
	s, loc, ref, in, obs, req := usageFixture(t)
	origin := s.origin
	if _, err := s.writer.Exec(dropUsageSchema + "PRAGMA user_version=9"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	var version int
	if err := s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version || s.origin != origin {
		t.Fatal(version, s.origin, err)
	}
	got, err := s.Bind(t.Context(), ref, in, &obs)
	if err != nil || !reflect.DeepEqual(got.Binding, req.Binding) {
		t.Fatal("升级改变原快照", got, err)
	}
	recreated, err := s.RecordUsageRequest(t.Context(), ref, usageInput(req))
	if err != nil || !reflect.DeepEqual(recreated, req) {
		t.Fatal(recreated, err)
	}
}

func TestUsageMigrationFailureIsAtomic(t *testing.T) {
	s, loc, _, _, _, _ := usageFixture(t)
	if _, err := s.writer.Exec(dropUsageSchema + "CREATE TABLE provider_usage_evidence(collision INTEGER); PRAGMA user_version=9"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if broken, err := Open(t.Context(), loc); err == nil {
		broken.Close()
		t.Fatal("迁移冲突仍启动")
	}
	db, err := openPool(t.Context(), loc.Dir+"/"+ledger, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, tables int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name IN ('provider_usage_requests','provider_usage_evidence_keys')").Scan(&tables); err != nil || version != 9 || tables != 0 {
		t.Fatal(version, tables, err)
	}
	var bindings int
	if err = db.QueryRow("SELECT count(*) FROM provider_bindings").Scan(&bindings); err != nil || bindings != 1 {
		t.Fatal(bindings, err)
	}
}

func TestUsageHistoricalReaderCannotPreventFreeze(t *testing.T) {
	s, _, _, _, _, req := usageFixture(t)
	prior, _ := usageVerified(t, s, req)
	tx, err := s.reader.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var before, after int
	if err = tx.QueryRow("SELECT count(*) FROM provider_usage_freezes").Scan(&before); err != nil || before != 0 {
		t.Fatal(before, err)
	}
	e := usageFact(req, "late-bill", "usage")
	e.Scope, e.Amount = "request", &provider.UsageAmount{Units: 60, Currency: "USD", Precision: 2, Basis: "settled"}
	got := usageApply(t, s, req, e)
	if !got.Frozen || prior.Frozen {
		t.Fatal(got)
	}
	if err = tx.QueryRow("SELECT count(*) FROM provider_usage_freezes").Scan(&after); err != nil || after != 0 {
		t.Fatal(after, err)
	}
	usageCount(t, s, "provider_usage_freezes", 1)
}

func TestUsageConcurrentEvidenceIsRecordedOnce(t *testing.T) {
	s, _, _, _, _, req := usageFixture(t)
	d := usageFact(req, "delivery", "delivery")
	d.Delivery = "sent"
	usageApply(t, s, req, d)
	e := usageFact(req, "concurrent", "usage")
	e.Scope, e.ActualRoute = "request", &req.Binding.Profile.Routes[0]
	e.Amount = &provider.UsageAmount{Units: 50, Currency: "USD", Precision: 2, Basis: "settled"}
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			<-start
			u, err := s.ReconcileUsage(t.Context(), req.Target.RequestID, &e)
			if err != nil || u.State != "verified" || u.Amount == nil || u.Amount.Units != 50 || u.Frozen {
				t.Error("并发证据重复或冲突", u, err)
			}
		})
	}
	close(start)
	wg.Wait()
	usageCount(t, s, "provider_usage_evidence", 2)
	usageCount(t, s, "provider_usage_evidence_keys", 2)
	usageCount(t, s, "provider_usage_checks", 3)
	usageCount(t, s, "provider_usage_freezes", 0)
}

// 在实际交接与回执提交之间收到另一池内账户的账单。
func TestB07RoleBillFirst(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	rec, err := s.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: rec.ID}
	in, ob := bindingInput("pool")
	actual := in.External.Routes[0]
	other := actual
	other.AccountRef = "account-2"
	in.External.Routes = append(in.External.Routes, other)
	ob.PossibleRoutes = in.External.Routes
	if _, err = s.Bind(ctx, ref, in, &ob); err != nil {
		t.Fatal(err)
	}
	req, err := s.RecordUsageRequest(ctx, ref, provider.UsageRequestInput{RequestID: "pool", Role: in.Role, RunnerID: in.RunnerID, BindingRevision: 1, OperationID: "assess", Fingerprint: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	delivery := usageFact(req, "intent", "delivery")
	delivery.Delivery = "possible"
	usageApply(t, s, req, delivery)
	bill := usageFact(req, "early", "usage")
	bill.ActualRoute = &other
	bill.Scope = "request"
	u := usageApply(t, s, req, bill)
	if u.Frozen || u.SourceState != "pending" {
		t.Fatal(u)
	}
	d := Dispatch{PreparationID: "round", Target: req.Target}
	err = s.write(ctx, func(tx *sql.Tx) error { return recordDelivery(ctx, tx, u, d, "sent", time.Now(), actual) })
	if err != nil {
		t.Fatal(err)
	}
	u, err = s.Usage(ctx, "pool")
	if err != nil || !u.Frozen || u.SourceState != "mismatch" {
		t.Fatal("先到账单漏核固定接收方", u.SourceState, err)
	}
	usageCount(t, s, "provider_usage_freezes", 1)
}
