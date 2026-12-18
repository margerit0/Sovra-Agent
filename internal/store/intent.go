package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

type IntentRequest struct {
	CallID, CallTarget        string
	Control                   domain.Control
	TriggerID                 int64
	Kind, QuestionID, PauseID string
}
type IntentOutcome struct {
	Decision ControlDecision
	Pause    Pause
	Question Question
}

func intentFingerprint(r IntentRequest) []byte {
	data, _ := json.Marshal(r)
	fp := sha256.Sum256(data)
	return fp[:]
}

// 原文只来自保存的来源事件。身份不能从正文、模型字段或问题内容推导。
func (s *Store) ControlCandidate(ctx context.Context, trigger int64, c domain.Control) (domain.Event, error) {
	if s.snapshotID != "" {
		return domain.Event{}, ErrRestoring
	}
	e, err := loadEvent(ctx, s.reader, trigger)
	if err != nil {
		return e, err
	}
	if !c.KeyValid() || c.Direct || c.Source != e.Key.Source || c.EventID != e.Key.EventID || c.Repository != e.Key.Repository || c.Thread != e.Thread ||
		c.Actor.ID != e.AuthorID || c.Actor.Kind != e.AuthorKind || e.AuthorKind == domain.Human && !c.Actor.Human() {
		return domain.Event{}, protocol.ErrDenied
	}
	return e, nil
}

func (s *Store) ControlInput(ctx context.Context, trigger int64, c domain.Control) (domain.Event, error) {
	e, err := s.ControlCandidate(ctx, trigger, c)
	if err != nil {
		return e, err
	}
	_, p, err := currentPolicy(ctx, s.reader)
	if err != nil {
		return e, err
	}
	if !p.Watches(e.Thread) || p.Source != e.Key.Source || p.Repository != e.Key.Repository || e.AuthorKind == domain.Human && !domain.ControlGate(p, e) {
		return domain.Event{}, protocol.ErrDenied
	}
	return e, nil
}

func readIntent(ctx context.Context, tx rowReader, r IntentRequest) (IntentOutcome, bool, error) {
	var out IntentOutcome
	var fp []byte
	var qid string
	err := tx.QueryRowContext(ctx, `SELECT fingerprint,coalesce(question_id,'') FROM intent_links WHERE source=? AND event_id=?`, r.Control.Source, r.Control.EventID).Scan(&fp, &qid)
	if errors.Is(err, sql.ErrNoRows) {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	if !bytes.Equal(fp, intentFingerprint(r)) {
		return out, true, protocol.ErrConflict
	}
	out.Decision, err = controlReceipt(ctx, tx, r.Control)
	if err != nil {
		return out, true, err
	}
	if qid != "" && (out.Decision.State == "paused" || out.Decision.State == "needs_target") {
		out.Question, err = scanQuestion(tx.QueryRowContext(ctx, questionSQL+`WHERE q.question_id=?`, qid))
		if err != nil {
			return out, true, err
		}
	}
	var pid string
	if err = tx.QueryRowContext(ctx, `SELECT pause_id FROM control_events WHERE source=? AND event_id=?`, r.Control.Source, r.Control.EventID).Scan(&pid); err != nil {
		return out, true, err
	}
	if pid != "" {
		out.Pause, err = readPause(tx.QueryRowContext(ctx, pauseFields+`WHERE pause_id=?`, pid))
	}
	return out, true, err
}

func (s *Store) IntentReceipt(ctx context.Context, r IntentRequest) (IntentOutcome, bool, error) {
	if s.snapshotID != "" {
		return IntentOutcome{}, false, ErrRestoring
	}
	if r.Kind == "stop" {
		// 明确停止的只读查重不能先竞争写锁，阻止其到达核权和封单。
		// 权威动作仍在后续写事务内查重；同键异义继续走原冲突留痕。
		tx, err := s.reader.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return IntentOutcome{}, false, err
		}
		out, replay, err := readIntent(ctx, tx, r)
		_ = tx.Rollback()
		if !errors.Is(err, protocol.ErrConflict) {
			return out, replay, err
		}
	}
	var out IntentOutcome
	var replay, conflict bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		var e error
		out, replay, e = readIntent(ctx, tx, r)
		if errors.Is(e, protocol.ErrConflict) {
			conflict = true
			out.Decision = ControlDecision{State: "conflict", Reason: "id_conflict"}
			return recordIntentConflict(tx, r)
		}
		return e
	})
	if err == nil && conflict {
		err = protocol.ErrConflict
	}
	return out, replay, err
}

