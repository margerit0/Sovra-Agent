package store

import (
	"context"
	"database/sql"
	"time"
	"unicode/utf8"

	"sovra/internal/protocol"
)

type DeliveryState struct {
	Reply
	Revision          int64
	Attempted         bool
	ReconcileOnly     bool
	Failures          int
	Next              time.Time
	Reason, ReceiptID string
}

type Resolution struct{ State, Reason, ReceiptID string }

// 返回的可核对标志不是发送许可。查远端期间不占用写锁或撤权通道。
func deliveryState(ctx context.Context, tx *sql.Tx, key string, now time.Time) (DeliveryState, bool, error) {
	var d DeliveryState
	r, err := scanReply(tx.QueryRowContext(ctx, replySQL+`WHERE o.key=?`, key))
	if err != nil {
		return d, false, err
	}
	d.Reply = r
	var due int64
	var blocked, valid bool
	err = tx.QueryRow(`SELECT o.revision,o.attempted,o.failures,o.next_ms,o.reason,o.receipt_id,
 EXISTS(SELECT 1 FROM outbox prior WHERE prior.ticket_id=o.ticket_id AND prior.turn<o.turn
 AND prior.source=o.source AND prior.repository=o.repository AND prior.thread=o.thread
 AND prior.state NOT IN ('sent','permanent','cancelled') AND prior.failures<3
 AND (prior.kind<>'question' OR EXISTS(SELECT 1 FROM attention_content c JOIN questions q ON q.question_id=c.question_id
 WHERE c.key=prior.key AND q.state='open'))),
 coalesce((m.status='valid' AND t.phase<>'stopped' AND t.pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold) AND (o.kind='confirmation' OR EXISTS(
 SELECT 1 FROM reports f WHERE f.turn=o.turn AND f.ticket_id=t.id AND f.instruction_rev=t.instruction_rev
 AND ((o.kind='delivery' AND f.status='ready' AND f.patch_digest=o.version AND t.phase='closed')
 OR (o.kind='failure' AND f.status='failed' AND t.phase='failed'))))),0)
 FROM outbox o LEFT JOIN tickets t ON t.id=o.ticket_id LEFT JOIN mandates m ON m.id=t.mandate_id WHERE o.key=?`, key).Scan(&d.Revision, &d.Attempted, &d.Failures, &due, &d.Reason, &d.ReceiptID, &blocked, &valid)
	if err != nil {
		return d, false, err
	}
	if due != 0 {
		d.Next = time.UnixMilli(due)
	}
	if r.State == "sent" || r.State == "permanent" || r.State == "cancelled" && d.Reason == "reopen_check" {
		return d, false, nil
	}
	var attentionAllowed bool
	if attentionKind(r.Kind) {
		valid, attentionAllowed, err = attentionDelivery(ctx, tx, r)
		if err != nil {
			return d, false, err
		}
	}
	if !valid && d.Attempted && (r.State == "unknown" || r.State == "sending") && (r.Kind == "delivery" || r.Kind == "failure") {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM reopen_checks x JOIN tickets t ON t.id=x.ticket_id
 JOIN mandates m ON m.id=t.mandate_id JOIN reports f ON f.ticket_id=t.id
 WHERE t.id=? AND x.state='resumed' AND m.status='valid' AND t.pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold)
 AND f.turn=? AND f.instruction_rev<t.instruction_rev)`, r.TicketID, r.Turn).Scan(&d.ReconcileOnly)
		if err != nil {
			return d, false, err
		}
		valid = d.ReconcileOnly
	}
	// 撤权或暂停后只核对原发送窗口。沿用下方来源与受众检查，不恢复发送资格。
	if !valid && d.Attempted && (r.State == "unknown" || r.State == "sending") {
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 WHERE t.id=? AND (t.phase='stopped' AND m.status='withdrawn' OR t.pause_id<>''))`, r.TicketID).Scan(&d.ReconcileOnly)
		if err != nil {
			return d, false, err
		}
		valid = d.ReconcileOnly
	}
	if !valid {
		return d, false, protocol.ErrDenied
	}
	if blocked || now.Before(d.Next) {
		return d, false, nil
	}
	_, p, err := currentPolicy(ctx, tx)
	if err != nil {
		return d, false, err
	}
	if attentionKind(r.Kind) && !attentionAllowed || !attentionKind(r.Kind) && (!p.Watches(r.Destination.Thread) || p.Disqualified || p.Delisted || p.Source != r.Destination.Source || p.Repository != r.Destination.Repository || p.Requester != r.Destination.Audience || p.Scope != r.Scope || p.MaxStrength < r.Strength) {
		d.State = "held"
		d.Reason = "source_or_audience_disabled"
		return d, false, nil
	}
	return d, true, nil
}

