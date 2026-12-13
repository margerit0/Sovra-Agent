package integration_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

func fresh(t *testing.T, name string) store.Location {
	return store.Location{Dir: filepath.Join(t.TempDir(), name)}
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func queued(t *testing.T, s *store.Store) (int64, store.Reply) {
	t.Helper()
	ctx := t.Context()
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, issue(), 1).ID)
	must(t, err)
	must(t, (engine.Router{Ledger: s}).Sync(ctx))
	replies, err := s.Replies(ctx, o.TicketID)
	must(t, err)
	return o.TicketID, replies[0]
}

// 不能让一份备份经普通 Open、重开恢复库、旧发送许可或绕过 IssueFlow 复活旧授权。
func TestRestoreOlderThanStopAndReceipt(t *testing.T) {
	ctx := t.Context()
	_, live := setup(t)
	id, r := queued(t, live)
	now := time.Unix(1000, 0)
	prior, ok, err := live.CheckDelivery(ctx, r.Key, now)
	if err != nil || !ok {
		t.Fatal(prior, err)
	}
	snap, dst := fresh(t, "快照 #1"), fresh(t, "恢复 #1")
	must(t, live.Backup(ctx, snap))
	if s, err := store.Open(ctx, snap); err == nil {
		s.Close()
		t.Fatal("普通 Open 激活备份")
	}
	sent := 0
	_, err = live.ResolveDelivery(ctx, prior, now, store.Resolution{State: "sending"}, func() store.Resolution { sent++; return store.Resolution{State: "sent", ReceiptID: "receipt-1"} })
	must(t, err)
	must(t, live.Revoke(ctx, id))
	must(t, store.Restore(ctx, snap, dst))
	binding := protocol.Workspace{ID: "w", Repository: issue().Repository, Scope: issue().Scope, Base: "base", Target: "target"}
	for pass := 0; pass < 2; pass++ {
		s := start(t, dst)
		db := inspect(t, dst)
		count(t, db, "restore_checks WHERE status='unknown' AND ticket_id=0", 4)
		count(t, db, "tickets WHERE phase='queued'", 1)
		if _, err = s.Assign(ctx, id, binding); !errors.Is(err, store.ErrRestoring) {
			t.Fatal("旧副本派工", err)
		}
		if pending, err := s.AwaitingAssignment(ctx, id); pending || !errors.Is(err, store.ErrRestoring) {
			t.Fatal(pending, err)
		}
		if _, query, err := s.CheckDelivery(ctx, r.Key, now); query || !errors.Is(err, store.ErrRestoring) {
			t.Fatal(query, err)
		}
		if _, err = s.ResolveDelivery(ctx, prior, now, store.Resolution{State: "sending"}, func() store.Resolution { sent++; return store.Resolution{State: "sent"} }); !errors.Is(err, store.ErrRestoring) || sent != 1 {
			t.Fatal(sent, err)
		}
		if _, err = s.VisibleReply(ctx, r.Key, r.Destination); !errors.Is(err, store.ErrRestoring) {
			t.Fatal(err)
		}
		if _, _, err = s.BeginEval(ctx, r.TriggerID); !errors.Is(err, store.ErrRestoring) {
			t.Fatal(err)
		}
		if err = (engine.Router{Ledger: s}).Sync(ctx); !errors.Is(err, store.ErrRestoring) {
			t.Fatal(err)
		}
		if pass == 1 {
			_, unrelated := setup(t)
			queued(t, unrelated)
			if err = s.ReconcileRestore(ctx, unrelated); err == nil {
				t.Fatal("不同账本的同号单")
			}
			must(t, s.ReconcileRestore(ctx, live))
			must(t, s.ReconcileRestore(ctx, live))
			count(t, db, "mandates WHERE status='revoked'", 1)
			count(t, db, "tickets WHERE phase='stopped'", 1)
			count(t, db, "outbox WHERE state='sent' AND receipt_id='receipt-1'", 1)
			count(t, db, "restore_checks WHERE kind='charge' AND status='unknown'", 1)
		}
		must(t, db.Close())
		must(t, s.Close())
	}
	s := start(t, dst)
	if err = s.Backup(ctx, fresh(t, "递归")); !errors.Is(err, store.ErrRestoring) {
		t.Fatal(err)
	}
	count(t, inspect(t, dst), "tickets WHERE phase='stopped'", 1)
}

