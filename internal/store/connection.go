package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"time"

	"sovra/internal/protocol"
)

// 能力交集只表示设备可提供的资源。模型、工具和人工控制仍分别核权。
func allowedCapabilities(d protocol.Device, body []byte) ([]byte, error) {
	var c protocol.Capabilities
	if json.Unmarshal(body, &c) != nil || c.TrustRev != d.TrustRev {
		return nil, protocol.ErrDenied
	}
	c.Roles = slices.DeleteFunc(c.Roles, func(v string) bool { return !slices.Contains(d.Roles, v) })
	c.Workspaces = slices.DeleteFunc(c.Workspaces, func(v string) bool { return !slices.Contains(d.Workspaces, v) })
	if len(c.Roles) == 0 {
		c.Slots = 0
	}
	return json.Marshal(c)
}

func (s *Store) RegisterControl(ctx context.Context, conn net.Conn, wire []byte) ([]byte, error) {
	e, err := protocol.Decode(bytes.NewReader(wire), protocol.FromRunner)
	if err != nil || e.Type != "register" {
		return nil, protocol.ErrEnvelope
	}
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	if !ok || link.ID != e.DeviceID || link.generation != 0 {
		return nil, protocol.ErrDenied
	}
	var reply []byte
	err = s.write(ctx, func(tx *sql.Tx) error {
		d, err := readDevice(tx.QueryRow(activeDevice, link.CertRef))
		if err != nil || d.ID != link.ID || d.TrustRev != link.TrustRev {
			return protocol.ErrDenied
		}
		allowed, err := allowedCapabilities(d, e.Body)
		if err != nil {
			return err
		}
		err = tx.QueryRow(`INSERT INTO device_connections VALUES(?,1,?,?,'online',1,?)
 ON CONFLICT(device_id) DO UPDATE SET generation=generation+1,trust_rev=excluded.trust_rev,
 observed_at=excluded.observed_at,state='online',capability_rev=capability_rev+1,
 capabilities=excluded.capabilities RETURNING generation`, d.ID, d.TrustRev, time.Now().UnixNano(), string(allowed)).Scan(&link.generation)
		if err != nil {
			return err
		}
		e.Generation = link.generation
		e.Type = "registered"
		e.Body = allowed
		reply, err = json.Marshal(e)
		if err != nil || len(reply) > protocol.MaxMessage {
			return protocol.ErrEnvelope
		}
		return insertControl(tx, e, protocol.FromEngine, reply, nil)
	})
	if err != nil {
		return nil, err
	}
	// 提交是换代点。尚未注册的并发握手不占用当前代次。
	s.links.live[conn] = link
	for other, old := range s.links.live {
		if other != conn && old.ID == link.ID && old.generation != 0 {
			old.expiry.Stop()
			delete(s.links.live, other)
			other.Close()
		}
	}
	return reply, nil
}

func (s *Store) CloseControl(conn net.Conn) {
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	if !ok || link.generation == 0 {
		return
	}
	// 即使库暂不可写也不能让关闭的连接再登记消息。
	delete(s.links.live, conn)
	link.expiry.Stop()
	s.write(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec("UPDATE device_connections SET state='closed' WHERE device_id=? AND generation=?", link.ID, link.generation)
		return err
	})
}

func insertControl(tx *sql.Tx, e protocol.Envelope, dir protocol.Direction, wire, reply []byte) error {
	_, err := tx.Exec("INSERT INTO control_messages VALUES(?,?,?,?,?,?,?,?)", e.DeviceID, e.Generation, dir, e.ID, protocol.Digest(wire), e.Type, string(e.Body), reply)
	return err
}

