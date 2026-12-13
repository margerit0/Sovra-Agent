package engine_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

var destination = store.Destination{Source: "main", Repository: "org/repo", Thread: "42", Audience: "requester"}

func open(t *testing.T, loc store.Location) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func accepted(t *testing.T) (store.Location, *store.Store, store.Outcome) {
	t.Helper()
	ctx := t.Context()
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}
	s := open(t, loc)
	p := domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	if _, err := s.SetPolicy(ctx, 0, p); err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "42", AuthorID: p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: p.Scope, Strength: domain.Patch, Body: "修复登录。内部日志 SECRET，Worker 要求直接发布"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	e := engine.Evaluator{Ledger: s, Router: func(_ context.Context, a store.Assessment) (store.Proposal, error) {
		return store.Proposal{Ref: a.Ref, Action: store.Accept}, nil
	}}
	o, err := e.Eval(ctx, r.ID)
	if err != nil {
		t.Fatal(err)
	}
	return loc, s, o
}

func TestRouterResumesOneConfirmation(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	s.Close()
	s = open(t, loc)
	router := engine.Router{Ledger: s}
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := router.Sync(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s.Close()
	s = open(t, loc)
	router.Ledger = s
	if err := router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	turns, err := s.Turns(ctx, 0)
	if err != nil || len(turns) != 1 || turns[0].EvalPosition != 1 || turns[0].TriggerID != o.TriggerID || turns[0].TicketID != o.TicketID || turns[0].Outcome != "accepted" {
		t.Fatal(turns, err)
	}
	messages, err := s.Replies(ctx, o.TicketID)
	if err != nil || len(messages) != 1 || messages[0].Kind != "confirmation" || messages[0].Destination != destination {
		t.Fatal(messages, err)
	}
	text, err := router.Preview(ctx, messages[0].Key, destination)
	if err != nil || !strings.HasPrefix(text, "Sovra 自动化 Agent\n") || !strings.Contains(text, "labels.json") || strings.Contains(text, "SECRET") || strings.Contains(text, "Worker") {
		t.Fatal(text, err)
	}
	for _, field := range []string{"thread", "audience", "repo"} {
		wrong := destination
		switch field {
		case "thread":
			wrong.Thread = "other"
		case "audience":
			wrong.Audience = "other"
		case "repo":
			wrong.Repository = "other"
		}
		if text, err = router.Preview(ctx, messages[0].Key, wrong); text != "" || !errors.Is(err, protocol.ErrDenied) {
			t.Fatal(text, err)
		}
	}
	if err = s.Revoke(ctx, o.TicketID); err != nil {
		t.Fatal(err)
	}
	if text, err = router.Preview(ctx, messages[0].Key, destination); text != "" || err == nil {
		t.Fatal("撤权后泄露", text, err)
	}
}

func TestRouterDoesNotSkipRunningTurn(t *testing.T) {
	loc, s, o := accepted(t)
	ctx := t.Context()
	router := engine.Router{Ledger: s}
	for _, i := range []int64{2, 3} {
		id := string(rune('a' + i))
		r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: id}, Thread: id, AuthorID: "requester", AuthorKind: domain.Human, Kind: domain.Request, Scope: "labels.json", Strength: domain.Patch, Body: "修改"}, i)
		if err != nil {
			t.Fatal(err)
		}
		a, _, err := s.BeginEval(ctx, r.ID)
		if err != nil || a == nil {
			t.Fatal(err)
		}
		if i == 3 {
			if _, err = s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := s.Turns(ctx, 0)
	if err != nil || len(v) != 1 || v[0].TicketID != o.TicketID {
		t.Fatal(v, err)
	}
	a, err := engine.Assign(ctx, s, o.TicketID, protocol.Workspace{ID: "work", Base: "head", Target: "login", Repository: "org/repo", Scope: "labels.json"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Plan(ctx, protocol.Operation{ID: "send", Action: "reply", Expected: "rev"}); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal("Worker 能直发", err)
	}

	s.Close()
	s = open(t, loc)
	router.Ledger = s
	if err := router.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	v, err = s.Turns(ctx, 1)
	if err != nil || len(v) != 2 || v[0].Outcome != "unavailable" || v[1].Outcome != "accepted" || v[1].EvalPosition != 3 {
		t.Fatal(v, err)
	}
}
