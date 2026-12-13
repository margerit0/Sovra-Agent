package integration_test

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"sovra/internal/engine"
	"sovra/internal/runner"
	"sovra/internal/store"
)

const original = `{"login":"Sing in"}` + "\n"

func sampleGit(t *testing.T, dir string, args ...string) string {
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
func sampleRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sampleGit(t, dir, "init", "-q", "--template=")
	if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	sampleGit(t, dir, "add", "labels.json")
	sampleGit(t, dir, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	return dir
}
func repair(t *testing.T, s *store.Store, dir, value string) (*runner.Workspace, engine.Report) {
	t.Helper()
	ctx := t.Context()
	e := engine.Evaluator{Ledger: s, Router: allow}
	o, err := e.Eval(ctx, record(t, s, issue(), 1).ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runner.Bind(ctx, dir, issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := engine.Assign(ctx, s, o.TicketID, b.Ref())
	if err != nil {
		t.Fatal(err)
	}
	result, err := w.Repair(ctx, b, value)
	if err != nil {
		t.Fatal(err)
	}
	return b, result
}
func TestReportVerifiesActualCalls(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	dir := sampleRepo(t)
	b, r := repair(t, s, dir, "Sign in")
	router := engine.Router{Ledger: s}
	db := inspect(t, loc)
	for _, tc := range []struct {
		name   string
		change func(*engine.Report)
	}{
		{"等待夹带结论", func(r *engine.Report) { r.Status = "waiting"; r.Patch = runner.Result{} }},
		{"自由文本", func(r *engine.Report) { r.Status = "已完成" }},
		{"未测", func(r *engine.Report) { r.Verification = runner.Result{} }},
		{"伪造通过", func(r *engine.Report) {
			r.Verification = r.Before
			r.Verification.Verdict = "passed"
			r.Verification.Version = r.Edit.Version
			r.Verification.Call.Operation.Expected = r.Edit.Version
		}},
		{"旧尝试", func(r *engine.Report) { r.Assignment.AttemptID = "stale" }},
		{"指令", func(r *engine.Report) { r.Assignment.Instruction++ }},
		{"基准", func(r *engine.Report) { r.Patch.Call.Workspace.Base = "wrong" }},
		{"目标", func(r *engine.Report) { r.Verification.Call.Workspace.Target = "wrong" }},
		{"错版", func(r *engine.Report) { r.Verification.Version = r.Before.Version }},
		{"正文", func(r *engine.Report) { r.Patch.Data = []byte("internal log") }},
		{"无补丁", func(r *engine.Report) { r.Patch.Data = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := r
			tc.change(&bad)
			if err := router.Submit(ctx, b, bad); err == nil {
				t.Fatal("接受无效证据")
			}
			count(t, db, "outbox WHERE kind='delivery'", 0)
		})
	}
	if err := router.Submit(ctx, b, r); err != nil {
		t.Fatal(err)
	}
	if err := router.Submit(ctx, b, r); err == nil {
		t.Fatal("结单后仍接受报告")
	}
	count(t, db, "reports WHERE status='ready'", 1)
	count(t, db, "tickets WHERE phase='closed'", 1)
	m, err := s.Replies(ctx, r.Assignment.TicketID)
	if err != nil || len(m) != 2 || m[0].Kind != "confirmation" || m[1].Kind != "delivery" || m[1].Version != runner.Digest(r.Patch.Data) {
		t.Fatal(m, err)
	}
	text, err := router.Preview(ctx, m[1].Key, m[1].Destination)
	if err != nil || !strings.Contains(text, "通过") {
		t.Fatal(text, err)
	}
	body, err := s.Patch(ctx, m[1].Key, m[1].Destination)
	if err != nil || string(body) != string(r.Patch.Data) {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(loc.Dir, "evidence-*", "*.patch"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if err = os.WriteFile(files[0], []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Patch(ctx, m[1].Key, m[1].Destination); err == nil {
		t.Fatal("读取了损坏证据")
	}
	if err = os.Remove(files[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = router.Preview(ctx, m[1].Key, m[1].Destination); err == nil {
		t.Fatal("缺失证据仍报成功")
	}
}
func TestReportFailureIsNotDelivery(t *testing.T) {
	loc, s := setup(t)
	ctx := t.Context()
	b, r := repair(t, s, sampleRepo(t), "Still wrong")
	router := engine.Router{Ledger: s}
	db := inspect(t, loc)
	if r.Status != "retry" || r.Verification.Verdict != "failed" {
		t.Fatal(r.Status)
	}
	if err := router.Submit(ctx, b, r); err != nil {
		t.Fatal(err)
	}
	count(t, db, "outbox WHERE kind<>'confirmation'", 0)
	r.Status = "failed"
	if err := router.Submit(ctx, b, r); err != nil {
		t.Fatal(err)
	}
	count(t, db, "outbox WHERE kind='delivery'", 0)
	count(t, db, "outbox WHERE kind='failure'", 1)
}
func TestReportHeldOrStale(t *testing.T) {
	for _, point := range []string{"revoked", "changed", "waiting"} {
		t.Run(point, func(t *testing.T) {
			loc, s := setup(t)
			dir := sampleRepo(t)
			ctx := t.Context()
			b, r := repair(t, s, dir, "Sign in")
			router := engine.Router{Ledger: s}
			switch point {
			case "revoked":
				if err := s.Revoke(ctx, r.Assignment.TicketID); err != nil {
					t.Fatal(err)
				}
			case "changed":
				if err := os.WriteFile(filepath.Join(dir, "labels.json"), []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			case "waiting":
				r = engine.Report{Assignment: r.Assignment, Status: "waiting", QuestionRef: "question-1"}
			}
			err := router.Submit(ctx, b, r)
			if (err == nil) != (point == "waiting") {
				t.Fatal(err)
			}
			db := inspect(t, loc)
			count(t, db, "outbox WHERE kind<>'confirmation'", 0)
			if point == "waiting" {
				count(t, db, "main_turns WHERE question_ref='question-1'", 1)
			}
		})
	}
}
func TestReportAtomicAndOrphan(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	s.Close()
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`CREATE TRIGGER fail_delivery AFTER INSERT ON outbox WHEN NEW.kind='delivery' BEGIN SELECT RAISE(ABORT,'fail'); END`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	s = start(t, loc)
	b, r := repair(t, s, sampleRepo(t), "Sign in")
	router := engine.Router{Ledger: s}
	if err = router.Submit(ctx, b, r); err == nil {
		t.Fatal("未注入故障")
	}
	db = inspect(t, loc)
	count(t, db, "reports", 0)
	count(t, db, "outbox WHERE kind='delivery'", 0)
	count(t, db, "tickets WHERE phase='running'", 1)
	files, err := filepath.Glob(filepath.Join(loc.Dir, "evidence-*", "*.patch"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if _, err = s.Patch(ctx, runner.Digest(r.Patch.Data), store.Destination{}); err == nil {
		t.Fatal("孤立正文可读")
	}
}
