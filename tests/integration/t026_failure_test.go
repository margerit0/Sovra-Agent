package integration_test

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/store"
	"sovra/tests/processfixture"
)

// 钩子仅在 TestMain 注册一次；并发安全的精确临时路径表限制故障归属。
// 不改变生产 Location、SQLite 配置或真实磁盘的容量。
var t026Limits = struct {
	sync.Mutex
	pages map[string]int64
}{pages: map[string]int64{}}

func t026RegisterFaults() {
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		parsed, err := url.Parse(dsn)
		if err != nil {
			return nil
		}
		path := parsed.Path
		if runtime.GOOS == "windows" && len(path) > 2 && path[0] == '/' && path[2] == ':' {
			path = path[1:]
		}
		t026Limits.Lock()
		pages := t026Limits.pages[filepath.Clean(filepath.FromSlash(path))]
		t026Limits.Unlock()
		if pages == 0 {
			return nil
		}
		_, err = conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA max_page_count=%d", pages), []driver.NamedValue{})
		return err
	})
}

func t026Reopen(t *testing.T, j *controlJourney) {
	t.Helper()
	must(t, j.x.s.Close())
	j.x.s = start(t, j.x.loc)
	q, err := engine.NewScheduler(j.x.s, 1)
	must(t, err)
	j.api.Scheduler = q
}