func TestRestoreEvidenceAndLaterCalls(t *testing.T) {
	ctx := t.Context()
	loc, live := setup(t)
	b, report := repair(t, live, sampleRepo(t), "Sign in")
	must(t, (engine.Router{Ledger: live}).Submit(ctx, b, report))
	id := report.Assignment.TicketID
	replies, err := live.Replies(ctx, id)
	must(t, err)
	r := replies[1]
	snap, dst := fresh(t, "快照"), fresh(t, "恢复")
	must(t, live.Backup(ctx, snap))
	files, err := os.ReadDir(snap.Dir)
	must(t, err)
	for _, f := range files {
		if f.IsDir() || f.Name() != "snapshot.sqlite" && f.Name() != "engine.lock" {
			t.Fatal(f.Name())
		}
	}
	// 补丁只存在于原账本的独立证据区；快照后删除不能被推断为获准重新生成。
	paths, err := filepath.Glob(filepath.Join(loc.Dir, "evidence-*", "*.patch"))
	must(t, err)
	must(t, os.Remove(paths[0]))
	must(t, store.Restore(ctx, snap, dst))
	s := start(t, dst)
	must(t, s.ReconcileRestore(ctx, live))
	if data, err := s.Patch(ctx, r.Key, r.Destination); len(data) != 0 || !errors.Is(err, store.ErrRestoring) {
		t.Fatal(len(data), err)
	}
	db := inspect(t, dst)
	count(t, db, "reports WHERE status='ready'", 1)
	count(t, db, "restore_checks WHERE kind='evidence' AND status='missing'", 1)
	count(t, db, "restore_checks WHERE kind='call' AND status='completed'", 5)
	count(t, db, "restore_checks WHERE kind='reply' AND status='unknown'", 2)
	count(t, db, "restore_checks WHERE kind='cleanup' AND status='unknown'", 1)
	sid, checks, err := s.RestoreChecks(ctx, 0)
	must(t, err)
	if sid == "" || len(checks) != 13 {
		t.Fatal(sid, checks)
	}
	cleanup := store.RestoreCheck{Kind: "evidence", TicketID: id, Subject: r.Version, Status: "purged", Proof: "purge:1"}
	charge := store.RestoreCheck{Kind: "charge", TicketID: id, Subject: "request:1", Status: "pending", Proof: "reservation:1"}
	if s.NoteRestoreFact(ctx, "wrong", cleanup) == nil {
		t.Fatal("串用快照")
	}
	for _, bad := range []store.RestoreCheck{
		{Kind: "evidence", TicketID: id, Subject: protocol.Digest(nil), Status: "purged", Proof: "purge:1"},
		{Kind: "charge", TicketID: id + 1, Subject: "request:1", Status: "settled", Proof: "bill:1"},
		{Kind: "charge", TicketID: id, Subject: "all", Status: "clear", Proof: "ok"},
	} {
		if s.NoteRestoreFact(ctx, sid, bad) == nil {
			t.Fatal(bad)
		}
	}
	must(t, s.NoteRestoreFact(ctx, sid, charge))
	must(t, s.NoteRestoreFact(ctx, sid, cleanup))
	must(t, s.Close())
	s = start(t, dst)
	must(t, s.ReconcileRestore(ctx, live))
	count(t, db, "restore_checks WHERE kind='charge' AND status='pending'", 1)
	count(t, db, "restore_checks WHERE kind='evidence' AND status='purged'", 1)
	charge.Status, charge.Proof = "settled", "bill:1"
	must(t, s.NoteRestoreFact(ctx, sid, charge))
	must(t, s.NoteRestoreFact(ctx, sid, charge))
	count(t, db, "restore_checks WHERE kind='charge' AND status='settled'", 1)
	count(t, db, "restore_checks WHERE ticket_id=0 AND status='unknown'", 4)
	if _, ok, err := s.CheckDelivery(ctx, replies[0].Key, time.Now()); ok || !errors.Is(err, store.ErrRestoring) {
		t.Fatal("单条凭据不能解锁", err)
	}
}

func TestRestoreRegisteredNotExecuted(t *testing.T) {
	ctx := t.Context()
	_, live := setup(t)
	id, _ := queued(t, live)
	w, err := engine.Assign(ctx, live, id, protocol.Workspace{ID: "w", Repository: issue().Repository, Scope: issue().Scope, Base: "b", Target: "v"})
	must(t, err)
	call, err := w.Plan(ctx, protocol.Operation{ID: "read", Action: protocol.Read, Expected: "b"})
	must(t, err)
	ack, err := w.Claim(ctx, "msg", call)
	must(t, err)
	snap, dst := fresh(t, "调用前"), fresh(t, "调用后")
	must(t, live.Backup(ctx, snap))
	must(t, w.Execute(ctx, ack, func() (string, error) { return "result-ref", nil }))
	must(t, store.Restore(ctx, snap, dst))
	s := start(t, dst)
	if err = s.RecordLocal(ctx, ack); !errors.Is(err, store.ErrRestoring) {
		t.Fatal(err)
	}
	if err = s.DispatchLocal(ctx, ack, func() (string, error) { t.Fatal("重复执行"); return "", nil }); !errors.Is(err, store.ErrRestoring) {
		t.Fatal(err)
	}
	if err = s.CommitReport(ctx, store.Report{Assignment: w.Assignment()}, nil, nil); !errors.Is(err, store.ErrRestoring) {
		t.Fatal(err)
	}
	must(t, s.ReconcileRestore(ctx, live))
	count(t, inspect(t, dst), "restore_checks WHERE kind='call' AND status='completed' AND proof='result-ref'", 1)
	if state, err := s.CallState(ctx, call.CallID); err != nil || state != "completed" {
		t.Fatal(state, err)
	}
}

