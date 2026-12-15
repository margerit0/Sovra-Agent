package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"sovra/internal/domain"
	"sovra/internal/protocol"
)

type Settings struct {
	Limit  int
	Policy domain.Policy
	Grants []domain.ControlGrant
}

func (s *Store) ControlLimit(ctx context.Context, fallback int) (int, error) {
	var n int
	err := s.reader.QueryRowContext(ctx, "SELECT coalesce((SELECT slots FROM control_limits ORDER BY revision DESC LIMIT 1),?)", fallback).Scan(&n)
	return n, err
}

// 只允许已经登记的维护者更新。工单号 0 仅用于管理决定，与工单共用请求号空间。
func (s *Store) Configure(ctx context.Context, by domain.Principal, id, action string, fp [32]byte, expected int64, in Settings) error {
	if !by.Human() || id == "" || expected < 0 {
		return protocol.ErrDenied
	}
	s.sourceGate.Lock()
	defer s.sourceGate.Unlock()
	var conflict bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		var owner string
		var grants, policy, limit int64
		if err := tx.QueryRow(`SELECT owner,revision,(SELECT max(revision) FROM policy_versions),
 coalesce((SELECT max(revision) FROM control_limits),0) FROM control_rules ORDER BY revision DESC LIMIT 1`).Scan(&owner, &grants, &policy, &limit); err != nil {
			return err
		}
		if by.ID != owner {
			return protocol.ErrDenied
		}
		var prior []byte
		err := tx.QueryRow("SELECT fingerprint FROM control_events WHERE source='ctl' AND event_id=?", id).Scan(&prior)
		if err == nil {
			if bytes.Equal(prior, fp[:]) {
				return nil
			}
			conflict = true
			_, err = tx.Exec("INSERT OR IGNORE INTO control_conflicts VALUES('ctl',?,?)", id, fp[:])
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		state := "configured"
		switch action {
		case "limit":
			if in.Limit < 1 {
				return protocol.ErrDenied
			}
			if expected != limit {
				state = "stale"
			} else if _, err = tx.Exec("INSERT INTO control_limits(slots) VALUES(?)", in.Limit); err != nil {
				return err
			}
		case "policy":
			if policy != expected {
				state = "stale"
			} else if err = replacePolicy(ctx, tx, expected, in.Policy, &policy); err != nil {
				return err
			}
		case "controls":
			if grants != expected {
				state = "stale"
			} else {
				if err = replaceControls(tx, by, expected, in.Grants); err != nil {
					return err
				}
				grants++
			}
		default:
			return protocol.ErrDenied
		}
		_, err = tx.Exec("INSERT INTO control_events VALUES('ctl',?,?,0,?,'','',?,?,?,?, '')", id, by.ID, action, fp[:], policy, grants, state)
		return err
	})
	if err == nil && conflict {
		return protocol.ErrConflict
	}
	return err
}

func (s *Store) Maintainer(ctx context.Context, by domain.Principal) bool {
	var owner string
	return s.snapshotID == "" && by.Human() && s.reader.QueryRowContext(ctx, "SELECT owner FROM control_rules ORDER BY revision DESC LIMIT 1").Scan(&owner) == nil && owner == by.ID
}
