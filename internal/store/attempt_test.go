package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

// 每次从独立对话走正式接单路径。两单可以有完全相同的仓库和相对文件名。
func attemptTicket(t *testing.T, s *Store, n int64, strength domain.Strength) (Outcome, protocol.Workspace) {
	t.Helper()
	ctx := t.Context()
	e := event()
	e.Thread = fmt.Sprint(n)
	e.Key.EventID = "issue:" + e.Thread
	e.Strength = strength
	if n == 1 {
		p := domain.Policy{RuleID: "explicit", Enabled: true, Source: e.Key.Source, AgentID: "agent", Requester: e.AuthorID, Repository: e.Key.Repository, Scope: e.Scope, MaxStrength: domain.Patch}
		if _, err := s.SetPolicy(ctx, 0, p); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := s.Record(ctx, e, n)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := s.BeginEval(ctx, rec.ID)
	if err != nil || a == nil {
		t.Fatal(a, err)
	}
	o, err := s.FinishEval(ctx, Proposal{Ref: a.Ref, Action: Accept})
	if err != nil || o.TicketID == 0 || o.MandateID == 0 {
		t.Fatal(o, err)
	}
	if ok, err := s.RouteNext(ctx); err != nil || !ok {
		t.Fatal(ok, err)
	}
	return o, protocol.Workspace{ID: "work-" + e.Thread, Repository: e.Key.Repository, Scope: e.Scope, Base: "base", Target: "login"}
}

func waitingReport(a protocol.Assignment) Report {
	empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
	return Report{Assignment: a, Status: "waiting", Before: empty, Edit: empty, Verification: empty, Patch: empty}
}

func checkAttempt(t *testing.T, s *Store, id int64, phase string, epoch int64, active int) {
	t.Helper()
	var got string
	var gen int64
	var count int
	err := s.reader.QueryRow(`SELECT phase,epoch,(SELECT count(*) FROM assignments WHERE ticket_id=t.id AND state='active') FROM tickets t WHERE id=?`, id).Scan(&got, &gen, &count)
	if err != nil || got != phase || gen != epoch || count != active {
		t.Fatalf("单 %d 得到 %s/%d/%d，期望 %s/%d/%d，错误 %v", id, got, gen, count, phase, epoch, active, err)
	}
}

func competeAttempt(t *testing.T, claim func(int) (protocol.Assignment, error)) protocol.Assignment {
	t.Helper()
	start := make(chan struct{})
	var wg sync.WaitGroup
	winners := make(chan protocol.Assignment, 16)
	for i := range cap(winners) {
		wg.Go(func() {
			<-start
			a, err := claim(i)
			if err == nil {
				winners <- a
			} else if !errors.Is(err, protocol.ErrDenied) || a != (protocol.Assignment{}) {
				t.Error(a, err)
			}
		})
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("成功尝试 %d", len(winners))
	}
	return <-winners
}

func TestAttemptConcurrentAssignAndEnd(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	o, b := attemptTicket(t, s, 1, domain.Patch)
	a := competeAttempt(t, func(i int) (protocol.Assignment, error) {
		w := b
		w.ID = fmt.Sprintf("work-%d", i)
		return s.Assign(ctx, o.TicketID, w)
	})
	checkAttempt(t, s, o.TicketID, "running", 1, 1)
	if err := s.CommitReport(ctx, waitingReport(a), nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.CommitReport(ctx, waitingReport(a), nil, nil); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	checkAttempt(t, s, o.TicketID, "waiting", 2, 0)
}

func TestAttemptRejectEpochRollback(t *testing.T) {
	s := mustOpen(t, location(t))
	o, b := attemptTicket(t, s, 1, domain.Patch)
	if _, err := s.Assign(t.Context(), o.TicketID, b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.writer.Exec("UPDATE tickets SET epoch=0 WHERE id=?", o.TicketID); err == nil {
		t.Fatal("运行中代次可回退到首派之前")
	}
	checkAttempt(t, s, o.TicketID, "running", 1, 1)
}

func TestAttemptSameFilename(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	root := t.TempDir()
	first, x := attemptTicket(t, s, 1, domain.Patch)
	second, y := attemptTicket(t, s, 2, domain.Read)
	a, err := s.Assign(ctx, first.TicketID, x)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Assign(ctx, second.TicketID, x); err == nil {
		t.Fatal("重复绑定")
	}
	b, err := s.Assign(ctx, second.TicketID, y)
	if err != nil || first.MandateID == second.MandateID || b.Strength != domain.Read {
		t.Fatal(b, err)
	}
	edit := protocol.Operation{ID: "same", Action: protocol.Edit, Expected: "base", Parameter: "change"}
	forged := b
	forged.Strength = a.Strength
	crossed := a
	crossed.Workspace = y
	for _, bad := range []protocol.Assignment{b, forged, crossed} {
		if _, err := s.PlanCall(ctx, bad, edit); !errors.Is(err, protocol.ErrDenied) {
			t.Fatal(bad, err)
		}
	}
	var wg sync.WaitGroup
	for _, w := range []protocol.Assignment{a, b} {
		wg.Go(func() {
			dir := filepath.Join(root, w.Workspace.ID)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Error(err)
				return
			}
			path := filepath.Join(dir, w.Workspace.Scope)
			if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
				t.Error(err)
				return
			}
			op := edit
			want := "changed"
			if w == b {
				op.Action = protocol.Read
				op.Parameter = ""
				want = "original"
			}
			c, err := s.PlanCall(ctx, w, op)
			if err != nil {
				t.Error(err)
				return
			}
			r := protocol.Receipt{MessageID: w.AttemptID, Call: c}
			// 同一业务键换成另一张单的有效尝试，不能使用原调用号登记结果。
			mixed := r
			if w == a {
				mixed.Call.Assignment = b
			} else {
				mixed.Call.Assignment = a
			}
			if err := s.RecordLocal(ctx, mixed); err == nil {
				t.Error("跨单调用号被接受")
				return
			}
			if err = s.RecordLocal(ctx, r); err != nil {
				t.Error(err)
				return
			}
			err = s.DispatchLocal(ctx, r, func() (string, error) {
				if op.Action == protocol.Edit {
					if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
						return "", err
					}
				}
				data, err := os.ReadFile(path)
				return protocol.Digest(data), err
			})
			if err != nil {
				t.Error(err)
				return
			}
			var got string
			err = s.reader.QueryRow(`SELECT result_ref FROM tool_calls WHERE ticket_id=? AND attempt_id=? AND operation_id='same' AND state='completed'`, w.TicketID, w.AttemptID).Scan(&got)
			if err != nil || got != protocol.Digest([]byte(want)) {
				t.Error(got, err)
			}
		})
	}
	wg.Wait()
	for _, w := range []protocol.Assignment{a, b} {
		data, err := os.ReadFile(filepath.Join(root, w.Workspace.ID, "labels.json"))
		if err != nil || w == a && string(data) != "changed" || w == b && string(data) != "original" {
			t.Fatal(w, string(data), err)
		}
	}
	if err := s.Revoke(ctx, a.TicketID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PlanCall(ctx, b, protocol.Operation{ID: "after", Action: protocol.Read, Expected: "base"}); err != nil {
		t.Fatal(err)
	}
}

func TestAttemptConcurrentReplacement(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	o, b := attemptTicket(t, s, 1, domain.Patch)
	placement := domain.Placement{SessionRef: "session", RunnerID: "device", Slot: "ordinary"}
	a, err := s.AssignAt(ctx, o.TicketID, b, placement)
	if err != nil {
		t.Fatal(err)
	}
	op := protocol.Operation{ID: "read", Action: protocol.Read, Expected: "base"}
	c, err := s.PlanCall(ctx, a, op)
	if err != nil {
		t.Fatal(err)
	}
	receipt := protocol.Receipt{MessageID: "old", Call: c}
	if err = s.RecordLocal(ctx, receipt); err != nil {
		t.Fatal(err)
	}
	next := competeAttempt(t, func(i int) (protocol.Assignment, error) {
		return s.ReplaceAttempt(ctx, a, placement)
	})
	if next.Epoch != 2 || next.AttemptID == a.AttemptID || next.AssignmentID == a.AssignmentID || next.Workspace != b || next.Instruction != a.Instruction || next.Placement != placement {
		t.Fatal(next)
	}
	checkAttempt(t, s, o.TicketID, "running", 2, 1)
	stale := next
	stale.Epoch = a.Epoch
	wrong := next
	wrong.Placement.SessionRef = "other"
	for _, bad := range []protocol.Assignment{a, stale, wrong} {
		if err := s.CommitReport(ctx, waitingReport(bad), nil, nil); !errors.Is(err, protocol.ErrDenied) {
			t.Fatal(err)
		}
		if _, err := s.ReplaceAttempt(ctx, bad, placement); !errors.Is(err, protocol.ErrDenied) {
			t.Fatal(err)
		}
	}
	if err := s.DispatchLocal(ctx, receipt, func() (string, error) { t.Fatal("旧尝试交付"); return "", nil }); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := s.PlanCall(ctx, next, op); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	op.ID = "current"
	if _, err := s.PlanCall(ctx, next, op); err != nil {
		t.Fatal(err)
	}
	usageCount(t, s, "reports", 0)
	usageCount(t, s, "assignments WHERE state='ended'", 1)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	checkAttempt(t, s, o.TicketID, "reconciling", 3, 0)
	if _, err := s.ReplaceAttempt(ctx, next, placement); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := s.Assign(ctx, o.TicketID, b); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
}

func TestAttemptReplaceRollbackAndUnknown(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	o, b := attemptTicket(t, s, 1, domain.Patch)
	a, err := s.Assign(ctx, o.TicketID, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.writer.Exec("CREATE TRIGGER reject_next BEFORE INSERT ON assignments BEGIN SELECT RAISE(ABORT,'reject next'); END"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ReplaceAttempt(ctx, a, domain.Placement{}); err == nil || got != (protocol.Assignment{}) {
		t.Fatal(got, err)
	}
	checkAttempt(t, s, o.TicketID, "running", 1, 1)
	if _, err = s.writer.Exec("DROP TRIGGER reject_next"); err != nil {
		t.Fatal(err)
	}
	c, err := s.PlanCall(ctx, a, protocol.Operation{ID: "edit", Action: protocol.Edit, Expected: "base", Parameter: "x"})
	if err != nil {
		t.Fatal(err)
	}
	r := protocol.Receipt{MessageID: "message", Call: c}
	if err = s.RecordLocal(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err = s.DispatchLocal(ctx, r, func() (string, error) { return "", protocol.ErrUnknown }); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	if _, err = s.ReplaceAttempt(ctx, a, domain.Placement{}); !errors.Is(err, protocol.ErrUnknown) {
		t.Fatal(err)
	}
	checkAttempt(t, s, o.TicketID, "running", 1, 1)
	if err = s.Revoke(ctx, o.TicketID); err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReplaceAttempt(ctx, a, domain.Placement{}); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	checkAttempt(t, s, o.TicketID, "stopped", 2, 0)
}

func TestAttemptReportRacesReplacement(t *testing.T) {
	ctx := t.Context()
	s := mustOpen(t, location(t))
	o, b := attemptTicket(t, s, 1, domain.Patch)
	a, err := s.Assign(ctx, o.TicketID, b)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var reportErr, replaceErr error
	var next protocol.Assignment
	wg.Go(func() { <-start; reportErr = s.CommitReport(ctx, waitingReport(a), nil, nil) })
	wg.Go(func() { <-start; next, replaceErr = s.ReplaceAttempt(ctx, a, domain.Placement{}) })
	close(start)
	wg.Wait()
	switch {
	case reportErr == nil && errors.Is(replaceErr, protocol.ErrDenied):
		checkAttempt(t, s, o.TicketID, "waiting", 2, 0)
	case replaceErr == nil && errors.Is(reportErr, protocol.ErrDenied):
		checkAttempt(t, s, o.TicketID, "running", 2, 1)
		usageCount(t, s, "reports", 0)
		if err := s.CommitReport(ctx, waitingReport(next), nil, nil); err != nil {
			t.Fatal(err)
		}
		checkAttempt(t, s, o.TicketID, "waiting", 3, 0)
	default:
		t.Fatal(reportErr, replaceErr)
	}
	usageCount(t, s, "reports", 1)
}

func TestAttemptMigrationFrom017(t *testing.T) {
	ctx := t.Context()
	loc := location(t)
	s := mustOpen(t, loc)
	o, b := attemptTicket(t, s, 1, domain.Patch)
	old, err := s.Assign(ctx, o.TicketID, b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.writer.Exec(dropAttemptSchema + "PRAGMA user_version=17"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = mustOpen(t, loc)
	checkAttempt(t, s, o.TicketID, "reconciling", 2, 0)
	usageCount(t, s, "assignments WHERE state='interrupted' AND session_ref='' AND runner_id='' AND slot=''", 1)
	if err = s.CommitReport(ctx, waitingReport(old), nil, nil); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal(err)
	}
	if _, err = s.writer.Exec("UPDATE tickets SET phase='invalid' WHERE id=?", o.TicketID); err == nil {
		t.Fatal("接受未知阶段")
	}
	if _, err = s.writer.Exec("INSERT INTO assignments(assignment_id,attempt_id,ticket_id,epoch,state) VALUES('other','other',?,3,'active')", o.TicketID); err == nil {
		t.Fatal("核对中越代派工")
	}
}
