package integration_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"sovra/internal/protocol"
	"strings"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/store"
)

func ctlCert(t *testing.T) control.Credentials {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"sovra.local"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return control.Credentials{Certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, Isolated: true}
}

func ctlExchange(t *testing.T, actor string, routes map[string]control.Handler, req control.Request) (control.Receipt, error) {
	t.Helper()
	client, server := ctlCert(t), ctlCert(t)
	b, e := control.NewBindings(map[control.Pin]domain.Principal{sha256.Sum256(client.Certificate.Leaf.Raw): {ID: actor, Kind: domain.Human, Verified: true}})
	must(t, e)
	name := rand.Text()
	if runtime.GOOS != "windows" {
		dir, err := os.MkdirTemp("", "ctl")
		must(t, err)
		defer os.Remove(dir)
		name = filepath.Join(dir, name)
	}
	ep, e := control.Listen(name, server, b, routes)
	must(t, e)
	defer ep.Close()
	done := make(chan error, 1)
	go func() { done <- ep.Serve(t.Context()) }()
	reply, e := control.Send(t.Context(), name, client, server.Certificate.Leaf, req)
	must(t, <-done)
	return reply, e
}

func fullCtl(t *testing.T) (*store.Store, *engine.Scheduler, protocol.Assignment) {
	_, s := setup(t)
	id, _ := queued(t, s)
	must(t, s.SetControls(t.Context(), stopRequest(id).Actor, 0, nil))
	q, e := engine.NewScheduler(s, 1)
	must(t, e)
	must(t, q.Enqueue(id, stopWorkspace("test"), domain.Placement{RunnerID: "local", SessionRef: "synthetic"}))
	w, e := q.Next(t.Context())
	must(t, e)
	if w == nil || id != 1 {
		t.Fatal(id, w)
	}
	return s, q, w.Assignment()
}

func TestB08CtlFull(t *testing.T) {
	_, q, _ := fullCtl(t)
	routes := control.Tickets{Scheduler: q, View: func(domain.Principal, int64) (bool, bool) { return true, true }}.Routes()
	for _, action := range []string{"status", "pause", "stop"} {
		r, e := ctlExchange(t, "owner", routes, control.Request{ID: rand.Text(), Action: action, Args: json.RawMessage(`{"Ticket":1}`)})
		if e != nil {
			t.Errorf("full, no model, %s: %s %v", action, r.State, e)
		}
	}
}

