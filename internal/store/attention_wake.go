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

type WakeRequest struct {
	Source, EventID, Kind                    string
	TicketID, TriggerID, PolicyRev, GrantRev int64
	Actor                                    domain.Principal
	Cleared                                  protocol.Fact
}

// 受阻记录结束当前执行权，保留当前执行者和障碍的关联，不由标签产生通知。
func (s *Store) BlockAttention(ctx context.Context, a protocol.Assignment, resource string, failed bool) error {
	if !attentionName.MatchString(resource) {
		return protocol.ErrDenied
	}
	f := s.fence(a.TicketID)
	f.Lock()
	defer f.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		phase := "blocked"
		if failed {
			phase = "failed"
		}
		if err := endAttempt(tx, a); err != nil {
			return err
		}
		var epoch int64
		if err := tx.QueryRow(`UPDATE tickets SET phase=?,epoch=epoch+1 WHERE id=? RETURNING epoch`, phase, a.TicketID).Scan(&epoch); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO attention_blocks VALUES(?,?,?,?) ON CONFLICT(ticket_id) DO UPDATE SET attempt_id=excluded.attempt_id,epoch=excluded.epoch,resource=excluded.resource`, a.TicketID, a.AttemptID, epoch, resource); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO main_turns(trigger_id,ticket_id,outcome,question_ref)
 SELECT trigger_id,ticket_id,?,? FROM confirmation_intents WHERE ticket_id=?`, phase, resource, a.TicketID)
		return err
	})
}

