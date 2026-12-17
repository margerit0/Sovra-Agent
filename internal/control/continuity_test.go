package control

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type continuityCase struct {
	*fixture
	api      ContinuityAdmin
	devices  map[string]protocol.Device
	resolves atomic.Int32
}

func continuitySetup(t *testing.T) *continuityCase {
	f := &continuityCase{fixture: setup(t), devices: make(map[string]protocol.Device)}
	work(t, f.admin.Ledger)
	f.api = ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: f.admin.Ledger}, Maintainer: "owner",
		View: func(p domain.Principal, id int64) (bool, bool) {
			return id == 1 && (p.ID == "owner" || p.ID == "pauseOnly"), p.ID == "owner"
		},
		Devices: func(_ context.Context, id string) (protocol.Device, bool) {
			f.resolves.Add(1)
			d, ok := f.devices[id]
			return d, ok
		}}
	return f
}

func (f *continuityCase) sendContinuity(t *testing.T, actor string, q Request) (Receipt, error) {
	t.Helper()
	return exchange(t, f.server, f.person, registry(t, f.person, actor), f.api.Routes(), q)
}
func (f *continuityCase) apply(t *testing.T, q Request) store.ContinuityReply {
	t.Helper()
	r, e := f.sendContinuity(t, "owner", q)
	must(t, e)
	var out store.ContinuityReply
	must(t, decode(r.Data, &out))
	return out
}
func (f *continuityCase) denied(t *testing.T, actor string, q Request) {
	t.Helper()
	r, e := f.sendContinuity(t, actor, q)
	if !errors.Is(e, ErrDenied) || string(r.Data) != "null" {
		t.Fatalf("%s %s: %v %s %s", actor, q.Action, e, r.State, r.Data)
	}
}
func (f *continuityCase) db(t *testing.T) *sql.DB {
	t.Helper()
	db, e := sql.Open("sqlite", filepath.ToSlash(filepath.Join(f.loc.Dir, "engine.sqlite")))
	must(t, e)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestB15ContinuityLegal(t *testing.T) {
	f := continuitySetup(t)
	initial := f.apply(t, query("continuityState", 0, ContinuityStateArgs{Kind: "grace"}))
	if initial.Current.Seconds != 30 || initial.Current.Revision != 0 {
		t.Fatal(initial)
	}
	grace := f.apply(t, writeRequest("grace", "continuityGrace", 0, ContinuityGraceArgs{10}))
	if grace.Decision != "configured" || grace.Applied != 1 || grace.Current.Seconds != 10 {
		t.Fatal(grace)
	}
	for _, role := range []string{"router", "worker"} {
		out := f.apply(t, writeRequest("position-"+role, "continuityPosition", 0, ContinuityPositionArgs{role, "cloud"}))
		if out.Current.Revision != 1 || out.Current.Position != "cloud" {
			t.Fatal(out)
		}
	}
	global := f.apply(t, writeRequest("global", "continuityDays", 0, ContinuityDaysArgs{Days: 14}))
	if global.Current.EffectiveDays != 14 {
		t.Fatal(global)
	}
	project := f.apply(t, writeRequest("project", "continuityDays", 0, ContinuityDaysArgs{Project: "org/repo", Days: 7}))
	if project.Current.EffectiveDays != 7 || project.Applied <= global.Applied {
		t.Fatal(project)
	}
	removed := f.apply(t, writeRequest("remove", "continuityDays", project.Applied, ContinuityDaysArgs{Project: "org/repo"}))
	if removed.Current.Days != 0 || removed.Current.EffectiveDays != 14 {
		t.Fatal(removed)
	}
	defaultDays := f.apply(t, writeRequest("default", "continuityDays", global.Applied, ContinuityDaysArgs{}))
	if defaultDays.Current.EffectiveDays != 30 {
		t.Fatal(defaultDays)
	}
	db := f.db(t)
	_, e := db.Exec("UPDATE tickets SET epoch=1 WHERE id=1")
	must(t, e)
	f.denied(t, "owner", writeRequest("active-clear", "continuityClear", 1, ticketArgs{Ticket: 1}))
	_, e = db.Exec("UPDATE tickets SET phase='closed',epoch=epoch+1 WHERE id=1")
	must(t, e)
	var epoch int64
	must(t, db.QueryRow("SELECT epoch FROM tickets WHERE id=1").Scan(&epoch))
	clear := f.apply(t, writeRequest("clear", "continuityClear", epoch, ticketArgs{Ticket: 1}))
	if clear.Decision != "cleared" || clear.Applied != epoch {
		t.Fatal(clear)
	}
}

func TestB15ContinuityGraceOverflow(t *testing.T) {
	f := continuitySetup(t)
	f.denied(t, "owner", writeRequest("overflow", "continuityGrace", 0, ContinuityGraceArgs{9223372036}))
	current := f.apply(t, query("continuityState", 0, ContinuityStateArgs{Kind: "grace"}))
	if current.Current.Revision != 0 || current.Current.Seconds != 30 {
		t.Fatal(current)
	}
}

func TestB15ContinuityOldRequest(t *testing.T) {
	f := continuitySetup(t)
	old := writeRequest("old", "continuityDays", 0, ContinuityDaysArgs{Days: 7})
	one := f.apply(t, old)
	two := f.apply(t, writeRequest("later", "continuityDays", one.Applied, ContinuityDaysArgs{Days: 14}))
	for range 3 {
		out := f.apply(t, old)
		if out.Applied != one.Applied || out.Current != two.Current {
			t.Fatal("重复恢复旧设置", out)
		}
	}
	stale := f.apply(t, writeRequest("stale", "continuityDays", one.Applied, ContinuityDaysArgs{Days: 30}))
	if stale.Decision != "stale" || stale.Applied != 0 || stale.Current != two.Current {
		t.Fatal(stale)
	}
	conflict := old
	conflict.Args = writeRequest("", "", 0, ContinuityDaysArgs{Days: 30}).Args
	f.denied(t, "owner", conflict)
	before := f.api.Deployment.Ledger
	must(t, before.Close())
	s, e := store.Open(t.Context(), f.loc)
	must(t, e)
	f.admin.Ledger = s
	f.api.Deployment.Ledger = s
	out := f.apply(t, query("continuityReceipt", 0, Lookup{"old"}))
	if out.Applied != one.Applied || out.Current != two.Current {
		t.Fatal("重开丢失原决定", out)
	}
	f.denied(t, "owner", query("continuityState", one.Applied, ContinuityStateArgs{Kind: "days"}))
	db := f.db(t)
	var n int
	must(t, db.QueryRow("SELECT count(*) FROM evidence_retention WHERE scope='global'").Scan(&n))
	if n != 2 {
		t.Fatal(n)
	}
	_, e = db.Exec("UPDATE control_rules SET owner='new-owner' WHERE revision=(SELECT max(revision) FROM control_rules)")
	must(t, e)
	f.denied(t, "owner", old)
	f.denied(t, "owner", query("continuityReceipt", 0, Lookup{"old"}))
}

func TestB15ContinuityIdentityAndAudience(t *testing.T) {
	f := continuitySetup(t)
	requests := []Request{
		writeRequest("pair", "continuityPair", 0, Lookup{"pc"}), writeRequest("revoke", "continuityRevoke", 1, ContinuityDeviceArgs{"pc"}),
		writeRequest("position", "continuityPosition", 0, ContinuityPositionArgs{"worker", "cloud"}), writeRequest("grace", "continuityGrace", 0, ContinuityGraceArgs{10}),
		writeRequest("switch", "continuitySwitch", 1, ContinuitySwitchArgs{"worker:1", "pc"}), writeRequest("days", "continuityDays", 0, ContinuityDaysArgs{Days: 7}),
		writeRequest("clear", "continuityClear", 1, ticketArgs{Ticket: 1}), query("continuityState", 0, ContinuityStateArgs{Kind: "grace"}), query("continuityReceipt", 0, Lookup{"old"}),
	}
	for _, actor := range []string{"stranger", "pauseOnly"} {
		for _, q := range requests {
			f.denied(t, actor, q)
		}
	}
	device := domain.Principal{ID: "owner", Kind: domain.Bot, Verified: true}
	if _, e := NewBindings(map[Pin]domain.Principal{pin(f.person): device}); e == nil {
		t.Fatal("设备身份进入人工登记")
	}
	for _, q := range requests {
		if _, e := f.api.handle(t.Context(), Call{Request: q, actor: device}); !errors.Is(e, ErrDenied) {
			t.Fatal(q.Action, e)
		}
	}
	q := query("continuityStatus", 0, ticketArgs{Ticket: 1})
	r, e := f.sendContinuity(t, "pauseOnly", q)
	must(t, e)
	var limited store.ContinuityStatus
	must(t, decode(r.Data, &limited))
	if limited.Waiting != "details_restricted" || limited.Worker != "" || limited.Workspace != "" || limited.Latest != "" || limited.Router != "" || len(limited.Calls) != 0 || limited.WorkerKey.Ref != "" {
		t.Fatal(limited)
	}
	f.denied(t, "stranger", q)
	q.ID = "forged"
	f.denied(t, "owner", q)
	if f.resolves.Load() != 0 {
		t.Fatal("越权请求解析设备", f.resolves.Load())
	}
	db := f.db(t)
	var n int
	must(t, db.QueryRow("SELECT count(*) FROM continuity_requests").Scan(&n))
	if n != 0 {
		t.Fatal(n)
	}
}

func TestB15ContinuityPairAndRevoke(t *testing.T) {
	f := continuitySetup(t)
	d := protocol.Device{ID: "pc", CertRef: protocol.Digest([]byte("first")), TrustRev: 1, Roles: []string{"worker"}, Workspaces: []string{"ws"}}
	f.devices[d.ID] = d
	pair := writeRequest("pair", "continuityPair", 0, Lookup{d.ID})
	one := f.apply(t, pair)
	if one.Current.Revision != 1 || one.Current.Disabled {
		t.Fatal(one)
	}
	bind := func(cert string) (net.Conn, net.Conn) {
		a, b := net.Pipe()
		t.Cleanup(func() { a.Close(); b.Close() })
		must(t, f.api.Deployment.Ledger.BindDevice(t.Context(), a, cert, time.Now().Add(time.Hour)))
		must(t, b.SetReadDeadline(time.Now().Add(10*time.Second)))
		return a, b
	}
	control, controlPeer := bind(d.CertRef)
	body, bodyPeer := bind(d.CertRef)
	stop := writeRequest("revoke", "continuityRevoke", 1, ContinuityDeviceArgs{d.ID})
	revoked := f.apply(t, stop)
	if !revoked.Current.Disabled {
		t.Fatal(revoked)
	}
	for _, c := range []net.Conn{control, body} {
		if _, ok := f.api.Deployment.Ledger.BoundDevice(c); ok {
			t.Fatal("旧连接仍受信")
		}
	}
	for _, c := range []net.Conn{controlPeer, bodyPeer} {
		if n, e := c.Read(make([]byte, 1)); n != 0 || e == nil {
			t.Fatal("撤销未结束存量连接", n, e)
		}
	}
	d.TrustRev++
	d.CertRef = protocol.Digest([]byte("second"))
	f.devices[d.ID] = d
	two := f.apply(t, writeRequest("new-pair", "continuityPair", 1, Lookup{d.ID}))
	current, _ := bind(d.CertRef)
	f.api.Devices = nil
	for _, q := range []Request{pair, stop} {
		for range 3 {
			out := f.apply(t, q)
			if out.Applied != 1 || out.Current.Revision != two.Current.Revision || out.Current.Disabled || out.Current.Subject != d.ID {
				t.Fatal(out)
			}
			if _, ok := f.api.Deployment.Ledger.BoundDevice(current); !ok {
				t.Fatal("重复撤销了新连接")
			}
		}
	}
	if f.resolves.Load() != 2 {
		t.Fatal("重复解析了已完成配对", f.resolves.Load())
	}
	stale := f.apply(t, writeRequest("old-revoke", "continuityRevoke", 1, ContinuityDeviceArgs{d.ID}))
	if stale.Decision != "stale" || stale.Current.Revision != two.Current.Revision || stale.Current.Disabled {
		t.Fatal(stale)
	}
	// 旧修订有持久拒绝回执，当前连接仍有效。
}

func TestB15ContinuityConcurrentAndCollision(t *testing.T) {
	f := continuitySetup(t)
	q := writeRequest("same", "continuityGrace", 0, ContinuityGraceArgs{10})
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := f.sendContinuity(t, "owner", q); errs <- e }()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		must(t, e)
	}
	one := f.apply(t, q)
	if one.Applied != 1 {
		t.Fatal(one)
	}
	other := q
	other.Action = "continuityPosition"
	other.Args = writeRequest("", "", 0, ContinuityPositionArgs{"worker", "cloud"}).Args
	f.denied(t, "owner", other)
	db := f.db(t)
	var n int
	must(t, db.QueryRow("SELECT count(*) FROM continuity_requests").Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
	// 原工单控制先使用编号，管理设置不能再使用它。
	scheduler, e := engine.NewScheduler(f.api.Deployment.Ledger, 1)
	must(t, e)
	tickets := Tickets{Scheduler: scheduler, View: f.api.View}
	_, e = exchange(t, f.server, f.person, registry(t, f.person, "owner"), tickets.Routes(), writeRequest("ticket-id", "stop", 0, ticketArgs{Ticket: 1}))
	must(t, e)
	f.denied(t, "owner", writeRequest("ticket-id", "continuityGrace", 1, ContinuityGraceArgs{20}))
	_, e = exchange(t, f.server, f.person, registry(t, f.person, "owner"), tickets.Routes(), writeRequest("same", "stop", 0, ticketArgs{Ticket: 1}))
	if e == nil {
		t.Fatal("管理编号被工单请求重用")
	}
}

