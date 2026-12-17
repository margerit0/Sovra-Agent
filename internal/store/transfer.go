package store

import (
	"context"
	"database/sql"
	"time"

	"sovra/internal/protocol"
)

// Transfers 由 Engine 装配。Allowed 只做有界、无 I/O 的当前资料权限检查。
// Load 在事务外按精确版本取数。Receive 只交给固定的同步内存接收端。
type Transfers struct {
	Ledger   *Store
	Evidence *EvidenceDownload
	Allowed  func(protocol.Transfer) bool
	Load     func(context.Context, protocol.Transfer) ([]byte, error)
	Receive  func(protocol.Transfer, []byte)
}

func (g Transfers) Download(ctx context.Context, x protocol.Transfer) ([]byte, error) {
	if g.Evidence != nil {
		return (CloudEvidence{g.Ledger, g.Evidence.Filter}).Read(ctx, g.Evidence.Ref)
	}
	if g.Load == nil {
		return nil, protocol.ErrDenied
	}
	return g.Load(ctx, x)
}

// Issue 只能由受信宿主在明确批准该内容后调用，传输编号永不复用。
func (g Transfers) Issue(ctx context.Context, x protocol.Transfer) error {
	if !x.Valid() || !digestPattern.MatchString(x.Digest) || x.Direction == "upload" && g.Receive == nil || x.Direction == "download" && g.Load == nil && g.Evidence == nil {
		return protocol.ErrDenied
	}
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	return g.check(ctx, protocol.Device{ID: x.DeviceID}, x.ID, func(tx *sql.Tx, d protocol.Device, now int64) error {
		if now >= x.ExpiresAt || !g.Allowed(x) {
			return protocol.ErrDenied
		}
		var err error
		release, err = g.checkDownload(ctx, tx, x)
		if err != nil {
			return err
		}
		res, err := tx.Exec(`INSERT INTO transfers
 SELECT ?,?,?,?,?,?,?,?,?,?,?,?,t.epoch,t.instruction_rev,?,'ready',0 FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN device_connections c ON c.device_id=? AND c.generation=? AND c.state='online' AND c.trust_rev=?
 WHERE t.id=? AND m.status='valid' AND t.phase IN ('queued','running','waiting','reconciling')`,
			x.ID, x.DeviceID, x.Generation, x.TicketID, x.Direction, x.Purpose, x.ContentRef, x.VersionRef, x.Size, x.Digest, x.ScopeRef, x.ExpiresAt, now, d.ID, x.Generation, d.TrustRev, x.TicketID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return protocol.ErrDenied
		}
		return nil
	}, nil)
}
func (g Transfers) Revoke(ctx context.Context, id string) error {
	return g.Ledger.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE transfers SET state='revoked' WHERE id=? AND state<>'published'", id)
		return err
	})
}

