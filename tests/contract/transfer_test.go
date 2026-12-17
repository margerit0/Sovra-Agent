package contract_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
	"sync/atomic"
	"testing"
	"time"
)

func TestB13Transfer(t *testing.T) {
	f := newControlFixture(t)
	ctx, s := t.Context(), f.ledger
	a := testcert.New(t)
	service, key := a.Issue(t, "engine.test"), a.Issue(t, "")
	d := protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(key.Leaf.Raw), Roles: []string{"worker"}, Workspaces: []string{"local"}}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.Pair(ctx, 0, d))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(err)
	ep, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), a.Roots, key)
	check(err)
	mux := http.NewServeMux()
	ledger := observedLedger{s, make(chan net.Conn, 4)}
	mux.Handle("/control", protocol.ControlHandler(ledger))
	srv := protocol.DeviceServer(service, a.Roots, s, mux)
	go srv.ServeTLS(ln, "", "")
	defer srv.Close()
	reg := func() net.Conn {
		c, err := ep.DialControl(ctx)
		check(err)
		t.Cleanup(func() { c.Close() })
		check(c.Write([]byte(`{"v":1,"id":"reg","device_id":"pc","generation":0,"type":"register","body":{"trust_rev":1,"roles":["worker"],"workspace_refs":["local"],"slots":2}}`)))
		_, err = c.Receive()
		check(err)
		return <-ledger.registered
	}
	start := time.Now()
	control := reg()
	var hits atomic.Int32
	body := bytes.Repeat([]byte("d"), 32768)
	var revoked atomic.Bool
	gate := store.Transfers{Ledger: s, Allowed: func(x protocol.Transfer) bool { return !revoked.Load() && x.ScopeRef == "scope" },
		Load: func(_ context.Context, x protocol.Transfer) ([]byte, error) { return body, nil },
		Receive: func(x protocol.Transfer, b []byte) {
			if !bytes.Equal(b, body) {
				t.Error("wrong body")
			}
			hits.Add(1)
		}}
	paused, resume := make(chan struct{}), make(chan struct{})
	mux.Handle("/body", protocol.TransferHandler(interruptTransfer{gate, paused, resume}))
	x := protocol.Transfer{ID: "first", DeviceID: "pc", Generation: 1, TicketID: f.ticket, Direction: "upload", Purpose: "log", ContentRef: "result", VersionRef: "v1", Size: len(body), Digest: protocol.Digest(body), ScopeRef: "scope", ExpiresAt: time.Now().Add(time.Minute).UnixNano()}
	denied := func(y protocol.Transfer) {
		t.Helper()
		var b []byte
		if y.Direction == "upload" {
			b = body
		}
		if out, err := ep.TransferBody(ctx, y, b); err == nil || out != nil {
			t.Fatal("unexpected transfer", y.ID)
		}
	}
	check(gate.Issue(ctx, x))
	for _, key := range []string{"Generation", "TicketID", "DeviceID", "Direction", "Purpose", "VersionRef", "ContentRef", "ScopeRef", "ExpiresAt"} {
		t.Run(key, func(t *testing.T) {
			y := x
			field := reflect.ValueOf(&y).Elem().FieldByName(key)
			if field.Kind() == reflect.Int64 {
				field.SetInt(field.Int() + 1)
			} else if key == "Direction" {
				y.Direction = "download"
			} else {
				field.SetString("other")
			}
			denied(y)
		})
	}
	y := x
	y.ID = "expired"
	y.ExpiresAt = 1
	if gate.Issue(ctx, y) == nil {
		t.Fatal("expired")
	}
	denied(y)
	y = x
	y.ID = "short"
	check(gate.Issue(ctx, y))
	// 绕过发送方本地校验，只依赖服务端核对实际字节。
	raw := func(y protocol.Transfer, b []byte) {
		proof, _ := json.Marshal(y)
		tr := &http.Transport{TLSClientConfig: &tls.Config{ServerName: "engine.test", RootCAs: a.Roots, Certificates: []tls.Certificate{key}}, DisableKeepAlives: true}
		req, err := http.NewRequestWithContext(ctx, "PUT", "https://"+ln.Addr().String()+"/body", bytes.NewReader(b))
		check(err)
		req.Header.Set("Transfer-ID", y.ID)
		req.Header.Set("Transfer-Proof", protocol.Digest(proof))
		res, err := tr.RoundTrip(req)
		check(err)
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatal(res.StatusCode)
		}
	}
	raw(y, body[:10])
	raw(y, bytes.Repeat([]byte("e"), len(body)))
	if hits.Load() != 0 {
		t.Fatal("partial")
	}
	y = x
	y.ID = "revoked"
	check(gate.Issue(ctx, y))
	check(gate.Revoke(ctx, y.ID))
	denied(y)
	revoked.Store(true)
	denied(x)
	revoked.Store(false)
	results := make(chan error, 3)
	for range 3 {
		go func() { _, err := ep.TransferBody(ctx, x, body); results <- err }()
	}
	successes := 0
	for range 3 {
		if <-results == nil {
			successes++
		}
	}
	if hits.Load() != 1 || successes != 1 {
		t.Fatal(hits.Load(), successes)
	}
	for range 3 {
		check(ep.ConfirmTransfer(ctx, x))
	}
	if hits.Load() != 1 {
		t.Fatal(hits.Load())
	}
	y = x
	y.ID = "diff"
	y.Direction = "download"
	check(gate.Issue(ctx, y))
	out, err := ep.TransferBody(ctx, y, nil)
	check(err)
	if !bytes.Equal(out, body) {
		t.Fatal("download")
	}
	denied(y)
	probe, err := sql.Open("sqlite", filepath.Join(f.loc.Dir, "engine.sqlite"))
	check(err)
	defer probe.Close()
	var count int
	check(probe.QueryRow("SELECT count(*) FROM device_connections WHERE generation=1 AND state='online'").Scan(&count))
	if count != 1 {
		t.Fatal("body changed control")
	}
	y.ID = "interrupt"
	check(gate.Issue(ctx, y))
	go func() { _, err := ep.TransferBody(ctx, y, nil); results <- err }()
	select {
	case <-paused:
	case <-time.After(5 * time.Second):
		t.Fatal("no progress")
	}
	check(gate.Revoke(ctx, y.ID))
	close(resume)
	if <-results == nil {
		t.Fatal("revoked during transfer")
	}
	check(probe.QueryRow("SELECT transferred FROM transfers WHERE id='interrupt' AND state='revoked'").Scan(&count))
	if count != 16384 {
		t.Fatalf("中途撤销后已写入字节记录=%d", count)
	}
	y.ID = "timeout"
	// 许可用控制握手前的时间基线和已过时长。回拨后的墙钟不能重新授予一秒权限。
	now := time.Now()
	base := max(now.UnixNano(), start.Add(now.Sub(start)).UnixNano())
	var checked int64
	check(probe.QueryRow("SELECT max(checked_at) FROM transfers").Scan(&checked))
	t.Logf("wall=%d elapsed=%d baseline=%d checked=%d", now.UnixNano(), now.Sub(start), base, checked)
	y.ExpiresAt = max(checked, base) + int64(time.Second)
	check(gate.Issue(ctx, y))
	time.Sleep(time.Duration(y.ExpiresAt-base) + 20*time.Millisecond)
	denied(y)
	y.ExpiresAt = x.ExpiresAt
	y.ID = "old"
	check(gate.Issue(ctx, y))
	control2 := reg()
	s.CloseControl(control)
	denied(y)
	y.Generation = 2
	y.ID = "offline"
	check(gate.Issue(ctx, y))
	s.CloseControl(control2)
	denied(y)
	check(probe.QueryRow("SELECT count(*) FROM transfers WHERE state='published'").Scan(&count))
	if count != 2 {
		t.Fatal(count)
	}
}

type interruptTransfer struct {
	store.Transfers
	paused, resume chan struct{}
}

func (g interruptTransfer) Progress(ctx context.Context, d protocol.Device, x protocol.Transfer, n int) error {
	if x.ID == "interrupt" && n == 16384 {
		close(g.paused)
		select {
		case <-g.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.Transfers.Progress(ctx, d, x, n)
}