func TestF03T026StopFailures(t *testing.T) {
	for _, entry := range []string{"ctl", "conversation"} {
		for _, fault := range []string{"sql-abort", "sqlite-full", "busy", "seal"} {
			t.Run(entry+"/"+fault, func(t *testing.T) {
				j := newControlJourney(t)
				t.Cleanup(func() { t026SQLProof(t, j.x.loc) })
				message := j.messageID(t, "永久停止这张工单", "t026-stop")
				db := j.x.db(t)
				if fault == "sql-abort" {
					_, err := db.Exec(`CREATE TRIGGER t026_abort AFTER INSERT ON control_events WHEN new.action='stop' BEGIN SELECT RAISE(ABORT,'t026-abort'); END`)
					must(t, err)
				} else if fault == "sqlite-full" {
					_, err := db.Exec(`CREATE TABLE t026_ballast(data BLOB); CREATE TRIGGER t026_full AFTER INSERT ON control_events WHEN new.action='stop' BEGIN INSERT INTO t026_ballast VALUES(zeroblob(2097152)); END`)
					must(t, err)
					var pages int64
					must(t, db.QueryRow("PRAGMA page_count").Scan(&pages))
					path := filepath.Join(j.x.loc.Dir, "engine.sqlite")
					t026Limits.Lock()
					t026Limits.pages[path] = pages
					t026Limits.Unlock()
					t.Cleanup(func() { t026Limits.Lock(); delete(t026Limits.pages, path); t026Limits.Unlock() })
					t026Reopen(t, j)
					t.Logf("仅本例账本 max_page_count=%d；2 MiB 临时触发器，不填满真实磁盘", pages)
				} else if fault == "busy" {
					_, err := db.Exec("BEGIN IMMEDIATE")
					must(t, err)
				} else {
					must(t, os.Mkdir(filepath.Join(j.x.loc.Dir, "pending-stop-1"), 0700))
				}
				err := t026ApplyStop(t, j, entry, message)
				if err == nil {
					t.Fatal("故障被报成停止成功", fault)
				}
				t.Logf("原入口错误: %v", err)
				if fault == "busy" {
					_, rollback := db.Exec("ROLLBACK")
					must(t, rollback)
				}
				count(t, db, "control_events WHERE decision='stopped'", 0)
				count(t, db, "tickets WHERE phase='stopped'", 0)
				peer := b16FinalPeer(t, "normal", j.dir)
				must(t, j.model.ConnectSyntheticPipe(peer.input, peer.output))
				channel := &b16BoundaryChannel{ledger: j.x.s, peer: peer}
				attempt := func() {
					_ = j.x.s.DispatchLocal(t.Context(), j.edit, t026Workspace(j, peer))
					_, _ = engine.Send(t.Context(), j.x.s, j.dispatch, j.model)
					_, _ = (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: channel}).Deliver(t.Context(), j.reply.Key, time.Now())
				}
				attempt()
				t026ReceiverCounts(t, peer, j, map[string]int{})
				if fault == "seal" {
					must(t, j.x.s.Close())
					if next, err := store.Open(t.Context(), j.x.loc); err == nil {
						_ = next.Close()
						t.Fatal("无法持久封单的损坏现场仍被打开")
					}
					return
				}
				t026Reopen(t, j)
				channel.ledger = j.x.s
				for range 3 {
					attempt()
				}
				t026ReceiverCounts(t, peer, j, map[string]int{})
				count(t, inspect(t, j.x.loc), "control_events WHERE decision='stopped'", 0)
				count(t, inspect(t, j.x.loc), "mandates WHERE status='stop_pending'", 1)
			})
		}
		for _, mode := range []string{"before", "after"} {
			t.Run(entry+"/crash-"+mode, func(t *testing.T) {
				j := newControlJourney(t)
				t.Cleanup(func() { t026SQLProof(t, j.x.loc) })
				message := j.messageID(t, "永久停止这张工单", "t026-stop")
				must(t, j.x.s.Close())
				executable, err := os.Executable()
				must(t, err)
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, executable, "-test.run=^$")
				processfixture.ConfigureCommand(cmd)
				cmd.Env = []string{"SOVRA_T026_CRASH_ROOT=" + j.x.loc.Dir, "SOVRA_T026_CRASH_ENTRY=" + entry, "SOVRA_T026_CRASH_MODE=" + mode,
					"SOVRA_T026_CRASH_TRIGGER=" + strconv.FormatInt(message.TriggerID, 10), "PATH=", "SystemRoot=" + os.Getenv("SystemRoot")}
				output, err := cmd.CombinedOutput()
				var status *exec.ExitError
				wantCode := 91
				if mode == "after" {
					wantCode = 92
				}
				if !errors.As(err, &status) || status.ExitCode() != wantCode {
					t.Fatal("原生退出码不符", err, string(output))
				}
				j.x.s = start(t, j.x.loc)
				want := 0
				if mode == "after" {
					want = 1
				}
				count(t, inspect(t, j.x.loc), "control_events WHERE decision='stopped'", want)
				if _, err := j.x.s.Assign(t.Context(), 1, stopWorkspace("after-crash")); err == nil {
					t.Fatal("提交未知或已停止后重启复活")
				}
				t.Logf("独占宿主 PID=%d 原生退出=%d，重开持久停止=%d；没有重发", cmd.Process.Pid, status.ExitCode(), want)
			})
		}
	}
	t.Run("conversation/unauthorized-busy", func(t *testing.T) {
		j := newControlJourney(t)
		i := issue()
		i.Kind, i.EventID, i.Body = domain.Comment, "unauthorized-stop", "永久停止这张工单"
		trigger := record(t, j.x.s, i, 2).ID
		request := stopRequest(1)
		request.Source, request.Repository, request.Thread, request.EventID, request.Direct = i.Source, i.Repository, "42", i.EventID, false
		request.Actor.ID = i.Author.ID // 原请求人未取得永久停止权限。
		db := j.x.db(t)
		_, err := db.Exec("BEGIN IMMEDIATE")
		must(t, err)
		_, err = (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), engine.Intervention{TriggerID: trigger, Control: request})
		if err == nil {
			t.Fatal("锁失败无权请求未拒绝")
		}
		_, err = db.Exec("ROLLBACK")
		must(t, err)
		if _, err := os.Lstat(filepath.Join(j.x.loc.Dir, "pending-stop-1")); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("无权请求留下了阻断标志", err)
		}
		peer := b16FinalPeer(t, "normal", j.dir)
		must(t, j.model.ConnectSyntheticPipe(peer.input, peer.output))
		channel := &b16BoundaryChannel{ledger: j.x.s, peer: peer}
		_ = j.x.s.DispatchLocal(t.Context(), j.edit, t026Workspace(j, peer))
		_, _ = engine.Send(t.Context(), j.x.s, j.dispatch, j.model)
		_, _ = (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: channel}).Deliver(t.Context(), j.reply.Key, time.Now())
		t026ReceiverCounts(t, peer, j, map[string]int{"workspace": 1, "model": 1, "channel": 1})
	})
}

