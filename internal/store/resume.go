package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

type ResumeCheck struct {
	AnswerCallID, AnswerCallTarget   string
	QuestionID, AnswerKind           string
	AnswerTrigger                    int64
	Pause                            Pause
	Workspace                        protocol.Workspace
	Latest                           int64
	VerifyOnly                       bool
	Current, Intent, Impact, Version string
	Proofs                           []string
}

// ReviewPermit 仅授权此次读取，控制提交时重新核对。历史重投无需再访问文件。
func (s *Store) ReviewPermit(ctx context.Context, c domain.Control, ref protocol.Workspace) (Pause, error) {
	var p Pause
	if c.Action != "resume" || !c.KeyValid() {
		return p, protocol.ErrDenied
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		_, e := controlReceipt(ctx, tx, c)
		if e == nil || errors.Is(e, protocol.ErrConflict) {
			return nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		d, e := evaluateControl(ctx, tx, c)
		if e != nil || d.State != "authorized" {
			return e
		}
		p, e = readPause(tx.QueryRow(pauseFields+`JOIN tickets t ON t.id=p.ticket_id JOIN mandates m ON m.id=t.mandate_id
 LEFT JOIN workspace_bindings b ON b.ticket_id=t.id
 WHERE t.id=? AND p.pause_id=t.pause_id AND p.state='open' AND m.status='valid'
 AND ((b.ticket_id IS NULL AND t.phase='queued' AND ?='') OR
 (b.workspace_id=? AND b.target=? AND b.base_ref=? AND m.repository=? AND m.scope=?))`,
			c.Ticket, ref.ID, ref.ID, ref.Target, ref.Base, ref.Repository, ref.Scope))
		if errors.Is(e, sql.ErrNoRows) {
			return nil
		}
		return e
	})
	return p, err
}

// 只恢复上一次的位置和原授权，不由请求端传入尝试、位置、强度或名额。
func continuation(tx *sql.Tx, id int64, limit int) (protocol.Assignment, string, error) {
	a := protocol.Assignment{TicketID: id}
	var used int
	err := tx.QueryRow(`SELECT t.epoch,t.instruction_rev,m.repository,m.scope,m.strength,b.workspace_id,b.base_ref,b.target,
 a.session_ref,a.runner_id,(SELECT count(*) FROM assignments WHERE state='active' AND slot='ordinary')
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN workspace_bindings b ON b.ticket_id=t.id
 JOIN assignments a ON a.ticket_id=t.id WHERE t.id=? AND m.status='valid' AND t.phase='reconciling'
 AND (a.state='interrupted' OR (a.state='ended' AND EXISTS(
 SELECT 1 FROM reopen_checks x WHERE x.ticket_id=t.id AND x.state='resumed' AND x.epoch=t.epoch))) ORDER BY a.epoch DESC LIMIT 1`, id).Scan(&a.Epoch, &a.Instruction, &a.Workspace.Repository, &a.Workspace.Scope, &a.Strength, &a.Workspace.ID, &a.Workspace.Base, &a.Workspace.Target, &a.Placement.SessionRef, &a.Placement.RunnerID, &used)
	if err != nil {
		return a, "", err
	}
	if a.Placement.SessionRef != "" {
		if used >= limit {
			return a, "slot_busy", nil
		}
		a.Placement.Slot = "ordinary"
	}
	if !a.Placement.Valid() {
		return a, "placement_unknown", nil
	}
	return a, "", nil
}

func (s *Store) holdReason(ctx context.Context, tx *sql.Tx, id int64) (string, error) {
	var reason string
	err := tx.QueryRow(`SELECT CASE
 WHEN m.status<>'valid' THEN 'mandate_invalid'
 WHEN EXISTS(SELECT 1 FROM global_hold) THEN 'global_pause'
 WHEN EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=t.id AND state IN ('running','unconfirmed','dispatching','unknown')) THEN 'operation_unknown'
 WHEN EXISTS(SELECT 1 FROM provider_sends s JOIN provider_usage_requests u USING(request_id)
 WHERE u.work_id='work:'||?||':'||d.trigger_id AND s.state IN ('sending','unknown')) THEN 'model_unknown'
 ELSE '' END FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id WHERE t.id=?`, s.origin, id).Scan(&reason)
	return reason, err
}

