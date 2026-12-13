package store

import (
	"errors"
	"os"
	"os/exec"
	"sync"
	"testing"

	"sovra/internal/domain"
)

func event() domain.Event {
	return domain.Event{Key: domain.EventKey{Source: "github", Repository: "owner/demo", EventID: "issue:101:opened"},
		Thread: "42", Kind: domain.Request, AuthorID: "user:17", AuthorKind: domain.Human, Scope: "labels.json", Strength: domain.Patch, Body: "修正登录标签"}
}

func TestConcurrentRedelivery(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	e := event()
	var wg sync.WaitGroup
	receipts := make([]Receipt, 3)
	for i := range receipts {
		wg.Go(func() {
			r, err := s.Record(ctx, e, 1)
			if err != nil {
				t.Error(err)
			}
			receipts[i] = r
		})
	}
	wg.Wait()
	var first int
	for _, r := range receipts {
		if !r.Replay {
			first++
		}
		if r.ID != receipts[0].ID || r.State != "pending" || r.Key != e.Key {
			t.Fatal(r)
		}
	}
	if first != 1 {
		t.Fatal(first)
	}
	e.Thread = "43"
	e.Key.EventID = "issue:102:opened"
	second, err := s.Record(ctx, e, 2)
	if err != nil || second.ID == receipts[0].ID || second.Replay {
		t.Fatal(second, err)
	}
	page, err := s.History(ctx, 0, 1)
	if err != nil || len(page) != 1 || page[0].ID != receipts[0].ID {
		t.Fatal(page, err)
	}
	page, err = s.History(ctx, page[0].ID, 1)
	if err != nil || len(page) != 1 || page[0] != second.Entry {
		t.Fatal(page, err)
	}
	e.Key.Source = "other"
	if r, err := s.Record(ctx, e, 1); err != nil || r.Replay {
		t.Fatal(r, err)
	}
}

func TestConflictQuarantine(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	e := event()
	first, err := s.Record(ctx, e, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*domain.Event){func(x *domain.Event) { x.Body = "覆盖原文" }, func(x *domain.Event) { x.AuthorID = "other" }, func(x *domain.Event) { x.Scope = "other" }, func(x *domain.Event) { x.Thread = "77" }} {
		x := e
		change(&x)
		for range 2 {
			if r, err := s.Record(ctx, x, 1); !errors.Is(err, ErrConflict) || r.ID != 0 {
				t.Fatal(r, err)
			}
		}
	}
	var count int
	if err = s.reader.QueryRow("SELECT count(*) FROM trigger_conflicts WHERE trigger_id=? AND reason='payload_changed'", first.ID).Scan(&count); err != nil || count != 4 {
		t.Fatal(count, err)
	}
	original, err := loadEvent(ctx, s.reader, first.ID)
	if err != nil || original != e {
		t.Fatal("原事件已被覆盖", err)
	}
	if r, err := s.Record(ctx, e, 2); err != nil || !r.Replay || r.Entry != first.Entry {
		t.Fatal(r, err)
	}
}

func TestCursorRollback(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	e := event()
	if _, err := s.Record(ctx, e, 2); !errors.Is(err, ErrPosition) {
		t.Fatal(err)
	}
	_, err := s.writer.Exec(`CREATE TRIGGER interrupt BEFORE INSERT ON source_cursors BEGIN SELECT RAISE(ABORT,'cursor failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	if r, err := s.Record(ctx, e, 1); err == nil || r.ID != 0 {
		t.Fatal(r, err)
	}
	page, err := s.History(ctx, 0, 10)
	if err != nil || len(page) != 0 {
		t.Fatal(page, err)
	}
	if pos, err := s.Cursor(ctx, e.Key.Source, e.Key.Repository); err != nil || pos != 0 {
		t.Fatal(pos, err)
	}
	if _, err = s.writer.Exec("DROP TRIGGER interrupt"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Record(ctx, e, 1); err != nil {
		t.Fatal(err)
	}
	e.Key.EventID = "different"
	if _, err = s.Record(ctx, e, 1); !errors.Is(err, ErrPosition) {
		t.Fatal(err)
	}
}

func TestTriggerRestart(t *testing.T) {
	ctx := t.Context()
	e := event()
	if dir := os.Getenv("SOVRA_TEST_RECORD"); dir != "" {
		s := mustOpen(t, Location{Dir: dir})
		if _, err := s.Record(ctx, e, 1); err != nil {
			t.Fatal(err)
		}
		os.Exit(17)
	}
	l := location(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestTriggerRestart$")
	cmd.Env = append(os.Environ(), "SOVRA_TEST_RECORD="+l.Dir)
	if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState.ExitCode() != 17 {
		t.Fatalf("%v: %s", err, out)
	}
	for range 2 {
		s := mustOpen(t, l)
		if pos, err := s.Cursor(ctx, e.Key.Source, e.Key.Repository); err != nil || pos != 1 {
			t.Fatal(pos, err)
		}
		r, err := s.Record(ctx, e, 1)
		if err != nil || !r.Replay || r.State != "pending" {
			t.Fatal(r, err)
		}
		s.Close()
	}
}