func t026SQLProof(t *testing.T, loc store.Location) {
	t.Helper()
	root := os.Getenv("SOVRA_T026_RUN_ROOT")
	if root == "" {
		return
	}
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite")+"?_query_only=1")
	if err != nil {
		t.Error(err)
		return
	}
	defer db.Close()
	var version string
	if err = db.QueryRow("SELECT sqlite_version()").Scan(&version); err != nil {
		t.Error(err)
		return
	}
	rows, err := db.Query("SELECT coalesce(sql,'') FROM sqlite_master ORDER BY type,name")
	if err != nil {
		t.Error(err)
		return
	}
	var schema []string
	for rows.Next() {
		var statement string
		if err = rows.Scan(&statement); err != nil {
			t.Error(err)
			break
		}
		schema = append(schema, statement)
	}
	rows.Close()
	counts := map[string]int{}
	for _, from := range []string{"control_events WHERE decision='stopped'", "mandates WHERE status='withdrawn'", "mandates WHERE status='stop_pending'", "tickets WHERE phase='stopped'"} {
		var n int
		if err = db.QueryRow("SELECT count(*) FROM " + from).Scan(&n); err != nil {
			t.Error(err)
		}
		counts[from] = n
	}
	proof := map[string]any{"case": t.Name(), "source": loc.Dir, "sqlite": version, "schema": schema,
		"schema_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(schema, "\n")))), "counts": counts, "wall_ns": time.Now().UnixNano()}
	raw, err := json.MarshalIndent(proof, "", "  ")
	if err != nil {
		t.Error(err)
		return
	}
	dir := filepath.Join(root, "evidence", "cases")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Error(err)
		return
	}
	path := filepath.Join(dir, "sql-"+rand.Text()+".json")
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Error(err)
		return
	}
	t.Logf("原 SQLite/version/schema/事务计数证据: %s", path)
}

// 固定的独占宿主在 API 返回后立即退出，不伪造中途事务已提交。
// before 是真实写锁失败、尚无提交；after 是已持久提交、尚未交付父回执。
func t026CrashMain() {
	root := os.Getenv("SOVRA_T026_CRASH_ROOT")
	if root == "" {
		return
	}
	ctx := context.Background()
	s, err := store.Open(ctx, store.Location{Dir: root})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(93)
	}
	c := stopRequest(1)
	c.EventID = "t026-stop"
	if os.Getenv("SOVRA_T026_CRASH_ENTRY") == "conversation" {
		c.Source, c.Repository, c.Thread, c.Direct = issue().Source, issue().Repository, "42", false
	}
	trigger, _ := strconv.ParseInt(os.Getenv("SOVRA_T026_CRASH_TRIGGER"), 10, 64)
	before := os.Getenv("SOVRA_T026_CRASH_MODE") == "before"
	if before {
		db, err := sql.Open("sqlite", filepath.Join(root, "engine.sqlite"))
		if err != nil {
			os.Exit(93)
		}
		if _, err = db.Exec("BEGIN IMMEDIATE"); err != nil {
			os.Exit(93)
		}
	}
	if c.Direct {
		err = (engine.Intent{Ledger: s}).Direct(ctx, engine.Intervention{Control: c})
	} else {
		_, err = (engine.Intent{Ledger: s}).Apply(ctx, engine.Intervention{Control: c, TriggerID: trigger})
	}
	if before {
		if err == nil {
			os.Exit(93)
		}
		fmt.Fprintln(os.Stderr, "原停止提交失败:", err)
		os.Exit(91)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(93)
	}
	os.Exit(92)
}
