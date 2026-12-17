package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
	"sovra/internal/store/testschema"
)

func continuityRequest(t *testing.T, id, action string, rev int64, args any) control.Request {
	t.Helper()
	raw, e := json.Marshal(args)
	must(t, e)
	return control.Request{ID: id, Action: action, Expected: rev, Args: raw}
}
func continuityQuery(t *testing.T, action string, args any) control.Request {
	t.Helper()
	q, e := control.ProviderQuery(action, 0, args)
	must(t, e)
	return q
}
func continuityApply(t *testing.T, api control.ContinuityAdmin, q control.Request) store.ContinuityReply {
	t.Helper()
	r, e := ctlExchange(t, "owner", api.Routes(), q)
	must(t, e)
	var out store.ContinuityReply
	must(t, json.Unmarshal(r.Data, &out))
	return out
}

func TestB15ContinuitySwitchEntry(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			r := b14Work(t, client)
			in := b15Target(t, r)
			session := &b15Session{stale: true}
			trusted := false
			api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: r.x.s}, Maintainer: "owner",
				Clock: func() (time.Time, bool) { return time.Now(), trusted },
				Local: func(_ context.Context, key store.RoleKey, device string) (store.RoleSite, error) {
					if key != in.RoleKey || device != in.Local.Device {
						return store.RoleSite{}, control.ErrDenied
					}
					return in.Local, nil
				},
				Session: func(key store.RoleKey) engine.SwitchBackSession {
					if key != in.RoleKey {
						t.Fatal(key)
					}
					return session
				}}
			q := continuityRequest(t, "manual-entry", "continuitySwitch", in.Epoch, control.ContinuitySwitchArgs{Ref: in.Ref, Device: in.Local.Device})
			if _, e := ctlExchange(t, "guest", api.Routes(), q); !errors.Is(e, control.ErrDenied) {
				t.Fatal(e)
			}
			if _, e := ctlExchange(t, "owner", api.Routes(), q); !errors.Is(e, control.ErrDenied) {
				t.Fatal("未核实时钟仍切回", e)
			}
			if session.syncs.Load() != 0 {
				t.Fatal("被拒请求准备了会话")
			}
			trusted = true
			first, e := ctlExchange(t, "owner", api.Routes(), q)
			must(t, e)
			var out store.ContinuityReply
			must(t, json.Unmarshal(first.Data, &out))
			if out.Decision != "switched" || out.Applied <= in.Epoch || out.Current.Position != "runner" {
				t.Fatal(out)
			}
			for _, secret := range []string{"Context", "Assignment", "Latest", "合成请求"} {
				if bytes.Contains(first.Data, []byte(secret)) {
					t.Fatal("管理回执披露了会话或派发许可", string(first.Data))
				}
			}
			api.Local, api.Session, api.Clock = nil, nil, nil
			for range 3 {
				again := continuityApply(t, api, q)
				if again.Applied != out.Applied || again.Current != out.Current {
					t.Fatal(again)
				}
			}
			if session.syncs.Load() != 1 || session.rebuilds.Load() != 1 {
				t.Fatal(session.syncs.Load(), session.rebuilds.Load())
			}
			count(t, r.x.db(t), "session_switches", 1)
			count(t, r.x.db(t), "assignments WHERE state='active'", 1)
			count(t, r.x.db(t), "assignments WHERE state='active' AND runner_id='cloud'", 0)
			b14Untouched(t, r)
			must(t, r.x.s.Close())
			r.x.s = exitOpen(t, r.x.loc)
			api.Deployment.Ledger = r.x.s
			again := continuityApply(t, api, q)
			if again.Applied != out.Applied || again.Current.Position != "runner" {
				t.Fatal(again)
			}
			count(t, r.x.db(t), "assignments WHERE state='active'", 0)
		})
	}
}

