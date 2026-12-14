package engine_test

import (
	"fmt"
	"sync"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func ticket(t *testing.T, s *store.Store, n int) int64 {
	t.Helper()
	ctx := t.Context()
	id := fmt.Sprint("issue-", n)
	r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: id}, Thread: id, AuthorID: "requester", AuthorKind: domain.Human, Kind: domain.Request, Scope: "labels.json", Strength: domain.Patch, Body: "修复登录"}, int64(n))
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := s.BeginEval(ctx, r.ID)
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	o, err := s.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	if err != nil {
		t.Fatal(err)
	}
	return o.TicketID
}

func placement(id int64) (protocol.Workspace, domain.Placement) {
	return protocol.Workspace{ID: fmt.Sprint("w", id), Repository: "org/repo", Scope: "labels.json", Base: "base", Target: "login"}, domain.Placement{RunnerID: "local", SessionRef: fmt.Sprint("s", id)}
}

func TestSchedulerNoHumanFirstDispatch(t *testing.T) {
	for _, n := range []int{1, 2} {
		_, s, o := accepted(t)
		id := o.TicketID
		for j := 1; j <= n+2; j++ {
			if j > 1 {
				id = ticket(t, s, j)
			}
			b, p := placement(id)
			p.Slot = "ordinary"
			if j > n {
				p.Slot = "human"
			}
			_, err := s.AssignAt(t.Context(), id, b, p)
			if j <= n && err != nil {
				t.Fatal(err)
			}
			if j > n && err == nil {
				t.Errorf("N=%d 满载，新单 %d 抢到人工名额", n, id)
			}
		}
	}
}

func TestSchedulerCapacity(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx := t.Context()
			_, s, o := accepted(t)
			q, err := engine.NewScheduler(s, n)
			if err != nil {
				t.Fatal(err)
			}
			enqueue := func(id int64) {
				b, p := placement(id)
				if err := q.Enqueue(id, b, p); err != nil {
					t.Fatal(err)
				}
			}
			take := func(id int64, slot string) *engine.Worker {
				w, err := q.Next(ctx)
				if err != nil || w == nil || w.Assignment().TicketID != id || w.Assignment().Placement.Slot != slot {
					t.Fatal(id, w, err)
				}
				return w
			}
			release := func(w *engine.Worker, state engine.Activity) {
				if err := q.Activity(ctx, w, state); err != nil {
					t.Fatal(err)
				}
			}
			empty := func() {
				if w, err := q.Next(ctx); w != nil || err != nil {
					t.Fatal("越额", w, err)
				}
			}
			one, two, ci := o.TicketID, ticket(t, s, 2), ticket(t, s, 3)
			for i, id := range []int64{one, two, ci} {
				enqueue(id)
				w := take(id, "ordinary")
				release(w, []engine.Activity{engine.Idle, engine.Offline, engine.HandedOff}[i])
			}
			var active *engine.Worker
			for i := range n {
				id := ticket(t, s, i+4)
				enqueue(id)
				active = take(id, "ordinary")
			}
			newID := ticket(t, s, n+4)
			enqueue(newID)
			wake := func(id int64, r engine.WakeReason, direct bool) *engine.Worker {
				w, err := q.Wake(id, r, direct)
				if err != nil {
					t.Fatal(err)
				}
				return w
			}
			wake(ci, engine.Automatic, false)
			wake(two, engine.Status, true)
			for _, phase := range []engine.Activity{engine.Preparing, engine.Turn, engine.Background} {
				release(active, phase)
				empty()
				if wake(active.Assignment().TicketID, engine.FollowUp, false) != active {
					t.Fatal("未复用")
				}
			}
			wake(one, engine.FollowUp, false)
			wake(two, engine.Status, false)
			var wg sync.WaitGroup
			got := make(chan *engine.Worker, 12)
			for range 12 {
				wg.Go(func() {
					w, err := q.Next(ctx)
					if err != nil {
						t.Error(err)
					}
					if w != nil {
						got <- w
					}
				})
			}
			wg.Wait()
			if len(got) != 1 {
				t.Fatal(len(got))
			}
			human := <-got
			if human.Assignment().TicketID != one || human.Assignment().Placement.Slot != "human" {
				t.Fatal(human)
			}
			empty()
			release(active, engine.Idle)
			second := take(two, "ordinary")
			release(human, engine.HandedOff)
			empty()
			release(second, engine.Offline)
			release(take(newID, "ordinary"), engine.Idle)
			take(ci, "ordinary")
		})
	}
}
