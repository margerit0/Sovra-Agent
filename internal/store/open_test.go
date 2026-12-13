package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"modernc.org/sqlite"
)

func location(t *testing.T) Location {
	return Location{Dir: filepath.Join(t.TempDir(), "受保护 账本 #1")}
}

func mustOpen(t *testing.T, loc Location) *Store {
	t.Helper()
	s, err := Open(t.Context(), loc)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func TestExclusiveEngine(t *testing.T) {
	if dir := os.Getenv("SOVRA_TEST_LOCK"); dir != "" {
		if _, err := Open(t.Context(), Location{Dir: dir}); !errors.Is(err, ErrActive) {
			t.Fatalf("第二进程：%v", err)
		}
		return
	}
	loc := location(t)
	s := mustOpen(t, loc)
	if _, err := Open(t.Context(), loc); !errors.Is(err, ErrActive) {
		t.Fatalf("同进程：%v", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestExclusiveEngine$")
	cmd.Env = append(os.Environ(), "SOVRA_TEST_LOCK="+loc.Dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	mustOpen(t, loc)
}

func TestUnsafeDirectory(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"project", "OneDrive - Demo", "Dropbox", "custom"} {
		parent := filepath.Join(root, name)
		if err := os.Mkdir(parent, 0700); err != nil {
			t.Fatal(err)
		}
		if name == "project" {
			if err := os.WriteFile(filepath.Join(parent, ".git"), nil, 0600); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(parent, "state")
		if _, err := Open(t.Context(), Location{Dir: dir, ExcludedRoots: []string{filepath.Join(root, "custom")}}); err == nil {
			t.Fatal(name)
		}
		if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("拒绝之前不应创建账本目录")
		}
	}
	for _, dir := range []string{"", "relative", `\\network\share\app`, "//server/share/data", root + "/../dirty"} {
		if _, err := Open(t.Context(), Location{Dir: dir}); err == nil {
			t.Fatal(dir)
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err == nil {
		if _, err := Open(t.Context(), Location{Dir: filepath.Join(alias, "state")}); err == nil {
			t.Fatal("拒绝链接")
		}
	}
}

func TestSQLiteSettings(t *testing.T) {
	ctx := t.Context()
	l := location(t)
	s := mustOpen(t, l)
	for _, db := range []*sql.DB{s.writer, s.reader, s.reader} {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		var v, mode string
		var fk, sync, wait, ro int
		for k, dest := range map[string]any{"journal_mode": &mode, "synchronous": &sync, "foreign_keys": &fk, "busy_timeout": &wait, "query_only": &ro} {
			if err = conn.QueryRowContext(ctx, "PRAGMA "+k).Scan(dest); err != nil {
				t.Fatal(err)
			}
		}
		if err = conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&v); err != nil {
			t.Fatal(err)
		}
		t.Logf("SQLite %s journal=%s sync=%d foreign_keys=%d wait=%d query_only=%d", v, mode, sync, fk, wait, ro)
		if !walFixed(v) || mode != "wal" || sync != 2 || fk != 1 || wait != busyMS || (ro == 1) != (db == s.reader) {
			t.Fatal("连接配置错误")
		}
	}
	for _, version := range []string{"", "3.49.1", "3.51.2", "3.51.30-unknown"} {
		if walFixed(version) {
			t.Fatal(version)
		}
	}
	if !walFixed("3.51.3") {
		t.Fatal("修复边界")
	}
	for _, bad := range []string{"_foreign_keys=0", "_synchronous=OFF", "_busy_timeout=0", "_journal_mode=DELETE", "_query_only=1"} {
		key, _, _ := strings.Cut(bad, "=")
		dsn := connectionURL(filepath.Join(t.TempDir(), "bad.db"), false)
		for _, item := range strings.Split(strings.SplitN(dsn, "?", 2)[1], "&") {
			if strings.HasPrefix(item, key+"=") {
				dsn = strings.Replace(dsn, item, bad, 1)
			}
		}
		base, err := sqlite.NewConnector(dsn)
		if err != nil {
			t.Fatal(err)
		}
		db := sql.OpenDB(checkedConnector{base, false})
		if err := db.PingContext(ctx); err == nil {
			t.Error("未阻止", bad)
		}
		db.Close()
	}
}

func TestRollbackAndWALReader(t *testing.T) {
	s := mustOpen(t, location(t))
	ctx := t.Context()
	if _, err := s.writer.Exec("CREATE TABLE probe(n INTEGER)"); err != nil {
		t.Fatal(err)
	}
	put := func(tx *sql.Tx) error { _, err := tx.Exec("INSERT INTO probe VALUES(1)"); return err }
	abort := errors.New("中断")
	if err := s.write(ctx, func(tx *sql.Tx) error {
		if err := put(tx); err != nil {
			return err
		}
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	r, err := s.reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Rollback()
	var n int
	if err = r.QueryRow("SELECT count(*) FROM probe").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err = s.write(ctx, put); err != nil {
		t.Fatal(err)
	}
	if err = r.QueryRow("SELECT count(*) FROM probe").Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if err = s.reader.QueryRow("SELECT count(*) FROM probe").Scan(&n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err = s.reader.Exec("DELETE FROM probe"); err == nil {
		t.Fatal("历史连接不能写")
	}
	if _, err = s.History(ctx, 0, 101); err == nil {
		t.Fatal("分页无上限")
	}
}

func TestMigrationFailure(t *testing.T) {
	l := location(t)
	s := mustOpen(t, l)
	if _, err := s.writer.Exec("PRAGMA user_version=999"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(t.Context(), l); err == nil {
		t.Fatal("不能降级")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	l = location(t)
	if _, err := Open(ctx, l); err == nil {
		t.Fatal("已取消")
	}
	mustOpen(t, l)
}

func TestRejectUnprotectedAndAliasedFiles(t *testing.T) {
	l := location(t)
	if err := os.Mkdir(l.Dir, 0755); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(t.Context(), l); err == nil {
		s.Close()
		t.Fatal("不能接管公共目录")
	}
	l = location(t)
	s := mustOpen(t, l)
	s.Close()
	if err := os.Link(filepath.Join(l.Dir, ledger), filepath.Join(l.Dir, "alias")); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(t.Context(), l); err == nil {
		s.Close()
		t.Fatal("不能通过硬链接共用账本")
	}
}

func TestMigrationAtomic(t *testing.T) {
	l := location(t)
	s := mustOpen(t, l)
	if _, err := s.writer.Exec("DROP TABLE triggers; PRAGMA user_version=0"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if _, err := Open(t.Context(), l); err == nil {
		t.Fatal("重复表应导致迁移失败")
	}
	db, err := openPool(t.Context(), filepath.Join(l.Dir, ledger), true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='triggers'").Scan(&count); err != nil || count != 0 {
		t.Fatal("失败迁移留下部分表", count, err)
	}
}

func TestWriteContention(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	other, err := openPool(ctx, filepath.Join(loc.Dir, ledger), false)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	tx, err := other.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	err = s.write(ctx, func(*sql.Tx) error { t.Fatal("有写锁时不应开始新写事务"); return nil })
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != 5 {
		t.Fatalf("应当有限等待后返回 SQLITE_BUSY，实际 %v", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = s.write(ctx, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