func TestB15ContinuityDeploymentAfterSwitch(t *testing.T) {
	r := b14Work(t, "codex")
	in := b15Target(t, r)
	api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: r.x.s}, Maintainer: "owner",
		View:    func(p domain.Principal, id int64) (bool, bool) { return p.ID == "owner" && id == r.a.TicketID, true },
		Clock:   func() (time.Time, bool) { return time.Now(), true },
		Local:   func(context.Context, store.RoleKey, string) (store.RoleSite, error) { return in.Local, nil },
		Session: func(store.RoleKey) engine.SwitchBackSession { return new(b15Session) }}
	continuityApply(t, api, continuityRequest(t, "switch-mode", "continuitySwitch", in.Epoch, control.ContinuitySwitchArgs{Ref: in.Ref, Device: in.Local.Device}))
	response, e := ctlExchange(t, "owner", api.Routes(), continuityQuery(t, "continuityStatus", struct{ Ticket int64 }{r.a.TicketID}))
	must(t, e)
	var out store.ContinuityStatus
	must(t, json.Unmarshal(response.Data, &out))
	if out.Deployment != "cloud" || out.Worker != "runner" || out.WorkerState != "active" {
		t.Fatal("部署与会话位置混同", out)
	}
	count(t, r.x.db(t), "session_switches", 1)
}

func TestB15ContinuityLegacyReceipt(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(fmt.Sprint(collision), func(t *testing.T) {
			r := b14Work(t, "codex")
			in := b15Target(t, r)
			out, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).SwitchBack(exitManager(t), in, new(b15Session))
			must(t, e)
			db := r.x.db(t)
			must(t, r.x.s.Close())
			_, e = db.Exec(testschema.DropContinuity + "PRAGMA user_version=41;")
			must(t, e)
			if collision {
				_, e = db.Exec("INSERT INTO control_events VALUES('ctl',?,'owner',0,'policy','','',zeroblob(32),1,1,'configured','')", in.OperationID)
				must(t, e)
			}
			s, e := store.Open(t.Context(), r.x.loc)
			if collision {
				if s != nil {
					s.Close()
				}
				if e == nil {
					t.Fatal("旧同号异义在升级中被接受")
				}
				var version int
				must(t, db.QueryRow("PRAGMA user_version").Scan(&version))
				if version != 41 {
					t.Fatal("失败迁移没有回滚", version)
				}
				count(t, db, "session_switches", 1)
				return
			}
			must(t, e)
			t.Cleanup(func() { s.Close() })
			api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: s}, Maintainer: "owner"}
			receipt := continuityApply(t, api, continuityQuery(t, "continuityReceipt", control.Lookup{ID: in.OperationID}))
			if receipt.Decision != "switched" || receipt.Applied != out.Epoch || receipt.Current.Position != "runner" {
				t.Fatal(receipt)
			}
			count(t, db, "session_switches", 1)
			count(t, db, "continuity_requests", 1)
		})
	}
}

func TestB15ContinuityLocalHost(t *testing.T) {
	x := b09New(t, "codex", "claude", "")
	x.open(t)
	for _, args := range [][]string{{"continuity", "grace", "10", "--revision", "0"}, {"continuity", "state", "grace"}} {
		generation := x.app.ControlGeneration()
		var buf bytes.Buffer
		if code := control.RunCTL(t.Context(), args, &buf, x.client.Send); code != 0 {
			t.Fatal(code, buf.String())
		}
		limit := time.NewTimer(5 * time.Second)
		tick := time.NewTicker(5 * time.Millisecond)
		for x.app.ControlGeneration() <= generation {
			select {
			case <-limit.C:
				t.Fatal("下一管理接收窗口未建立")
			case <-tick.C:
			}
		}
		limit.Stop()
		tick.Stop()
	}
	value, e := x.app.Ledger().DisconnectGrace(t.Context())
	must(t, e)
	if value != 10 {
		t.Fatal(value)
	}
	x.actual(t, 0, 0, 0, 0)
}