// 扩展关联同键异义也须留痕，不能只返回错误或覆盖原控制决定。
func recordIntentConflict(tx *sql.Tx, r IntentRequest) error {
	_, err := tx.Exec(`INSERT OR IGNORE INTO control_conflicts VALUES(?,?,?)`, r.Control.Source, r.Control.EventID, intentFingerprint(r))
	return err
}

func saveIntent(tx *sql.Tx, r IntentRequest, qid string) error {
	_, err := tx.Exec(`INSERT INTO intent_links VALUES(?,?,?,?,nullif(?,''),?,?)`, r.Control.Source, r.Control.EventID, r.TriggerID, r.Kind, qid, r.PauseID, intentFingerprint(r))
	if err == nil && r.Kind != "replace" {
		state, reason := "control", "control_recorded"
		if r.Kind == "ignored" {
			state, reason = "ignored", "no_intervention"
		}
		_, err = tx.Exec(`UPDATE triggers SET state=?,reason=? WHERE id=?`, state, reason, r.TriggerID)
	}
	return err
}
func recordControl(tx *sql.Tx, c domain.Control, d ControlDecision) error {
	_, err := tx.Exec(`INSERT INTO control_events VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`, c.Source, c.EventID, c.Actor.ID, c.Ticket, c.Action, c.CallID, c.PauseID, controlFingerprint(c), d.PolicyRev, d.GrantRev, d.State, d.Reason)
	return err
}

func questionCurrent(ctx context.Context, db rowReader, c domain.Control, id, pause string) (bool, error) {
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM questions q LEFT JOIN tickets t ON t.id=q.ticket_id LEFT JOIN mandates m ON m.id=t.mandate_id
 WHERE q.question_id=? AND q.state='open' AND q.source=? AND q.repository=? AND q.thread=? AND
 ((q.kind='target' AND q.ticket_id IS NULL AND ?='' AND ?>0) OR
 (q.ticket_id=? AND q.pause_id=? AND q.pause_id=t.pause_id AND m.status='valid' AND t.phase<>'stopped')))`, id, c.Source, c.Repository, c.Thread, pause, c.Ticket, c.Ticket, pause).Scan(&ok)
	return ok, err
}
func (s *Store) QuestionCurrent(ctx context.Context, c domain.Control, id, pause string) (bool, error) {
	return questionCurrent(ctx, s.reader, c, id, pause)
}

func (s *Store) QuestionKind(ctx context.Context, id string) (string, error) {
	var kind string
	err := s.reader.QueryRowContext(ctx, `SELECT kind FROM questions WHERE question_id=?`, id).Scan(&kind)
	return kind, err
}

// 未定位目标时只核对可见的当前来源和人工资格，不枚举或披露候选工单。
func targetAudience(ctx context.Context, db rowReader, c domain.Control) (bool, error) {
	_, p, err := currentPolicy(ctx, db)
	if err != nil {
		return false, err
	}
	if !c.Actor.Human() || c.Actor.ID == p.AgentID || !c.Visible || c.Direct || !p.Watches(c.Thread) || c.Source != p.Source || c.Repository != p.Repository {
		return false, nil
	}
	var owner string
	err = db.QueryRowContext(ctx, `SELECT owner FROM control_rules ORDER BY revision DESC LIMIT 1`).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if c.Actor.ID == owner || c.Actor.ID == p.Requester && !p.Disqualified && !p.Delisted {
		return true, nil
	}
	var grants string
	err = db.QueryRowContext(ctx, `SELECT grants FROM control_rules ORDER BY revision DESC LIMIT 1`).Scan(&grants)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var all []domain.ControlGrant
	if err = json.Unmarshal([]byte(grants), &all); err != nil {
		return false, err
	}
	for _, g := range all {
		if g.Actor == c.Actor.ID {
			var visible bool
			if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id WHERE t.id=? AND m.status='valid' AND t.phase<>'stopped'
 AND m.source=? AND m.repository=? AND r.thread=?)`, g.Ticket, c.Source, c.Repository, c.Thread).Scan(&visible); err != nil {
				return false, err
			}
			if visible {
				return true, nil
			}
		}
	}
	return false, nil
}

