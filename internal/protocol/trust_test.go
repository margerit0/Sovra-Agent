package protocol_test

import (
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
)

func TestB10Trust(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	a := testcert.New(t)
	service, first, second := a.Issue(t, "engine.test"), a.Issue(t, ""), a.Issue(t, "")
	db, err := store.Open(ctx, store.Location{Dir: filepath.Join(t.TempDir(), "ledger")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var received, redirected atomic.Int32
	var redirect atomic.Bool
	srv := protocol.DeviceServer(service, a.Roots, db, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		d, ok := protocol.Peer(r)
		if !ok || d.ID != "pc" {
			t.Error("wrong peer")
			return
		}
		if r.URL.Path == "/other" {
			redirected.Add(1)
			return
		}
		if redirect.Load() {
			http.Redirect(w, r, "/other", 307)
			return
		}
		w.Write([]byte("1"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	srv.ErrorLog = log.New(io.Discard, "", 0)
	go srv.ServeTLS(ln, "", "")
	defer srv.Close()
	endpoint := func(name string, cert, key tls.Certificate) *protocol.Endpoint {
		e, err := protocol.NewEndpoint(ln.Addr().String(), name, protocol.Digest(cert.Leaf.Raw), a.Roots, key)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	original := endpoint("engine.test", service, first)
	fresh := endpoint("engine.test", service, second)
	denied := func(e *protocol.Endpoint) {
		t.Helper()
		n := received.Load()
		for _, ctrl := range []bool{false, true} {
			if resp, err := e.Open(ctx, ctrl); err == nil {
				resp.Body.Close()
				t.Fatal("unexpected access")
			}
		}
		if received.Load() != n || ctx.Err() != nil {
			t.Fatal("unexpected receipt or timeout", received.Load(), ctx.Err())
		}
	}
	denied(original)
	d := protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(first.Leaf.Raw), Roles: []string{"worker"}, Workspaces: []string{"local"}}
	if err = db.Pair(ctx, 0, d); err != nil {
		t.Fatal(err)
	}
	denied(fresh)
	denied(endpoint("wrong.test", service, first))
	denied(endpoint("engine.test", a.Issue(t, "engine.test"), first))
	// 即便通过同一根验证，未登记的客户端也不能用转发头进入。
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: a.Roots, ServerName: "engine.test", Certificates: []tls.Certificate{second}}}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://"+ln.Addr().String()+"/control", nil)
	req.Header.Set("X-Device-ID", "pc")
	req.Header.Set("X-Forwarded-Client-Cert", d.CertRef)
	if resp, err := tr.RoundTrip(req); err == nil {
		resp.Body.Close()
		t.Fatal("forwarded identity")
	}
	if received.Load() != 0 {
		t.Fatal(received.Load())
	}
	redirect.Store(true)
	for _, ctrl := range []bool{false, true} {
		if resp, err := original.Open(ctx, ctrl); err == nil {
			resp.Body.Close()
			t.Fatal("redirect accepted")
		}
	}
	if received.Load() != 2 || redirected.Load() != 0 {
		t.Fatal(received.Load(), redirected.Load())
	}
	redirect.Store(false)
	openBoth := func(e *protocol.Endpoint) []*http.Response {
		var streams []*http.Response
		for _, ctrl := range []bool{true, false} {
			resp, err := e.Open(ctx, ctrl)
			if err != nil {
				t.Fatal(err)
			}
			if !ctrl && !resp.TLS.DidResume {
				t.Fatal("no actual TLS resumption")
			}
			if _, err = io.ReadFull(resp.Body, make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			streams = append(streams, resp)
		}
		return streams
	}
	stopped := func(streams []*http.Response) {
		for _, r := range streams {
			n, err := r.Body.Read(make([]byte, 1))
			r.Body.Close()
			if n != 0 || err == nil || ctx.Err() != nil {
				t.Fatal("stream not terminated", n, err, ctx.Err())
			}
		}
	}
	old := openBoth(original)
	d.TrustRev++
	d.CertRef = protocol.Digest(second.Leaf.Raw)
	if db.Pair(ctx, 0, d) == nil || db.RevokeDevice(ctx, "pc", 2) == nil {
		t.Fatal("stale revision accepted")
	}
	if err = db.Pair(ctx, 1, d); err != nil {
		t.Fatal(err)
	}
	stopped(old)
	denied(original)
	current := openBoth(fresh)
	if err = db.RevokeDevice(ctx, "pc", 2); err != nil {
		t.Fatal(err)
	}
	stopped(current)
	denied(fresh)
	d.TrustRev++
	if db.Pair(ctx, 2, d) == nil {
		t.Fatal("revoked key reused")
	}
}
