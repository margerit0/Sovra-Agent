// Package store 管理单个活动 Engine 的本机账本。外部操作不能放入写事务。
package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"embed"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"

	"sovra/internal/domain"
)

const busyMS = 500
const ledger = "engine.sqlite"

var ErrActive = errors.New("已有活动 Engine")

//go:embed migrations/*.sql
var migrations embed.FS

type Store struct {
	retention             retentionWorker
	links                 deviceLinks
	writer, reader        *sql.DB
	lock                  *os.File
	lifecycle             sync.RWMutex
	closed                bool
	outlets               sync.RWMutex
	sourceGate            sync.RWMutex
	priority              sync.RWMutex   // 控制写入优先于后到的普通业务
	pendingStops          map[int64]bool // 受 priority 保护，落账未明时只阻断本单
	fences                sync.Map       // ticket_id -> *sync.Mutex
	switchBacks           sync.Map       // 原手动请求串行；不阻塞撤权和其他请求
	origin, snapshotID    string         // Open 后不变；非空 snapshotID 的库永远不是活动写者
	beginWait, busyWrites atomic.Int64
}

func Open(ctx context.Context, loc Location) (*Store, error) {
	lock, err := loc.acquire()
	if err != nil {
		return nil, err
	}
	s := &Store{lock: lock}
	s.retention.start = time.Now()
	ok := false
	defer func() {
		if !ok {
			s.Close()
		}
	}()
	path := filepath.Join(loc.Dir, ledger)
	if err = checkLedgerDir(loc.Dir); err != nil {
		return nil, err
	}
	// 先以私有权限创建主库，避免 SQLite 的默认模式被日志文件继承。
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = f.Close(); err != nil {
		return nil, err
	}
	if s.writer, err = openPool(ctx, path, false); err != nil {
		return nil, err
	}
	if err = s.transact(ctx, func(tx *sql.Tx) error {
		if err := migrate(tx); err != nil {
			return err
		}
		var role string
		if err := tx.QueryRow("SELECT origin,role,snapshot_id FROM ledger_identity WHERE singleton=1").Scan(&s.origin, &role, &s.snapshotID); err != nil {
			return err
		}
		if role != "active" && role != "restored" {
			return ErrRestoring
		}
		if role == "active" {
			if _, err := tx.Exec("UPDATE device_connections SET state='closed' WHERE state='online'"); err != nil {
				return err
			}
			if err := s.loadStopHolds(tx); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE provider_sends SET state='unknown',reason='outcome_unknown' WHERE state='sending'"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE provider_switches SET state='paused',reason='switch_interrupted' WHERE state='checking'"); err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE attention_retries SET state='unknown' WHERE state='running'"); err != nil {
				return err
			}
		}
		if err := checkContinuity(tx); err != nil {
			return err
		}
		if err := interruptWorkers(tx); err != nil {
			return err
		}
		return invalidateRunning(tx, "engine_restarted")
	}); err != nil {
		return nil, fmt.Errorf("迁移账本: %w", err)
	}
	if s.reader, err = openPool(ctx, path, true); err != nil {
		return nil, err
	}
	if err = s.startRetention(ctx); err != nil {
		return nil, err
	}
	ok = true
	return s, nil
}

func (s *Store) Close() error {
	if s.retention.cancel != nil {
		s.retention.cancel()
		<-s.retention.done
	}
	s.links.Lock()
	defer s.links.Unlock()
	s.links.drop("")
	s.outlets.Lock()
	defer s.outlets.Unlock()
	s.priority.Lock()
	defer s.priority.Unlock()
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	var err error
	for _, db := range []*sql.DB{s.reader, s.writer} {
		if db != nil {
			err = errors.Join(err, db.Close())
		}
	}
	return errors.Join(err, s.lock.Close())
}

func connectionURL(path string, readOnly bool) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	q := url.Values{"_busy_timeout": {strconv.Itoa(busyMS)}, "_foreign_keys": {"1"}, "_synchronous": {"FULL"}}
	if readOnly {
		q.Set("mode", "ro")
		q.Set("_query_only", "1")
	} else {
		q.Set("_query_only", "0")
		q.Set("_journal_mode", "WAL")
		q.Set("_txlock", "immediate")
	}
	return (&url.URL{Scheme: "file", Path: p, RawQuery: q.Encode()}).String()
}