// RecordControl 只记收发事实。下行登记不派工，回执不改变调用、输入或授权。
func (s *Store) RecordControl(ctx context.Context, conn net.Conn, dir protocol.Direction, wire []byte) ([]byte, error) {
	e, err := protocol.Decode(bytes.NewReader(wire), dir)
	if err != nil {
		return nil, err
	}
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	if !ok || link.ID != e.DeviceID || link.generation == 0 || link.generation != e.Generation {
		return nil, protocol.ErrDenied
	}
	var reply []byte
	var conflict bool
	err = s.write(ctx, func(tx *sql.Tx) error {
		var one int
		if err := tx.QueryRow(`SELECT 1 FROM device_connections c JOIN devices d USING(device_id,trust_rev)
 WHERE c.device_id=? AND c.generation=? AND c.state='online' AND d.disabled_at IS NULL AND d.cert_ref=?`, link.ID, link.generation, link.CertRef).Scan(&one); err != nil {
			return protocol.ErrDenied
		}
		var prior string
		err := tx.QueryRow(`SELECT fingerprint,reply FROM control_messages
 WHERE device_id=? AND generation=? AND direction=? AND id=?`, link.ID, link.generation, dir, e.ID).Scan(&prior, &reply)
		if err == nil {
			if prior == protocol.Digest(wire) {
				return nil
			}
			conflict = true
			_, err = tx.Exec("INSERT OR IGNORE INTO control_message_conflicts VALUES(?,?,?,?,?,?)", link.ID, link.generation, dir, e.ID, protocol.Digest(wire), time.Now().UnixNano())
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		switch e.Type {
		case "request_tool", "stop_assignment", "interrupt_assignment":
			if dir != protocol.FromEngine {
				return protocol.ErrDenied
			}
			return insertControl(tx, e, dir, wire, nil)
		case "recorded":
			if dir != protocol.FromRunner || !matchesRequest(tx, e) {
				return protocol.ErrDenied
			}
			return insertControl(tx, e, dir, wire, nil)
		case "cancel_tool", "reconcile":
			if dir == protocol.FromEngine {
				return insertControl(tx, e, dir, wire, nil)
			}
		case "offline_notice":
		// 本批只登记通知。离线判定与接续留给 Engine。
		case "heartbeat", "capabilities":
			allowed, err := allowedCapabilities(link.Device, e.Body)
			if err != nil {
				return err
			}
			if e.Type == "capabilities" {
				_, err = tx.Exec("UPDATE device_connections SET capabilities=?,capability_rev=capability_rev+1 WHERE device_id=?", string(allowed), link.ID)
			} else {
				_, err = tx.Exec("UPDATE device_connections SET observed_at=? WHERE device_id=?", time.Now().UnixNano(), link.ID)
			}
			if err != nil {
				return err
			}
		default:
			return protocol.ErrDenied
		}
		refs := map[string]string{"ref_id": e.ID}
		if e.Type == "cancel_tool" || e.Type == "reconcile" {
			_ = json.Unmarshal(e.Body, &refs)
			refs["ref_id"] = e.ID
		}
		body, _ := json.Marshal(refs)
		ack := protocol.Envelope{Version: 1, ID: "ack-" + protocol.Digest(wire), Type: "recorded", DeviceID: link.ID, Generation: link.generation, Body: body}
		reply, err = json.Marshal(ack)
		if err != nil {
			return err
		}
		if err = insertControl(tx, e, dir, wire, reply); err != nil {
			return err
		}
		return insertControl(tx, ack, protocol.FromEngine, reply, nil)
	})
	if err != nil {
		return nil, err
	}
	if conflict {
		return nil, protocol.ErrConflict
	}
	return reply, nil
}

func matchesRequest(tx *sql.Tx, e protocol.Envelope) bool {
	var receipt map[string]string
	if json.Unmarshal(e.Body, &receipt) != nil {
		return false
	}
	var raw string
	if tx.QueryRow(`SELECT body FROM control_messages WHERE device_id=? AND generation=?
 AND direction='engine' AND id=? AND kind IN ('request_tool','stop_assignment','interrupt_assignment','cancel_tool','reconcile')`, e.DeviceID, e.Generation, receipt["ref_id"]).Scan(&raw) != nil {
		return false
	}
	var request map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &request) != nil {
		return false
	}
	for _, k := range []string{"ticket_id", "operation_id", "call_id", "decision_id"} {
		if _, ok := request[k]; !ok {
			continue
		}
		var want string
		if json.Unmarshal(request[k], &want) != nil || receipt[k] != want {
			return false
		}
	}
	return true
}
