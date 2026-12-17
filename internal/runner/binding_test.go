package runner_test

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func b12Connect(t *testing.T, s *store.Store, id, ws string, first bool) net.Conn {
	ctx := t.Context()
	pc, other := net.Pipe()
	t.Cleanup(func() { pc.Close(); other.Close() })
	cert := protocol.Digest([]byte(id))
	if first {
		if e := s.Pair(ctx, 0, protocol.Device{ID: id, CertRef: cert, Roles: []string{}, Workspaces: []string{ws}, TrustRev: 1}); e != nil {
			t.Fatal(e)
		}
	}
	if e := s.BindDevice(ctx, pc, cert, time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	_, e := s.RegisterControl(ctx, pc, []byte(fmt.Sprintf(`{"v":1,"id":"reg","device_id":"%s","generation":0,"type":"register","body":{"trust_rev":1,"roles":[],"workspace_refs":["%s"],"slots":0}}`, id, ws)))
	if e != nil {
		t.Fatal(e)
	}
	return pc
}

func TestB12WorkspaceGuards(t *testing.T) {
	for _, name := range []string{"moved", "same-name", "clean", "unknown", "old-writer", "late", "migration", "offline"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			dir := repo(t)
			file := filepath.Join(dir, "labels.json")
			manual := strings.Replace(initial, "original", "manual", 1)
			put(t, file, manual)
			w, b, s := workerStore(t, dir)
			pc := b12Connect(t, s, "pc", b.Ref().ID, true)
			expected := runner.Digest([]byte(manual))
			target, prior, e := b.BindWriter(ctx, s, w.Assignment(), "pc", 1, store.WorkspaceBinding{})
			if e != nil {
				t.Fatal(e)
			}
			switch name {
			case "moved":
				if e := os.Rename(dir, dir+"-moved"); e != nil {
					t.Fatal(e)
				}
				dir += "-moved"
				file = filepath.Join(dir, "labels.json")
				var e error
				target, e = runner.Bind(ctx, dir, "org/repo", "labels.json", goal)
				if e != nil {
					t.Fatal(e)
				}
				if _, _, e = target.BindWriter(ctx, s, w.Assignment(), "pc", 1, prior); !errors.Is(e, runner.ErrChanged) {
					t.Fatal(e)
				}
			case "same-name", "clean":
				if e := os.Rename(dir, dir+"-old"); e != nil {
					t.Fatal(e)
				}
				git(t, filepath.Dir(dir), "clone", "--no-local", "--template=", "-q", dir+"-old", dir)
				if name == "same-name" {
					put(t, file, manual)
				} else {
					manual = initial
					expected = runner.Digest([]byte(initial))
				}
				if _, _, e = b.BindWriter(ctx, s, w.Assignment(), "pc", 1, prior); e == nil {
					t.Fatal("副本取得写权")
				}
			case "unknown":
				s.UnbindDevice(pc)
			case "old-writer":
				b12Connect(t, s, "pc", b.Ref().ID, false)
			case "late":
				manual += " "
				put(t, file, manual)
			case "migration":
				b12Connect(t, s, "cloud", b.Ref().ID, true)
				if _, _, e = b.BindWriter(ctx, s, w.Assignment(), "cloud", 1, prior); !errors.Is(e, runner.ErrMigration) {
					t.Fatal(e)
				}
				if _, _, e = b.BindWriter(ctx, s, w.Assignment(), "cloud", 1, store.WorkspaceBinding{}); e == nil {
					t.Fatal("重新首绑迁移")
				}
				target = b
			case "offline":
				s.CloseControl(pc)
			}
			if _, e := w.Tool(ctx, target, "write", protocol.Edit, expected, goal.Want); e == nil {
				t.Error("无原设备当前写权仍可编辑")
			}
			if contents(t, file) != manual {
				t.Error("文件被覆盖")
			}
		})
	}
}
func TestB12WriterRace(t *testing.T) {
	ctx := t.Context()
	dir := repo(t)
	w, b, s := workerStore(t, dir)
	b12Connect(t, s, "pc", b.Ref().ID, true)
	old, prior, e := b.BindWriter(ctx, s, w.Assignment(), "pc", 1, store.WorkspaceBinding{})
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(dir, "labels.json")
	manual := strings.Replace(initial, "original", "independent", 1)
	put(t, file, manual)
	var wg sync.WaitGroup
	writers := make(chan *runner.Workspace, 3)
	for range 3 {
		wg.Go(func() {
			next, _, err := b.BindWriter(ctx, s, w.Assignment(), "pc", 1, prior)
			if err == nil {
				writers <- next
			} else if !errors.Is(err, protocol.ErrDenied) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(writers)
	if len(writers) != 1 {
		t.Fatalf("取得写权 %d", len(writers))
	}
	next := <-writers
	v := runner.Digest([]byte(manual))
	if _, e = w.Tool(ctx, old, "stale", protocol.Edit, v, goal.Want); e == nil {
		t.Fatal("旧写权")
	}
	if _, e = w.Tool(ctx, b, "unbound", protocol.Edit, v, goal.Want); e == nil {
		t.Fatal("绕过写权")
	}
	result, e := w.Tool(ctx, next, "write", protocol.Edit, v, goal.Want)
	if e != nil {
		t.Fatal(e)
	}
	actual, e := s.WorkspaceWriter(ctx, w.Assignment().TicketID)
	if e != nil || actual.WriterEpoch != 3 || actual.DeviceID != "pc" || !strings.HasSuffix(actual.ContentRef, result.Version) {
		t.Fatal(actual, e)
	}
	if contents(t, file) != strings.Replace(manual, "Sing in", "Sign in", 1) {
		t.Fatal("未保留人工修改")
	}
	if _, e = w.Tool(ctx, next, "replay", protocol.Edit, result.Version, "other"); e == nil {
		t.Fatal("写权复用")
	}
	renewed, _, e := b.BindWriter(ctx, s, w.Assignment(), "pc", 1, actual)
	if e != nil {
		t.Fatal(e)
	}
	if r, e := w.Tool(ctx, renewed, "verify", protocol.Verify, result.Version, ""); e != nil || r.Verdict != "passed" {
		t.Fatal(e, r)
	}
}

func TestB12WriterReview(t *testing.T) {
	ctx := t.Context()
	dir := repo(t)
	rule := filepath.Join(dir, "rules.json")
	file := filepath.Join(dir, "labels.json")
	put(t, rule, `{"login":"Sign in"}`)
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "state")}
	w, b, s := workerAt(t, dir, loc, "rules.json")
	b12Connect(t, s, "pc", b.Ref().ID, true)
	a := w.Assignment()
	v := runner.Digest([]byte(runner.Digest([]byte(initial)) + runner.Digest([]byte(contents(t, rule)))))
	if _, e := w.Tool(ctx, b, "raw", protocol.Edit, v, goal.Want); e == nil {
		t.Fatal("未固定设备即写入")
	}
	old, prior, e := b.BindWriter(ctx, s, a, "pc", 1, store.WorkspaceBinding{})
	if e != nil {
		t.Fatal(e)
	}
	for _, change := range []struct {
		file, body string
		want       error
	}{
		{file, strings.Replace(initial, "Sing in", "custom", 1), protocol.ErrConflict},
		{rule, `{"login":"disabled"}`, protocol.ErrConflict},
		{rule, "?", runner.ErrChanged},
	} {
		saved := contents(t, change.file)
		put(t, change.file, change.body)
		if _, _, e = b.BindWriter(ctx, s, a, "pc", 1, prior); !errors.Is(e, change.want) {
			t.Fatal(e)
		}
		if contents(t, change.file) != change.body {
			t.Fatal("争议改动被覆盖")
		}
		put(t, change.file, saved)
	}
	b12Connect(t, s, "pc", b.Ref().ID, false)
	next, current, e := b.BindWriter(ctx, s, a, "pc", 2, prior)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = w.Tool(ctx, old, "old", protocol.Edit, v, goal.Want); e == nil {
		t.Fatal("旧代次")
	}
	if _, _, e = b.BindWriter(ctx, s, a, "pc", 2, prior); e == nil {
		t.Fatal("迟到续权")
	}
	if e = s.RevokeDevice(ctx, "pc", 1); e != nil {
		t.Fatal(e)
	}
	if _, e = w.Tool(ctx, next, "revoked", protocol.Edit, v, goal.Want); e == nil {
		t.Fatal("设备已撤权")
	}
	if contents(t, file) != initial {
		t.Fatal("撤权仍写入")
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	reopened, e := store.Open(ctx, loc)
	if e != nil {
		t.Fatal(e)
	}
	defer reopened.Close()
	saved, e := reopened.WorkspaceWriter(ctx, a.TicketID)
	if e != nil || saved != current {
		t.Fatal(saved, e)
	}
	if _, _, e = b.BindWriter(ctx, reopened, a, "pc", 2, current); e == nil {
		t.Fatal("重开复活")
	}
}