func openPool(ctx context.Context, path string, readOnly bool) (*sql.DB, error) {
	base, err := sqlite.NewConnector(connectionURL(path, readOnly))
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(checkedConnector{base, readOnly})
	db.SetMaxOpenConns(1)
	if readOnly {
		db.SetMaxOpenConns(4)
	}
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

// 包括掉线后池内补建的物理连接。不能仅在第一次 Open 后查询一次 PRAGMA。
type checkedConnector struct {
	driver.Connector
	readOnly bool
}

func (c checkedConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	if err = checkSettings(ctx, conn.(driver.QueryerContext), c.readOnly); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func checkSettings(ctx context.Context, conn driver.QueryerContext, readOnly bool) error {
	ro := int64(0)
	if readOnly {
		ro = 1
	}
	for query, want := range map[string]driver.Value{
		"PRAGMA journal_mode": "wal", "PRAGMA synchronous": int64(2), "PRAGMA foreign_keys": int64(1),
		"PRAGMA busy_timeout": int64(busyMS), "PRAGMA query_only": ro, "SELECT sqlite_version()": nil,
	} {
		rows, err := conn.QueryContext(ctx, query, nil)
		if err != nil {
			return err
		}
		var row [1]driver.Value
		if err = errors.Join(rows.Next(row[:]), rows.Close()); err != nil {
			return err
		}
		if want == nil {
			v, _ := row[0].(string)
			if !walFixed(v) {
				return errors.New("未确认 SQLite WAL-reset 修复")
			}
		} else if row[0] != want {
			return fmt.Errorf("账本连接配置不符: %s", query)
		}
	}
	return nil
}

// 仅接受上游 3.51.3 及以后版本，不推断早期发行版是否回移了修复。
func walFixed(v string) bool {
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return false
	}
	var n [3]int
	for i, s := range parts {
		x, err := strconv.Atoi(s)
		if err != nil || x < 0 {
			return false
		}
		n[i] = x
	}
	return n[0] > 3 || n[0] == 3 && (n[1] > 51 || n[1] == 51 && n[2] >= 3)
}

func migrate(tx *sql.Tx) error {
	files, err := migrations.ReadDir("migrations")
	if err != nil {
		return err
	}
	var current int
	if err = tx.QueryRow("PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current < 0 || current > len(files) {
		return fmt.Errorf("不支持账本版本 %d", current)
	}
	for i, f := range files {
		if !strings.HasPrefix(f.Name(), fmt.Sprintf("%03d_", i+1)) {
			return errors.New("迁移序号不连续")
		}
		if i < current {
			continue
		}
		script, err := migrations.ReadFile("migrations/" + f.Name())
		if err != nil {
			return err
		}
		if _, err = tx.Exec(string(script)); err != nil {
			return fmt.Errorf("迁移 %s：%w", f.Name(), err)
		}
		if _, err = tx.Exec(fmt.Sprintf("PRAGMA user_version=%d", i+1)); err != nil {
			return err
		}
	}
	// 重建父表会留下延迟检查计数，先核对所有实际外键，再结束延迟。
	// foreign_keys 从未关闭；任何缺失旧引用都让本次迁移整体回滚。
	rows, err := tx.Query("PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	broken := rows.Next()
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if broken {
		return errors.New("账本迁移后存在无效外键")
	}
	_, err = tx.Exec("PRAGMA defer_foreign_keys=OFF")
	return err
}

func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.snapshotID != "" {
		return ErrRestoring
	}
	return s.transact(ctx, fn)
}

// transact 只供启库、隔离核对以及经过恢复保护的 write 使用。
func (s *Store) transact(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.transactThen(ctx, fn, nil)
}

// 单写连接归还前只允许有界、同步的隔离接收。事务先提交，提交失败绝不交接。
// 独占活动 Engine 和单写连接共同保证其他控制写入不能插在提交和接收之间。
func (s *Store) transactThen(ctx context.Context, fn func(*sql.Tx) error, receive func()) error {
	s.priority.RLock()
	defer s.priority.RUnlock()
	return s.commit(ctx, fn, receive)
}

func (s *Store) commit(ctx context.Context, fn func(*sql.Tx) error, receive func()) error {
	s.lifecycle.RLock()
	defer s.lifecycle.RUnlock()
	if s.closed {
		return errors.New("账本已关闭")
	}
	conn, err := s.writer.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	start := time.Now()
	tx, err := conn.BeginTx(ctx, nil)
	s.beginWait.Add(int64(time.Since(start)))
	if err != nil {
		var e *sqlite.Error
		if errors.As(err, &e) && e.Code()&255 == 5 {
			s.busyWrites.Add(1)
		}
		return err
	}
	defer tx.Rollback()
	for ticket := range s.pendingStops {
		if err = holdStop(tx, ticket); err != nil {
			return err
		}
	}
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil && receive != nil {
		receive()
	}
	return err
}

type Entry struct {
	ID            int64
	Key           domain.EventKey
	State, Reason string
}

// History 只读一页审计摘要；返回前释放快照，结果不能作为后续授权。
func (s *Store) History(ctx context.Context, after int64, limit int) ([]Entry, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, errors.New("分页参数无效")
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT id,source,repository,event_id,state,reason FROM triggers WHERE id>? ORDER BY id LIMIT ?`, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []Entry
	for rows.Next() {
		var e Entry
		if err = rows.Scan(&e.ID, &e.Key.Source, &e.Key.Repository, &e.Key.EventID, &e.State, &e.Reason); err != nil {
			return nil, err
		}
		page = append(page, e)
	}
	return page, rows.Err()
}