// 与注册、换代、撤销及关连接采用同一锁序。即使关闭未落库也必须存在活连接。
func (g Transfers) check(ctx context.Context, peer protocol.Device, id string, fn func(*sql.Tx, protocol.Device, int64) error, receive func()) error {
	s := g.Ledger
	if s == nil || s.snapshotID != "" || g.Allowed == nil || !protocol.ValidRef(id) {
		return protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	for _, link := range s.links.live {
		if link.ID != peer.ID || link.generation == 0 || peer.CertRef != "" && (peer.CertRef != link.CertRef || peer.TrustRev != link.TrustRev) {
			continue
		}
		return s.transactThen(ctx, func(tx *sql.Tx) error {
			var one int
			if err := tx.QueryRow(`SELECT 1 FROM device_connections c JOIN devices d USING(device_id,trust_rev)
 WHERE c.device_id=? AND generation=? AND c.state='online' AND d.disabled_at IS NULL AND d.cert_ref=?
 AND NOT EXISTS(SELECT 1 FROM control_messages WHERE device_id=c.device_id AND generation=c.generation AND kind='offline_notice')`, link.ID, link.generation, link.CertRef).Scan(&one); err != nil {
				return protocol.ErrDenied
			}
			// 即使墙钟倒退，也不得延长本次控制连接签发的许可。
			now := time.Now()
			return fn(tx, link.Device, currentTransferTime(link.boundAt, now.Sub(link.boundAt), now))
		}, receive)
	}
	return protocol.ErrDenied
}

func (g Transfers) change(ctx context.Context, d protocol.Device, id string, op string, want protocol.Transfer, n int, b []byte) (protocol.Transfer, string, error) {
	var x protocol.Transfer
	var state string
	deliver := false
	var release func()
	defer func() {
		if release != nil {
			release()
		}
	}()
	if d.CertRef == "" {
		return x, state, protocol.ErrDenied
	}
	err := g.check(ctx, d, id, func(tx *sql.Tx, device protocol.Device, now int64) error {
		var last int
		err := tx.QueryRow(`SELECT a.id,a.device_id,a.generation,a.ticket_id,a.direction,a.purpose,a.content_ref,a.version_ref,a.size,a.digest,a.scope_ref,a.expires_at,a.state,a.transferred
 FROM transfers a JOIN runnable_tickets t ON t.id=a.ticket_id AND t.epoch=a.epoch AND t.instruction_rev=a.instruction_rev
 JOIN mandates m ON m.id=t.mandate_id JOIN device_connections c ON c.device_id=a.device_id AND c.generation=a.generation
 WHERE a.id=? AND a.device_id=? AND m.status='valid' AND t.phase IN ('queued','running','waiting','reconciling')
 AND a.state<>'revoked' AND a.checked_at<=? AND a.expires_at>?`, id, device.ID, now, now).Scan(
			&x.ID, &x.DeviceID, &x.Generation, &x.TicketID, &x.Direction, &x.Purpose, &x.ContentRef, &x.VersionRef, &x.Size, &x.Digest, &x.ScopeRef, &x.ExpiresAt, &state, &last)
		if err != nil || !g.Allowed(x) || op != "inspect" && x != want {
			return protocol.ErrDenied
		}
		release, err = g.checkDownload(ctx, tx, x)
		if err != nil {
			return err
		}
		switch op {
		case "claim":
			if state != "ready" {
				return protocol.ErrDenied
			}
			state = "active"
		case "progress":
			if state != "active" || n < last || n > x.Size {
				return protocol.ErrDenied
			}
			last = n
		case "complete":
			if state == "published" {
				return nil
			}
			if state != "active" || last != x.Size {
				return protocol.ErrDenied
			}
			if x.Direction == "upload" {
				if g.Receive == nil || len(b) != x.Size {
					return protocol.ErrDenied
				}
				deliver = true
			}
			state = "published"
		}
		_, err = tx.Exec("UPDATE transfers SET checked_at=?,state=?,transferred=? WHERE id=?", now, state, last, id)
		return err
	}, func() {
		if deliver {
			g.Receive(x, b)
		}
	})
	if err != nil {
		return protocol.Transfer{}, "", err
	}
	return x, state, nil
}
func (g Transfers) Inspect(ctx context.Context, d protocol.Device, id string) (protocol.Transfer, string, error) {
	return g.change(ctx, d, id, "inspect", protocol.Transfer{}, 0, nil)
}
func (g Transfers) Claim(ctx context.Context, d protocol.Device, x protocol.Transfer) error {
	_, _, err := g.change(ctx, d, x.ID, "claim", x, 0, nil)
	return err
}
func (g Transfers) Progress(ctx context.Context, d protocol.Device, x protocol.Transfer, n int) error {
	_, _, err := g.change(ctx, d, x.ID, "progress", x, n, nil)
	return err
}
func (g Transfers) Complete(ctx context.Context, d protocol.Device, x protocol.Transfer, b []byte) error {
	if x.Direction == "upload" && !x.Matches(b) {
		return protocol.ErrDenied
	}
	_, _, err := g.change(ctx, d, x.ID, "complete", x, 0, b)
	return err
}

func currentTransferTime(bound time.Time, elapsed time.Duration, wall time.Time) int64 {
	return max(wall.UnixNano(), bound.Add(elapsed).UnixNano())
}

// Abort 仅补记接收或写入 HTTP 的本地字节数，不认定对端已取得正文。
// 撤权和断线不妨碍补记，旧请求不能复活许可或改写已发布的结果。
func (g Transfers) Abort(ctx context.Context, x protocol.Transfer, n int) error {
	if n < 0 || n > x.Size {
		return protocol.ErrDenied
	}
	return g.Ledger.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE transfers SET state='revoked',transferred=max(transferred,?)
 WHERE id=? AND device_id=? AND generation=? AND ticket_id=? AND digest=? AND state IN ('active','revoked')`,
			n, x.ID, x.DeviceID, x.Generation, x.TicketID, x.Digest)
		return err
	})
}
