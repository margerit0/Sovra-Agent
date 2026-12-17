package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/provider"
)

var ErrEvidencePurged = errors.New("evidence_purged")

type retentionWorker struct {
	start  time.Time
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
}

// 同一次运行中，较早达到期限的时钟决定拒读。两个时钟均跨过期限才能物理删除。
func retentionBounds(start, now time.Time) (int64, int64) {
	return evidenceWindow(now.UnixMilli(), start.Add(now.Sub(start)).UnixMilli())
}

func evidenceWindow(wall, elapsed int64) (int64, int64) {
	return min(wall, elapsed), max(wall, elapsed)
}

// SetEvidenceDays 只由已核实的维护者调用。空项目表示全局，零天移除该层设置。
func (s *Store) SetEvidenceDays(ctx context.Context, project string, days int) error {
	if _, err := provider.ManagementActor(ctx); err != nil {
		return err
	}
	if strings.TrimSpace(project) != project || strings.ContainsAny(project, "\x00\n\r") || days < 0 || int64(days) > (1<<63-1-time.Now().UnixMilli())/86400000 {
		return ErrEvidence
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		scope := "global"
		if project != "" {
			scope = "project"
		}
		_, err := tx.Exec("INSERT INTO evidence_retention(scope,scope_ref,days) VALUES(?,?,nullif(?,0))", scope, project, days)
		return err
	})
}

// ClearEvidence 和自动清理共用持久拒读与删除重试。提前清理只接受已结束工单。
func (s *Store) ClearEvidence(ctx context.Context, ticket int64) error {
	if _, err := provider.ManagementActor(ctx); err != nil {
		return err
	}
	if ticket <= 0 {
		return ErrEvidence
	}
	return s.purge(ctx, ticket)
}
func (s *Store) SweepEvidence(ctx context.Context) error { return s.purge(ctx, 0) }

func (s *Store) expireEvidence(ctx context.Context, tx *sql.Tx, ticket int64) error {
	_, latest := retentionBounds(s.retention.start, time.Now())
	_, err := tx.ExecContext(ctx, `UPDATE cloud_evidence SET state='inaccessible',reason='elapsed'
 WHERE state='available' AND expires_at<=? AND (?=0 OR ticket_id=?)`, latest, ticket, ticket)
	return err
}

func (s *Store) purge(ctx context.Context, ticket int64) error {
	return s.purgeEvidence(ctx, ticket, true)
}

// 管理请求重投只重试已失效的正文，不重新标记后来产生的证据。
func (s *Store) purgeEvidence(ctx context.Context, ticket int64, mark bool) error {
	s.retention.mu.Lock()
	defer s.retention.mu.Unlock()
	type pending struct {
		ticket int64
		key    string
	}
	var bodies []pending
	err := s.write(ctx, func(tx *sql.Tx) error {
		if ticket != 0 && mark {
			var one int
			if err := tx.QueryRow("SELECT 1 FROM tickets WHERE id=? AND phase IN ('closed','stopped')", ticket).Scan(&one); err != nil {
				return ErrEvidence
			}
			if _, err := tx.Exec("UPDATE cloud_evidence SET state='inaccessible',reason='early' WHERE ticket_id=? AND state<>'purged'", ticket); err != nil {
				return err
			}
		} else if ticket == 0 {
			if err := s.expireEvidence(ctx, tx, 0); err != nil {
				return err
			}
		}
		earliest, _ := retentionBounds(s.retention.start, time.Now())
		rows, err := tx.Query(`SELECT ticket_id,body_ref FROM cloud_evidence WHERE state='inaccessible'
 AND (?=0 OR ticket_id=?) AND (reason='early' OR reason='elapsed' AND expires_at<=?)`, ticket, ticket, earliest)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p pending
			if err = rows.Scan(&p.ticket, &p.key); err != nil {
				return err
			}
			bodies = append(bodies, p)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var failures error
	for _, p := range bodies {
		if ctx.Err() != nil {
			return errors.Join(failures, ctx.Err())
		}
		path, err := s.cloudPath(p.ticket, p.key)
		if err == nil {
			err = removeCloud(path)
		}
		if err == nil {
			err = s.write(ctx, func(tx *sql.Tx) error {
				_, err := tx.Exec("UPDATE cloud_evidence SET state='purged' WHERE ticket_id=? AND body_ref=? AND state='inaccessible'", p.ticket, p.key)
				return err
			})
		}
		if err != nil {
			failures = errors.Join(failures, ErrEvidence)
		}
	}
	return failures
}

// 只删私有常规文件。删除后、登记前中断可按同一引用再次核对。
func removeCloud(path string) error {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || !st.Mode().IsRegular() || linked(st) || !privateFile(path, st) {
		return ErrEvidence
	}
	if err = os.Remove(path); err != nil {
		return ErrEvidence
	}
	if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return ErrEvidence
	}
	return nil
}

// 启动时尚无生产者，才可安全回收先落盘后登记期间中断的文件。
func (s *Store) recoverCloud(ctx context.Context) error {
	dirs, err := os.ReadDir(filepath.Dir(s.lock.Name()))
	if err != nil {
		return err
	}
	for _, item := range dirs {
		if !strings.HasPrefix(item.Name(), "cloud-") {
			continue
		}
		dir := filepath.Join(filepath.Dir(s.lock.Name()), item.Name())
		var ticket int64
		if _, err := fmt.Sscanf(filepath.Base(dir), "cloud-%d", &ticket); err != nil || ticket <= 0 || s.cloudDir(ticket) != dir {
			continue
		}
		if _, err := s.cloudPath(ticket, "probe"); err != nil {
			return err
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			key, ok := strings.CutSuffix(entry.Name(), ".body")
			if !ok || len(key) != 26 || !protocol.ValidRef(key) {
				continue
			}
			var retained bool
			if err = s.reader.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cloud_evidence WHERE ticket_id=? AND body_ref=? AND state<>'purged')", ticket, key).Scan(&retained); err != nil {
				return err
			}
			if !retained && removeCloud(filepath.Join(dir, entry.Name())) != nil {
				return ErrEvidence
			}
		}
	}
	return nil
}

func (s *Store) startRetention(ctx context.Context) error {
	if s.snapshotID != "" {
		return nil
	}
	if err := s.recoverCloud(ctx); err != nil {
		return err
	}
	var pending bool
	if err := s.reader.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM cloud_evidence WHERE state<>'purged')").Scan(&pending); err != nil {
		return err
	}
	if pending {
		// 已到期或此前删除中断的文件在首次定时检查前就重试，失败仍保持拒读。
		_ = s.SweepEvidence(ctx)
	}
	root, cancel := context.WithCancel(context.Background())
	s.retention.cancel = cancel
	s.retention.done = make(chan struct{})
	go func() {
		defer close(s.retention.done)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			select {
			case <-root.Done():
				return
			case <-tick.C:
				// 错误不会撤回拒读状态，下轮按持久记录重试。
				_ = s.SweepEvidence(root)
			}
		}
	}()
	return nil
}