func runTicket(t *testing.T, api control.Tickets, who, args string, ok bool, lose bool) (control.Request, store.TicketReply) {
	t.Helper()
	var buf bytes.Buffer
	var saved control.Request
	var result store.TicketReply
	calls := 0
	code := control.RunCTL(t.Context(), strings.Fields(args), &buf, func(_ context.Context, r control.Request) (control.Receipt, error) {
		calls++
		if calls != 1 || r.ID == "" || !strings.Contains(buf.String(), r.ID) {
			t.Fatal(calls, buf.String())
		}
		saved = r
		out, err := ctlExchange(t, who, api.Routes(), r)
		if lose {
			if err != nil {
				t.Fatal(err)
			}
			return control.Receipt{}, control.ErrUnknown
		}
		if err == nil {
			must(t, json.Unmarshal(out.Data, &result))
		}
		return out, err
	})
	if calls != 1 || (code == 0) != ok || lose && !strings.Contains(buf.String(), "结果未确认") {
		t.Fatalf("%s %d %s", args, code, buf.String())
	}
	return saved, result
}
func TestB08CtlLoss(t *testing.T) {
	s, q, a := fullCtl(t)
	ctx := t.Context()
	c, e := s.QueueCheck(ctx, a, protocol.Operation{ID: "full", Action: protocol.Verify, Expected: "base"}, "full")
	must(t, e)
	must(t, s.ClaimCheck(ctx, c, func(string) bool { return true }))
	visible, details := true, false
	signals := 0
	api := control.Tickets{Scheduler: q, View: func(domain.Principal, int64) (bool, bool) { return visible, details }, Signal: func(id string) bool { signals++; return id == c.CallID }}
	_, r := runTicket(t, api, "owner", "list", true, false)
	if len(r.Current) != 1 || r.Current[0].Latest != "" || r.Current[0].Workspace != "" {
		t.Fatal(r)
	}
	runTicket(t, api, "guest", "stop 1", false, false)
	cancel, _ := runTicket(t, api, "owner", "cancel 1 --call "+c.CallID, true, false)
	_, e = ctlExchange(t, "owner", api.Routes(), cancel)
	must(t, e)
	if signals != 1 {
		t.Fatal(signals)
	}
	stop, _ := runTicket(t, api, "owner", "stop 1", false, true)
	_, r = runTicket(t, api, "owner", "receipt "+stop.ID, true, false)
	if r.Decision != "stopped" || r.Current[0].Calls[0].Reason == "" || r.Current[0].Calls[0].State != "running" {
		t.Fatal(r)
	}
	must(t, s.FinishCheck(ctx, protocol.Fact{Call: c, Version: "base", Verdict: "terminated"}))
	details = true
	_, r = runTicket(t, api, "owner", "receipt "+cancel.ID, true, false)
	v := r.Current[0]
	if r.Decision != "cancel_requested" || v.Phase != "stopped" || v.Calls[0].Verdict != "terminated" || v.Calls[0].Reason != "" || v.Latest != issue().Body {
		t.Fatal(r)
	}
	runTicket(t, api, "guest", "receipt "+stop.ID, false, false)
	visible = false
	runTicket(t, api, "owner", "receipt "+stop.ID, false, false)
	runTicket(t, api, "owner", "status 1", false, false)
	_, r = runTicket(t, api, "owner", "list", true, false)
	if len(r.Current) != 0 {
		t.Fatal(r)
	}
}
func TestB08CtlHistory(t *testing.T) {
	loc, s := setup(t)
	id, _ := queued(t, s)
	must(t, s.SetControls(t.Context(), stopRequest(id).Actor, 0, nil))
	q, e := engine.NewScheduler(s, 1)
	must(t, e)
	api := control.Tickets{Scheduler: q, View: func(domain.Principal, int64) (bool, bool) { return true, false }}
	_, p := runTicket(t, api, "user:17", "pause 1", true, false)
	runTicket(t, api, "user:17", "resume 1 --pause old", false, false)
	r, _ := runTicket(t, api, "user:17", "resume 1 --pause "+p.Pause, true, false)
	_, p2 := runTicket(t, api, "owner", "pause 1", true, false)
	if p.Pause == "" || p.Pause == p2.Pause {
		t.Fatal(p, p2)
	}
	runTicket(t, api, "user:17", "resume 1 --pause "+p2.Pause, false, false)
	must(t, s.Close())
	s = start(t, loc)
	api.Scheduler, e = engine.NewScheduler(s, 1)
	must(t, e)
	_, now := runTicket(t, api, "user:17", "receipt "+r.ID, true, false)
	if now.Decision != "resumed" || now.Pause != p.Pause || now.Current[0].Pause != p2.Pause {
		t.Fatal(now)
	}
	r.Action = "stop"
	r.Args = json.RawMessage(`{"Ticket":1}`)
	got, e := ctlExchange(t, "user:17", api.Routes(), r)
	must(t, e)
	if !strings.Contains(string(got.Data), "conflict") {
		t.Fatal(string(got.Data))
	}
}
func TestB08CtlAdmin(t *testing.T) {
	s, q, _ := fullCtl(t)
	api := control.Tickets{Scheduler: q, Settings: func(action, id string) (store.Settings, bool) {
		return store.Settings{Policy: policy(), Grants: []domain.ControlGrant{{Actor: "guest", Ticket: 1, Action: "pause"}}, Limit: len(id)}, true
	}, View: func(domain.Principal, int64) (bool, bool) { return true, false }}
	runTicket(t, api, "guest", "limit ab --revision 0", false, false)
	r, _ := runTicket(t, api, "owner", "limit ab --revision 0", true, false)
	runTicket(t, api, "owner", "limit abc --revision 1", true, false)
	runTicket(t, api, "owner", "limit x --revision 1", false, false)
	_, e := ctlExchange(t, "owner", api.Routes(), r)
	must(t, e)
	n, e := s.ControlLimit(t.Context(), 1)
	must(t, e)
	if n != 3 {
		t.Fatal(n)
	}
	runTicket(t, api, "owner", "controls grant --revision 1", true, false)
	runTicket(t, api, "guest", "pause 1", true, false)
	runTicket(t, api, "guest", "policy rule --revision 1", false, false)
	runTicket(t, api, "owner", "policy rule --revision 1", true, false)
	runTicket(t, api, "owner", "policy rule --revision 1", false, false)
	_, now := runTicket(t, api, "owner", "receipt "+r.ID, true, false)
	if now.PolicyRevision != 2 || now.GrantRevision != 2 || now.Limit != 3 {
		t.Fatal(now)
	}
}
func TestB08CtlBeforeSend(t *testing.T) {
	for _, args := range []string{"stop", "stop *", "pause 01", "stop 1 --actor owner", "resume 1", "cancel 1", "stop 1"} {
		var buf bytes.Buffer
		calls := 0
		code := control.RunCTL(t.Context(), strings.Fields(args), &buf, func(context.Context, control.Request) (control.Receipt, error) {
			calls++
			return control.Receipt{}, control.ErrDenied
		})
		if code == 0 || !strings.Contains(buf.String(), "未提交") || calls > 0 && args != "stop 1" {
			t.Fatal(args, calls, buf.String())
		}
	}
}
