package integration_test

import (
	"sovra/internal/domain"
	"sovra/internal/engine"
	"testing"
)

func TestPausePaidBarrier(t *testing.T) {
	x := exitWork(t, "worker", "metered", domain.Patch, "codex")
	ctx := t.Context()
	x.paid(t)
	d := x.run(t, "prepared", "")
	req := stopRequest(x.in.Ref.TicketID)
	must(t, x.s.SetControls(ctx, req.Actor, 0, nil))
	req.Action = "pause"
	out := x.exit(func() { _, err := engine.Pause(ctx, x.s, req, "base", nil); must(t, err) }, x.profile.Routes[0])
	r, err := engine.Send(ctx, x.s, d, out)
	must(t, err)
	if r.State != "not_sent" || out.Count() != 0 {
		t.Fatal(r, out.Count())
	}
}

func TestPauseIsolated(t *testing.T) {
	ctx := t.Context()
	_, s := setup(t)
	id, _ := queued(t, s)
	req := stopRequest(id)
	req.Action = "pause"
	must(t, s.SetControls(ctx, req.Actor, 0, nil))
	i := issue()
	i.Number++
	i.EventID = "other"
	b, e := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, i, 2).ID)
	must(t, e)
	_, e = engine.Pause(ctx, s, req, "", nil)
	must(t, e)
	if _, e = s.Assign(ctx, id, stopWorkspace("a")); e == nil {
		t.Fatal("暂停仍能首派")
	}
	_, e = s.Assign(ctx, b.TicketID, stopWorkspace("b"))
	must(t, e)
	if _, e = engine.Stop(ctx, s, stopRequest(id)); e == nil {
		t.Fatal("同号变更动作未隔离")
	}
	stop := stopRequest(id)
	stop.EventID = "withdraw"
	_, e = engine.Stop(ctx, s, stop)
	must(t, e)
	if _, e = s.CurrentPause(ctx, id); e == nil {
		t.Fatal("停止后仍有有效暂停")
	}
}