// 仅解除受阻/失败，暂停和停止仍优先。重投只读决定，不交回第二份执行者。
func (s *Store) AdvanceAttention(ctx context.Context, r WakeRequest, limit int) (protocol.Assignment, string, error) {
	if r.TicketID <= 0 || !attentionName.MatchString(r.Source) || !attentionName.MatchString(r.EventID) || limit < 1 {
		return protocol.Assignment{}, "", protocol.ErrDenied
	}
	data, _ := json.Marshal(r)
	fp := sha256.Sum256(data)
	f := s.fence(r.TicketID)
	f.Lock()
	defer f.Unlock()
	var next protocol.Assignment
	var state, reason string
	err := s.write(ctx, func(tx *sql.Tx) error {
		var saved []byte
		err := tx.QueryRow(`SELECT fingerprint,state,reason FROM attention_wakes WHERE source=? AND event_id=?`, r.Source, r.EventID).Scan(&saved, &state, &reason)
		if err == nil {
			if !bytes.Equal(saved, fp[:]) {
				return protocol.ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		state, reason = "held", "not_authorized"
		var phase, source, repository, scope string
		var strength domain.Strength
		var epoch int64
		var valid bool
		err = tx.QueryRow(`SELECT t.phase,m.source,m.repository,m.scope,m.strength,t.epoch,
 m.status='valid' AND t.pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold)
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=?`, r.TicketID).Scan(&phase, &source, &repository, &scope, &strength, &epoch, &valid)
		if err != nil {
			return err
		}
		if valid && (phase == "blocked" || phase == "failed") {
			allowed := false
			switch r.Kind {
			case "human_input":
				e, eErr := attentionEvent(ctx, tx, r.TriggerID, r.TicketID)
				if eErr != nil && !errors.Is(eErr, protocol.ErrDenied) {
					return eErr
				}
				if eErr == nil && r.Actor.Human() && r.Actor.ID == e.AuthorID && r.Source == e.Key.Source && r.EventID == e.Key.EventID {
					if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND trigger_id=? AND consumed_by IS NULL)`, r.TicketID, r.TriggerID).Scan(&allowed); err != nil {
						return err
					}
				}
			case "manual_retry":
				var owner string
				var rev int64
				err = tx.QueryRow(`SELECT owner,revision FROM control_rules ORDER BY revision DESC LIMIT 1`).Scan(&owner, &rev)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				pRev, p, pErr := currentPolicy(ctx, tx)
				if pErr != nil {
					return pErr
				}
				allowed = r.Source == "ctl" && r.Actor.Human() && r.Actor.ID == owner && r.GrantRev == rev && rev > 0 && r.PolicyRev == pRev &&
					p.Enabled && p.Source == source && p.Repository == repository && p.Scope == scope && p.MaxStrength >= strength
			case "cleared":
				c := r.Cleared.Call
				a := c.Assignment
				if r.Source == "executor" && c.TicketID == r.TicketID && r.Cleared.Verdict == "passed" && digestPattern.MatchString(r.Cleared.DataDigest) {
					var active bool
					if err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments a JOIN workspace_bindings b ON b.ticket_id=a.ticket_id
 JOIN attention_blocks h ON h.ticket_id=a.ticket_id AND h.attempt_id=a.attempt_id
 WHERE a.ticket_id=? AND a.assignment_id=? AND a.attempt_id=? AND a.epoch=? AND h.epoch=? AND h.resource=?
 AND b.workspace_id=? AND b.base_ref=? AND b.target=? AND a.session_ref=? AND a.runner_id=? AND a.slot=?)`,
						r.TicketID, a.AssignmentID, a.AttemptID, a.Epoch, epoch, c.Operation.ID, a.Workspace.ID, a.Workspace.Base, a.Workspace.Target, a.Placement.SessionRef, a.Placement.RunnerID, a.Placement.Slot).Scan(&active); err != nil {
						return err
					}
					if active {
						err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls c JOIN questions q ON q.ticket_id=c.ticket_id AND q.resource=c.operation_id
 WHERE c.ticket_id=? AND c.call_id=? AND c.attempt_id=? AND c.instruction_rev=? AND c.result_ref=? AND c.state='completed' AND q.state='open')`,
							r.TicketID, c.CallID, a.AttemptID, a.Instruction, r.Cleared.Ref()).Scan(&allowed)
						if err != nil {
							return err
						}
					}
				}
			}
			if allowed {
				reason, err = s.holdReason(ctx, tx, r.TicketID)
				if err != nil {
					return err
				}
				if reason == "" {
					{
						var used int
						next.TicketID = r.TicketID
						err = tx.QueryRow(`SELECT t.epoch,m.strength,m.repository,m.scope,b.workspace_id,b.base_ref,b.target,a.session_ref,a.runner_id,
 (SELECT count(*) FROM assignments WHERE state='active' AND slot='ordinary' AND ticket_id<>t.id)
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN workspace_bindings b ON b.ticket_id=t.id
 JOIN assignments a ON a.ticket_id=t.id WHERE t.id=? ORDER BY a.epoch DESC LIMIT 1`, r.TicketID).
							Scan(&next.Epoch, &next.Strength, &next.Workspace.Repository, &next.Workspace.Scope, &next.Workspace.ID, &next.Workspace.Base, &next.Workspace.Target, &next.Placement.SessionRef, &next.Placement.RunnerID, &used)
						if err != nil {
							return err
						}
						if next.Placement.SessionRef != "" {
							if used >= limit {
								reason = "slot_busy"
							} else {
								next.Placement.Slot = "ordinary"
							}
						}
						if reason == "" {
							if _, err = tx.Exec(`UPDATE assignments SET state='interrupted' WHERE ticket_id=? AND state='active'`, r.TicketID); err != nil {
								return err
							}
							if _, err = tx.Exec(`UPDATE tickets SET phase='reconciling' WHERE id=?`, r.TicketID); err != nil {
								return err
							}
							err = startAttempt(tx, &next, domain.Reconciling)
						}
					}
					if err == nil && reason == "" && r.Kind == "cleared" {
						_, err = tx.Exec(`UPDATE questions SET state='answered' WHERE ticket_id=? AND resource=? AND state='open'`, r.TicketID, r.Cleared.Call.Operation.ID)
					}
					if err != nil {
						return err
					}
					if reason == "" {
						state = "continued"
					} else {
						next = protocol.Assignment{}
					}
				}
			}
		}
		_, err = tx.Exec(`INSERT INTO attention_wakes VALUES(?,?,?,?,?,?)`, r.Source, r.EventID, fp[:], r.TicketID, state, reason)
		return err
	})
	if err != nil {
		return protocol.Assignment{}, "", err
	}
	return next, state, nil
}
