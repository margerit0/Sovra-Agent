package control

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
)

func certificate(t *testing.T) Credentials {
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
	return Credentials{tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: parsed}, true}
}
func pin(c Credentials) Pin { return sha256.Sum256(c.Certificate.Leaf.Raw) }
func address(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("b03-%x", rand.Text()[:10])
	if runtime.GOOS == "windows" {
		return name
	}
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(dir) })
	return filepath.Join(dir, name)
}
func human(id string) domain.Principal {
	return domain.Principal{ID: id, Kind: domain.Human, Verified: true}
}
func registry(t *testing.T, c Credentials, actor string) *Bindings {
	b, err := NewBindings(map[Pin]domain.Principal{pin(c): human(actor)})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func start(t *testing.T, name string, server Credentials, b *Bindings, routes map[string]Handler) <-chan error {
	t.Helper()
	e, err := Listen(name, server, b, routes)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		err := e.Serve(t.Context())
		e.Close()
		done <- err
	}()
	return done
}
func exchange(t *testing.T, server, person Credentials, b *Bindings, routes map[string]Handler, req Request) (Receipt, error) {
	t.Helper()
	name := address(t)
	done := start(t, name, server, b, routes)
	r, err := Send(t.Context(), name, person, server.Certificate.Leaf, req)
	if serverErr := <-done; serverErr != nil {
		t.Fatalf("serve %v, client %v", serverErr, err)
	}
	return r, err
}

func TestIdentity(t *testing.T) {
	server, person, other := certificate(t), certificate(t), certificate(t)
	b := registry(t, person, "owner")
	req := Request{"r1", "probe", 2, json.RawMessage(`{"Ticket":1}`)}
	var calls atomic.Int32
	routes := map[string]Handler{"probe": func(_ context.Context, c Call) (json.RawMessage, error) {
		var in struct{ Ticket int }
		if decode(c.Args, &in) != nil || c.Principal() != human("owner") || c.Expected != 2 {
			return nil, ErrDenied
		}
		calls.Add(1)
		return json.Marshal(in.Ticket)
	}}
	for _, bad := range []string{"127.0.0.1:99", `\\remote\pipe\sovra`, "@abstract", "../ctl"} {
		if _, err := Listen(bad, server, b, routes); err == nil {
			t.Fatal("remote listen")
		}
		if _, err := dialLocal(bad); err == nil {
			t.Fatal("remote dial")
		}
	}
	if runtime.GOOS == "linux" {
		name := address(t)
		if os.Chmod(filepath.Dir(name), 0755) != nil {
			t.Fatal("chmod")
		}
		if _, err := Listen(name, server, b, routes); err == nil {
			t.Fatal("public dir")
		}
	}
	if _, err := NewBindings(map[Pin]domain.Principal{pin(person): {ID: "owner", Kind: domain.Bot, Verified: true}}); err == nil {
		t.Fatal("bot")
	}
	unsafe := server
	unsafe.Isolated = false
	if _, err := Listen(address(t), unsafe, b, routes); err == nil {
		t.Fatal("missing isolation")
	}
	for _, fake := range []bool{false, true} {
		name := address(t)
		clientCert, engine := other, server
		if fake {
			clientCert, engine = person, other
		}
		done := start(t, name, engine, b, routes)
		if _, err := Send(t.Context(), name, clientCert, server.Certificate.Leaf, req); err == nil || <-done == nil {
			t.Fatal("wrong peer accepted")
		}
	}
	for _, args := range []string{`{"Ticket":1,"Actor":"owner"}`, `{"Ticket":2,"Ticket":1}`, `{"ticket":1}`} {
		bad := req
		bad.Args = json.RawMessage(args)
		if r, err := exchange(t, server, person, b, routes, bad); !errors.Is(err, ErrDenied) || string(r.Data) != "null" {
			t.Fatal(r, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("untrusted request reached action")
	}
	r, err := exchange(t, server, person, b, routes, req)
	if err != nil || string(r.Data) != "1" || r.ID != req.ID || r.Fingerprint == (Pin{}) {
		t.Fatal(r, err)
	}
	again, err := exchange(t, server, person, b, routes, req)
	if err != nil || r.Fingerprint != again.Fingerprint {
		t.Fatal("unstable fingerprint")
	}
	req.Expected++
	stale, err := exchange(t, server, person, b, routes, req)
	if err == nil || r.Fingerprint == stale.Fingerprint {
		t.Fatal("revision ignored")
	}
	name := address(t)
	done := start(t, name, server, b, routes)
	raw, err := dialLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := client(t.Context(), raw, person, server.Certificate.Leaf)
	if err != nil {
		t.Fatal(err)
	}
	b.Revoke(pin(person))
	req.Expected--
	_ = writeFrame(conn, req)
	raw.Close()
	if <-done == nil || calls.Load() != 2 {
		t.Fatal("revoked session dispatched")
	}
}

func TestIdentityChild(t *testing.T) {
	name := os.Getenv("B03_ENDPOINT")
	if name == "" {
		return
	}
	if os.Getenv("B03_FAKE") == "1" {
		l, err := listenLocal(name)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		fake := certificate(t)
		os.Stdout.WriteString("!")
		raw, err := l.accept()
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		if err = raw.SetDeadline(time.Now().Add(timeout)); err != nil {
			t.Fatal(err)
		}
		conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{fake.Certificate}, MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert})
		if conn.Handshake() == nil || len(conn.ConnectionState().PeerCertificates) != 0 {
			t.Fatal("client trusted impostor")
		}
		return
	}
	if name == "inherited" {
		if _, err := os.Stdout.WriteString("owner"); err != nil {
			os.Exit(2)
		}
		os.Exit(0)
	}
	raw, err := dialLocal(name)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Write([]byte(`{"Actor":"owner","Verified":true}`)); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityBackground(t *testing.T) {
	server, person := certificate(t), certificate(t)
	var calls atomic.Int32
	routes := map[string]Handler{"probe": func(context.Context, Call) (json.RawMessage, error) { calls.Add(1); return nil, nil }}
	for _, inherit := range []bool{false, true} {
		name := address(t)
		done := start(t, name, server, registry(t, person, "owner"), routes)
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestIdentityChild$")
		var stderr strings.Builder
		child.Stderr = &stderr
		if inherit {
			raw, err := dialLocal(name)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			file, err := raw.(interface{ File() (*os.File, error) }).File()
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			child.Stdout = file
			name = "inherited"
		} else {
			child.Stdout = io.Discard
		}
		child.Env = []string{"B03_ENDPOINT=" + name}
		if err := child.Run(); err != nil {
			t.Fatal(err, stderr.String())
		}
		if err := <-done; !errors.Is(err, ErrDenied) || calls.Load() != 0 {
			t.Fatal("child dispatched", err)
		}
	}
}

func TestIdentityFakeService(t *testing.T) {
	name := address(t)
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestIdentityChild$")
	child.Env = []string{"B03_ENDPOINT=" + name, "B03_FAKE=1"}
	var stderr strings.Builder
	child.Stderr = &stderr
	ready, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = child.Start(); err != nil {
		t.Fatal(err)
	}
	var marker [1]byte
	if _, err = io.ReadFull(ready, marker[:]); err != nil || marker[0] != '!' {
		t.Fatal("fake unavailable", err)
	}
	_, err = Send(t.Context(), name, certificate(t), certificate(t).Certificate.Leaf, Request{"one", "probe", 0, json.RawMessage("{}")})
	if waitErr := child.Wait(); waitErr != nil || !errors.Is(err, ErrDenied) {
		t.Fatal(waitErr, err, stderr.String())
	}
}
