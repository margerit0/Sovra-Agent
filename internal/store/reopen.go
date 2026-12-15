package store

import (
	"context"
	"database/sql"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// 只有原来源、对话和范围命中仍有效的正常结单时才做复核。
// 返回 done=false 时仍由普通 Gate 处理，切版及重投复用同一 Trigger。
func reopen(ctx context.Context, tx *sql.Tx, id, rev int64, p domain.Policy, e domain.Event) (Outcome, bool, error) {
	if e.Kind == domain.Replacement {
		var linked bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM intent_links WHERE trigger_id=? AND kind='replace')`, id).Scan(&linked)
		if err != nil {
			return Outcome{}, false, err
		}
		if !linked {
			return Outcome{}, false, protocol.ErrDenied
		}
		return Outcome{}, false, nil
	}
	if e.Kind != domain.ReviewReopened && (e.AuthorKind != domain.Human || e.AuthorID == p.AgentID || e.Kind != domain.Comment && e.Kind != domain.Request) {
		return Outcome{}, false, nil
	}
	var ticket, epoch int64
	var m mandateBasis
	err := tx.QueryRow(`SELECT t.id,t.epoch,m.source,m.repository,r.thread,m.requester,m.scope,m.basis,m.rule_id,m.strength
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id
 WHERE t.phase='closed' AND m.status='valid' AND m.source=? AND m.repository=? AND r.thread=? AND m.scope=?`,
		e.Key.Source, e.Key.Repository, e.Thread, e.Scope).Scan(&ticket, &epoch, &m.source, &m.repository, &m.thread, &m.requester, &m.scope, &m.basis, &m.rule, &m.strength)
	if errors.Is(err, sql.ErrNoRows) {
		return Outcome{}, false, nil
	}
	if err != nil {
		return Outcome{}, false, err
	}
	record := func(state string) error {
		_, err := tx.Exec("INSERT INTO reopen_checks VALUES(?,?,?,?,?)", id, ticket, rev, epoch, state)
		return err
	}
	if e.Kind == domain.ReviewReopened {
		if !p.Watches(m.thread) || p.Source != m.source || p.Repository != m.repository {
			return Outcome{}, false, nil
		}
		if err = record("tracking"); err != nil {
			return Outcome{}, false, err
		}
		o, err := decide(ctx, tx, id, rev, "", "follow_up", "tracking_only")
		return o, true, err
	}
	if !m.valid(p) {
		if _, err = tx.Exec("UPDATE mandates SET status='revoked' WHERE id=(SELECT mandate_id FROM tickets WHERE id=?)", ticket); err != nil {
			return Outcome{}, false, err
		}
		if _, err = tx.Exec("UPDATE tickets SET epoch=epoch+1 WHERE id=?", ticket); err != nil {
			return Outcome{}, false, err
		}
		epoch++
		if err = cancelUnsent(tx, ticket, true); err != nil {
			return Outcome{}, false, err
		}
		return Outcome{}, false, record("revoked")
	}
	if domain.Gate(p, e, domain.History{Owned: true}).Route != domain.FollowUp {
		return Outcome{}, false, nil
	}
	if e.Strength > m.strength {
		o, err := decide(ctx, tx, id, rev, "", "denied", "mandate_strength")
		return o, true, err
	}
	// 已完成的尝试保持 ended。只进入待核对阶段，实际派工仍经 Recover。
	err = tx.QueryRow(`UPDATE tickets SET phase='reconciling',epoch=epoch+1,instruction_rev=instruction_rev+1
 WHERE id=? AND phase='closed' AND pause_id='' RETURNING epoch`, ticket).Scan(&epoch)
	if err != nil {
		return Outcome{}, false, err
	}
	if err = record("resumed"); err != nil {
		return Outcome{}, false, err
	}
	if err = cancelUnsent(tx, ticket, false); err != nil {
		return Outcome{}, false, err
	}
	o, err := decide(ctx, tx, id, rev, "", "follow_up", "owned_thread")
	if err == nil && o.TicketID != ticket {
		err = protocol.ErrDenied
	}
	return o, true, err
}

func (s *Store) ReopenedTicket(ctx context.Context, trigger int64) (int64, int64, error) {
	var id, epoch int64
	err := s.reader.QueryRowContext(ctx, `SELECT t.id,x.epoch FROM reopen_checks x JOIN tickets t ON t.id=x.ticket_id
 JOIN worker_inputs i ON i.trigger_id=x.trigger_id AND i.ticket_id=t.id
 WHERE x.trigger_id=? AND x.state='resumed' AND t.epoch=x.epoch AND i.consumed_by IS NULL`, trigger).Scan(&id, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		err = protocol.ErrConsumed
	}
	return id, epoch, err
}

// 只取消未发送的旧成果。接收结果未知时保留地址、修订和回执窗口。
func cancelUnsent(tx *sql.Tx, ticket int64, revoked bool) error {
	_, err := tx.Exec(`UPDATE outbox SET state='cancelled',reason='reopen_check',revision=revision+1
 WHERE ticket_id=? AND (? OR kind IN ('delivery','failure')) AND attempted=0 AND state IN ('pending','held')`, ticket, revoked)
	return err
}