func TestB15ContinuityCLI(t *testing.T) {
	f := continuitySetup(t)
	for _, args := range []string{"continuity grace 10 --revision 0", "continuity state grace --revision 1", "continuity status 1"} {
		var buf bytes.Buffer
		calls := 0
		code := RunCTL(t.Context(), strings.Fields(args), &buf, func(_ context.Context, q Request) (Receipt, error) {
			calls++
			if !strings.Contains(buf.String(), q.ID) {
				t.Fatal("提交前未交付请求号")
			}
			return f.sendContinuity(t, "owner", q)
		})
		if code != 0 || calls != 1 {
			t.Fatal(args, code, calls, buf.String())
		}
	}
	for _, args := range []string{"continuity grace 01 --revision 1", "continuity grace -1 --revision 1", "continuity position worker local", "continuity switch worker:1 pc --revision 0", "continuity clear 1 --revision 0", "continuity pair pc --revision 0 --actor owner", "continuity status 01"} {
		var buf bytes.Buffer
		calls := 0
		code := RunCTL(t.Context(), strings.Fields(args), &buf, func(context.Context, Request) (Receipt, error) { calls++; return Receipt{}, nil })
		if code != 2 || calls != 0 || !strings.Contains(buf.String(), "未提交") {
			t.Fatal(args, code, calls, buf.String())
		}
	}
	var buf bytes.Buffer
	var saved Request
	calls := 0
	code := RunCTL(t.Context(), []string{"continuity", "days", "14", "--revision", "0"}, &buf, func(_ context.Context, q Request) (Receipt, error) {
		calls++
		saved = q
		_, e := f.sendContinuity(t, "owner", q)
		must(t, e)
		return Receipt{}, ErrUnknown
	})
	if code != 1 || calls != 1 || !strings.Contains(buf.String(), "结果未确认") {
		t.Fatal(code, calls, buf.String())
	}
	buf.Reset()
	code = RunCTL(t.Context(), []string{"continuity", "receipt", saved.ID}, &buf, func(_ context.Context, q Request) (Receipt, error) { return f.sendContinuity(t, "owner", q) })
	if code != 0 || !strings.Contains(buf.String(), "原请求已生效") {
		t.Fatal(code, buf.String())
	}
}
