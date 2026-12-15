package contract_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type controlEvent struct {
	ID, Kind, Actor string
	Target          json.RawMessage
	CallID          string `json:"call_id"`
	PauseID         string `json:"pause_id"`
	QuestionID      string `json:"question_id"`
}
type controlCase struct {
	ID     string
	Events []controlEvent
	Expect struct {
		State                                     string
		Pauses, Questions, Normal, Force, Resumes int
	}
}

func controlCases(t *testing.T) []controlCase {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "specs", "003-task-control-recovery", "contracts", "control-cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []controlCase
	if err = json.Unmarshal(b, &cases); err != nil || len(cases) != 17 {
		t.Fatal(len(cases), err)
	}
	return cases
}

type controlFixture struct {
	baseline                  string
	loc                       store.Location
	ledger                    *store.Store
	workspace                 *runner.Workspace
	scheduler                 *engine.Scheduler
	intent                    engine.Intent
	ticket, trigger, position int64
	assignment                protocol.Assignment
	call                      protocol.Call
	normal, force             int
	clock                     time.Time
}

func newControlFixture(t *testing.T) *controlFixture {
	ctx := t.Context()
	f := &controlFixture{loc: store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}, clock: time.Unix(1000, 0)}
	var err error
	f.ledger, err = store.Open(ctx, f.loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.ledger.Close() })
	p := domain.Policy{RuleID: "rule", Enabled: true, Source: "main", Requester: "requester", AgentID: "agent", Repository: "org/repo", Scope: "labels.json", MaxStrength: domain.Patch}
	if _, err = f.ledger.SetPolicy(ctx, 0, p); err != nil {
		t.Fatal(err)
	}
	rec, err := f.ledger.Record(ctx, domain.Event{Key: domain.EventKey{Source: p.Source, Repository: p.Repository, EventID: "issue"}, Thread: "42", AuthorID: p.Requester, AuthorKind: domain.Human, Kind: domain.Request, Scope: p.Scope, Strength: domain.Patch, Body: "修复登录"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	f.trigger = rec.ID
	f.position = 1
	a, _, err := f.ledger.BeginEval(ctx, rec.ID)
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	o, err := f.ledger.FinishEval(ctx, store.Proposal{Ref: a.Ref, Action: store.Accept})
	if err != nil {
		t.Fatal(err)
	}
	f.ticket = o.TicketID
	if err = (engine.Router{Ledger: f.ledger}).Sync(ctx); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "HOME=" + dir}
		b, e := cmd.CombinedOutput()
		if e != nil {
			t.Fatal(e, string(b))
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "--template=", "-q")
	if err = os.WriteFile(filepath.Join(dir, "labels.json"), []byte(`{"login":"Sing in"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "labels.json")
	git("-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "base")
	f.workspace, err = runner.Bind(ctx, dir, p.Repository, p.Scope, runner.Check{Key: "login", Want: "Sign in"})
	if err != nil {
		t.Fatal(err)
	}
	f.assignment, err = f.ledger.AssignAt(ctx, f.ticket, f.workspace.Ref(), domain.Placement{SessionRef: "original", RunnerID: "local", Slot: "ordinary"})
	if err != nil {
		t.Fatal(err)
	}
	base, err := f.workspace.Baseline(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.baseline = base
	f.call, err = f.ledger.QueueCheck(ctx, f.assignment, protocol.Operation{ID: "full-test", Action: protocol.Verify, Expected: strings.Split(base, ".")[2]}, "full")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.ledger.ClaimCheck(ctx, f.call, func(string) bool { return true }); err != nil {
		t.Fatal(err)
	}
	owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	if err = f.ledger.SetControls(ctx, owner, 0, []domain.ControlGrant{{Actor: "delegate", Ticket: f.ticket, Action: "pause"}}); err != nil {
		t.Fatal(err)
	}
	f.scheduler, err = engine.NewScheduler(f.ledger, 2)
	if err != nil {
		t.Fatal(err)
	}
	f.intent = engine.Intent{Ledger: f.ledger, Scheduler: f.scheduler, Signal: func(id string) bool {
		if id != f.call.CallID {
			t.Errorf("跨调用退出 %s", id)
		}
		f.normal++
		return true
	}}
	return f
}
func (f *controlFixture) request(t *testing.T, event controlEvent, body string) engine.Intervention {
	t.Helper()
	kind := domain.Human
	verified := true
	if event.Actor == "bot" {
		kind = domain.Bot
		verified = false
	}
	f.position++
	rec, err := f.ledger.Record(t.Context(), domain.Event{Key: domain.EventKey{Source: "main", Repository: "org/repo", EventID: event.ID}, Thread: "42", AuthorID: event.Actor, AuthorKind: kind, Kind: domain.Comment, Scope: "labels.json", Strength: domain.Patch, Body: body}, f.position)
	if err != nil {
		t.Fatal(err)
	}
	ticket := f.ticket
	if string(event.Target) == "null" {
		ticket = 0
	}
	c := domain.Control{Source: "main", EventID: event.ID, Actor: domain.Principal{ID: event.Actor, Kind: kind, Verified: verified}, Ticket: ticket, Repository: "org/repo", Thread: "42", Visible: true, Explicit: true, PolicyRev: 1, GrantRev: 1}
	return engine.Intervention{Control: c, TriggerID: rec.ID, Baseline: f.baseline, Plan: engine.ResumePlan{Workspace: f.workspace, Intent: f.workspace.Ref().Target}}
}

func TestControlContractAmbiguousAtomic(t *testing.T) {
	f := newControlFixture(t)
	first := controlCases(t)[0].Events[0]
	r, err := f.intent.Apply(t.Context(), f.request(t, first, "停一下"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.ledger.CurrentPause(t.Context(), f.ticket)
	if err != nil || p.ID == "" || f.normal != 1 {
		t.Fatal(p, err, f.normal)
	}
	questions, err := f.ledger.Questions(t.Context(), f.ticket)
	if err != nil || len(questions) != 1 || r.Question.ID == "" || r.Question.PauseID != p.ID {
		t.Fatalf("暂停后未同事务保存唯一问题：pause=%+v questions=%+v result=%+v error=%v", p, questions, r, err)
	}
}

// 全部 17 例走生产 Engine、Store、Router 和分级终止，逐事件核先后及独立接收数。
func TestControlContractReplay(t *testing.T) {
	for _, row := range controlCases(t) {
		t.Run(row.ID, func(t *testing.T) {
			r := newControlReplay(t)
			wasStopped := false
			lastPauses, lastQuestions := 0, 0
			for n, event := range row.Events {
				out := r.apply(t, event)
				state := r.state(t)
				if wasStopped && state != "stopped" {
					t.Fatal("已停止后恢复", event, state)
				}
				wasStopped = state == "stopped"
				pauses := r.scalar(t, "SELECT count(*) FROM pauses")
				questions := r.scalar(t, "SELECT count(*) FROM questions")
				if pauses-lastPauses > 1 || questions-lastQuestions > 1 {
					t.Fatal("同一输入重复生效", event, pauses, questions)
				}
				if event.Kind == "ambiguous_stop" && out.Decision.State == "paused" && questions > lastQuestions && state != "paused" {
					t.Fatal("先问后暂停", event)
				}
				if state != "active" {
					if _, err := r.ledger.PlanCall(t.Context(), r.assignment, protocol.Operation{ID: "old_after_control", Action: protocol.Read, Expected: "base"}); err == nil {
						t.Fatal("旧执行权仍可派工")
					}
				}
				r.deliver(t)
				if r.receiver.count("question") > questions {
					t.Fatal("重复提问", r.receiver.messages)
				}
				resumes := r.scalar(t, "SELECT count(*) FROM control_events WHERE decision='resumed'")
				t.Logf("step %d %s/%s: %s, pause=%d question=%d normal=%d force=%d resume=%d received=%d", n+1, event.ID, event.Kind, state, pauses, questions, r.normal, r.force, resumes, r.receiver.count("question"))
				lastPauses, lastQuestions = pauses, questions
			}
			want := row.Expect
			resumes := r.scalar(t, "SELECT count(*) FROM control_events WHERE decision='resumed'")
			if r.state(t) != want.State || lastPauses != want.Pauses || lastQuestions != want.Questions || r.normal != want.Normal || r.force != want.Force || resumes != want.Resumes {
				t.Fatalf("得到 %s/%d/%d/%d/%d/%d，预期 %+v", r.state(t), lastPauses, lastQuestions, r.normal, r.force, resumes, want)
			}
			if want.Questions > 0 && r.receiver.count("question") != want.Questions {
				t.Fatal("问题未实际收到", r.receiver.count("question"), want.Questions)
			}
		})
	}
}
