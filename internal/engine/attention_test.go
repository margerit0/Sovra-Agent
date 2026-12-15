package engine_test

import (
	"strings"
	"testing"
	"time"

	"sovra/internal/engine"
)

func TestAttentionRequestReplayed(t *testing.T) {
	d, c, initial := delivery(t, false)
	ctx := t.Context()
	if _, err := d.Deliver(ctx, initial[0].Key, now); err != nil {
		t.Fatal(err)
	}
	f := follow(t, d.Router.Ledger, 2)
	a := engine.Attention{Router: d.Router}
	var key string
	for range 3 {
		r, err := a.Receive(ctx, f.TriggerID, engine.WorkIntent{Action: "verify", Target: "login"})
		if err != nil {
			t.Fatal(err)
		}
		if r.Kind != "request_confirmation" || r.TriggerID != f.TriggerID || key != "" && key != r.Key {
			t.Fatalf("修改请求没有独立且唯一的确认：%+v", r)
		}
		key = r.Key
		if _, err = d.Deliver(ctx, key, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if c.count.Load() != 2 {
		t.Fatalf("接单与三投修改请求实际收件=%d，预期2", c.count.Load())
	}
	text, err := d.Router.Preview(ctx, key, destination)
	if err != nil || !strings.Contains(text, "login") || !strings.Contains(text, "尚待") || strings.Contains(text, "SECRET") {
		t.Fatal(text, err)
	}
}
