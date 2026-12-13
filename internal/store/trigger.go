package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
)

var (
	ErrConflict = errors.New("同一事件的内容已变化，已隔离")
	ErrPosition = errors.New("来源位置不连续或已用于其他事件")
)

type Receipt struct {
	Entry
	Replay bool
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// v1 固定字段顺序，避免依赖 Go 结构体的字段名；投递位置不属于事件内容。
func fingerprint(e domain.Event) ([sha256.Size]byte, error) {
	b, err := json.Marshal([]any{1, e.Key.Source, e.Key.Repository, e.Key.EventID, e.Thread, e.Kind, e.AuthorID, e.AuthorKind, e.Scope, e.Strength, e.Body})
	return sha256.Sum256(b), err
}

func loadEvent(ctx context.Context, db rowReader, id int64) (domain.Event, error) {
	var e domain.Event
	var saved []byte
	err := db.QueryRowContext(ctx, `SELECT source,repository,event_id,thread,kind,author_id,author_kind,scope,strength,body,fingerprint
 FROM triggers WHERE id=?`, id).Scan(&e.Key.Source, &e.Key.Repository, &e.Key.EventID, &e.Thread, &e.Kind, &e.AuthorID, &e.AuthorKind, &e.Scope, &e.Strength, &e.Body, &saved)
	if err != nil {
		return domain.Event{}, err
	}
	digest, err := fingerprint(e)
	if err != nil || !bytes.Equal(saved, digest[:]) || e.Validate() != nil {
		return domain.Event{}, errors.New("来源记录不完整")
	}
	return e, nil
}

func cursor(ctx context.Context, db rowReader, source, repo string) (int64, error) {
	var pos int64
	err := db.QueryRowContext(ctx, "SELECT position FROM source_cursors WHERE source=? AND repository=?", source, repo).Scan(&pos)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return pos, err
}

func (s *Store) Cursor(ctx context.Context, source, repo string) (int64, error) {
	return cursor(ctx, s.reader, source, repo)
}

// Record 的 position 是接入端在来源和仓库内从 1 起连续分配的补收位置，不是 GitHub ID。
// 冲突也要先提交审计，再返回 ErrConflict；绝不把原事件的回执交给冲突载荷。
func (s *Store) Record(ctx context.Context, e domain.Event, position int64) (Receipt, error) {
	if position < 1 {
		return Receipt{}, ErrPosition
	}
	if err := e.Validate(); err != nil {
		return Receipt{}, err
	}
	digest, err := fingerprint(e)
	if err != nil {
		return Receipt{}, err
	}
	var r Receipt
	var conflict bool
	err = s.write(ctx, func(tx *sql.Tx) error {
		var writeErr error
		r, conflict, writeErr = recordEvent(ctx, tx, e, position, digest)
		return writeErr
	})
	if err != nil {
		return Receipt{}, err
	}
	if conflict {
		return Receipt{}, ErrConflict
	}
	return r, nil
}

// 位置 0 仅由整页补收使用：为新事实连续分配位置，重扫旧页不消耗位置。
// 冲突单独返回，以便先提交审计，再由外层向调用者报告 ErrConflict。
func recordEvent(ctx context.Context, tx *sql.Tx, e domain.Event, position int64, digest [32]byte) (Receipt, bool, error) {
	k := e.Key
	r := Receipt{Entry: Entry{Key: k}}
	var conflict, seenConflict bool
	last, err := cursor(ctx, tx, k.Source, k.Repository)
	if err != nil {
		return r, conflict, err
	}
	auto := position == 0
	if auto {
		position = last + 1
	}
	if position < 1 || position-last > 1 {
		return r, false, ErrPosition
	}
	var saved []byte
	err = tx.QueryRowContext(ctx, `SELECT id,state,reason,fingerprint FROM triggers WHERE source=? AND repository=? AND event_id=?`, k.Source, k.Repository, k.EventID).Scan(&r.ID, &r.State, &r.Reason, &saved)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if position <= last {
			return r, false, ErrPosition
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO triggers(source,repository,event_id,thread,kind,author_id,author_kind,scope,strength,body,fingerprint,position)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?) RETURNING id,state`, k.Source, k.Repository, k.EventID, e.Thread, e.Kind, e.AuthorID, e.AuthorKind, e.Scope, e.Strength, e.Body, digest[:], position).Scan(&r.ID, &r.State)
	case err != nil:
		return r, conflict, err
	case !bytes.Equal(saved, digest[:]):
		conflict = true
		var result sql.Result
		result, err = tx.ExecContext(ctx, `INSERT INTO trigger_conflicts(trigger_id,fingerprint,position,reason) VALUES(?,?,?,'payload_changed')
 ON CONFLICT(trigger_id,fingerprint) DO NOTHING`, r.ID, digest[:], position)
		if err == nil && auto {
			n, e := result.RowsAffected()
			if e != nil {
				return r, conflict, e
			}
			seenConflict = n == 0
		}
	default:
		r.Replay = true
	}
	if err != nil || position <= last || auto && (r.Replay || seenConflict) {
		return r, conflict, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO source_cursors(source,repository,position) VALUES(?,?,?)
 ON CONFLICT(source,repository) DO UPDATE SET position=excluded.position`, k.Source, k.Repository, position)
	return r, conflict, err
}