func TestB15ContinuityLossOverflow(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	must(t, x.s.Pair(t.Context(), 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), TrustRev: 1, Roles: []string{"worker"}, Workspaces: []string{"ws"}}))
	pc := registeredRunner(t, x.s)
	d := engine.Deployment{Cloud: true, Ledger: x.s}
	placed, e := d.Place(t.Context(), x.in, b12Sites(x))
	must(t, e)
	x.s.CloseControl(pc)
	seconds := int64(2)
	future := time.Unix(0, (1<<63-1)-int64(time.Second))
	if out, e := d.Detect(t.Context(), "runner", 1, future, time.Second, &seconds, placed.Key); !errors.Is(e, protocol.ErrDenied) {
		t.Fatal("溢出的期限没有在领域入口拒绝", out, e)
	}
	count(t, x.db(t), "losses", 0)
}

func TestB15ContinuityPositionAndGrace(t *testing.T) {
	for _, role := range []string{"router", "worker"} {
		t.Run(role, func(t *testing.T) {
			x := exitWork(t, role, "subscription", domain.Patch, "codex")
			must(t, x.s.SetControls(t.Context(), domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, 0, nil))
			must(t, x.s.Pair(t.Context(), 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), TrustRev: 1, Roles: []string{"router", "worker"}, Workspaces: []string{"ws"}}))
			pc := registeredRunner(t, x.s)
			api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: x.s}, Maintainer: "owner"}
			set := continuityApply(t, api, continuityRequest(t, "position", "continuityPosition", 0, control.ContinuityPositionArgs{Role: role, Position: "cloud"}))
			placed, e := api.Deployment.Place(t.Context(), x.in, b12Sites(x))
			must(t, e)
			if placed.Device != "cloud" {
				t.Fatal("角色位置设置没有生效", placed)
			}
			if role == "worker" {
				x.in.Assignment = placed.Assignment
			}
			continuityApply(t, api, continuityRequest(t, "local", "continuityPosition", set.Applied, control.ContinuityPositionArgs{Role: role, Position: "local"}))
			again, e := api.Deployment.Place(t.Context(), x.in, b12Sites(x))
			must(t, e)
			if again.Device != "cloud" || again.Key != placed.Key || !again.Reused {
				t.Fatal("默认设置切换了有效会话", again)
			}
			other := "worker"
			if role == "worker" {
				other = "router"
			}
			position, e := x.s.RolePosition(t.Context(), other)
			must(t, e)
			if position != "local" {
				t.Fatal("改了另一角色", position)
			}
			continuityApply(t, api, continuityRequest(t, "grace", "continuityGrace", 0, control.ContinuityGraceArgs{Seconds: 10}))
			x.s.CloseControl(pc)
			now := time.Now()
			loss, e := api.Deployment.Detect(t.Context(), "runner", 1, now, time.Second, nil, placed.Key)
			must(t, e)
			if loss.GraceSeconds != 10 || loss.DueAt-loss.DetectedAt != int64(10*time.Second) {
				t.Fatal(loss)
			}
			continuityApply(t, api, continuityRequest(t, "grace-later", "continuityGrace", 1, control.ContinuityGraceArgs{Seconds: 30}))
			old, e := api.Deployment.Detect(t.Context(), "runner", 1, now.Add(time.Second), time.Second, nil, placed.Key)
			must(t, e)
			if old.DueAt != loss.DueAt || old.GraceSeconds != 10 {
				t.Fatal("重复请求延长原失联期限", old)
			}
		})
	}
}

