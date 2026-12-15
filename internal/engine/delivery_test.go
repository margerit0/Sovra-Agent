package engine_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 渠道替身既不去重，也不把空查询解释为未送达。
type channel struct {
	status              string
	denied, wrong, lose bool
	count               atomic.Int32
	queries             atomic.Int32
	during              func()
}

func (c *channel) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	c.queries.Add(1)
	if c.during != nil {
		c.during()
	}
	if c.wrong {
		a.Destination.Thread = "unrelated"
	}
	if c.status == "offline" {
		return engine.Observation{}, errors.New("offline")
	}
	obs := engine.Observation{Address: a, Status: c.status, Allowed: !c.denied}
	if c.status == "received" {
		obs.ReceiptID = "proof"
	}
	return obs, nil
}
func (c *channel) ReceiveInline(_ context.Context, m engine.Message) (engine.Observation, error) {
	c.count.Add(1)
	if c.lose {
		return engine.Observation{}, errors.New("lost")
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: "accepted"}, nil
}
func delivery(t *testing.T, withPatch bool) (engine.Delivery, *channel, []store.Reply) {
	t.Helper()
	_, s, o := accepted(t)
	ctx := t.Context()
	router := engine.Router{Ledger: s}
	if err := router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if withPatch {
		dir := t.TempDir()
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = dir
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "HOME=" + dir}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
		}
		git("init", "--template=", "-q")
		if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(`{"login":"Sing in"}`+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "labels.json")
		git("-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
		b, err := runner.Bind(ctx, dir, "org/repo", "labels.json", runner.Check{Key: "login", Want: "Sign in"})
		if err != nil {
			t.Fatal(err)
		}
		w, err := engine.Assign(ctx, s, o.TicketID, b.Ref())
		if err != nil {
			t.Fatal(err)
		}
		report, err := w.Repair(ctx, b, "Sign in")
		if err != nil {
			t.Fatal(err)
		}
		if err = router.Submit(ctx, b, report); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(list) == 0 || withPatch && len(list) != 2 {
		t.Fatal(list, err)
	}
	c := &channel{status: "absent"}
	return engine.Delivery{Router: router, Channel: c}, c, list
}

var now = time.Unix(1000, 0)

func TestDeliveryOnlyConfirmedAbsent(t *testing.T) {
	for _, tc := range []struct {
		status        string
		denied, wrong bool
		state         string
		sent          int32
	}{
		{"received", false, false, "sent", 0}, {"absent", false, false, "sent", 1}, {"unknown", false, false, "unknown", 0}, {"", false, false, "unknown", 0}, {"offline", false, false, "unknown", 0}, {"closed", false, false, "held", 0}, {"permanent", false, false, "permanent", 0}, {"unwatched", false, false, "permanent", 0}, {"absent", true, false, "held", 0}, {"absent", false, true, "unknown", 0},
	} {
		t.Run(tc.status, func(t *testing.T) {
			d, c, v := delivery(t, false)
			c.status = tc.status
			c.denied = tc.denied
			c.wrong = tc.wrong
			state, err := d.Deliver(t.Context(), v[0].Key, now)
			if err != nil || state.State != tc.state || c.count.Load() != tc.sent || state.Reason == "" {
				t.Fatal(state, err, c.count.Load())
			}
			if state.State == "sent" || state.State == "permanent" {
				c.status = "absent"
				if _, err = d.Deliver(t.Context(), v[0].Key, now.Add(time.Hour)); err != nil || c.count.Load() != tc.sent || c.queries.Load() != 1 {
					t.Fatal(err)
				}
			}
		})
	}
}
func TestDeliveryBackoffAndOrder(t *testing.T) {
	ctx := t.Context()
	d, c, v := delivery(t, true)
	c.status = "offline"
	at := now
	for i, wait := range []int{5, 10, 20, 40, 80, 160, 300, 300} {
		state, err := d.Deliver(ctx, v[0].Key, at)
		if err != nil || state.Failures != i+1 || !state.Next.Equal(at.Add(time.Duration(wait)*time.Second)) {
			t.Fatal(i, state, err)
		}
		n := c.queries.Load()
		if _, err = d.Deliver(ctx, v[0].Key, state.Next.Add(-time.Millisecond)); err != nil || n != c.queries.Load() {
			t.Fatal("提前重试", err)
		}
		if i <= 2 {
			c.status = "absent"
			if _, err = d.Deliver(ctx, v[1].Key, at); err != nil || i < 2 && c.count.Load() != 0 || i == 2 && c.count.Load() != 1 {
				t.Fatal("顺序", i, err, c.count.Load())
			}
			c.status = "offline"
		}
		at = state.Next
	}
}
func TestDeliveryRevokeDuringLookup(t *testing.T) {
	ctx := t.Context()
	d, c, v := delivery(t, false)
	s := d.Router.Ledger
	c.during = func() {
		if err := s.Revoke(ctx, v[0].TicketID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Deliver(ctx, v[0].Key, now); !errors.Is(err, protocol.ErrDenied) || c.count.Load() != 0 {
		t.Fatal(err)
	}
}
func TestDeliveryRaceAndLostReceipt(t *testing.T) {
	ctx := t.Context()
	d, c, v := delivery(t, false)
	c.lose = true
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := d.Deliver(ctx, v[0].Key, now); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if c.count.Load() != 1 {
		t.Fatal(c.count.Load())
	}
	c.status = "unknown"
	state, err := d.Deliver(ctx, v[0].Key, now.Add(time.Minute))
	if err != nil || state.State != "unknown" || c.count.Load() != 1 {
		t.Fatal(state, err)
	}
	c.status = "received"
	state, err = d.Deliver(ctx, v[0].Key, state.Next)
	if err != nil || state.State != "sent" || state.ReceiptID != "proof" || c.count.Load() != 1 {
		t.Fatal(state, err)
	}
}

func TestDeliverySourceDisabledBeforeSend(t *testing.T) {
	ctx := t.Context()
	d, c, v := delivery(t, false)
	s := d.Router.Ledger
	p := domain.Policy{RuleID: "rule", Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	c.during = func() {
		if _, err := s.SetPolicy(ctx, 1, p); err != nil {
			t.Fatal(err)
		}
	}
	state, err := d.Deliver(ctx, v[0].Key, now)
	if err != nil || state.State != "held" || c.count.Load() != 0 {
		t.Fatal(state, err)
	}
	c.during = nil
	if _, err = d.Deliver(ctx, v[0].Key, now); err != nil || c.queries.Load() != 1 {
		t.Fatal("停用仍访问渠道", err)
	}
	p.Enabled = true
	if _, err = s.SetPolicy(ctx, 2, p); err != nil {
		t.Fatal(err)
	}
	if state, err = d.Deliver(ctx, v[0].Key, now); err != nil || state.State != "sent" || c.count.Load() != 1 {
		t.Fatal(state, err)
	}
}