func TestRestoreDoesNotInventMissingWork(t *testing.T) {
	ctx := t.Context()
	_, live := setup(t)
	snap, dst := fresh(t, "空账本"), fresh(t, "恢复")
	must(t, live.Backup(ctx, snap))
	id, _ := queued(t, live)
	must(t, live.Revoke(ctx, id))
	must(t, store.Restore(ctx, snap, dst))
	s := start(t, dst)
	must(t, s.ReconcileRestore(ctx, live))
	db := inspect(t, dst)
	count(t, db, "tickets", 0)
	count(t, db, "restore_checks WHERE kind='mandate' AND status='revoked'", 1)
	count(t, db, "restore_checks WHERE kind='reply' AND status='unknown'", 1)
	event, err := issue().Event()
	must(t, err)
	if _, err = s.Record(ctx, event, 1); !errors.Is(err, store.ErrRestoring) {
		t.Fatal("不能借旧游标重新建单", err)
	}
}

func TestRestoreRejectsUnsafeTargets(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	snap := fresh(t, "快照")
	if err := s.Backup(ctx, loc); err == nil {
		t.Fatal("覆盖活动库")
	}
	bad := fresh(t, "excluded")
	bad.ExcludedRoots = []string{bad.Dir}
	if err := s.Backup(ctx, bad); err == nil {
		t.Fatal("绕过路径检查")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	partial := fresh(t, "中断快照")
	if err := s.Backup(cancelled, partial); err == nil {
		t.Fatal("取消后仍发布")
	}
	if _, err := os.Stat(filepath.Join(partial.Dir, "snapshot.sqlite")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if db, err := store.Open(ctx, partial); err == nil {
		db.Close()
		t.Fatal("部分副本可激活")
	}
	must(t, s.Backup(ctx, snap))
	if err := s.Backup(ctx, snap); err == nil {
		t.Fatal("覆盖快照")
	}
	must(t, s.Close())
	if err := store.Restore(ctx, snap, loc); err == nil {
		t.Fatal("覆盖原库")
	}
	if err := store.Restore(ctx, loc, fresh(t, "误用")); err == nil {
		t.Fatal("非快照")
	}
	must(t, os.Truncate(filepath.Join(snap.Dir, "snapshot.sqlite"), 512))
	if err := store.Restore(ctx, snap, fresh(t, "损坏")); err == nil {
		t.Fatal("接受截断副本")
	}
}

func TestRestoreWALAndContention(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	db := inspect(t, loc)
	read, err := db.BeginTx(ctx, nil)
	must(t, err)
	defer read.Rollback()
	var n int
	must(t, read.QueryRow("SELECT count(*) FROM triggers").Scan(&n))
	id, _ := queued(t, s)
	pinned, err := s.Checkpoint(ctx)
	must(t, err)
	if pinned.WALBytes <= 0 || pinned.Frames <= pinned.Copied {
		t.Fatal(pinned)
	}
	other, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	must(t, err)
	defer other.Close()
	lock, err := other.Conn(ctx)
	must(t, err)
	defer lock.Close()
	_, err = lock.ExecContext(ctx, "BEGIN IMMEDIATE; UPDATE tickets SET phase='stopped'")
	must(t, err)
	snap, dst := fresh(t, "WAL 快照"), fresh(t, "恢复 WAL")
	must(t, s.Backup(ctx, snap))
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			var busy *sqlite.Error
			if err := s.Revoke(ctx, id); !errors.As(err, &busy) || busy.Code() != 5 {
				t.Error(err)
			}
		})
	}
	// 与撤权使用不同的仲裁锁，争用单写连接。
	wg.Go(func() {
		e, _ := issue().Event()
		var busy *sqlite.Error
		if _, err := s.Record(ctx, e, 1); !errors.As(err, &busy) || busy.Code() != 5 {
			t.Error(err)
		}
	})
	wg.Wait()
	_, err = lock.ExecContext(ctx, "ROLLBACK")
	must(t, err)
	startStop := time.Now()
	must(t, s.Revoke(ctx, id))
	t.Logf("解除争用后撤权提交耗时 %s", time.Since(startStop))
	must(t, read.Rollback())
	done, err := s.Checkpoint(ctx)
	must(t, err)
	t.Logf("长读 %+v；释放后 %+v", pinned, done)
	if done.Frames != done.Copied || done.QueueWait <= 0 || done.BeginWait < time.Second || done.BusyWrites < 3 {
		t.Fatal(done)
	}
	must(t, store.Restore(ctx, snap, dst))
	restored := start(t, dst)
	count(t, inspect(t, dst), "tickets WHERE phase='queued'", 1)
	if got, err := restored.Cursor(ctx, "main", "owner/demo"); err != nil || got != 1 {
		t.Fatal(got, err)
	}
}
