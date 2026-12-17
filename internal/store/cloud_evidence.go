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
	"slices"
	"sovra/internal/protocol"
	"time"
)

// EvidenceRef 只标识资料和预期接收对象，不携带路径、正文或可复用的授权。
type EvidenceRef struct {
	TicketID                                   int64
	ID, Origin, Version, Scope, Kind, Audience string
	Target                                     HandoffTarget
}

type EvidenceFilter interface {
	// 不等待写锁。成功时持有来源读锁，直到短事务提交和同步接收完成。
	CheckEvidence(HandoffFacts, EvidenceRef, string, bool) (release func(), ok bool)
	CleanEvidence([]byte) bool
}
type CloudEvidence struct {
	Ledger *Store
	Filter EvidenceFilter
}
type evidenceFile struct{ key, digest string }

func (s *Store) cloudDir(ticket int64) string {
	return filepath.Join(filepath.Dir(s.lock.Name()), fmt.Sprintf("cloud-%d", ticket))
}

func (s *Store) cloudPath(ticket int64, key string) (string, error) {
	dir := s.cloudDir(ticket)
	if !protocol.ValidRef(key) || privateDir(dir) != nil {
		return "", ErrEvidence
	}
	st, err := os.Lstat(dir)
	if err != nil || linked(st) || !st.IsDir() {
		return "", ErrEvidence
	}
	return filepath.Join(dir, key+".body"), nil
}

func (s *Store) readCloud(ticket int64, file evidenceFile) ([]byte, error) {
	path, err := s.cloudPath(ticket, file.key)
	if err != nil {
		return nil, ErrEvidence
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || linked(st) || !privateFile(path, st) {
		return nil, ErrEvidence
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ErrEvidence
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, protocol.MaxTransfer+1))
	if err != nil || len(data) == 0 || len(data) > protocol.MaxTransfer || protocol.Digest(data) != file.digest {
		return nil, ErrEvidence
	}
	return data, nil
}

func (c CloudEvidence) authorize(ctx context.Context, tx *sql.Tx, r EvidenceRef, digest string, save bool) (string, func(), error) {
	f, err := c.Ledger.handoffFacts(ctx, tx, WorkRef{TicketID: r.TicketID}, r.Target)
	if err != nil || f.BindingState == "paused" || c.Filter == nil {
		return "", nil, ErrEvidence
	}
	release, ok := c.Filter.CheckEvidence(f, r, digest, save)
	if !ok || release == nil {
		return "", nil, ErrEvidence
	}
	return f.Repository, release, nil
}

