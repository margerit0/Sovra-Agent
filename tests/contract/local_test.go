package contract_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func accepted(t *testing.T, strength domain.Strength) (*store.Store, store.Location, int64) {
	t.Helper()
	ctx := t.Context()
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}
	s, err := store.Open(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p := domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "user", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	if _, err = s.SetPolicy(ctx, 0, p); err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "1", AuthorID: p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: p.Scope, Strength: strength, Body: "修复登录"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.Evaluator{Ledger: s, Router: func(_ context.Context, a store.Assessment) (store.Proposal, error) {
		return store.Proposal{Ref: a.Ref, Action: store.Accept}, nil
	}}
	o, err := e.Eval(ctx, r.ID)
	if err != nil || o.TicketID == 0 {
		t.Fatal(o, err)
	}
	return s, loc, o.TicketID
}

var binding = protocol.Workspace{ID: "work-1", Repository: "org/repo", Scope: "labels.json", Base: "commit", Target: "login"}
var edit = protocol.Operation{ID: "edit-v1", Action: protocol.Edit, Expected: "initial", Parameter: "change"}

func assigned(t *testing.T) (*store.Store, store.Location, *engine.Worker, protocol.Call) {
	t.Helper()
	s, loc, id := accepted(t, domain.Patch)
	w, err := engine.Assign(t.Context(), s, id, binding)
	if err != nil {
		t.Fatal(err)
	}
	c, err := w.Plan(t.Context(), edit)
	if err != nil {
		t.Fatal(err)
	}
	return s, loc, w, c
}

func TestOriginalCall(t *testing.T) {
	ctx := t.Context()
	s, _, w, c := assigned(t)
	if c.CallID == "" || c.AttemptID == "" || c.Epoch != 1 || c.Instruction != 1 {
		t.Fatal(c)
	}
	if again, err := w.Plan(ctx, edit); err != nil || again != c {
		t.Fatal(again, err)
	}
	diff := edit
	diff.Parameter = "other"
	if _, err := w.Plan(ctx, diff); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
	forged := c
	forged.Operation = diff
	if _, err := w.Claim(ctx, "bad", forged); err == nil {
		t.Fatal("异文领取")
	}
	if err := w.Execute(ctx, protocol.Receipt{MessageID: "fake", Call: c}, func() (string, error) { t.Fatal("未登记也启动"); return "", nil }); err == nil {
		t.Fatal("未登记")
	}
	r, err := w.Claim(ctx, "one", c)
	if err != nil {
		t.Fatal(err)
	}
	other, err := w.Claim(ctx, "two", c)
	if err != nil || r.Call != other.Call || other.MessageID != "two" {
		t.Fatal(other, err)
	}
	if state, err := s.CallState(ctx, c.CallID); err != nil || state != "recorded" {
		t.Fatal(state, err)
	}
	var n atomic.Int32
	var wg sync.WaitGroup
	for _, ack := range []protocol.Receipt{r, other, r} {
		wg.Go(func() {
			err := w.Execute(ctx, ack, func() (string, error) { n.Add(1); return "result", nil })
			if err != nil && !errors.Is(err, protocol.ErrConsumed) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if state, err := s.CallState(ctx, c.CallID); err != nil || state != "completed" || n.Load() != 1 {
		t.Fatal(state, n.Load(), err)
	}
	third, err := w.Claim(ctx, "three", c)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Execute(ctx, third, func() (string, error) { t.Fatal("重投重做"); return "", nil }); !errors.Is(err, protocol.ErrConsumed) {
		t.Fatal(err)
	}
	diff.ID = "edit-v2"
	next, err := w.Plan(ctx, diff)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Claim(ctx, "one", next); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal(err)
	}
}

func TestAssignmentAndScope(t *testing.T) {
	ctx := t.Context()
	s, _, id := accepted(t, domain.Read)
	wrong := binding
	wrong.Repository = "other"
	if _, err := engine.Assign(ctx, s, id, wrong); err == nil {
		t.Fatal("跨仓库")
	}
	var n atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			w, err := engine.Assign(ctx, s, id, binding)
			if err == nil {
				n.Add(1)
				if _, err = w.Plan(ctx, edit); err == nil {
					t.Error("只读变写入")
				}
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatal(n.Load())
	}
	wrong = binding
	wrong.ID = "another"
	if _, err := engine.Assign(ctx, s, id, wrong); err == nil {
		t.Fatal("重复派工")
	}
}

func TestRevokeBeforeClaimOrEffect(t *testing.T) {
	for _, point := range []string{"claim", "effect"} {
		t.Run(point, func(t *testing.T) {
			ctx := t.Context()
			s, _, w, c := assigned(t)
			var ack protocol.Receipt
			var err error
			if point == "effect" {
				ack, err = w.Claim(ctx, "m", c)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err = s.Revoke(ctx, c.TicketID); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Claim(ctx, "again", c); !errors.Is(err, protocol.ErrDenied) {
				t.Fatal(err)
			}
			if point == "effect" {
				if err = w.Execute(ctx, ack, func() (string, error) { t.Fatal("撤权后交付"); return "", nil }); !errors.Is(err, protocol.ErrDenied) {
					t.Fatal(err)
				}
			}
			if _, err = engine.Assign(ctx, s, c.TicketID, binding); err == nil {
				t.Fatal("复活工单")
			}
		})
	}
}

func TestUnknownBlocksWorkspace(t *testing.T) {
	ctx := t.Context()
	s, loc, w, c := assigned(t)
	ack, err := w.Claim(ctx, "m", c)
	if err != nil {
		t.Fatal(err)
	}
	second := edit
	second.ID = "other"
	d, err := w.Plan(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	r, err := w.Claim(ctx, "n", d)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Execute(ctx, ack, func() (string, error) { return "", errors.New("lost") }); err == nil {
		t.Fatal("未知误报")
	}
	if err = w.Execute(ctx, r, func() (string, error) { t.Fatal("冲突写入"); return "", nil }); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	s.Close()
	again, err := store.Open(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if state, err := again.CallState(ctx, c.CallID); err != nil || state != "unknown" {
		t.Fatal(state, err)
	}
	if _, err := engine.Assign(ctx, again, c.TicketID, binding); err == nil {
		t.Fatal("重启清除冲突")
	}
}
