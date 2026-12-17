package store

import (
	"context"
	"database/sql"
	"time"
)

// ControlStatus 只接纳当前代次持久登记的通知。代次为零的正文连接不参与判活。
func (s *Store) ControlStatus(ctx context.Context, id string, gen int64, cutoff time.Time) (string, error) {
	s.links.Lock()
	defer s.links.Unlock()
	var state, reason string
	var observed int64
	err := s.reader.QueryRowContext(ctx, `SELECT state,observed_at,COALESCE((SELECT json_extract(body,'$.reason')
 FROM control_messages WHERE device_id=c.device_id AND generation=c.generation AND direction='runner'
 AND kind='offline_notice' ORDER BY rowid LIMIT 1),'') FROM device_connections c WHERE device_id=? AND generation=?`, id, gen).Scan(&state, &observed, &reason)
	if err != nil {
		return "", err
	}
	if state == "closed" {
		if reason != "" {
			return reason, nil
		}
		return "lost", nil
	}
	for conn, l := range s.links.live {
		if l.ID != id || l.generation != gen {
			continue
		}
		if reason == "" && observed > cutoff.UnixNano() {
			return "online", nil
		}
		delete(s.links.live, conn)
		l.expiry.Stop()
		conn.Close()
		break
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		var n int
		if err := tx.QueryRow("UPDATE device_connections SET state='closed' WHERE device_id=? AND generation=? RETURNING 1", id, gen).Scan(&n); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if reason == "" {
		reason = "lost"
	}
	return reason, nil
}
