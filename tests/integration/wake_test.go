package integration_test

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func linkPC(t *testing.T, s *store.Store) net.Conn {
	t.Helper()
	pc, other := net.Pipe()
	t.Cleanup(func() { pc.Close(); other.Close() })
	must(t, s.BindDevice(t.Context(), pc, protocol.Digest([]byte("pc")), time.Now().Add(time.Hour)))
	_, err := s.RegisterControl(t.Context(), pc, []byte(`{"v":1,"id":"reg","device_id":"pc","generation":0,"type":"register","body":{"trust_rev":1,"roles":["router","worker"],"workspace_refs":["local"],"slots":2}}`))
	must(t, err)
	return pc
}

func pairPC(t *testing.T, s *store.Store) {
	must(t, s.Pair(t.Context(), 0, protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest([]byte("pc")), Roles: []string{"router", "worker"}, Workspaces: []string{"local"}}))
}

func TestB11Wake(t *testing.T) {
	ctx := t.Context()
	loc, _, h, c := ghSetup(t)
	h.change(func() { h.fail = commentsPath + ":2" })
	if err := (engine.Deployment{}).Wake(ctx, c); err == nil {
		t.Fatal("missing fault")
	} else {
		if !strings.Contains(err.Error(), "补收缺口") {
			t.Errorf("没有标识补收缺口 %v", err)
		}
	}
	h.change(func() { h.fail = "" })
	for range 3 {
		must(t, (engine.Deployment{}).Wake(ctx, c))
	}
	count(t, inspect(t, loc), "triggers", 3)
}

func TestB11Presence(t *testing.T) {
	loc, s := setup(t)
	pairPC(t, s)
	pc := linkPC(t, s)
	db := inspect(t, loc)
	// 控制心跳已过期，仅正文路径可用。
	body, peer := net.Pipe()
	defer body.Close()
	defer peer.Close()
	must(t, s.BindDevice(t.Context(), body, protocol.Digest([]byte("pc")), time.Now().Add(time.Hour)))
	d := engine.Deployment{Ledger: s, Cloud: true}
	ctx := t.Context()
	check := func(gen int64, at time.Time, want string) {
		t.Helper()
		got, err := d.Presence(ctx, "pc", gen, at, time.Minute)
		if err != nil || got != want {
			t.Fatal(got, err)
		}
	}
	check(1, time.Now(), "online")
	check(1, time.Now().Add(2*time.Minute), "lost")
	count(t, db, "device_connections WHERE state='closed'", 1)
	s.CloseControl(pc)
	for i, reason := range []string{"lost", "sleep", "voluntary"} {
		pc = linkPC(t, s)
		gen := int64(i + 2)
		var p runner.Presence
		notice := reason
		if i == 0 {
			notice = "sleep"
		}
		err := p.Offline("pc", gen, "bye", notice, func(wire []byte) error {
			if p.Claim(func() error { return nil }) == nil {
				t.Fatal("离线仍领取")
			}
			if i == 0 {
				return io.EOF
			}
			_, err := s.RecordControl(ctx, pc, protocol.FromRunner, wire)
			return err
		})
		if i == 0 {
			if err != io.EOF {
				t.Fatal(err)
			}
			s.CloseControl(pc)
		} else {
			must(t, err)
		}
		check(gen, time.Now(), reason)
	}
	for _, err := range []error{protocol.ErrDenied, protocol.ErrEnvelope} {
		if _, ok := runner.ReconnectDelay(0, err); ok {
			t.Fatal(err)
		}
	}
	seen := map[time.Duration]bool{}
	for i := range 64 {
		delay, ok := runner.ReconnectDelay(uint(i), io.EOF)
		if !ok || delay <= 0 || delay > 30*time.Second {
			t.Fatal(delay)
		}
		if i > 5 {
			seen[delay] = true
		}
	}
	if len(seen) < 2 {
		t.Fatal("缺少抖动")
	}
}
