package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"modernc.org/sqlite"
)

var ErrRestoring = errors.New("旧快照尚有未核清事实，禁止派工与外发")

const snapshotFile = "snapshot.sqlite"
const staging = "building.sqlite"

// 临时库即使在标记前崩溃也不能被误作普通重启；不接管失败的目标目录。
func checkLedgerDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := strings.ToLower(e.Name())
		if strings.HasPrefix(name, snapshotFile) || strings.HasPrefix(name, staging) {
			return ErrRestoring
		}
	}
	return nil
}

// Backup 从独立读连接建立 SQLite 在线快照。只读数据库页，不枚举证据目录。
func (s *Store) Backup(ctx context.Context, dst Location) error {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if s.closed || s.snapshotID != "" {
		return ErrRestoring
	}
	return publish(ctx, s.reader, dst, snapshotFile)
}

// Restore 只能把已封存的快照还原到新的隔离目录，不修改原快照或替换运行库。
func Restore(ctx context.Context, src, dst Location) error {
	lock, err := src.acquire()
	if err != nil {
		return err
	}
	defer lock.Close()
	path := filepath.Join(src.Dir, snapshotFile)
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(src.Dir)
	if err != nil {
		return err
	}
	if len(entries) != 2 || !info.Mode().IsRegular() || linked(info) || !privateFile(path, info) {
		return errLocation
	}
	db, err := sql.Open("sqlite", connectionURL(path, true))
	if err != nil {
		return err
	}
	defer db.Close()
	return publish(ctx, db, dst, ledger)
}

// 目标必须为空且持有独占锁。只有完整性校验、角色变更和关闭成功后才公开最终文件名。
func publish(ctx context.Context, source *sql.DB, dst Location, name string) error {
	lock, err := dst.acquire()
	if err != nil {
		return err
	}
	defer lock.Close()
	entries, err := os.ReadDir(dst.Dir)
	if err != nil {
		return err
	}
	if len(entries) != 1 || entries[0].Name() != "engine.lock" {
		return errLocation
	}
	path := filepath.Join(dst.Dir, staging)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = copyPages(ctx, source, path); err != nil {
		return fmt.Errorf("SQLite 快照: %w", err)
	}
	if err = seal(ctx, path, name); err != nil {
		return fmt.Errorf("封存快照: %w", err)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return os.Rename(path, filepath.Join(dst.Dir, name))
}

func copyPages(ctx context.Context, db *sql.DB, path string) error {
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Raw(func(raw any) (err error) {
		driver, ok := raw.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("账本驱动不支持在线快照")
		}
		b, err := driver.NewBackup(connectionURL(path, false))
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, b.Finish()) }()
		for more := true; more; {
			if err = ctx.Err(); err != nil {
				return err
			}
			more, err = b.Step(128)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func seal(ctx context.Context, path, name string) (err error) {
	db, err := openPool(ctx, path, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	// 只对私有临时库切回回滚日志。标记须随主文件一起发布，不能留在旁路 WAL。
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var mode, check string
	if err = conn.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil {
		return err
	}
	if mode != "delete" {
		return errors.New("快照仍依赖 WAL")
	}
	if err = conn.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("快照完整性校验失败")
	}
	var invalid bool
	if err = conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_check)").Scan(&invalid); err != nil {
		return err
	}
	if invalid {
		return errors.New("快照引用不完整")
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id string
	if name == snapshotFile {
		err = tx.QueryRow(`UPDATE ledger_identity SET role='snapshot',snapshot_id=? WHERE role='active' RETURNING snapshot_id`, rand.Text()).Scan(&id)
	} else {
		err = tx.QueryRow(`UPDATE ledger_identity SET role='restored' WHERE role='snapshot' RETURNING snapshot_id`).Scan(&id)
		if err == nil {
			if err = migrate(tx); err == nil {
				_, err = tx.Exec(restoreInventory)
			}
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// CheckpointReport 的队列与 BEGIN IMMEDIATE 耗时为本进程累计值；后者包含获取锁的开销，
// 不是 SQLite 内部精确休眠时长。Frames/Copied 是本次 PASSIVE 返回的总帧和已回写帧。
type CheckpointReport struct {
	QueueWait, BeginWait         time.Duration
	Queued, BusyWrites, WALBytes int64
	Busy, Frames, Copied         int
}

func (s *Store) Checkpoint(ctx context.Context) (CheckpointReport, error) {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	var r CheckpointReport
	err := s.writer.QueryRowContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)").Scan(&r.Busy, &r.Frames, &r.Copied)
	if err != nil {
		return r, err
	}
	st := s.writer.Stats()
	r.Queued, r.QueueWait = st.WaitCount, st.WaitDuration
	r.BeginWait = time.Duration(s.beginWait.Load())
	r.BusyWrites = s.busyWrites.Load()
	info, err := os.Stat(filepath.Join(filepath.Dir(s.lock.Name()), ledger+"-wal"))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	r.WALBytes = info.Size()
	return r, nil
}
