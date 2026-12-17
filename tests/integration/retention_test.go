package integration_test

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/store"
)

func retentionDB(t *testing.T, x *cloudCase) *sql.DB {
	db, err := sql.Open("sqlite", filepath.Join(x.loc.Dir, "engine.sqlite"))
	must(t, err)
	t.Cleanup(func() { db.Close() })
	return db
}
func TestB13Retention(t *testing.T) {
	for _, days := range []int{7, 14, 30} {
		for _, phase := range []string{"closed", "stopped"} {
			t.Run(fmt.Sprintf("%d-%s", days, phase), func(t *testing.T) {
				x := cloudFixture(t)
				ctx := paidManagement(t)
				must(t, x.save(t, x.r, []byte("synthetic"), true))
				db := retentionDB(t, x)
				if days != 30 {
					must(t, x.s.SetEvidenceDays(ctx, "", 14))
				}
				if days == 7 {
					must(t, x.s.SetEvidenceDays(ctx, issue().Repository, 7))
				}
				if x.s.SetEvidenceDays(t.Context(), "", 1) == nil || x.s.SetEvidenceDays(ctx, "", -1) == nil {
					t.Fatal("untrusted policy")
				}
				if x.s.ClearEvidence(ctx, x.r.TicketID) == nil {
					t.Fatal("active")
				}
				for _, p := range []string{"waiting", "blocked", "queued"} {
					_, err := db.Exec("UPDATE tickets SET phase=?,pause_id='held' WHERE id=?", p, x.r.TicketID)
					must(t, err)
					count(t, db, "cloud_evidence WHERE expires_at IS NULL", 1)
					_, err = db.Exec("UPDATE tickets SET pause_id='' WHERE id=?", x.r.TicketID)
					must(t, err)
					count(t, db, "cloud_evidence WHERE expires_at IS NULL", 1)
				}
				before := time.Now().UnixMilli()
				if phase == "closed" {
					_, err := db.Exec("UPDATE tickets SET phase='closed',epoch=epoch+1 WHERE id=?", x.r.TicketID)
					must(t, err)
				} else {
					req := stopRequest(x.r.TicketID)
					must(t, x.s.SetControls(ctx, req.Actor, 0, nil))
					decision, err := engine.Stop(ctx, x.s, req)
					if err != nil || decision.State != "stopped" {
						t.Fatal(err)
					}
				}
				var end, due int64
				must(t, db.QueryRow("SELECT ended_ms,expires_at FROM cloud_evidence").Scan(&end, &due))
				if due-end != int64(days)*86400000 || end < before-5000 || end > time.Now().UnixMilli()+5000 {
					t.Fatal(end, due)
				}
				must(t, x.s.SetEvidenceDays(ctx, "", 90))
				// 结单时冻结当时生效的规则，后续设置不能改写旧来源。
				var scope, ref string
				var applied, revision int
				must(t, db.QueryRow("SELECT p.scope,p.scope_ref,p.days,p.revision FROM evidence_retention p JOIN cloud_evidence c ON c.policy_revision=p.revision").Scan(&scope, &ref, &applied, &revision))
				expected := map[int]string{7: "project", 14: "global", 30: "default"}[days]
				if scope != expected || applied != days || revision < 1 || days == 7 && ref != issue().Repository || days != 7 && ref != "" {
					t.Fatal(scope, ref, applied, revision)
				}
				b, err := x.cloud.Read(ctx, x.r)
				if phase == "closed" {
					if err != nil || string(b) != "synthetic" {
						t.Fatal(err)
					}
					i := issue()
					i.Kind = domain.Comment
					i.EventID = "follow"
					i.Body = "请复核配置"
					out, err := (engine.Evaluator{Ledger: x.s, Router: allow}).Eval(ctx, record(t, x.s, i, 2).ID)
					must(t, err)
					if out.TicketID != x.r.TicketID || out.State != "follow_up" {
						t.Fatal(out)
					}
				} else if b != nil || err == nil {
					t.Fatal("stopped")
				}
				var frozen int64
				must(t, db.QueryRow("SELECT expires_at FROM cloud_evidence").Scan(&frozen))
				if frozen != due {
					t.Fatal("deadline reset")
				}
				// 仅在隔离库将同一期限平移至过去，不修改宿主时钟。
				_, err = db.Exec("UPDATE cloud_evidence SET expires_at=1")
				must(t, err)
				b, err = x.cloud.Read(ctx, x.r)
				if b != nil || err == nil || phase == "closed" && !errors.Is(err, store.ErrEvidencePurged) {
					t.Fatal("expired", err)
				}
				count(t, db, "cloud_evidence WHERE state='inaccessible'", 1)
				must(t, x.s.SweepEvidence(ctx))
				count(t, db, "cloud_evidence WHERE state='purged'", 1)
				count(t, db, "tickets", 1)
				count(t, db, "mandates", 1)
			})
		}
	}
}
func TestB13RetentionRetry(t *testing.T) {
	x := cloudFixture(t)
	ctx := paidManagement(t)
	must(t, x.save(t, x.r, []byte("synthetic"), true))
	other := otherCloud(t, x)
	db := retentionDB(t, x)
	snap, dst := fresh(t, "snapshot"), fresh(t, "restored")
	must(t, x.s.Backup(ctx, snap))
	_, err := db.Exec("UPDATE tickets SET phase='closed',epoch=epoch+1 WHERE id=?", x.r.TicketID)
	must(t, err)
	files, err := filepath.Glob(filepath.Join(x.loc.Dir, fmt.Sprint("cloud-", x.r.TicketID), "*.body"))
	must(t, err)
	if len(files) != 1 {
		t.Fatal(files)
	}
	patch := filepath.Join(t.TempDir(), "delivered.patch")
	must(t, os.WriteFile(patch, []byte("already delivered"), 0600))
	if x.s.ClearEvidence(t.Context(), x.r.TicketID) == nil {
		t.Fatal("no maintainer")
	}
	must(t, os.Rename(files[0], files[0]+".hold"))
	must(t, os.Mkdir(files[0], 0700))
	if x.s.ClearEvidence(ctx, x.r.TicketID) == nil {
		t.Fatal("false purge")
	}
	count(t, db, "cloud_evidence WHERE state='inaccessible' AND reason='early'", 1)
	must(t, os.Remove(files[0]))
	must(t, os.Rename(files[0]+".hold", files[0]))
	if b, err := x.cloud.Read(ctx, x.r); b != nil || !errors.Is(err, store.ErrEvidencePurged) {
		t.Fatal(err)
	}
	must(t, store.Restore(ctx, snap, dst))
	old, err := store.Open(ctx, dst)
	must(t, err)
	defer old.Close()
	checkOld := func(state string) {
		must(t, old.ReconcileRestore(ctx, x.s))
		if b, err := (store.CloudEvidence{Ledger: old, Filter: x.c}).Read(ctx, x.r); b != nil || err == nil {
			t.Fatal("restored")
		}
		_, checks, err := old.RestoreChecks(ctx, 0)
		must(t, err)
		for _, c := range checks {
			if c.Kind == "cloud_evidence" && c.Subject == x.r.ID && c.Status == state {
				return
			}
		}
		t.Fatal("missing restore fact", state)
	}
	checkOld("inaccessible")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := x.s.SweepEvidence(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	checkOld("purged")
	if _, err := os.Stat(files[0]); !os.IsNotExist(err) {
		t.Fatal("not removed", err)
	}
	if b, err := x.cloud.Read(ctx, other); err != nil || string(b) != "independent" {
		t.Fatal("other lost", err)
	}
	count(t, db, "tickets", 2)
	count(t, db, "mandates", 2)
	count(t, db, "confirmation_intents", 2)
	if b, err := os.ReadFile(patch); err != nil || string(b) != "already delivered" {
		t.Fatal("lost delivery")
	}
}
func otherCloud(t *testing.T, x *cloudCase) store.EvidenceRef {
	ctx := t.Context()
	i := issue()
	i.Number++
	i.EventID = "other"
	o, err := (engine.Evaluator{Ledger: x.s, Router: allow}).Eval(ctx, record(t, x.s, i, 2).ID)
	must(t, err)
	b, obs := bindingFixture("profile-a")
	ref := store.WorkRef{TicketID: o.TicketID}
	bound, err := x.s.Bind(ctx, ref, b, &obs)
	must(t, err)
	work, err := x.s.Work(ctx, ref)
	must(t, err)
	other := *x
	other.r.TicketID = o.TicketID
	other.r.Target = store.HandoffTargetFor(bound.Binding)
	other.r.Origin = fmt.Sprint("trigger:", work.TriggerID)
	other.r.ID = "second"
	other.access.Target = other.r.Target
	other.source(t, "second-root", nil, other.access)
	p := other.transfer(t, other.r, []byte("independent"))
	a := other.access
	a.Evidence.Digest = p.Digest
	a.Evidence.Version = p.VersionRef
	a.Evidence.Kind = other.r.Kind
	other.source(t, other.r.ID, []string{"second-root"}, a)
	must(t, other.gate.Issue(ctx, p))
	_, err = other.ep.TransferBody(ctx, p, []byte("independent"))
	must(t, err)
	must(t, other.cloud.Save(ctx, other.r, p.ID, <-other.inbox))
	return other.r
}

// 同单实际提交 F01 补丁后提前清理，核实结论、引用和工作区仍可用。
func TestB13RetentionDelivery(t *testing.T) {
	x := cloudFixture(t)
	ctx := paidManagement(t)
	must(t, x.save(t, x.r, []byte("synthetic"), true))
	repo := sampleRepo(t)
	ws, err := runner.Bind(ctx, repo, issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, err)
	w, err := engine.Assign(ctx, x.s, x.r.TicketID, ws.Ref())
	must(t, err)
	result, err := w.Repair(ctx, ws, "Sign in")
	must(t, err)
	must(t, (engine.Router{Ledger: x.s}).Submit(ctx, ws, result))
	replies, err := x.s.Replies(ctx, x.r.TicketID)
	must(t, err)
	reply := replies[len(replies)-1]
	patch, err := x.s.Patch(ctx, reply.Key, reply.Destination)
	must(t, err)
	read := func() []byte { b, err := os.ReadFile(filepath.Join(repo, issue().Scope)); must(t, err); return b }
	before := read()
	must(t, x.s.ClearEvidence(ctx, x.r.TicketID))
	after, err := x.s.Patch(ctx, reply.Key, reply.Destination)
	must(t, err)
	if !bytes.Equal(patch, after) || len(patch) == 0 || !bytes.Equal(before, read()) {
		t.Fatal("delivery changed")
	}
	db := inspect(t, x.loc)
	count(t, db, "reports WHERE status='ready'", 1)
	count(t, db, "cloud_evidence WHERE state='purged'", 1)
	i := issue()
	i.Kind = domain.Comment
	i.EventID = "follow"
	i.Body = "请复核配置"
	o, err := (engine.Evaluator{Ledger: x.s, Router: allow}).Eval(ctx, record(t, x.s, i, 2).ID)
	must(t, err)
	if o.TicketID != x.r.TicketID || o.State != "follow_up" {
		t.Fatal(o)
	}
	if b, err := x.cloud.Read(ctx, x.r); b != nil || !errors.Is(err, store.ErrEvidencePurged) {
		t.Fatal(err)
	}
}

func TestB13RetentionRestart(t *testing.T) {
	x := cloudFixture(t)
	ctx := t.Context()
	data := bytes.Repeat([]byte("d"), 32768)
	must(t, x.save(t, x.r, data, true))
	db := retentionDB(t, x)
	p := x.transfer(t, x.r, data)
	p.ID = "download"
	p.Direction = "download"
	p.Purpose = "evidence"
	d := protocol.Device{ID: p.DeviceID, TrustRev: 1}
	must(t, db.QueryRow("SELECT cert_ref FROM devices WHERE device_id=?", d.ID).Scan(&d.CertRef))
	must(t, x.gate.Issue(ctx, p))
	must(t, x.gate.Claim(ctx, d, p))
	must(t, x.gate.Progress(ctx, d, p, 0))
	_, err := db.Exec("UPDATE cloud_evidence SET expires_at=1")
	must(t, err)
	if x.gate.Progress(ctx, d, p, 16384) == nil || x.gate.Complete(ctx, d, p, nil) == nil {
		t.Fatal("transfer outlived evidence")
	}
	dir := filepath.Join(x.loc.Dir, fmt.Sprint("cloud-", x.r.TicketID))
	orphan := filepath.Join(dir, rand.Text()+".body")
	must(t, os.WriteFile(orphan, []byte("orphan"), 0600))
	must(t, db.Close())
	must(t, x.s.Close())
	s := start(t, x.loc)
	if b, err := (store.CloudEvidence{Ledger: s, Filter: x.c}).Read(ctx, x.r); b != nil || !errors.Is(err, store.ErrEvidencePurged) {
		t.Fatal(err)
	}
	count(t, inspect(t, x.loc), "cloud_evidence WHERE state='purged'", 1)
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("orphan")
	}
}
