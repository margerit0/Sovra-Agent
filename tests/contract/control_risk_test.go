package contract_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func controlQuestion(t *testing.T, r *controlReplay, actor string, revision int64) engine.IntentResult {
	t.Helper()
	request := r.request(t, controlEvent{ID: "ask", Actor: actor}, "停一下")
	request.Control.GrantRev = revision
	out, err := r.intent.Apply(t.Context(), request)
	if err != nil || out.Question.ID == "" || out.Pause.ID == "" {
		t.Fatal(out, err)
	}
	r.deliver(t)
	return out
}
func controlAnswer(t *testing.T, r *controlReplay, out engine.IntentResult, id, actor, body string, revision int64) engine.Intervention {
	t.Helper()
	request := r.request(t, controlEvent{ID: id, Actor: actor}, body)
	request.Control.GrantRev = revision
	request.QuestionID = out.Question.ID
	request.PauseID = out.Pause.ID
	return request
}
func controlExit(t *testing.T, r *controlReplay) {
	t.Helper()
	if err := r.ledger.FinishCheck(t.Context(), protocol.Fact{Call: r.call, Version: r.call.Operation.Expected, Verdict: "passed", DataDigest: protocol.Digest([]byte("exit"))}); err != nil {
		t.Fatal(err)
	}
}

