package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"unicode/utf8"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

func (s *Store) Assign(ctx context.Context, id int64, b protocol.Workspace) (protocol.Assignment, error) {
	return s.AssignAt(ctx, id, b, domain.Placement{})
}

// AssignAt 只供 Engine 首派。工作区一经绑定，换代不能另选目录。
func (s *Store) AssignAt(ctx context.Context, id int64, b protocol.Workspace, p domain.Placement) (protocol.Assignment, error) {
	if !p.Valid() || p.Slot == "human" || b.ID == "" || b.Base == "" || b.Target == "" || !utf8.ValidString(b.ID) || !utf8.ValidString(b.Base) || !utf8.ValidString(b.Target) {
		return protocol.Assignment{}, protocol.ErrDenied
	}
	a := protocol.Assignment{TicketID: id, Workspace: b, Placement: p}
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT m.strength,t.epoch FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN decisions d ON d.id=m.decision_id WHERE t.id=? AND t.phase='queued' AND m.status='valid'
 AND m.repository=? AND m.scope=? AND d.state='accepted'`, id, b.Repository, b.Scope).Scan(&a.Strength, &a.Epoch)
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.ErrDenied
		}
		if err != nil {
			return err
		}
		if _, err = tx.Exec(`INSERT INTO workspace_bindings(ticket_id,workspace_id,base_ref,target) VALUES(?,?,?,?)`, id, b.ID, b.Base, b.Target); err != nil {
			return err
		}
		return startAttempt(tx, &a, domain.Queued)
	})
	if err != nil {
		return protocol.Assignment{}, err
	}
	return a, nil
}

// ReplaceAttempt 仅供 Engine 在仍在执行的工单上交接。与报告、撤权和本机
// 交付按工单串行。旧调用保留原业务键，不因更换执行者重放或推断已退出。
func (s *Store) ReplaceAttempt(ctx context.Context, old protocol.Assignment, p domain.Placement) (protocol.Assignment, error) {
	if !p.Valid() || (p.Slot == "human" && old.Placement.Slot != "human") {
		return protocol.Assignment{}, protocol.ErrDenied
	}
	f := s.fence(old.TicketID)
	f.Lock()
	defer f.Unlock()
	next := old
	next.Placement = p
	err := s.write(ctx, func(tx *sql.Tx) error {
		if err := settledWorker(tx, old); err != nil {
			return err
		}
		if err := endAttempt(tx, old); err != nil {
			return err
		}
		return startAttempt(tx, &next, domain.Running)
	})
	if err != nil {
		return protocol.Assignment{}, err
	}
	return next, nil
}

func startAttempt(tx *sql.Tx, a *protocol.Assignment, from domain.Phase) error {
	err := tx.QueryRow(`UPDATE tickets SET phase='running',epoch=epoch+1
 WHERE id=? AND phase=? AND epoch=? AND pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold) RETURNING epoch,instruction_rev`, a.TicketID, from, a.Epoch).Scan(&a.Epoch, &a.Instruction)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.ErrDenied
	}
	if err != nil {
		return err
	}
	a.AssignmentID, a.AttemptID = rand.Text(), rand.Text()
	_, err = tx.Exec(`INSERT INTO assignments(assignment_id,attempt_id,ticket_id,epoch,state,session_ref,runner_id,slot)
 VALUES(?,?,?,?,'active',?,?,?)`, a.AssignmentID, a.AttemptID, a.TicketID, a.Epoch, a.Placement.SessionRef, a.Placement.RunnerID, a.Placement.Slot)
	return err
}

// 调用方已在同一事务核对当前尝试，必须同时递增工单代次。
func endAttempt(tx *sql.Tx, a protocol.Assignment) error {
	_, err := tx.Exec("UPDATE assignments SET state='ended' WHERE attempt_id=?", a.AttemptID)
	return err
}

func settledWorker(tx *sql.Tx, a protocol.Assignment) error {
	if err := currentWorker(tx, a); err != nil {
		return err
	}
	var blocked bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('dispatching','unknown','running','unconfirmed'))`, a.TicketID).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return protocol.ErrUnknown
	}
	return nil
}

// SetSlot 只调整当前执行者的名额。唯一活动 Engine 的额外名额在同一写事务内复核。
func (s *Store) SetSlot(ctx context.Context, a protocol.Assignment, slot string) error {
	if a.Placement.SessionRef == "" || (slot != "" && slot != "ordinary" && slot != "human") {
		return protocol.ErrDenied
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, a); err != nil {
			return err
		}
		if slot == "" {
			var running bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('dispatching','running'))", a.TicketID).Scan(&running); err != nil {
				return err
			}
			if running {
				return protocol.ErrDenied
			}
		}
		var id string
		err := tx.QueryRow(`UPDATE assignments SET slot=? WHERE attempt_id=? AND
 (?<>'human' OR NOT EXISTS(SELECT 1 FROM assignments WHERE state='active' AND slot='human' AND attempt_id<>?))
 RETURNING attempt_id`, slot, a.AttemptID, slot, a.AttemptID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return protocol.ErrDenied
		}
		return err
	})
}

// ActiveSlots 包括从其他入口首派的尝试，已结束和撤销的尝试不再占位。
func (s *Store) ActiveSlots(ctx context.Context) (map[string]string, error) {
	rows, err := s.reader.QueryContext(ctx, "SELECT attempt_id,slot FROM assignments WHERE state='active'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	slots := map[string]string{}
	for rows.Next() {
		var id, slot string
		if err := rows.Scan(&id, &slot); err != nil {
			return nil, err
		}
		slots[id] = slot
	}
	return slots, rows.Err()
}