func TestB15ContinuityStatus(t *testing.T) {
	r := b14Work(t, "codex")
	b14Route(t, r)
	api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: r.x.s}, Maintainer: "owner",
		View: func(p domain.Principal, id int64) (bool, bool) {
			return id == r.a.TicketID && (p.ID == "owner" || p.ID == "guest"), p.ID == "owner"
		}}
	q := continuityQuery(t, "continuityStatus", struct{ Ticket int64 }{r.a.TicketID})
	status := func(actor string) store.ContinuityStatus {
		t.Helper()
		response, e := ctlExchange(t, actor, api.Routes(), q)
		must(t, e)
		var out store.ContinuityStatus
		must(t, json.Unmarshal(response.Data, &out))
		return out
	}
	out := status("owner")
	if out.Deployment != "cloud" || out.Worker != "cloud" || out.WorkerState != "active" || out.WorkerKey.Ref != fmt.Sprint("worker:", r.a.TicketID) || out.WorkspaceDevice != "runner" {
		t.Fatal(out)
	}
	limited := status("guest")
	if limited.Waiting != "details_restricted" || limited.Worker != "" || limited.WorkspaceDevice != "" || limited.WorkerKey.Ref != "" || limited.Latest != "" {
		t.Fatal(limited)
	}
	r.x.s.CloseControl(r.connection)
	if out = status("owner"); out.Waiting != "waiting_device" {
		t.Fatal(out)
	}
	c := domain.Control{Source: "ctl", EventID: "pause-status", Ticket: r.a.TicketID, Action: "pause", Actor: domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, Direct: true, Visible: true, Explicit: true}
	must(t, r.x.s.SetControls(t.Context(), c.Actor, 0, nil))
	must(t, r.x.s.ControlVersions(t.Context(), &c))
	_, e := r.x.s.Pause(t.Context(), c, "baseline", nil)
	must(t, e)
	if out = status("owner"); out.Waiting != "paused" {
		t.Fatal(out)
	}
	must(t, r.x.s.Revoke(t.Context(), r.a.TicketID))
	if out = status("owner"); out.Waiting != "stopped" || out.WorkerState != "inactive" {
		t.Fatal(out)
	}
	_, e = r.x.db(t).Exec("DROP TABLE workspace_writers")
	must(t, e)
	if _, e = r.x.s.ContinuityStatus(t.Context(), c.Actor, api.View, r.a.TicketID); e == nil {
		t.Fatal("查询错误被伪装成缺少设备")
	}
}

func TestB15ContinuityClearRetry(t *testing.T) {
	x := cloudFixture(t)
	ctx := t.Context()
	must(t, x.save(t, x.r, []byte("synthetic"), true))
	other := otherCloud(t, x)
	must(t, x.s.SetControls(ctx, domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, 0, nil))
	api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: x.s}, Maintainer: "owner"}
	db := retentionDB(t, x)
	_, e := db.Exec("UPDATE tickets SET phase='closed',epoch=epoch+1 WHERE id=?", x.r.TicketID)
	must(t, e)
	var epoch int64
	must(t, db.QueryRow("SELECT epoch FROM tickets WHERE id=?", x.r.TicketID).Scan(&epoch))
	files, e := filepath.Glob(filepath.Join(x.loc.Dir, fmt.Sprint("cloud-", x.r.TicketID), "*.body"))
	must(t, e)
	if len(files) != 1 {
		t.Fatal(files)
	}
	must(t, os.Rename(files[0], files[0]+".hold"))
	must(t, os.Mkdir(files[0], 0700))
	q := continuityRequest(t, "clear", "continuityClear", epoch, struct{ Ticket int64 }{x.r.TicketID})
	if _, e = ctlExchange(t, "owner", api.Routes(), q); !errors.Is(e, control.ErrUnknown) {
		t.Fatal("删除失败被报告为完成", e)
	}
	count(t, db, "cloud_evidence WHERE ticket_id=1 AND state='inaccessible'", 1)
	if body, e := x.cloud.Read(ctx, x.r); body != nil || !errors.Is(e, store.ErrEvidencePurged) {
		t.Fatal("失败后仍可读", e)
	}
	receipt := continuityApply(t, api, continuityQuery(t, "continuityReceipt", control.Lookup{ID: q.ID}))
	if receipt.Decision != "clearing" {
		t.Fatal(receipt)
	}
	must(t, os.Remove(files[0]))
	must(t, os.Rename(files[0]+".hold", files[0]))
	must(t, x.s.Close())
	s, e := store.Open(ctx, x.loc)
	must(t, e)
	t.Cleanup(func() { s.Close() })
	api.Deployment.Ledger = s
	for range 3 {
		out := continuityApply(t, api, q)
		if out.Decision != "cleared" || out.Applied != epoch {
			t.Fatal(out)
		}
	}
	if _, e = os.Stat(files[0]); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("正文未删除", e)
	}
	if body, e := (store.CloudEvidence{Ledger: s, Filter: x.c}).Read(ctx, other); e != nil || string(body) != "independent" {
		t.Fatal("清理波及他单", e)
	}
	count(t, db, "tickets", 2)
	count(t, db, "continuity_requests", 1)
}

