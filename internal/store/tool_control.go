package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"strconv"

	"sovra/internal/protocol"
)

// 原调用的传输记录跨连接保留。未知不以新消息号重发；recorded 仍不是执行事实。
func toolControl(ctx context.Context, db rowReader, device string, c protocol.Call) (bool, bool, error) {
	var body, id string
	var generation int64
	err := db.QueryRowContext(ctx, `SELECT generation,id,body FROM control_messages WHERE device_id=? AND direction='engine'
 AND kind='request_tool' AND json_extract(body,'$.ticket_id')=? AND json_extract(body,'$.operation_id')=?
 AND json_extract(body,'$.call_id')=? ORDER BY rowid LIMIT 1`, device, strconv.FormatInt(c.TicketID, 10), c.Operation.ID, c.CallID).Scan(&generation, &id, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !protocol.MatchesTool(protocol.Envelope{Type: "request_tool", Body: []byte(body)}, c) {
		return true, false, protocol.ErrConflict
	}
	var recorded bool
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM control_messages WHERE device_id=? AND generation=?
 AND direction='runner' AND kind='recorded' AND json_extract(body,'$.ref_id')=?)`, device, generation, id).Scan(&recorded)
	return true, recorded, err
}

// BeginToolControl 只保存一次传输意图。原操作、指令与当前连接仍须有效。
// 不持有数据库事务等待 WSS，也不从设备配对推导模型或人工授权。
func (s *Store) BeginToolControl(ctx context.Context, conn net.Conn, c protocol.Call, wire []byte) (send, recorded bool, err error) {
	e, err := protocol.Decode(bytes.NewReader(wire), protocol.FromEngine)
	if err != nil || !protocol.MatchesTool(e, c) {
		return false, false, protocol.ErrDenied
	}
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	if !ok || link.ID != e.DeviceID || link.generation != e.Generation || link.generation <= 0 {
		return false, false, protocol.ErrDenied
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		if err := currentWorker(tx, c.Assignment); err != nil {
			return err
		}
		var fingerprint []byte
		if err := tx.QueryRow("SELECT fingerprint FROM tool_calls WHERE call_id=? AND ticket_id=? AND operation_id=? AND attempt_id=?",
			c.CallID, c.TicketID, c.Operation.ID, c.AttemptID).Scan(&fingerprint); err != nil {
			return err
		}
		fp := c.Fingerprint()
		if !bytes.Equal(fingerprint, fp[:]) {
			return protocol.ErrConflict
		}
		found, known, err := toolControl(ctx, tx, link.ID, c)
		if err != nil {
			return err
		}
		if found {
			recorded = known
			return nil
		}
		if err = insertControl(tx, e, protocol.FromEngine, wire, nil); err != nil {
			return err
		}
		send = true
		return nil
	})
	return send, recorded, err
}

func (s *Store) ToolControlRecorded(ctx context.Context, conn net.Conn, c protocol.Call) (bool, error) {
	s.links.Lock()
	defer s.links.Unlock()
	link, ok := s.links.live[conn]
	if !ok || link.generation <= 0 {
		return false, protocol.ErrDenied
	}
	_, recorded, err := toolControl(ctx, s.reader, link.ID, c)
	return recorded, err
}
