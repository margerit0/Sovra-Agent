package store

import (
	"context"
	"database/sql"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// SourceRevision 只读检查受信接入配置；不能当成随后的提交或发送许可。
func (s *Store) SourceRevision(ctx context.Context, p domain.Policy) (int64, error) {
	if s.snapshotID != "" {
		return 0, ErrRestoring
	}
	rev, cur, err := currentPolicy(ctx, s.reader)
	if err != nil {
		return 0, err
	}
	if cur != p || !cur.Enabled {
		return 0, protocol.ErrDenied
	}
	return rev, nil
}

type SourcePage struct{ Page, Revision int64 }

func sourcePage(ctx context.Context, db rowReader, p domain.Policy, feed string) (SourcePage, error) {
	var pos SourcePage
	err := db.QueryRowContext(ctx, "SELECT page,revision FROM source_pages WHERE source=? AND repository=? AND feed=?", p.Source, p.Repository, feed).Scan(&pos.Page, &pos.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return SourcePage{Page: 1}, nil
	}
	return pos, err
}
func (s *Store) SourcePage(ctx context.Context, p domain.Policy, feed string) (SourcePage, error) {
	return sourcePage(ctx, s.reader, p, feed)
}

// CommitPage 在同一事务内复核规则和页版本，提交事件、冲突审计、连续位置与下页。
// 重叠扫描不能向前跳页；末页回到起点，以便下一轮补收期间移动或新增的对象。
func (s *Store) CommitPage(ctx context.Context, p domain.Policy, rev int64, feed string, prior SourcePage, more bool, events []domain.Event) error {
	if feed == "" || len(events) > 100 {
		return ErrPosition
	}
	digests := make([][32]byte, len(events))
	for i, e := range events {
		if e.Key.Source != p.Source || e.Key.Repository != p.Repository || e.Scope != p.Scope || e.Strength > p.MaxStrength {
			return protocol.ErrDenied
		}
		if err := e.Validate(); err != nil {
			return err
		}
		var err error
		if digests[i], err = fingerprint(e); err != nil {
			return err
		}
	}
	conflict := false
	err := s.write(ctx, func(tx *sql.Tx) error {
		version, cur, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		if !cur.Enabled || cur != p || version != rev {
			return ErrStale
		}
		pos, err := sourcePage(ctx, tx, p, feed)
		if err != nil {
			return err
		}
		if pos != prior {
			return ErrPosition
		}
		for i, e := range events {
			_, changed, err := recordEvent(ctx, tx, e, 0, digests[i])
			if err != nil {
				return err
			}
			conflict = conflict || changed
		}
		next := int64(1)
		if more {
			next = pos.Page + 1
		}
		_, err = tx.Exec(`INSERT INTO source_pages VALUES(?,?,?,?,?) ON CONFLICT(source,repository,feed) DO UPDATE SET page=excluded.page,revision=excluded.revision`, p.Source, p.Repository, feed, next, pos.Revision+1)
		return err
	})
	if err == nil && conflict {
		return ErrConflict
	}
	return err
}

// WorkInput 仅把已接单且仍可派工的原输入交回 Engine。重扫页、消息自称身份和
// 调用方提供的工单号都不能改变它。实际派工仍由 Assign 的新事务仲裁。
func (s *Store) WorkInput(ctx context.Context, ticket, trigger int64) (domain.Event, error) {
	var e domain.Event
	err := s.write(ctx, func(tx *sql.Tx) error {
		var valid bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id
   JOIN decisions d ON d.id=m.decision_id WHERE t.id=? AND d.trigger_id=? AND d.state='accepted'
   AND t.phase='queued' AND m.status='valid')`, ticket, trigger).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return protocol.ErrDenied
		}
		_, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		e, err = loadEvent(ctx, tx, trigger)
		if err != nil {
			return err
		}
		if domain.Gate(p, e, domain.History{}).Route != domain.Assess {
			return protocol.ErrDenied
		}
		return nil
	})
	if err != nil {
		return domain.Event{}, err
	}
	return e, nil
}