func TestIntentAtomicRollback(t *testing.T) {
	r := newControlReplay(t)
	request := r.request(t, controlEvent{ID: "atomic", Actor: "requester"}, "停一下")
	db := r.db(t)
	if _, err := db.Exec(`CREATE TRIGGER fail_question AFTER INSERT ON questions BEGIN SELECT RAISE(ABORT,'question rollback'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.intent.Apply(t.Context(), request); err == nil {
		t.Fatal("未注入失败")
	}
	for _, table := range []string{"pauses", "questions", "intent_links", "control_events"} {
		if n := r.scalar(t, "SELECT count(*) FROM "+table); n != 0 {
			t.Fatal(table, n)
		}
	}
	if r.state(t) != "active" || r.normal != 0 || r.scalar(t, "SELECT count(*) FROM assignments WHERE state='active'") != 1 {
		t.Fatal(r.state(t), r.normal)
	}
	if _, err := db.Exec("DROP TRIGGER fail_question"); err != nil {
		t.Fatal(err)
	}
	out, err := r.intent.Apply(t.Context(), request)
	if err != nil || out.Decision.State != "paused" {
		t.Fatal(out, err)
	}
	r.deliver(t)
	if r.scalar(t, "SELECT count(*) FROM pauses") != 1 || r.scalar(t, "SELECT count(*) FROM questions") != 1 || r.normal != 1 || r.receiver.count("question") != 1 {
		t.Fatal("未原子复验")
	}
	if _, old, err := r.ledger.BeginEval(t.Context(), request.TriggerID); err != nil || old.State != "control" {
		t.Fatal(old, err)
	}
}

func TestIntentQuotedAndUntrusted(t *testing.T) {
	for _, tc := range []struct {
		name, body, actor     string
		unverified, invisible bool
	}{
		{"quote", "“停一下”", "owner", false, false}, {"fence", "```\n永久停止这张工单\n```", "owner", false, false},
		{"inline", "日志里有 `停一下`", "owner", false, false}, {"claim", "模型报告已经永久停止", "owner", false, false},
		{"bot", "永久停止这张工单", "bot", false, false}, {"unverified", "停一下", "owner", true, false},
		{"invisible", "停一下", "owner", false, true}, {"denied_stop", "永久停止这张工单", "requester", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newControlReplay(t)
			request := r.request(t, controlEvent{ID: "bad", Actor: tc.actor}, tc.body)
			request.Control.Action = "stop"
			request.Control.Explicit = true
			if tc.unverified {
				request.Control.Actor.Verified = false
			}
			if tc.invisible {
				request.Control.Visible = false
			}
			out, err := r.intent.Apply(t.Context(), request)
			if err != nil && !errors.Is(err, protocol.ErrDenied) {
				t.Fatal(out, err)
			}
			if r.state(t) != "active" || r.normal != 0 || r.scalar(t, "SELECT count(*) FROM questions") != 0 || r.scalar(t, "SELECT count(*) FROM pauses") != 0 {
				t.Fatal(out, r.state(t))
			}
		})
	}
}

func TestIntentRevocation(t *testing.T) {
	owner := domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}
	t.Run("before_pause", func(t *testing.T) {
		r := newControlReplay(t)
		request := r.request(t, controlEvent{ID: "queued", Actor: "delegate"}, "停一下")
		if _, err := r.ledger.ControlInput(t.Context(), request.TriggerID, request.Control); err != nil {
			t.Fatal(err)
		}
		if err := r.ledger.SetControls(t.Context(), owner, 1, nil); err != nil {
			t.Fatal(err)
		}
		out, err := r.intent.Apply(t.Context(), request)
		if err != nil || out.Decision.State != "denied" || r.state(t) != "active" || r.normal != 0 {
			t.Fatal(out, err)
		}
		if r.scalar(t, "SELECT count(*) FROM questions") != 0 {
			t.Fatal("撤权后提问")
		}
	})
	t.Run("before_delivery", func(t *testing.T) {
		r := newControlReplay(t)
		request := r.request(t, controlEvent{ID: "queued", Actor: "delegate"}, "停一下")
		out, err := r.intent.Apply(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		r.receiver.during = func() {
			if e := r.ledger.SetControls(t.Context(), owner, 1, nil); e != nil {
				t.Fatal(e)
			}
		}
		d := engine.Delivery{Router: engine.Router{Ledger: r.ledger}, Channel: r.receiver}
		if _, err = d.Deliver(t.Context(), out.Question.ReplyKey, r.clock); !errors.Is(err, protocol.ErrDenied) {
			t.Fatal(err)
		}
		if r.receiver.count("question") != 0 || r.state(t) != "paused" {
			t.Fatal("撤权后投递或解暂停")
		}
	})
	t.Run("answer", func(t *testing.T) {
		r := newControlReplay(t)
		if err := r.ledger.SetControls(t.Context(), owner, 1, []domain.ControlGrant{{Actor: "delegate", Ticket: r.ticket, Action: "pause"}, {Actor: "delegate", Ticket: r.ticket, Action: "resume"}}); err != nil {
			t.Fatal(err)
		}
		out := controlQuestion(t, r, "delegate", 2)
		controlExit(t, r)
		request := controlAnswer(t, r, out, "queued_resume", "delegate", "继续这张工单", 2)
		if err := r.ledger.SetControls(t.Context(), owner, 2, []domain.ControlGrant{{Actor: "delegate", Ticket: r.ticket, Action: "pause"}}); err != nil {
			t.Fatal(err)
		}
		answer, err := r.intent.Apply(t.Context(), request)
		if err != nil || answer.Worker != nil || answer.Decision.State != "denied" || r.state(t) != "paused" {
			t.Fatal(answer, err)
		}
		request = controlAnswer(t, r, out, "fresh_resume", "delegate", "继续这张工单", 3)
		answer, err = r.intent.Apply(t.Context(), request)
		if err != nil || answer.Worker != nil || answer.Decision.State != "denied" {
			t.Fatal(answer, err)
		}
		request = controlAnswer(t, r, out, "owner_resume", "owner", "继续这张工单", 3)
		answer, err = r.intent.Apply(t.Context(), request)
		if err != nil || answer.Worker == nil || r.state(t) != "active" {
			t.Fatal(answer, err)
		}
	})
}

func TestIntentExpiredAndCancelled(t *testing.T) {
	for _, kind := range []string{"resume", "stop", "cancel"} {
		t.Run(kind, func(t *testing.T) {
			r := newControlReplay(t)
			out := controlQuestion(t, r, "requester", 1)
			controlExit(t, r)
			if err := r.ledger.QuestionState(t.Context(), out.Question.ID, "expired"); err != nil {
				t.Fatal(err)
			}
			body := map[string]string{"resume": "继续这张工单", "stop": "永久停止这张工单", "cancel": "只取消全量测试"}[kind]
			request := controlAnswer(t, r, out, "late", "owner", body, 1)
			if kind == "cancel" {
				request.Control.CallID = r.call.CallID
			}
			for range 2 {
				answer, err := r.intent.Apply(t.Context(), request)
				if err != nil || answer.Worker != nil || answer.Decision.State != "stale" {
					t.Fatal(answer, err)
				}
			}
			r.clock = r.clock.Add(time.Hour)
			r.sweep(t)
			if r.state(t) != "paused" || r.normal != 1 || r.force != 0 || r.scalar(t, "SELECT count(*) FROM control_events WHERE decision='resumed'") != 0 {
				t.Fatal("过期答复生效")
			}
		})
	}
	t.Run("cancelled_context", func(t *testing.T) {
		r := newControlReplay(t)
		out := controlQuestion(t, r, "requester", 1)
		controlExit(t, r)
		request := controlAnswer(t, r, out, "cancelled", "requester", "继续这张工单", 1)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := r.intent.Apply(ctx, request); err == nil {
			t.Fatal("取消上下文仍提交")
		}
		if r.state(t) != "paused" || r.scalar(t, "SELECT count(*) FROM control_events WHERE decision='resumed'") != 0 {
			t.Fatal("取消后恢复")
		}
	})
}

func TestIntentCompoundActions(t *testing.T) {
	for _, mode := range []string{"owner", "cancel_only", "resume_only"} {
		t.Run(mode, func(t *testing.T) {
			r := newControlReplay(t)
			out := controlQuestion(t, r, "requester", 1)
			controlExit(t, r)
			actor, revision := "owner", int64(1)
			if mode != "owner" {
				actor, revision = "delegate", 2
				action := map[string]string{"cancel_only": "cancel", "resume_only": "resume"}[mode]
				if err := r.ledger.SetControls(t.Context(), domain.Principal{ID: "owner", Kind: domain.Human, Verified: true}, 1, []domain.ControlGrant{{Actor: actor, Ticket: r.ticket, Action: action}}); err != nil {
					t.Fatal(err)
				}
			}
			request := controlAnswer(t, r, out, "compound", actor, "只取消全量测试并继续", revision)
			request.Control.CallID = r.call.CallID
			answer, err := r.intent.Apply(t.Context(), request)
			if err != nil {
				t.Fatal(answer, err)
			}
			if mode == "owner" {
				if answer.Worker == nil || answer.Decision.State != "resumed" || r.state(t) != "active" {
					t.Fatal(answer)
				}
			} else if answer.Worker != nil || r.state(t) != "paused" {
				t.Fatal(answer)
			}
			if r.normal != 1 || r.force != 0 {
				t.Fatal("已退出仍被取消或强停", r.normal, r.force)
			}
			again, err := r.intent.Apply(t.Context(), request)
			if err != nil || again.Worker != nil {
				t.Fatal(again, err)
			}
			if mode == "owner" {
				request.Control.CallID = "different_call"
				if _, err = r.intent.Apply(t.Context(), request); !errors.Is(err, protocol.ErrConflict) {
					t.Fatal("异义复投未隔离", err)
				}
				if r.scalar(t, "SELECT count(*) FROM control_conflicts WHERE event_id='compound'") != 1 {
					t.Fatal("异义复投未保存冲突")
				}
			}
		})
	}
}

func TestIntentConcurrentConflict(t *testing.T) {
	r := newControlReplay(t)
	request := r.request(t, controlEvent{ID: "conflict", Actor: "owner"}, "停一下")
	var wg sync.WaitGroup
	for _, pause := range []string{"first", "second"} {
		wg.Go(func() {
			v := request
			v.PauseID = pause
			out, err := r.intent.Apply(t.Context(), v)
			if err != nil && !errors.Is(err, protocol.ErrConflict) || err == nil && out.Decision.State != "paused" {
				t.Error(out, err)
			}
		})
	}
	wg.Wait()
	r.deliver(t)
	if r.scalar(t, "SELECT count(*) FROM control_conflicts WHERE event_id='conflict'") != 1 ||
		r.scalar(t, "SELECT count(*) FROM pauses") != 1 || r.scalar(t, "SELECT count(*) FROM questions") != 1 ||
		r.normal != 1 || r.receiver.count("question") != 1 {
		t.Fatal("并发冲突未隔离或重复生效")
	}
}

type controlCrashInput struct {
	TriggerID, Ticket int64
	Baseline          string
}

// 无账号测试进程在控制事务提交后、问题发送前退出，保留 WAL 与原回复键。
func TestIntentProcessCrash(t *testing.T) {
	if dir := os.Getenv("SOVRA_B05_INTENT_DB"); dir != "" {
		data, err := os.ReadFile(os.Getenv("SOVRA_B05_INTENT_REQUEST"))
		if err != nil {
			t.Fatal(err)
		}
		var input controlCrashInput
		if err = json.Unmarshal(data, &input); err != nil {
			t.Fatal(err)
		}
		// 模拟受信入口核实固定夹具身份，绝不从 JSON 自报身份取得权限。
		request := engine.Intervention{TriggerID: input.TriggerID, Baseline: input.Baseline,
			Control: domain.Control{Source: "main", EventID: "process_pause", Repository: "org/repo", Thread: "42", Ticket: input.Ticket,
				Actor: domain.Principal{ID: "requester", Kind: domain.Human, Verified: true}, Visible: true, PolicyRev: 1, GrantRev: 1}}
		ledger, err := store.Open(t.Context(), store.Location{Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		out, err := (engine.Intent{Ledger: ledger}).Apply(t.Context(), request)
		if err != nil || out.Decision.State != "paused" || out.Question.ID == "" {
			t.Fatal(out, err)
		}
		os.Exit(91)
	}
	r := newControlReplay(t)
	request := r.request(t, controlEvent{ID: "process_pause", Actor: "requester"}, "停一下")
	request.Plan = engine.ResumePlan{}
	data, err := json.Marshal(controlCrashInput{TriggerID: request.TriggerID, Ticket: r.ticket, Baseline: request.Baseline})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "request.json")
	if err = os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = r.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIntentProcessCrash$", "-test.timeout=25s")
	cmd.Env = []string{"SOVRA_B05_INTENT_DB=" + r.loc.Dir, "SOVRA_B05_INTENT_REQUEST=" + path,
		"SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + os.TempDir(), "TMP=" + os.TempDir(), "TMPDIR=" + os.TempDir()}
	output, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 91 {
		t.Fatal(err, string(output))
	}
	r.reopen(t)
	all, err := r.ledger.Questions(t.Context(), r.ticket)
	if err != nil || len(all) != 1 || all[0].State != "open" || r.state(t) != "paused" ||
		r.scalar(t, "SELECT count(*) FROM intent_links WHERE event_id='process_pause'") != 1 ||
		r.scalar(t, "SELECT count(*) FROM assignments WHERE state='active'") != 0 || r.receiver.count("question") != 0 {
		t.Fatal(all, err, "退出后丢失控制事实或自动恢复")
	}
	for range 3 {
		out, err := r.intent.Apply(t.Context(), request)
		if err != nil || out.Decision.State != "paused" || out.Question.ReplyKey != all[0].ReplyKey {
			t.Fatal(out, err)
		}
		r.deliver(t)
	}
	if r.state(t) != "paused" || r.normal != 0 || r.force != 0 || r.receiver.count("question") != 1 ||
		r.scalar(t, "SELECT count(*) FROM pauses") != 1 || r.scalar(t, "SELECT count(*) FROM questions") != 1 {
		t.Fatal("退出重开后重复控制、提问或恢复")
	}
}

func TestIntentTargetAnswerAndWrongCall(t *testing.T) {
	t.Run("target", func(t *testing.T) {
		r := newControlReplay(t)
		request := r.request(t, controlEvent{ID: "target", Actor: "owner"}, "停一下")
		request.Control.Ticket = 0
		out, err := r.intent.Apply(t.Context(), request)
		if err != nil || out.Decision.State != "needs_target" || r.state(t) != "active" {
			t.Fatal(out, err)
		}
		r.deliver(t)
		request = r.request(t, controlEvent{ID: "selected", Actor: "owner"}, "暂停这张工单")
		request.QuestionID = out.Question.ID
		answer, err := r.intent.Apply(t.Context(), request)
		if err != nil || answer.Decision.State != "paused" || r.state(t) != "paused" || r.scalar(t, "SELECT count(*) FROM questions") != 1 {
			t.Fatal(answer, err)
		}
		if r.normal != 1 || r.receiver.count("question") != 1 {
			t.Fatal(r.normal, r.receiver.messages)
		}
	})
	t.Run("wrong_call", func(t *testing.T) {
		r := newControlReplay(t)
		call, err := r.ledger.QueueCheck(t.Context(), r.assignment, protocol.Operation{ID: "lint", Action: protocol.Verify, Expected: "base"}, "independent")
		if err != nil {
			t.Fatal(err)
		}
		if err = r.ledger.ClaimCheck(t.Context(), call, func(string) bool { return true }); err != nil {
			t.Fatal(err)
		}
		request := r.request(t, controlEvent{ID: "cancel", Actor: "owner"}, "只取消全量测试")
		request.Control.CallID = call.CallID
		answer, err := r.intent.Apply(t.Context(), request)
		if err != nil || answer.Decision.State != "denied" || r.normal != 0 || r.state(t) != "active" {
			t.Fatal(answer, err)
		}
		state, err := r.ledger.BackgroundState(t.Context(), r.ticket, call.CallID)
		if err != nil || state.Cancellation != "none" || state.Execution != "running" {
			t.Fatal(state, err)
		}
	})
}

func TestIntentReceiptIsNotAnswer(t *testing.T) {
	r := newControlReplay(t)
	request := r.request(t, controlEvent{ID: "ask", Actor: "requester"}, "停一下")
	out, err := r.intent.Apply(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	r.receiver.lose = true
	r.deliver(t)
	if r.receiver.count("question") != 1 {
		t.Fatal("未实际接收")
	}
	r.reopen(t)
	r.receiver.unknown = true
	r.clock = r.clock.Add(time.Minute)
	r.deliver(t)
	r.receiver.unknown = false
	r.receiver.lose = false
	r.clock = r.clock.Add(time.Minute)
	r.deliver(t)
	q, err := r.ledger.Questions(t.Context(), r.ticket)
	if err != nil || len(q) != 1 || q[0].State != "open" || r.state(t) != "paused" || r.receiver.count("question") != 1 {
		t.Fatal(q, err)
	}
	background := controlAnswer(t, r, out, "background", "requester", "只是补充背景", 1)
	if answer, e := r.intent.Apply(t.Context(), background); e != nil || answer.Decision.State != "held" {
		t.Fatal(answer, e)
	}
	if r.scalar(t, "SELECT count(*) FROM control_events WHERE decision='resumed'") != 0 {
		t.Fatal("收件或背景被当成恢复")
	}
}

func TestIntentSupersedesQuestion(t *testing.T) {
	for _, mode := range []string{"not_sent", "received", "receipt_unknown"} {
		t.Run(mode, func(t *testing.T) {
			r := newControlReplay(t)
			attention := engine.Attention{Router: engine.Router{Ledger: r.ledger}}
			if err := attention.Block(t.Context(), r.assignment, "needed_permission", false); err != nil {
				t.Fatal(err)
			}
			old, err := attention.Ask(t.Context(), store.QuestionRequest{TicketID: r.ticket, TriggerID: r.trigger, Kind: "permission", Resource: "needed_permission"})
			if err != nil {
				t.Fatal(err)
			}
			oldReceived := 0
			if mode != "not_sent" {
				r.receiver.lose = mode == "receipt_unknown"
				r.deliver(t)
				r.receiver.lose = false
				oldReceived = 1
			}
			request := r.request(t, controlEvent{ID: "stop_scope", Actor: "requester"}, "停一下")
			out, err := r.intent.Apply(t.Context(), request)
			if err != nil || out.Decision.State != "paused" || out.Question.ID == old.ID {
				t.Fatal(out, err)
			}
			r.clock = r.clock.Add(time.Minute)
			r.deliver(t)
			if r.receiver.count("question") != oldReceived+1 || r.scalar(t, "SELECT count(*) FROM questions WHERE state='open'") != 1 ||
				r.scalar(t, "SELECT count(*) FROM questions WHERE state='superseded'") != 1 || r.state(t) != "paused" {
				t.Fatal("被取代的问题阻塞了唯一有效问题", r.receiver.count("question"), out.Question)
			}
		})
	}
}

func TestIntentConcurrentDuplicate(t *testing.T) {
	r := newControlReplay(t)
	request := r.request(t, controlEvent{ID: "duplicate", Actor: "requester"}, "停一下")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if out, err := r.intent.Apply(t.Context(), request); err != nil || out.Decision.State != "paused" {
				t.Error(out, err)
			}
		})
	}
	wg.Wait()
	r.deliver(t)
	if r.scalar(t, "SELECT count(*) FROM pauses") != 1 || r.scalar(t, "SELECT count(*) FROM questions") != 1 || r.normal != 1 || r.receiver.count("question") != 1 {
		t.Fatal("并发重复生效")
	}
}

func TestIntentOrder(t *testing.T) {
	var orders [][]int
	var visit func([]int)
	visit = func(prefix []int) {
		if len(prefix) == 4 {
			orders = append(orders, append([]int(nil), prefix...))
			return
		}
		for i := 0; i < 4; i++ {
			used := false
			for _, j := range prefix {
				used = used || i == j
			}
			if !used {
				visit(append(prefix, i))
			}
		}
	}
	visit(nil)
	for _, order := range orders {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			r := newControlReplay(t)
			pause := r.request(t, controlEvent{ID: "pause", Actor: "owner"}, "停一下")
			stop := r.request(t, controlEvent{ID: "stop", Actor: "owner"}, "永久停止这张工单")
			call, err := r.ledger.PlanCall(t.Context(), r.assignment, protocol.Operation{ID: "old", Action: protocol.Read, Expected: "base"})
			if err != nil {
				t.Fatal(err)
			}
			receipt := protocol.Receipt{MessageID: "old_message", Call: call}
			if err = r.ledger.RecordLocal(t.Context(), receipt); err != nil {
				t.Fatal(err)
			}
			started := 0
			for _, event := range order {
				switch event {
				case 0, 1:
					if _, err = r.intent.Apply(t.Context(), pause); err != nil {
						t.Fatal(err)
					}
				case 2:
					err = r.ledger.DispatchLocal(t.Context(), receipt, func() (string, error) { started++; return "read_fact", nil })
					if err != nil && !errors.Is(err, protocol.ErrDenied) {
						t.Fatal(err)
					}
				case 3:
					if _, err = r.intent.Apply(t.Context(), stop); err != nil {
						t.Fatal(err)
					}
				}
			}
			want := 0
			if order[0] == 2 {
				want = 1
			}
			if started != want || r.state(t) != "stopped" {
				t.Fatal(order, started, r.state(t))
			}
			r.deliver(t)
			if r.receiver.count("question") != 0 {
				t.Fatal("停止后投递旧问题")
			}
		})
	}
}