// 复核在原控制事务内消费。重投只读决定，不返回另一个可执行 Worker。
func (s *Store) Resume(ctx context.Context, c domain.Control, v ResumeCheck, limit int) (ControlDecision, protocol.Assignment, bool, error) {
	var d ControlDecision
	var next protocol.Assignment
	var ask bool
	if c.Action != "resume" {
		return d, next, false, protocol.ErrDenied
	}
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		var reason string
		var err error
		intent := IntentRequest{Control: c, TriggerID: v.AnswerTrigger, Kind: v.AnswerKind, QuestionID: v.QuestionID, PauseID: c.PauseID, CallID: v.AnswerCallID, CallTarget: v.AnswerCallTarget}
		if v.AnswerTrigger > 0 {
			prior, replay, e := readIntent(ctx, tx, intent)
			if errors.Is(e, protocol.ErrConflict) {
				d = ControlDecision{State: "conflict", Reason: "id_conflict"}
				return recordIntentConflict(tx, intent)
			}
			if e != nil {
				return e
			}
			if replay {
				d = prior.Decision
				return nil
			}
		}
		d, err = decideControl(ctx, tx, c, func(tx *sql.Tx) (string, error) {
			if v.QuestionID != "" {
				ok, e := questionCurrent(ctx, tx, c, v.QuestionID, c.PauseID)
				if e != nil {
					return "", e
				}
				if !ok {
					reason = "stale_answer"
					return "stale", nil
				}
			}
			reason, err = s.holdReason(ctx, tx, c.Ticket)
			if err != nil || reason != "" {
				return "held", err
			}
			p, e := readPause(tx.QueryRow(pauseFields+"WHERE ticket_id=? AND state='open'", c.Ticket))
			if e != nil {
				return "", e
			}
			if v.Pause != p {
				reason = "workspace_mismatch"
				return "held", nil
			}
			var latest int64
			if e = tx.QueryRow("SELECT coalesce(max(trigger_id),0) FROM worker_inputs WHERE ticket_id=?", c.Ticket).Scan(&latest); e != nil {
				return "", e
			}
			if latest != v.Latest {
				reason = "instruction_changed"
				return "held", nil
			}
			if p.PriorPhase != "queued" {
				if v.Impact != "independent" || v.Intent != v.Workspace.Target || !digestPattern.MatchString(v.Version) {
					reason = "review_required"
					if e = tx.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM resume_reviews WHERE pause_id=? AND asked=1)", p.ID).Scan(&ask); e != nil {
						return "", e
					}
					return "held", saveReview(tx, c, v, ask, "")
				}
				if p.PriorPhase == "running" || p.PriorPhase == "reconciling" {
					a, hold, e := continuation(tx, c.Ticket, limit)
					if e != nil {
						return "", e
					}
					if hold != "" {
						reason = hold
						return "held", nil
					}
					if a.Workspace != v.Workspace {
						return "", protocol.ErrDenied
					}
					next = a
				}
			}
			if _, e = tx.Exec("UPDATE pauses SET state='resumed' WHERE pause_id=?", p.ID); e != nil {
				return "", e
			}
			// 有新尝试时由 startAttempt 换代。等待和排队只换代，保留原阶段。
			if _, e = tx.Exec("UPDATE tickets SET pause_id='',paused_by='',epoch=epoch+? WHERE id=?", next.TicketID == 0, c.Ticket); e != nil {
				return "", e
			}
			if p.PriorPhase == "failed" && (p.BaselineRef != v.Current || latest != 0) {
				if _, e = tx.Exec("UPDATE tickets SET instruction_rev=instruction_rev+1 WHERE id=?", c.Ticket); e != nil {
					return "", e
				}
			}
			if next.TicketID != 0 {
				if latest != 0 {
					if _, e = tx.Exec("UPDATE tickets SET instruction_rev=instruction_rev+1 WHERE id=?", c.Ticket); e != nil {
						return "", e
					}
				}
				if e = startAttempt(tx, &next, domain.Reconciling); e != nil {
					return "", e
				}
			}
			if _, e = tx.Exec(`UPDATE questions SET state='answered' WHERE ticket_id=? AND pause_id=? AND kind='stop_scope' AND state='open'`, c.Ticket, p.ID); e != nil {
				return "", e
			}
			return "resumed", saveReview(tx, c, v, false, next.AttemptID)
		})
		if err == nil && d.State == "conflict" {
			return nil
		}
		if err == nil && d.State == "denied" && d.Reason == "stale_pause" {
			d.State = "stale"
			_, err = tx.Exec("UPDATE control_events SET decision='stale' WHERE source=? AND event_id=?", c.Source, c.EventID)
		}
		if err == nil && reason != "" {
			d.Reason = reason
			_, err = tx.Exec("UPDATE control_events SET reason=? WHERE source=? AND event_id=?", reason, c.Source, c.EventID)
		}
		if err == nil && v.AnswerTrigger > 0 {
			err = saveIntent(tx, intent, v.QuestionID)
		}
		return err
	})
	if err != nil {
		return ControlDecision{}, protocol.Assignment{}, false, err
	}
	if d.State == "conflict" {
		return d, protocol.Assignment{}, false, protocol.ErrConflict
	}
	return d, next, ask, nil
}

func saveReview(tx *sql.Tx, c domain.Control, v ResumeCheck, ask bool, attempt string) error {
	proofs, err := json.Marshal(v.Proofs)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO resume_reviews VALUES(?,?,?,?,?,?,?,?,?,?,nullif(?,''),?)`, c.PauseID, c.Source, c.EventID, v.Current, v.Intent, v.Latest, v.VerifyOnly, v.Impact, string(proofs), v.Version, attempt, ask)
	return err
}

// 恢复后的写入限于复核版本。未处理输入优先于新操作，定向验证不重开后台全量。
func reviewedOperation(tx *sql.Tx, c protocol.Call, background bool) error {
	var only, unread bool
	// 重启后也可能没有人工暂停记录。必须先处理已归属的输入。
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NULL)
	AND (EXISTS(SELECT 1 FROM assignments WHERE ticket_id=? AND state='interrupted') OR
 EXISTS(SELECT 1 FROM attention_blocks WHERE ticket_id=?))`, c.TicketID, c.TicketID, c.TicketID).Scan(&unread); err != nil {
		return err
	}
	if unread {
		return protocol.ErrDenied
	}
	var version string
	err := tx.QueryRow(`SELECT r.verify_only,r.version
 FROM resume_reviews r JOIN pauses p USING(pause_id) WHERE p.ticket_id=? AND r.attempt_id IS NOT NULL ORDER BY r.rowid DESC LIMIT 1`, c.TicketID).Scan(&only, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	op := c.Operation
	if only && (background || op.Action != protocol.Read && op.Action != protocol.Verify) || op.Action == protocol.Edit && op.Expected != version {
		return protocol.ErrDenied
	}
	return nil
}
