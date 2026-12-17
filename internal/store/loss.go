package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"time"

	"sovra/internal/protocol"
)

type Loss struct {
	ID, Generation, DetectedAt, GraceSeconds, DueAt int64
	Device, Reason, State                           string
}

type RoleKey struct {
	Ref   string
	Epoch int64
}

type Continuation struct {
	Loss
	RoleKey
	Status, Decision string
	Next             int64
}

func loadLoss(tx *sql.Tx, id int64) (Loss, error) {
	var l Loss
	err := tx.QueryRow("SELECT loss_id,device_id,generation,reason,detected_at,grace_s,due_at,state FROM losses WHERE loss_id=?", id).Scan(&l.ID, &l.Device, &l.Generation, &l.Reason, &l.DetectedAt, &l.GraceSeconds, &l.DueAt, &l.State)
	return l, err
}

// DetectLoss 核当前控制代次和已登记的通知。心跳超时仍可接收同代迟到的休眠证据。
func validGrace(now time.Time, grace int64) bool {
	if now.IsZero() || grace < 0 || grace > int64((1<<63-1)/time.Second) {
		return false
	}
	nanos := now.UnixNano()
	return now.Equal(time.Unix(0, nanos)) && (nanos <= 0 || int64(time.Duration(grace)*time.Second) <= (1<<63-1)-nanos)
}

func (s *Store) DetectLoss(ctx context.Context, id string, gen int64, now time.Time, timeout time.Duration, grace int64, roles []RoleKey) (Loss, error) {
	var l Loss
	if len(roles) == 0 || gen <= 0 || timeout <= 0 || !validGrace(now, grace) {
		return l, protocol.ErrDenied
	}
	err := s.write(ctx, func(tx *sql.Tx) error {
		var reason, state string
		var last int64
		if err := tx.QueryRow(`SELECT state,observed_at,COALESCE((SELECT json_extract(body,'$.reason') FROM control_messages
 WHERE device_id=c.device_id AND generation=c.generation AND direction='runner' AND kind='offline_notice'
 ORDER BY rowid LIMIT 1),'lost') FROM device_connections c WHERE device_id=? AND generation=?`, id, gen).Scan(&state, &last, &reason); err != nil {
			return err
		}
		due := now.UnixNano()
		if reason == "lost" {
			if state != "closed" && last > now.Add(-timeout).UnixNano() {
				return protocol.ErrDenied
			}
			due = now.Add(time.Duration(grace) * time.Second).UnixNano()
		}
		var key int64
		err := tx.QueryRow(`INSERT INTO losses(device_id,generation,reason,detected_at,grace_s,due_at,state)
 VALUES(?,?,?,?,?,?,CASE WHEN ?<=? THEN 'due' ELSE 'suspect' END)
 ON CONFLICT(device_id,generation) DO UPDATE SET due_at=min(due_at,excluded.due_at),
 reason=excluded.reason,state='due' WHERE state='suspect' AND excluded.reason<>'lost' AND excluded.detected_at>=detected_at
 RETURNING loss_id`, id, gen, reason, now.UnixNano(), grace, due, due, now.UnixNano()).Scan(&key)
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.QueryRow("SELECT loss_id FROM losses WHERE device_id=? AND generation=?", id, gen).Scan(&key)
		}
		if err != nil {
			return err
		}
		l, err = loadLoss(tx, key)
		if err != nil {
			return err
		}
		if l.State == "recovered" {
			return protocol.ErrDenied
		}
		for _, r := range roles {
			if r.Ref == "" || r.Epoch <= 0 {
				return protocol.ErrDenied
			}
			if _, err = tx.Exec("INSERT INTO continuations(loss_id,role_ref,prior_epoch,state,next_epoch,decision_ref) VALUES(?,?,?,'pending',NULL,?) ON CONFLICT(loss_id,role_ref,prior_epoch) DO NOTHING", key, r.Ref, r.Epoch, rand.Text()); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return Loss{}, err
	}
	return l, nil
}

type Deadline struct {
	LossID int64
	RoleKey
	At time.Time
	// 由 Engine 同步原会话和输入后提供新注册代次。握手不提供该值。
	RestoredGeneration int64
	Hold               bool
}

func resolveLoss(tx *sql.Tx, d Deadline) (Continuation, error) {
	l, err := loadLoss(tx, d.LossID)
	c := Continuation{Loss: l, RoleKey: d.RoleKey}
	if err != nil {
		return c, err
	}
	err = tx.QueryRow("SELECT state,decision_ref,coalesce(next_epoch,0) FROM continuations WHERE loss_id=? AND role_ref=? AND prior_epoch=?", l.ID, d.Ref, d.Epoch).Scan(&c.Status, &c.Decision, &c.Next)
	if err != nil || c.Status != "pending" {
		return c, err
	}
	var gen int64
	var online, paused bool
	err = tx.QueryRow(`SELECT generation,state='online' AND disabled_at IS NULL AND c.trust_rev=v.trust_rev,
 EXISTS(SELECT 1 FROM global_hold) FROM device_connections c JOIN devices v USING(device_id) WHERE device_id=?`, l.Device).Scan(&gen, &online, &paused)
	if err != nil {
		return c, err
	}
	switch {
	case d.Hold || paused:
		c.Status = "held"
	case d.RestoredGeneration > l.Generation && d.RestoredGeneration == gen && online:
		c.Status = "cancelled"
	case gen == l.Generation && d.At.UnixNano() >= l.DueAt:
		c.Status = "waiting_capacity"
		c.State = "due"
	default:
		return c, nil
	}
	if _, err = tx.Exec("UPDATE continuations SET state=? WHERE decision_ref=? AND state='pending'", c.Status, c.Decision); err != nil {
		return c, err
	}
	if c.Status == "cancelled" {
		var pending bool
		if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM continuations WHERE loss_id=? AND state IN ('pending','waiting_capacity','assigned'))", l.ID).Scan(&pending); err != nil {
			return c, err
		}
		if !pending {
			c.State = "recovered"
		}
	}
	_, err = tx.Exec("UPDATE losses SET state=? WHERE loss_id=?", c.State, l.ID)
	return c, err
}

// 仲裁只决定是否应交接，不能据此启动会话或执行操作。
func (s *Store) ResolveLoss(ctx context.Context, d Deadline) (Continuation, error) {
	var c Continuation
	err := s.write(ctx, func(tx *sql.Tx) error {
		var tracked bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM role_sessions WHERE role_ref=? AND epoch=?)", d.Ref, d.Epoch).Scan(&tracked); err != nil {
			return err
		}
		if tracked {
			return protocol.ErrDenied
		}
		var err error
		c, err = resolveLoss(tx, d)
		return err
	})
	if err != nil {
		return Continuation{}, err
	}
	return c, nil
}