func TestB15ContinuityRevokeStreams(t *testing.T) {
	_, s := setup(t)
	id, _ := queued(t, s)
	must(t, s.SetControls(t.Context(), stopRequest(id).Actor, 0, nil))
	ca := testcert.New(t)
	service, first, second := ca.Issue(t, "engine.test"), ca.Issue(t, ""), ca.Issue(t, "")
	d := protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(first.Leaf.Raw), Roles: []string{"worker"}, Workspaces: []string{"ws"}}
	api := control.ContinuityAdmin{Deployment: engine.Deployment{Cloud: true, Ledger: s}, Maintainer: "owner", Devices: func(_ context.Context, id string) (protocol.Device, bool) { return d, id == d.ID }}
	pair := continuityRequest(t, "pair", "continuityPair", 0, control.Lookup{ID: d.ID})
	continuityApply(t, api, pair)
	probe := make(chan struct{})
	srv := protocol.DeviceServer(service, ca.Roots, s, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte{1})
		w.(http.Flusher).Flush()
		select {
		case <-probe:
			w.Write([]byte{2})
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
		<-r.Context().Done()
	}))
	ln, e := net.Listen("tcp", "127.0.0.1:0")
	must(t, e)
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close() })
	oldEndpoint, e := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, first)
	must(t, e)
	newEndpoint, e := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, second)
	must(t, e)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	open := func(ep *protocol.Endpoint) []*http.Response {
		t.Helper()
		var out []*http.Response
		for _, c := range []bool{true, false} {
			response, e := ep.Open(ctx, c)
			must(t, e)
			_, e = io.ReadFull(response.Body, make([]byte, 1))
			must(t, e)
			out = append(out, response)
		}
		return out
	}
	ended := func(streams []*http.Response) {
		t.Helper()
		for _, response := range streams {
			n, e := response.Body.Read(make([]byte, 1))
			response.Body.Close()
			if n != 0 || e == nil || ctx.Err() != nil {
				t.Fatal("撤销后存量流仍可用", n, e, ctx.Err())
			}
		}
	}
	old := open(oldEndpoint)
	revoke := continuityRequest(t, "revoke", "continuityRevoke", 1, control.ContinuityDeviceArgs{Device: d.ID})
	continuityApply(t, api, revoke)
	ended(old)
	if response, e := oldEndpoint.Open(ctx, true); e == nil {
		response.Body.Close()
		t.Fatal("旧钥仍可连接")
	}
	d.TrustRev = 2
	d.CertRef = protocol.Digest(second.Leaf.Raw)
	continuityApply(t, api, continuityRequest(t, "pair-new", "continuityPair", 1, control.Lookup{ID: d.ID}))
	current := open(newEndpoint)
	api.Devices = nil
	continuityApply(t, api, pair)
	continuityApply(t, api, revoke)
	close(probe)
	for _, response := range current {
		_, e := io.ReadFull(response.Body, make([]byte, 1))
		must(t, e)
	}
	continuityApply(t, api, continuityRequest(t, "revoke-new", "continuityRevoke", 2, control.ContinuityDeviceArgs{Device: d.ID}))
	ended(current)
}