// 取消只收缩原调用的影响，不需要恢复业务执行权；不将退出请求当成退出事实。
func cancelControl(tx *sql.Tx, c domain.Control) (string, error) {
	var state, cancel string
	err := tx.QueryRow(`SELECT t.state,coalesce(b.cancellation,'none') FROM tool_calls t LEFT JOIN background_checks b USING(call_id) WHERE t.ticket_id=? AND t.call_id=?`, c.Ticket, c.CallID).Scan(&state, &cancel)
	if errors.Is(err, sql.ErrNoRows) {
		return "", protocol.ErrDenied
	}
	if err != nil {
		return "", err
	}
	if state == "completed" || state == "cancelled" || cancel != "none" {
		return "", nil
	}
	if state == "queued" || state == "planned" || state == "recorded" {
		if err = setCallState(tx, c.CallID, "cancelled", ""); err != nil {
			return "", err
		}
		_, err = tx.Exec(`UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?`, c.CallID)
		return "", err
	}
	if state != "running" && state != "unconfirmed" {
		return "", protocol.ErrDenied
	}
	_, err = tx.Exec(`UPDATE background_checks SET cancellation='requested' WHERE call_id=?`, c.CallID)
	return c.CallID, err
}

// 暂停、代次、旧尝试失效及问题同事务提交，外部退出请求只在提交后处理。
func (s *Store) Intervene(ctx context.Context, r IntentRequest, baseline string, signal func(string) bool) (IntentOutcome, error) {
	c := r.Control
	if !c.KeyValid() {
		return IntentOutcome{}, protocol.ErrDenied
	}
	if c.Ticket > 0 && r.QuestionID != "" {
		var target bool
		if e := s.reader.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM questions WHERE question_id=? AND ticket_id IS NULL AND kind='target')`, r.QuestionID).Scan(&target); e != nil {
			return IntentOutcome{}, e
		}
		if target {
			qf := s.fence(0)
			qf.Lock()
			defer qf.Unlock()
		}
	}
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	var out IntentOutcome
	var calls []string
	var actionReason string
	err := s.write(ctx, func(tx *sql.Tx) error {
		prior, replay, err := readIntent(ctx, tx, r)
		if errors.Is(err, protocol.ErrConflict) {
			out.Decision = ControlDecision{State: "conflict", Reason: "id_conflict"}
			return recordIntentConflict(tx, r)
		}
		if err != nil {
			return err
		}
		if replay {
			out = prior
			return nil
		}
		if r.QuestionID != "" {
			ok, e := questionCurrent(ctx, tx, c, r.QuestionID, r.PauseID)
			if e != nil {
				return e
			}
			if !ok {
				policyRev, _, e := currentPolicy(ctx, tx)
				if e != nil {
					return e
				}
				var rev int64
				if e = tx.QueryRow(`SELECT coalesce(max(revision),0) FROM control_rules`).Scan(&rev); e != nil {
					return e
				}
				out.Decision = ControlDecision{State: "stale", Reason: "stale_answer", PolicyRev: policyRev, GrantRev: rev}
				if e = recordControl(tx, c, out.Decision); e != nil {
					return e
				}
				return saveIntent(tx, r, "")
			}
		}
		if r.Kind == "ignored" || r.Kind == "needs_target" {
			policyRev, p, err := currentPolicy(ctx, tx)
			if err != nil {
				return err
			}
			var rev int64
			err = tx.QueryRow(`SELECT coalesce(max(revision),0) FROM control_rules`).Scan(&rev)
			if err != nil {
				return err
			}
			out.Decision = ControlDecision{State: "ignored", Reason: "no_intervention", PolicyRev: policyRev, GrantRev: rev}
			if r.Kind == "needs_target" {
				allowed, e := targetAudience(ctx, tx, c)
				if e != nil {
					return e
				}
				out.Decision.State = "denied"
				out.Decision.Reason = "not_authorized"
				if allowed && c.PolicyRev == policyRev && c.GrantRev == rev && c.Source == p.Source {
					out.Decision.State = "needs_target"
					out.Decision.Reason = "target_unknown"
					out.Question, err = askQuestion(tx, QuestionRequest{TriggerID: r.TriggerID, Kind: "target", Resource: "target"}, Destination{c.Source, c.Repository, c.Thread, c.Actor.ID}, nil)
					if err != nil {
						return err
					}
				}
			}
			if err = recordControl(tx, c, out.Decision); err != nil {
				return err
			}
			return saveIntent(tx, r, out.Question.ID)
		}
		out.Decision, err = decideControl(ctx, tx, c, func(tx *sql.Tx) (string, error) {
			if r.QuestionID != "" {
				ok, e := questionCurrent(ctx, tx, c, r.QuestionID, r.PauseID)
				if e != nil {
					return "", e
				}
				if !ok {
					return "stale", nil
				}
			}
			switch r.Kind {
			case "answer_background":
				return "held", nil
			case "answer_hold":
				_, e := tx.Exec(`UPDATE questions SET state='answered' WHERE question_id=?`, r.QuestionID)
				return "held", e
			case "cancel", "answer_cancel", "answer_cancel_child":
				if r.CallTarget != "" {
					var target string
					if e := tx.QueryRow(`SELECT b.target FROM background_checks b JOIN tool_calls t USING(call_id) WHERE t.ticket_id=? AND t.call_id=?`, c.Ticket, c.CallID).Scan(&target); e != nil || target != r.CallTarget {
						if e != nil && !errors.Is(e, sql.ErrNoRows) {
							return "", e
						}
						actionReason = "target_unknown"
						return "denied", nil
					}
				}
				id, e := cancelControl(tx, c)
				if id != "" {
					calls = append(calls, id)
				}
				if e == nil && r.Kind == "answer_cancel" {
					_, e = tx.Exec(`UPDATE questions SET state='answered' WHERE question_id=?`, r.QuestionID)
				}
				return "cancel_requested", e
			case "pause", "ambiguous_stop":
				var id string
				if e := tx.QueryRow(`SELECT pause_id FROM tickets WHERE id=?`, c.Ticket).Scan(&id); e != nil {
					return "", e
				}
				if id == "" {
					calls, err = freeze(tx, c, baseline)
					if err != nil {
						return "", err
					}
				}
				out.Pause, err = readPause(tx.QueryRow(pauseFields+`WHERE ticket_id=? AND state='open'`, c.Ticket))
				if err != nil {
					return "", err
				}
				if r.Kind == "ambiguous_stop" {
					out.Question, err = scanQuestion(tx.QueryRow(questionSQL+`WHERE q.pause_id=? AND q.kind='stop_scope'`, out.Pause.ID))
					if errors.Is(err, sql.ErrNoRows) {
						// 旧障碍保留为已取代，停止意图的问题优先且一次只问一件事。
						if _, err = tx.Exec(`UPDATE questions SET state='superseded' WHERE ticket_id=? AND state='open'`, c.Ticket); err != nil {
							return "", err
						}
						if _, err = tx.Exec(`UPDATE outbox SET state='cancelled',reason='question_superseded',revision=revision+1
 WHERE ticket_id=? AND kind='question' AND attempted=0 AND state IN ('pending','held') AND key IN
 (SELECT c.key FROM attention_content c JOIN questions q ON q.question_id=c.question_id WHERE q.state='superseded')`, c.Ticket); err != nil {
							return "", err
						}
						options := []string{"保持暂停"}
						for _, action := range []string{"resume", "cancel", "stop"} {
							x := c
							x.Action = action
							x.PauseID = ""
							x.CallID = ""
							if action == "resume" {
								x.PauseID = out.Pause.ID
							}
							if action == "cancel" {
								_ = tx.QueryRow(`SELECT call_id FROM tool_calls WHERE ticket_id=? ORDER BY rowid LIMIT 1`, c.Ticket).Scan(&x.CallID)
							}
							d, e := evaluateControl(ctx, tx, x)
							if e != nil {
								return "", e
							}
							if d.State == "authorized" {
								options = append(options, map[string]string{"resume": "明确继续（须复核）", "cancel": "取消指定调用（须另核）", "stop": "永久停止整单"}[action])
							}
						}
						out.Question, err = askQuestion(tx, QuestionRequest{TicketID: c.Ticket, TriggerID: r.TriggerID, Kind: "stop_scope", Resource: "stop_scope", PauseID: out.Pause.ID}, Destination{c.Source, c.Repository, c.Thread, c.Actor.ID}, options)
						if err != nil {
							return "", err
						}
						var pending int
						if err = tx.QueryRow(`SELECT count(*) FROM tool_calls WHERE ticket_id=? AND state IN ('running','unconfirmed','dispatching','unknown')`, c.Ticket).Scan(&pending); err != nil {
							return "", err
						}
						var raw string
						if err = tx.QueryRow(`SELECT data FROM attention_content WHERE key=?`, out.Question.ReplyKey).Scan(&raw); err != nil {
							return "", err
						}
						var content AttentionContent
						if err = json.Unmarshal([]byte(raw), &content); err != nil {
							return "", err
						}
						content.Awaiting = pending
						data, _ := json.Marshal(content)
						if _, err = tx.Exec(`UPDATE attention_content SET data=? WHERE key=?`, string(data), out.Question.ReplyKey); err != nil {
							return "", err
						}
						if _, err = tx.Exec(`UPDATE outbox SET version=? WHERE key=?`, protocol.Digest(data), out.Question.ReplyKey); err != nil {
							return "", err
						}
						if _, err = tx.Exec(`UPDATE main_turns SET result_ref=? WHERE seq=(SELECT turn FROM outbox WHERE key=?)`, protocol.Digest(data), out.Question.ReplyKey); err != nil {
							return "", err
						}
					}
					if err != nil {
						return "", err
					}
				}
				return "paused", nil
			}
			return "", protocol.ErrDenied
		})
		if err != nil {
			return err
		}
		if out.Decision.State == "conflict" {
			return nil
		}
		if actionReason != "" {
			out.Decision.Reason = actionReason
			if _, err = tx.Exec(`UPDATE control_events SET reason=? WHERE source=? AND event_id=?`, actionReason, c.Source, c.EventID); err != nil {
				return err
			}
		}
		if out.Pause.ID != "" {
			if _, err = tx.Exec(`UPDATE control_events SET pause_id=? WHERE source=? AND event_id=?`, out.Pause.ID, c.Source, c.EventID); err != nil {
				return err
			}
		}
		qid := out.Question.ID
		if qid == "" && r.QuestionID != "" {
			qid = r.QuestionID
		}
		if r.QuestionID != "" && (out.Decision.State == "paused" || out.Decision.State == "cancel_requested") {
			if _, err = tx.Exec(`UPDATE questions SET state='answered' WHERE question_id=? AND kind='target'`, r.QuestionID); err != nil {
				return err
			}
		}
		if err = saveIntent(tx, r, qid); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return IntentOutcome{}, err
	}
	if out.Decision.State == "conflict" {
		return out, protocol.ErrConflict
	}
	for _, id := range calls {
		if signal != nil && signal(id) {
			err = errors.Join(err, s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error {
				_, e := tx.Exec(`UPDATE background_checks SET cancellation='acknowledged' WHERE call_id=?`, id)
				return e
			}))
		}
	}
	return out, err
}

// Stop 等既有事务的原决定补关联，不重做动作。重复时仍核对完整输入指纹。
func (s *Store) LinkIntent(ctx context.Context, r IntentRequest) error {
	var conflict bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		_, replay, err := readIntent(ctx, tx, r)
		if errors.Is(err, protocol.ErrConflict) {
			conflict = true
			return recordIntentConflict(tx, r)
		}
		if err != nil || replay {
			return err
		}
		if _, err = controlReceipt(ctx, tx, r.Control); err != nil {
			return err
		}
		if r.QuestionID != "" {
			var state string
			if err = tx.QueryRow(`SELECT decision FROM control_events WHERE source=? AND event_id=?`, r.Control.Source, r.Control.EventID).Scan(&state); err != nil {
				return err
			}
			if state == "stopped" || state == "resumed" || state == "cancel_requested" {
				if _, err = tx.Exec(`UPDATE questions SET state='answered' WHERE question_id=? AND kind='target'`, r.QuestionID); err != nil {
					return err
				}
			}
		}
		return saveIntent(tx, r, r.QuestionID)
	})
	if err == nil && conflict {
		err = protocol.ErrConflict
	}
	return err
}