func (s *Store) CheckDelivery(ctx context.Context, key string, now time.Time) (DeliveryState, bool, error) {
	// 禁止在同进程尚在实际交付时观察到 sending 后抢先查询“未收”。
	var ticket int64
	if err := s.reader.QueryRowContext(ctx, "SELECT coalesce(ticket_id,0) FROM outbox WHERE key=?", key).Scan(&ticket); err != nil {
		return DeliveryState{}, false, err
	}
	f := s.fence(ticket)
	f.Lock()
	defer f.Unlock()
	var d DeliveryState
	var query bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		d, query, err = deliveryState(ctx, tx, key, now)
		return err
	})
	return d, query, err
}

func persistDelivery(tx *sql.Tx, d *DeliveryState, now time.Time, out Resolution) error {
	d.State = out.State
	d.Reason = out.Reason
	d.ReceiptID = out.ReceiptID
	d.Revision++
	d.Next = time.Time{}
	var due int64
	switch out.State {
	case "unknown":
		delay := min(300, 5<<min(d.Failures, 6))
		d.Failures++
		due = now.Add(time.Duration(delay) * time.Second).UnixMilli()
		d.Next = time.UnixMilli(due)
	case "sent":
		d.Failures = 0
	case "sending":
		d.Attempted = true
	case "held", "permanent":
	default:
		return protocol.ErrDenied
	}
	_, err := tx.Exec(`UPDATE outbox SET state=?,revision=?,failures=?,next_ms=?,reason=?,receipt_id=?,attempted=? WHERE key=?`, d.State, d.Revision, d.Failures, due, d.Reason, d.ReceiptID, d.Attempted, d.Key)
	return err
}

// ResolveDelivery 用版本仲裁并发查询，实际交付前再读当前授权。首次交付或确认未收才进入
// sending；崩溃后此状态仍需查询，不能以本机没有回执为理由直接发送。
func (s *Store) ResolveDelivery(ctx context.Context, prior DeliveryState, now time.Time, out Resolution, send func() Resolution) (DeliveryState, error) {
	f := s.fence(prior.TicketID)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	s.sourceGate.RLock()
	defer s.sourceGate.RUnlock()
	var d DeliveryState
	var submit bool
	err := s.write(ctx, func(tx *sql.Tx) error {
		var ok bool
		var err error
		d, ok, err = deliveryState(ctx, tx, prior.Key, now)
		// 仅补记撤权前已发送、核对在途的原回执。不能携带发送回调或改投。
		if err == protocol.ErrDenied && send == nil && out.State == "sent" && out.Reason == "received" &&
			out.ReceiptID != "" && len(out.ReceiptID) <= 256 && utf8.ValidString(out.ReceiptID) &&
			d.Attempted && (d.State == "unknown" || d.State == "sending") && d.Revision == prior.Revision && d.Reply == prior.Reply {
			var withdrawn bool
			if queryErr := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=? AND (t.phase='stopped' AND m.status='withdrawn' OR t.pause_id<>'' OR m.status='revoked' AND t.phase='closed' AND EXISTS(SELECT 1 FROM reopen_checks x WHERE x.ticket_id=t.id AND x.state='revoked')))", d.TicketID).Scan(&withdrawn); queryErr != nil {
				return queryErr
			}
			if withdrawn {
				return persistDelivery(tx, &d, now, out)
			}
		}
		if err != nil || !ok || d.Revision != prior.Revision {
			return err
		}
		if d.Reply != prior.Reply {
			return protocol.ErrDenied
		}
		if d.ReconcileOnly && (out.State != "sent" || out.Reason != "received" || send != nil || out.ReceiptID == "" || len(out.ReceiptID) > 256 || !utf8.ValidString(out.ReceiptID)) {
			return nil
		}
		submit = out.State == "sending"
		if submit && (send == nil || out.Reason == "first_submission" && d.Attempted) {
			return protocol.ErrDenied
		}
		return persistDelivery(tx, &d, now, out)
	})
	if err != nil {
		return DeliveryState{}, err
	}
	if !submit {
		return d, nil
	}
	// 本机受控接收端必须在返回前完成接收，不能在后台另行提交或自行重试。
	result := send()
	err = s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error { return persistDelivery(tx, &d, now, result) })
	if err != nil {
		return DeliveryState{}, err
	}
	return d, nil
}
