package runner_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

const initial = "{\n  \"login\": \"Sing in\",\n  \"other\": \"original\"\n}\n"

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "HOME=" + dir}
	b, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	return strings.TrimSpace(string(b))
}
func put(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0600); err != nil {
		t.Fatal(err)
	}
}
func contents(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
func repo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "配置 示例")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	git(t, dir, "init", "-q", "--template=")
	put(t, filepath.Join(dir, "labels.json"), initial)
	git(t, dir, "add", "labels.json")
	git(t, dir, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	return dir
}

var goal = runner.Check{Key: "login", Want: "Sign in"}

func worker(t *testing.T, dir string) (*engine.Worker, *runner.Workspace) {
	t.Helper()
	w, b, _ := workerStore(t, dir)
	return w, b
}
func workerStore(t *testing.T, dir string) (*engine.Worker, *runner.Workspace, *store.Store) {
	return workerAt(t, dir, store.Location{Dir: filepath.Join(t.TempDir(), "state")})
}
func workerAt(t *testing.T, dir string, loc store.Location, rules ...string) (*engine.Worker, *runner.Workspace, *store.Store) {
	ctx := t.Context()
	b, err := runner.Bind(ctx, dir, "org/repo", "labels.json", goal)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) > 0 {
		b, err = b.WithRule(rules[0])
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p := domain.Policy{RuleID: "one", Enabled: true, Source: "main", Requester: "user", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	if _, err = s.SetPolicy(ctx, 0, p); err != nil {
		t.Fatal(err)
	}
	r, err := s.Record(ctx, domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "1", AuthorID: p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: p.Scope, Strength: domain.Patch, Body: "修复登录"}, 1)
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
	w, err := engine.Assign(ctx, s, o.TicketID, b.Ref())
	if err != nil {
		t.Fatal(err)
	}
	return w, b, s
}
func TestWorkspacePatch(t *testing.T) {
	ctx := t.Context()
	dir := repo(t)
	file := filepath.Join(dir, "labels.json")
	user := strings.Replace(initial, "original", "manual", 1)
	put(t, file, user)
	put(t, filepath.Join(dir, "notes"), "private")
	w, b := worker(t, dir)
	run := func(id string, act protocol.Action, expected, value string) runner.Result {
		t.Helper()
		res, err := w.Tool(ctx, b, id, act, expected, value)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	start := run("read", protocol.Read, b.Ref().Base, "")
	if string(start.Data) != user {
		t.Fatal("未读取原工作区")
	}
	failed := run("before", protocol.Verify, start.Version, "")
	if failed.Verdict != "failed" {
		t.Fatal(failed)
	}
	edited := run("fix", protocol.Edit, start.Version, "Sign in")
	if edited.Version == start.Version {
		t.Fatal("没有改动")
	}
	passed := run("after", protocol.Verify, edited.Version, "")
	if passed.Verdict != "passed" {
		t.Fatal(passed)
	}
	patch := run("diff", protocol.Patch, edited.Version, "")
	if len(patch.Data) == 0 || strings.Contains(string(patch.Data), "manual") || strings.Contains(string(patch.Data), "private") {
		t.Fatal(string(patch.Data))
	}
	if contents(t, file) != strings.Replace(user, "Sing in", "Sign in", 1) || contents(t, filepath.Join(dir, "notes")) != "private" {
		t.Fatal("丢失人工内容")
	}
	copyDir := t.TempDir()
	git(t, copyDir, "clone", "--no-local", "--template=", "-q", dir, ".")
	put(t, filepath.Join(copyDir, "result.patch"), string(patch.Data))
	git(t, copyDir, "apply", "result.patch")
	if contents(t, filepath.Join(copyDir, "labels.json")) != strings.Replace(initial, "Sing in", "Sign in", 1) {
		t.Fatal("交付不匹配")
	}
}
func TestWorkspaceGuard(t *testing.T) {
	ctx := t.Context()
	dir := repo(t)
	for _, path := range []string{"../labels.json", ".git/config", `..\labels.json`, "/tmp/labels.json", "*.json", "-a.json"} {
		if _, err := runner.Bind(ctx, dir, "org/repo", path, goal); err == nil {
			t.Fatal(path)
		}
	}
	w, b := worker(t, dir)
	read, err := w.Tool(ctx, b, "read", protocol.Read, b.Ref().Base, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Tool(ctx, b, "shell", "git push", read.Version, ""); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	put(t, filepath.Join(dir, "labels.json"), initial+" ")
	if _, err = w.Tool(ctx, b, "edit", protocol.Edit, read.Version, "Sign in"); err == nil || contents(t, filepath.Join(dir, "labels.json")) != initial+" " {
		t.Fatal("覆盖了写前变更", err)
	}
}
func TestWorkspaceReplacement(t *testing.T) {
	ctx := t.Context()
	dir := repo(t)
	w, b := worker(t, dir)
	read, err := w.Tool(ctx, b, "read", protocol.Read, b.Ref().Base, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(dir, dir+"-old"); err != nil {
		t.Fatal(err)
	}
	git(t, filepath.Dir(dir), "clone", "--no-local", "--template=", "-q", dir+"-old", dir)
	if _, err = w.Tool(ctx, b, "edit", protocol.Edit, read.Version, "Sign in"); err == nil {
		t.Fatal("同一基准的替换目录被接受")
	}
	if contents(t, filepath.Join(dir, "labels.json")) != initial || contents(t, filepath.Join(dir+"-old", "labels.json")) != initial {
		t.Fatal("误写")
	}
}

func TestWorkspaceRejectsAliasAndAmbiguousJSON(t *testing.T) {
	for _, kind := range []string{"hardlink", "duplicate"} {
		t.Run(kind, func(t *testing.T) {
			dir := repo(t)
			w, b := worker(t, dir)
			file := filepath.Join(dir, "labels.json")
			if kind == "hardlink" {
				if err := os.Link(file, filepath.Join(dir, "alias")); err != nil {
					t.Fatal(err)
				}
			} else {
				put(t, file, `{"login":"Sing in","login":"Sign in"}`)
			}
			if _, err := w.Tool(t.Context(), b, "read", protocol.Read, b.Ref().Base, ""); err == nil {
				t.Fatal("接受了不明确的输入")
			}
		})
	}
}