// Save 只接受原传输已发布的同一份净化内容。文件写入、同步和重读不占用数据库写锁。
func (c CloudEvidence) Save(ctx context.Context, r EvidenceRef, transfer string, data []byte) error {
	s := c.Ledger
	if s == nil || s.snapshotID != "" || c.Filter == nil || !protocol.ValidRef(r.ID) || !protocol.ValidRef(transfer) || !slices.Contains([]string{"snippet", "diff", "output", "log"}, r.Kind) || len(data) == 0 || len(data) > protocol.MaxTransfer {
		return ErrEvidence
	}
	data = slices.Clone(data)
	if !c.Filter.CleanEvidence(data) {
		return ErrEvidence
	}
	file := evidenceFile{rand.Text(), protocol.Digest(data)}
	register := func(final bool) error {
		var unlock func()
		defer func() {
			if unlock != nil {
				unlock()
			}
		}()
		return s.write(ctx, func(tx *sql.Tx) error {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM transfers a JOIN runnable_tickets t ON a.ticket_id=t.id AND a.epoch=t.epoch AND a.instruction_rev=t.instruction_rev
 WHERE a.id=? AND a.ticket_id=? AND a.state='published' AND direction='upload' AND purpose=? AND content_ref=? AND version_ref=? AND scope_ref=? AND digest=? AND size=?
 AND t.phase IN ('queued','running','waiting','reconciling') AND NOT EXISTS(SELECT 1 FROM cloud_evidence WHERE id=?)`,
				transfer, r.TicketID, r.Kind, r.ID, r.Version, r.Scope, file.digest, len(data), r.ID).Scan(&one); err != nil {
				return ErrEvidence
			}
			project, release, err := c.authorize(ctx, tx, r, file.digest, true)
			if err != nil {
				return err
			}
			unlock = release
			if final {
				_, err = tx.Exec(`INSERT INTO cloud_evidence(id,ticket_id,project_ref,origin_ref,version_ref,scope_ref,kind,transfer_id,body_ref,digest,state) VALUES(?,?,?,?,?,?,?,?,?,?,'available')`,
					r.ID, r.TicketID, project, r.Origin, r.Version, r.Scope, r.Kind, transfer, file.key, file.digest)
			}
			return err
		})
	}
	if err := register(false); err != nil {
		return err
	}
	path, err := s.cloudPath(r.TicketID, file.key)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return ErrEvidence
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err == nil {
		_, err = s.readCloud(r.TicketID, file)
	}
	if err == nil {
		err = register(true)
	}
	if err != nil {
		return errors.Join(ErrEvidence, os.Remove(path))
	}
	return nil
}

func (c CloudEvidence) lookup(ctx context.Context, tx *sql.Tx, r EvidenceRef) (evidenceFile, func(), error) {
	var file evidenceFile
	var project, state string
	var expiry sql.NullInt64
	err := tx.QueryRow(`SELECT body_ref,digest,project_ref,state,expires_at FROM cloud_evidence
 WHERE ticket_id=? AND id=? AND origin_ref=? AND version_ref=? AND scope_ref=? AND kind=?`,
		r.TicketID, r.ID, r.Origin, r.Version, r.Scope, r.Kind).Scan(&file.key, &file.digest, &project, &state, &expiry)
	if err != nil {
		return file, nil, ErrEvidence
	}
	repo, release, err := c.authorize(ctx, tx, r, file.digest, false)
	if err != nil {
		return file, nil, err
	}
	if repo != project {
		release()
		return file, nil, ErrEvidence
	}
	_, latest := retentionBounds(c.Ledger.retention.start, time.Now())
	if state != "available" || expiry.Valid && expiry.Int64 <= latest {
		release()
		return file, nil, ErrEvidencePurged
	}
	return file, release, nil
}

// Read 每次在打开文件前和交接前分别核权，不生成可绕过来源检查的摘要。
func (c CloudEvidence) Read(ctx context.Context, r EvidenceRef) ([]byte, error) {
	s := c.Ledger
	if s == nil || s.snapshotID != "" {
		return nil, ErrEvidence
	}
	var file evidenceFile
	if err := s.write(ctx, func(tx *sql.Tx) error { return s.expireEvidence(ctx, tx, r.TicketID) }); err != nil {
		return nil, ErrEvidence
	}
	var data, result []byte
	for _, final := range []bool{false, true} {
		var unlock func()
		err := s.transactThen(ctx, func(tx *sql.Tx) error {
			current, release, err := c.lookup(ctx, tx, r)
			if err != nil {
				return err
			}
			unlock = release
			if final && file != current {
				return ErrEvidence
			}
			file = current
			return nil
		}, func() {
			if final && ctx.Err() == nil {
				result = data
			}
		})
		if unlock != nil {
			unlock()
		}
		if errors.Is(err, ErrEvidencePurged) {
			return nil, ErrEvidencePurged
		}
		if err != nil {
			return nil, ErrEvidence
		}
		if !final {
			data, err = s.readCloud(r.TicketID, file)
			if err != nil {
				return nil, ErrEvidence
			}
		}
	}
	if result == nil {
		return nil, ErrEvidence
	}
	return result, nil
}

// EvidenceDownload 将一次下载固定到原目标。独立 HTTPS 的每个块和最终回执也重核来源。
type EvidenceDownload struct {
	Ref    EvidenceRef
	Filter EvidenceFilter
}

func (g Transfers) checkDownload(ctx context.Context, tx *sql.Tx, x protocol.Transfer) (func(), error) {
	if x.Direction != "download" {
		return nil, nil
	}
	if g.Evidence == nil {
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM cloud_evidence WHERE id=?)", x.ContentRef).Scan(&exists); err != nil || exists || x.Purpose == "evidence" {
			return nil, ErrEvidence
		}
		return nil, nil
	}
	r := g.Evidence.Ref
	if x.Purpose != "evidence" || x.DeviceID != r.Target.RunnerID || x.ContentRef != r.ID || x.TicketID != r.TicketID || x.ScopeRef != r.Scope || x.VersionRef != r.Version {
		return nil, ErrEvidence
	}
	file, release, err := (CloudEvidence{g.Ledger, g.Evidence.Filter}).lookup(ctx, tx, r)
	if err != nil {
		return nil, err
	}
	if file.digest != x.Digest {
		release()
		return nil, ErrEvidence
	}
	return release, nil
}
