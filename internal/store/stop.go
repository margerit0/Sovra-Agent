package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// SQLite 写锁忙时也必须能留下阻断标志。私有账本目录内的空文件只含工单号，
// 不能作授权或成功回执。即使在提交前进程退出，重开也只能待核对。
const holdPrefix = "pending-stop-"

func holdStop(tx *sql.Tx, id int64) error {
	_, err := tx.Exec("UPDATE mandates SET status='stop_pending' WHERE status='valid' AND id=(SELECT mandate_id FROM tickets WHERE id=?)", id)
	return err
}

func (s *Store) loadStopHolds(tx *sql.Tx) error {
	s.pendingStops = make(map[int64]bool)
	entries, err := os.ReadDir(filepath.Dir(s.lock.Name()))
	if err != nil {
		return err
	}
	for _, e := range entries {
		value, ok := strings.CutPrefix(e.Name(), holdPrefix)
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(value, 10, 64)
		if err != nil || id <= 0 || !e.Type().IsRegular() {
			return errLocation
		}
		if err = holdStop(tx, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) sealStop(id int64, path string) error {
	s.pendingStops[id] = true
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || linked(info) || !privateFile(path, info) {
			return errLocation
		}
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}

// Stop 在同单接收边界内核权。优先取得写通道后不允许许可、策略或业务交接
// 插入两次核对之间。失败保留单独阻断，只有持久决定可回答 stopped。
func (s *Store) Stop(ctx context.Context, c domain.Control) (ControlDecision, error) {
	if s.snapshotID != "" {
		return ControlDecision{}, ErrRestoring
	}
	if !c.KeyValid() || c.Action != "stop" {
		return ControlDecision{}, protocol.ErrDenied
	}
	f := s.fence(c.Ticket)
	f.Lock()
	defer f.Unlock()
	s.priority.Lock()
	defer s.priority.Unlock()
	prior, err := controlReceipt(ctx, s.reader, c)
	if err == nil {
		return prior, nil
	}
	conflict := errors.Is(err, protocol.ErrConflict)
	if !conflict && !errors.Is(err, sql.ErrNoRows) {
		return ControlDecision{}, err
	}
	var path string
	if !conflict {
		d, err := evaluateControl(ctx, s.reader, c)
		if err != nil {
			return ControlDecision{}, err
		}
		if d.State == "authorized" {
			path = filepath.Join(filepath.Dir(s.lock.Name()), holdPrefix+strconv.FormatInt(c.Ticket, 10))
			if err = s.sealStop(c.Ticket, path); err != nil {
				return ControlDecision{}, errors.Join(protocol.ErrUnknown, err)
			}
		}
	}
	var d ControlDecision
	err = s.commit(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = decideControl(ctx, tx, c, func(tx *sql.Tx) (string, error) {
			if path == "" {
				return "", protocol.ErrDenied
			}
			return "stopped", withdraw(tx, c.Ticket)
		})
		return err
	}, nil)
	if err != nil {
		return ControlDecision{}, errors.Join(protocol.ErrUnknown, err)
	}
	if path != "" && d.State == "stopped" {
		delete(s.pendingStops, c.Ticket)
		// 提交后即使清理中断，重开只对仍有效的授权设置阻断。
		if err = os.Remove(path); err != nil {
			return ControlDecision{}, errors.Join(protocol.ErrUnknown, err)
		}
	}
	return d, nil
}

func withdraw(tx *sql.Tx, id int64) error {
	var mandate int64
	err := tx.QueryRow(`UPDATE tickets SET phase='stopped',epoch=epoch+1,pause_id='',paused_by=''
 WHERE id=? AND phase NOT IN ('closed','stopped') RETURNING mandate_id`, id).Scan(&mandate)
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE mandates SET status='withdrawn' WHERE id=?", mandate); err != nil {
		return err
	}
	// 不把已发送、发送未明或已启动的动作改记为未执行。
	for _, q := range []string{
		`INSERT INTO stop_calls(call_id,normal) SELECT c.call_id,
 CASE b.cancellation WHEN 'acknowledged' THEN 'received' WHEN 'requested' THEN 'unknown' ELSE 'none' END
 FROM tool_calls c LEFT JOIN background_checks b USING(call_id)
 WHERE c.ticket_id=? AND c.state IN ('running','unconfirmed','dispatching','unknown')`,
		"UPDATE assignments SET state='revoked' WHERE ticket_id=? AND state='active'",
		"UPDATE local_receipts SET state='cancelled' WHERE ticket_id=? AND state='recorded'",
		"UPDATE tool_calls SET state='cancelled' WHERE ticket_id=? AND state IN ('planned','queued','recorded')",
		"UPDATE confirmation_intents SET state='cancelled' WHERE ticket_id=? AND state IN ('pending','queued')",
		"UPDATE outbox SET state='cancelled',reason='withdrawn',revision=revision+1 WHERE ticket_id=? AND state IN ('pending','held') AND attempted=0",
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	return nil
}
