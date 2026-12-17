package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"sync"
	"time"

	"sovra/internal/protocol"
)

// deviceLinks 与活动库共生。绑定、换钥和撤销串行，锁内只关底层套接字，不等 TLS 对端。
type deviceLink struct {
	protocol.Device
	expiry     *time.Timer
	boundAt    time.Time
	generation int64
}
type deviceLinks struct {
	sync.Mutex
	live map[net.Conn]deviceLink
}

func (l *deviceLinks) drop(id string) {
	for conn, d := range l.live {
		if id == "" || d.ID == id {
			d.expiry.Stop()
			delete(l.live, conn)
			conn.Close()
		}
	}
}

func readDevice(row *sql.Row) (protocol.Device, error) {
	var d protocol.Device
	var roles, refs string
	err := row.Scan(&d.ID, &d.CertRef, &d.TrustRev, &roles, &refs)
	if err != nil {
		return d, err
	}
	if json.Unmarshal([]byte(roles), &d.Roles) != nil || json.Unmarshal([]byte(refs), &d.Workspaces) != nil {
		return protocol.Device{}, protocol.ErrDenied
	}
	return d, nil
}

// Pair 仅由受信宿主显式调用。expected 为上次看到的版本，初配为 0。
func (s *Store) Pair(ctx context.Context, expected int64, d protocol.Device) error {
	if !d.Valid() || expected < 0 || d.TrustRev != expected+1 {
		return protocol.ErrDenied
	}
	roles, _ := json.Marshal(d.Roles)
	refs, _ := json.Marshal(d.Workspaces)
	s.links.Lock()
	defer s.links.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		return pairDevice(tx, expected, d, string(roles), string(refs))
	})
	if err == nil {
		s.links.drop(d.ID)
	}
	return err
}

func pairDevice(tx *sql.Tx, expected int64, d protocol.Device, roles, refs string) error {
	var rev int64
	err := tx.QueryRow("SELECT trust_rev FROM devices WHERE device_id=?", d.ID).Scan(&rev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if rev != expected {
		return protocol.ErrConflict
	}
	if _, err = tx.Exec("INSERT INTO device_keys VALUES(?,?,?)", d.CertRef, d.ID, d.TrustRev); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO devices VALUES(?,?,?,?,?,NULL)
 ON CONFLICT(device_id) DO UPDATE SET cert_ref=excluded.cert_ref,trust_rev=excluded.trust_rev,
 roles=excluded.roles,workspace_refs=excluded.workspace_refs,disabled_at=NULL`, d.ID, d.CertRef, d.TrustRev, roles, refs)
	return err
}

func (s *Store) RevokeDevice(ctx context.Context, id string, rev int64) error {
	s.links.Lock()
	defer s.links.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE devices SET disabled_at=? WHERE device_id=? AND trust_rev=? AND disabled_at IS NULL", time.Now().UnixNano(), id, rev)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return protocol.ErrDenied
		}
		return nil
	})
	if err == nil {
		s.links.drop(id)
	}
	return err
}

const activeDevice = `SELECT device_id,cert_ref,trust_rev,roles,workspace_refs FROM devices WHERE disabled_at IS NULL AND cert_ref=?`

func (s *Store) BindDevice(ctx context.Context, conn net.Conn, cert string, expires time.Time) error {
	s.links.Lock()
	defer s.links.Unlock()
	if s.snapshotID != "" || conn == nil {
		return protocol.ErrDenied
	}
	d, err := readDevice(s.reader.QueryRowContext(ctx, activeDevice, cert))
	if err != nil {
		return protocol.ErrDenied
	}
	if s.links.live == nil {
		s.links.live = make(map[net.Conn]deviceLink)
	}
	if _, exists := s.links.live[conn]; exists || !expires.After(time.Now()) {
		return protocol.ErrDenied
	}
	s.links.live[conn] = deviceLink{Device: d, boundAt: time.Now(), expiry: time.AfterFunc(time.Until(expires), func() {
		s.CloseControl(conn)
		s.UnbindDevice(conn)
		conn.Close()
	})}
	return nil
}

func (s *Store) BoundDevice(conn net.Conn) (protocol.Device, bool) {
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	d := link.Device
	d.Roles = slices.Clone(d.Roles)
	d.Workspaces = slices.Clone(d.Workspaces)
	return d, ok
}
func (s *Store) UnbindDevice(conn net.Conn) {
	s.links.Lock()
	defer s.links.Unlock()
	if d, ok := s.links.live[conn]; ok {
		d.expiry.Stop()
		delete(s.links.live, conn)
	}
}
