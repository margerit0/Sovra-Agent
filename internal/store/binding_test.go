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

func bindingInput(id string) (provider.SelectionInput, provider.Observation) {
	forwarded := false
	p := provider.Profile{ID: id, Revision: 1, Client: "codex", Manager: "native", Forwarded: &forwarded,
		Routes: []provider.Route{{Service: "service-1", AccountRef: "account-1", Billing: "subscription"}}}
	o := provider.Observation{Trusted: true, LocalRef: "device-private-reference", RunnerID: "local-1", ProfileID: id, ProfileRevision: 1,
		Client: "codex", ClientVersion: "0.177.1", Manager: "native", Forwarded: &forwarded, AuthClass: "login",
		PossibleRoutes: append([]provider.Route(nil), p.Routes...), Constrained: true, EvidenceRef: "observation-1", ObservedAt: time.Unix(1000, 0)}
	return provider.SelectionInput{RunnerID: "local-1", Role: "router", External: &p}, o
}

func TestBindingConcurrentFirstChoice(t *testing.T) {
	s := mustOpen(t, location(t))
	ctx := t.Context()
	r, err := s.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	start := make(chan struct{})
	results := make([]provider.Selection, 24)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			id := "profile-a"
			if i%2 == 1 {
				id = "profile-b"
			}
			in, o := bindingInput(id)
			<-start
			var err error
			results[i], err = s.Bind(ctx, ref, in, &o)
			if err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	work, err := s.Work(ctx, ref)
	if err != nil || work.ID == "" || work.TriggerID != r.ID || work.TicketID != 0 {
		t.Fatal(work, err)
	}
	for _, result := range results {
		if result.Binding.WorkID != work.ID || result.Binding.Profile.ID != results[0].Binding.Profile.ID || result.Binding.Revision != 1 || result.Binding.Layer != "external" {
			t.Fatal("并发请求产生冲突绑定", results)
		}
	}
	var n int
	if err := s.reader.QueryRow("SELECT count(*) FROM provider_bindings").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// 重复相同核对不增加历史，响应与调用方的可变字段不影响账本。
	in, o := bindingInput(results[0].Binding.Profile.ID)
	got, err := s.Bind(ctx, ref, in, &o)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.reader.QueryRow("SELECT count(*) FROM provider_binding_checks").Scan(&n); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err = s.Bind(ctx, ref, in, &o); err != nil {
			t.Fatal(err)
		}
	}
	var after int
	if err = s.reader.QueryRow("SELECT count(*) FROM provider_binding_checks").Scan(&after); err != nil || after != n {
		t.Fatal("重复核对增记", after, n, err)
	}
	got.Binding.Profile.Routes[0].AccountRef = "mutated-return"
	in.External.Routes[0].AccountRef = "mutated-input"
	saved, err := s.Binding(ctx, ref, "router")
	if err != nil || saved.Binding.Profile.Routes[0].AccountRef != "account-1" || saved.Binding.State != "bound" {
		t.Fatal(saved, err)
	}
	var payload string
	if err = s.reader.QueryRow("SELECT inspection FROM provider_binding_checks ORDER BY id DESC LIMIT 1").Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, o.LocalRef) || strings.Contains(strings.ToLower(payload), "trusted") {
		t.Fatal("设备引用或信任标志入账", payload)
	}
}

