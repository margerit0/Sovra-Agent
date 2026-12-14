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
	if !p.Valid() || b.ID == "" || b.Base == "" || b.Target == "" || !utf8.ValidString(b.ID) || !utf8.ValidString(b.Base) || !utf8.ValidString(b.Target) {
		return protocol.Assignment{}, protocol.ErrDenied
	}
	a := protocol.Assignment{TicketID: id, Workspace: b, Placement: p}
	err := s.write(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRow(`SELECT m.strength FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN decisions d ON d.id=m.decision_id WHERE t.id=? AND t.phase='queued' AND m.status='valid'
 AND m.repository=? AND m.scope=? AND d.state='accepted'`, id, b.Repository, b.Scope).Scan(&a.Strength)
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
	if !p.Valid() {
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
 WHERE id=? AND phase=? AND epoch=? RETURNING epoch,instruction_rev`, a.TicketID, from, a.Epoch).Scan(&a.Epoch, &a.Instruction)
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
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('dispatching','unknown'))`, a.TicketID).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return protocol.ErrUnknown
	}
	return nil
}
