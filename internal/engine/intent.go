package engine

import (
	"context"
	"errors"
	"strings"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Intervention struct {
	Control                       domain.Control
	TriggerID                     int64
	QuestionID, PauseID, Baseline string
	Plan                          ResumePlan
}
type IntentResult struct {
	Decision store.ControlDecision
	Pause    store.Pause
	Question store.Question
	Worker   *Worker
}
type Intent struct {
	Ledger    *store.Store
	Scheduler *Scheduler
	Signal    func(string) bool
}

// 只识别有明确语法的人工干预，不把单个词、引用或代码当作指令。
// 本切片只覆盖下列明确语法，复杂自然语言未识别时保留输入，不猜测动作或目标。
func controlText(body string) string {
	var lines []string
	fenced := false
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || strings.HasPrefix(line, ">") {
			continue
		}
		var out strings.Builder
		var end rune
		for _, r := range line {
			if end != 0 {
				if r == end {
					end = 0
				}
				continue
			}
			switch r {
			case '`', '"':
				end = r
			case '“':
				end = '”'
			case '「':
				end = '」'
			default:
				out.WriteRune(r)
			}
		}
		lines = append(lines, out.String())
	}
	text := strings.TrimSpace(strings.Join(lines, " "))
	text = strings.Trim(text, "。.!！ ")
	return strings.TrimPrefix(text, "请")
}
func controlMeaning(text string) string {
	switch text {
	case "停一下", "先停一下", "先暂停一下":
		return "ambiguous_stop"
	case "暂停这张工单", "暂停这单", "先暂停这单，等我确认":
		return "pause"
	case "停止这张工单", "永久停止这张工单", "永久停止整单":
		return "stop"
	case "只取消全量测试", "取消指定测试":
		return "cancel"
	case "继续", "继续这张工单", "恢复这张工单":
		return "resume"
	case "保持暂停":
		return "hold"
	case "只取消全量测试并继续":
		return "cancel_resume"
	}
	return "ignored"
}

func (i Intent) Apply(ctx context.Context, r Intervention) (IntentResult, error) {
	if i.Ledger == nil {
		return IntentResult{}, protocol.ErrDenied
	}
	event, err := i.Ledger.ControlInput(ctx, r.TriggerID, r.Control)
	if err != nil {
		return IntentResult{Decision: store.ControlDecision{State: "denied", Reason: "not_authorized"}}, err
	}
	kind := controlMeaning(controlText(event.Body))
	if !r.Control.Actor.Human() {
		kind = "ignored"
	}
	c := r.Control
	c.Explicit = kind != "ignored"
	pause := r.PauseID
	if pause == "" {
		pause = c.PauseID
	}
	call := c.CallID
	c.CallID = ""
	c.PauseID = ""
	c.Action = "pause"
	switch kind {
	case "stop":
		c.Action = "stop"
	case "cancel":
		c.Action = "cancel"
		c.CallID = call
	case "resume", "cancel_resume":
		c.Action = "resume"
		c.PauseID = pause
	}
	request := store.IntentRequest{Control: c, TriggerID: r.TriggerID, Kind: kind, QuestionID: r.QuestionID, PauseID: pause}
	if kind == "cancel_resume" {
		request.CallID = call
	}
	if controlText(event.Body) == "只取消全量测试" || kind == "cancel_resume" {
		request.CallTarget = "full"
	}
	if r.QuestionID != "" {
		questionKind, _ := i.Ledger.QuestionKind(ctx, r.QuestionID)
		if questionKind != "target" {
			switch kind {
			case "cancel":
				request.Kind = "answer_cancel"
			case "hold":
				request.Kind = "answer_hold"
			case "resume":
				request.Kind = "answer_resume"
			case "cancel_resume":
				request.Kind = "answer_cancel_resume"
			case "ignored", "ambiguous_stop":
				request.Kind = "answer_background"
				c.Action = "pause"
				c.Explicit = true
				request.Control = c
			}
		}
	}
	if c.Ticket == 0 && kind != "ignored" {
		request.Kind = "needs_target"
		request.QuestionID = ""
		request.PauseID = ""
	}
	prior, replay, err := i.Ledger.IntentReceipt(ctx, request)
	if err != nil {
		return IntentResult{Decision: store.ControlDecision{State: "conflict", Reason: "id_conflict"}}, err
	}
	if replay {
		return IntentResult{Decision: prior.Decision, Pause: prior.Pause, Question: prior.Question}, nil
	}
	if request.QuestionID != "" {
		current, e := i.Ledger.QuestionCurrent(ctx, c, r.QuestionID, pause)
		if e != nil {
			return IntentResult{}, e
		}
		if !current {
			out, e := i.Ledger.Intervene(ctx, request, r.Baseline, nil)
			return IntentResult{Decision: out.Decision}, e
		}
	}
	if request.Kind == "needs_target" {
		out, e := i.Ledger.Intervene(ctx, request, r.Baseline, nil)
		return IntentResult{Decision: out.Decision, Question: out.Question}, e
	}
	if kind == "stop" {
		var d store.ControlDecision
		d, err = i.Ledger.StopIntent(ctx, request)
		if errors.Is(err, protocol.ErrDenied) {
			err = nil
		}
		if err == nil && d.State == "stale" {
			out, e := i.Ledger.Intervene(ctx, request, r.Baseline, nil)
			return IntentResult{Decision: out.Decision}, e
		}
		if err == nil {
			err = i.Ledger.LinkIntent(context.WithoutCancel(ctx), request)
		}
		return IntentResult{Decision: d}, err
	}
	if kind == "cancel_resume" {
		child := request
		child.Control.Action = "cancel"
		child.Control.CallID = call
		child.Control.PauseID = ""
		child.Control.EventID = c.EventID + ":cancel"
		child.Kind = "answer_cancel_child"
		out, e := i.Ledger.Intervene(ctx, child, r.Baseline, i.Signal)
		if e != nil || out.Decision.State != "cancel_requested" {
			return IntentResult{Decision: out.Decision}, e
		}
		kind = "resume"
	}
	if kind == "resume" {
		if i.Scheduler == nil {
			return IntentResult{}, protocol.ErrDenied
		}
		var resumed Resumption
		if r.QuestionID != "" {
			resumed, err = i.Scheduler.resumeQuestion(ctx, c, r.Plan, r.QuestionID, r.TriggerID, request.Kind, request.CallID, request.CallTarget)
		} else {
			resumed, err = i.Scheduler.resumeQuestion(ctx, c, r.Plan, "", r.TriggerID, request.Kind, request.CallID, request.CallTarget)
		}
		return IntentResult{Decision: resumed.Decision, Worker: resumed.Worker}, err
	}
	if kind == "hold" && r.QuestionID == "" {
		request.Kind = "pause"
	}
	out, err := i.Ledger.Intervene(ctx, request, r.Baseline, i.Signal)
	return IntentResult{Decision: out.Decision, Pause: out.Pause, Question: out.Question}, err
}