func TestBindingRollbackAndPausedHistory(t *testing.T) {
	s := mustOpen(t, location(t))
	ctx := t.Context()
	r, err := s.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	in, o := bindingInput("profile-a")
	// 第二条写入失败时，不能留下没有核对结果的半份绑定。
	if _, err = s.writer.Exec(`CREATE TRIGGER fail_binding AFTER INSERT ON provider_binding_checks BEGIN SELECT RAISE(ABORT,'check failed'); END`); err != nil {
		t.Fatal(err)
	}
	got, err := s.Bind(ctx, ref, in, &o)
	if err == nil || !reflect.DeepEqual(got, provider.Selection{}) {
		t.Fatal(got, err)
	}
	for _, table := range []string{"provider_bindings", "provider_binding_checks"} {
		var n int
		if err = s.reader.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatal("失败留下部分记录", table, n, err)
		}
	}
	if _, err = s.writer.Exec("DROP TRIGGER fail_binding"); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = s.Bind(cancelled, ref, in, &o); err == nil {
		t.Fatal("已取消的绑定仍提交")
	}
	got, err = s.Bind(ctx, ref, in, nil)
	if err != nil || got.Binding.State != "paused" || got.Binding.Profile.ID != "profile-a" {
		t.Fatal(got, err)
	}
	for range 3 {
		if _, err = s.Bind(ctx, ref, in, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = s.Bind(ctx, ref, in, &o); err != nil {
		t.Fatal(err)
	}
	o.Constrained = false
	if _, err = s.Bind(ctx, ref, in, &o); err != nil {
		t.Fatal(err)
	}
	rows, err := s.reader.Query("SELECT state FROM provider_binding_checks ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var states []string
	for rows.Next() {
		var state string
		if err = rows.Scan(&state); err != nil {
			t.Fatal(err)
		}
		states = append(states, state)
	}
	if err = rows.Err(); err != nil || !reflect.DeepEqual(states, []string{"paused", "bound", "paused"}) {
		t.Fatal(states, err)
	}
}

func TestBindingRejectsUnrecordedAndConflictingWork(t *testing.T) {
	s := mustOpen(t, location(t))
	ctx := t.Context()
	in, o := bindingInput("profile-a")
	for _, ref := range []WorkRef{{}, {TriggerID: -1}, {TicketID: 1}, {TriggerID: 999}, {TriggerID: 1, TicketID: -1}} {
		if _, err := s.Bind(ctx, ref, in, &o); err == nil {
			t.Fatal("凭空产生工作", ref)
		}
	}
	r, err := s.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	if _, err = s.Binding(ctx, ref, "router"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	bad := in
	bad.Task = &provider.Profile{}
	if _, err = s.Bind(ctx, ref, bad, &o); err == nil {
		t.Fatal("指定无效配置回落外部配置")
	}
	if _, err = s.Binding(ctx, ref, "router"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("错误结果入账", err)
	}
	if _, err = s.Binding(ctx, ref, "admin"); err == nil {
		t.Fatal("非法角色")
	}
	other := mustOpen(t, location(t))
	or, err := other.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	one, err := s.Work(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	two, err := other.Work(ctx, WorkRef{TriggerID: or.ID})
	if err != nil || one.ID == two.ID {
		t.Fatal("不同权威库串用工作键", one, two, err)
	}
}

func TestBindingMigrationFrom008(t *testing.T) {
	loc := location(t)
	s := mustOpen(t, loc)
	r, err := s.Record(t.Context(), event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	// 在临时库还原确切的 008 结构；保留已有事件、游标和 origin。
	if _, err = s.writer.Exec(dropUsageSchema + "DROP TABLE provider_binding_checks; DROP TABLE provider_bindings; PRAGMA user_version=8"); err != nil {
		t.Fatal(err)
	}
	origin := s.origin
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	var version int
	if err = s.reader.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != testschema.Version || s.origin != origin {
		t.Fatal(version, s.origin, err)
	}
	in, o := bindingInput("profile-a")
	got, err := s.Bind(t.Context(), WorkRef{TriggerID: r.ID}, in, &o)
	if err != nil || got.Binding.State != "bound" {
		t.Fatal(got, err)
	}
	again, err := s.Record(t.Context(), event(), 1)
	if err != nil || !again.Replay || again.ID != r.ID {
		t.Fatal("升级丢失原事件", again, err)
	}
}

func TestBindingMigrationFailureIsAtomic(t *testing.T) {
	loc := location(t)
	s := mustOpen(t, loc)
	if _, err := s.writer.Exec(dropUsageSchema + "DROP TABLE provider_binding_checks; DROP TABLE provider_bindings; CREATE TABLE provider_binding_checks(collision INTEGER); PRAGMA user_version=8"); err != nil {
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
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='provider_bindings'").Scan(&tables); err != nil || tables != 0 || version != 8 {
		t.Fatal("迁移留下半张表", tables, version, err)
	}
}

func TestBindingPoolSnapshotAcrossRestart(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	r, err := s.Record(ctx, event(), 1)
	if err != nil {
		t.Fatal(err)
	}
	ref := WorkRef{TriggerID: r.ID}
	in, obs := bindingInput("pool-a")
	in.External.Routes = append(in.External.Routes, provider.Route{Service: "service-2", AccountRef: "account-2", Billing: "subscription"})
	initial, err := s.Bind(ctx, ref, in, &obs)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	added := provider.Route{Service: "service-3", AccountRef: "account-3", Billing: "metered"}
	in.External.Routes = append(in.External.Routes, added)
	obs.PossibleRoutes = []provider.Route{added}
	blocked, err := s.Bind(ctx, ref, in, &obs)
	if err != nil || blocked.Binding.State != "paused" || !reflect.DeepEqual(blocked.Binding.Profile.Routes, initial.Binding.Profile.Routes) {
		t.Fatal(blocked, err)
	}
	obs.PossibleRoutes = []provider.Route{initial.Binding.Profile.Routes[1]}
	rotated, err := s.Bind(ctx, ref, in, &obs)
	if err != nil || !reflect.DeepEqual(rotated.Binding, initial.Binding) {
		t.Fatal("原集合内轮换不能重选配置", rotated, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	persisted, err := s.Binding(ctx, ref, "router")
	if err != nil || !reflect.DeepEqual(persisted.Binding, initial.Binding) || !reflect.DeepEqual(persisted.Inspection.Observed.PossibleRoutes, obs.PossibleRoutes) {
		t.Fatal(persisted, err)
	}
}
