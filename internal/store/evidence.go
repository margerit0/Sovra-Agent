package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

var ErrEvidence = errors.New("缺少匹配原操作的有效证据")
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

const patchLimit = 256 << 10

type Report struct {
	Assignment                        protocol.Assignment
	Status, QuestionRef               string
	Before, Edit, Verification, Patch protocol.Fact
}

func (r Report) check(tx *sql.Tx) error {
	if err := settledWorker(tx, r.Assignment); err != nil {
		return err
	}
	var unread bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=? AND consumed_by IS NULL)", r.Assignment.TicketID).Scan(&unread); err != nil {
		return err
	}
	if unread {
		return protocol.ErrDenied
	}
	empty := protocol.Fact{DataDigest: protocol.Digest(nil)}
	if r.Status == "waiting" {
		if r.Before != empty || r.Edit != empty || r.Verification != empty || r.Patch != empty {
			return ErrEvidence
		}
		return nil
	}
	before, edit, verify, patch := r.Before, r.Edit, r.Verification, r.Patch
	if before.Call.Operation.Action != protocol.Verify || before.Verdict != "failed" || before.Version != before.Call.Operation.Expected ||
		edit.Call.Operation.Action != protocol.Edit || edit.Call.Operation.Expected != before.Version || edit.Version == before.Version ||
		verify.Call.Operation.Action != protocol.Verify || verify.Version != edit.Version || verify.Call.Operation.Expected != edit.Version {
		return ErrEvidence
	}
	facts := []protocol.Fact{before, edit, verify}
	switch r.Status {
	case "ready":
		if verify.Verdict != "passed" || patch.Call.Operation.Action != protocol.Patch || patch.Call.Operation.Expected != edit.Version || patch.Version != edit.Version {
			return ErrEvidence
		}
		facts = append(facts, patch)
	case "failed", "retry":
		if verify.Verdict != "failed" || patch != empty {
			return ErrEvidence
		}
	default:
		return ErrEvidence
	}
	var replacement string
	err := tx.QueryRow(`SELECT n.call_id FROM redirects r JOIN tool_calls n ON n.call_id=r.replacement_id
 WHERE n.ticket_id=? AND n.instruction_rev=?`, r.Assignment.TicketID, r.Assignment.Instruction).Scan(&replacement)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if replacement != "" && verify.Call.CallID != replacement {
		return ErrEvidence
	}
	for i, fact := range facts {
		c := fact.Call
		// 仅基线和编辑可沿用同一尝试改令前的原事实。新验证和补丁仍严格绑定当前指令。
		expected := r.Assignment
		if replacement != "" && i < 2 && c.Instruction < expected.Instruction {
			expected.Instruction = c.Instruction
		}
		if c.Assignment != expected {
			return ErrEvidence
		}
		fp, ref := c.Fingerprint(), fact.Ref()
		var ok bool
		err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tool_calls t JOIN local_receipts l ON l.call_id=t.call_id
 WHERE t.ticket_id=? AND t.attempt_id=? AND t.call_id=? AND t.fingerprint=? AND t.result_ref=? AND t.state='completed'
 AND l.ticket_id=t.ticket_id AND l.operation_id=t.operation_id AND l.fingerprint=t.fingerprint AND l.result_ref=t.result_ref AND l.state='completed')`, c.TicketID, c.AttemptID, c.CallID, fp[:], ref).Scan(&ok)
		if err != nil {
			return err
		}
		if !ok {
			return ErrEvidence
		}
	}
	return nil
}

func (s *Store) evidenceDir(ticket int64) string {
	return filepath.Join(filepath.Dir(s.lock.Name()), fmt.Sprintf("evidence-%d", ticket))
}

// 临时正文先同步、重读校验，再发布引用。孤立文件没有可用于取回的已提交回复键。
func (s *Store) savePatch(ticket int64, digest string, data []byte) error {
	dir := s.evidenceDir(ticket)
	if d, err := os.Lstat(dir); err == nil && (!d.IsDir() || linked(d)) {
		return ErrEvidence
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := privateDir(dir); err != nil {
		return err
	}
	temp := filepath.Join(dir, rand.Text()+".tmp")
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = os.Rename(temp, filepath.Join(dir, digest+".patch")); err != nil {
		return err
	}
	_, err = s.readPatch(ticket, digest)
	return err
}

func (s *Store) readPatch(ticket int64, digest string) ([]byte, error) {
	if !digestPattern.MatchString(digest) {
		return nil, ErrEvidence
	}
	dir := s.evidenceDir(ticket)
	d, err := os.Lstat(dir)
	if err != nil || !d.IsDir() || linked(d) || privateDir(dir) != nil {
		return nil, ErrEvidence
	}
	path := filepath.Join(dir, digest+".patch")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || linked(info) || !privateFile(path, info) {
		return nil, ErrEvidence
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrEvidence
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, patchLimit+1))
	if err != nil || len(b) == 0 || len(b) > patchLimit || protocol.Digest(b) != digest {
		return nil, ErrEvidence
	}
	return b, nil
}

func (s *Store) Patch(ctx context.Context, key string, d Destination) ([]byte, error) {
	m, err := s.VisibleReply(ctx, key, d)
	if err != nil {
		return nil, err
	}
	if m.Kind != "delivery" {
		return nil, ErrEvidence
	}
	var digest string
	err = s.reader.QueryRowContext(ctx, `SELECT patch_digest FROM reports WHERE ticket_id=? AND turn=? AND status='ready' AND patch_digest=?`, m.TicketID, m.Turn, m.Version).Scan(&digest)
	if err != nil {
		return nil, ErrEvidence
	}
	return s.readPatch(m.TicketID, digest)
}

func (s *Store) CommitReport(ctx context.Context, r Report, patch []byte, checkVersion func(context.Context, string) error) error {
	id := r.Assignment.TicketID
	f := s.fence(id)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	if err := s.write(ctx, r.check); err != nil {
		return err
	}
	if r.Status == "ready" {
		if len(patch) == 0 || len(patch) > patchLimit || protocol.Digest(patch) != r.Patch.DataDigest {
			return ErrEvidence
		}
		if err := s.savePatch(id, r.Patch.DataDigest, patch); err != nil {
			return err
		}
	} else if len(patch) != 0 {
		return ErrEvidence
	}
	if r.Status != "waiting" {
		if err := checkVersion(ctx, r.Verification.Version); err != nil {
			return err
		}
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if err := r.check(tx); err != nil {
			return err
		}
		return r.commit(tx)
	})
}

func (r Report) commit(tx *sql.Tx) error {
	a := r.Assignment
	var turn int64
	var version, kind string
	var phase domain.Phase
	switch r.Status {
	case "ready":
		version, kind, phase = r.Patch.DataDigest, "delivery", domain.Closed
	case "failed":
		version, kind, phase = r.Verification.Ref(), "failure", domain.Failed
	case "waiting":
		phase = domain.Waiting
	case "retry":
		phase = domain.Running
	}
	err := tx.QueryRow(`INSERT INTO main_turns(trigger_id,ticket_id,outcome,question_ref,result_ref)
 SELECT trigger_id,ticket_id,?,?,? FROM confirmation_intents WHERE ticket_id=? AND state='queued' RETURNING seq`, r.Status, r.QuestionRef, version, a.TicketID).Scan(&turn)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO reports(ticket_id,turn,attempt_id,instruction_rev,status,before_id,edit_id,verification_id,patch_id,base_ref,version,target,verdict,patch_digest)
 VALUES(?,?,?,?,?,nullif(?,''),nullif(?,''),nullif(?,''),nullif(?,''),?,?,?,?,?)`, a.TicketID, turn, a.AttemptID, a.Instruction, r.Status, r.Before.Call.CallID, r.Edit.Call.CallID, r.Verification.Call.CallID, r.Patch.Call.CallID, a.Workspace.Base, r.Verification.Version, a.Workspace.Target, r.Verification.Verdict, nullablePatch(r))
	if err != nil {
		return err
	}
	if kind != "" {
		if err = enqueue(tx, turn, a.TicketID, kind, version); err != nil {
			return err
		}
	}
	if phase == domain.Running {
		return nil
	}
	if err = endAttempt(tx, a); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE tickets SET phase=?,epoch=epoch+1 WHERE id=?`, phase, a.TicketID)
	return err
}
func nullablePatch(r Report) any {
	if r.Status == "ready" {
		return r.Patch.DataDigest
	}
	return nil
}
