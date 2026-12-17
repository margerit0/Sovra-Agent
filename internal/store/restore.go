package store

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
)

// 范围缺口始终与快照内的逐项事实分开。快照里甚至可能还没有相关工单。
const restoreInventory = `INSERT INTO restore_checks(kind,ticket_id,subject,status)
 VALUES ('authority',0,'after_snapshot','unknown'),('charge',0,'after_snapshot','unknown'),
 ('cleanup',0,'after_snapshot','unknown'),('external',0,'after_snapshot','unknown');
 INSERT INTO restore_checks(kind,ticket_id,subject,status)
 SELECT 'mandate',t.id,hex(r.fingerprint),'unknown' FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id
 UNION ALL SELECT 'reply',ticket_id,key,'unknown' FROM outbox
 UNION ALL SELECT 'call',ticket_id,call_id,'unknown' FROM tool_calls
 UNION ALL SELECT 'cloud_evidence',ticket_id,id,'missing' FROM cloud_evidence
 UNION ALL SELECT 'evidence',ticket_id,patch_digest,'missing' FROM reports WHERE status='ready'`

type RestoreCheck struct {
	ID, TicketID                 int64
	Kind, Subject, Status, Proof string
}

// RestoreChecks 返回快照标识和一页核对事实；只供内部审计，不授予读取正文的权限。
func (s *Store) RestoreChecks(ctx context.Context, after int64) (string, []RestoreCheck, error) {
	if s.snapshotID == "" || after < 0 {
		return "", nil, errReview
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT rowid,kind,ticket_id,subject,status,proof FROM restore_checks WHERE rowid>? ORDER BY rowid LIMIT 100`, after)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	var page []RestoreCheck
	for rows.Next() {
		var c RestoreCheck
		if err = rows.Scan(&c.ID, &c.Kind, &c.TicketID, &c.Subject, &c.Status, &c.Proof); err != nil {
			return "", nil, err
		}
		page = append(page, c)
	}
	return s.snapshotID, page, rows.Err()
}

var errReview = errors.New("核对来源、快照或原操作不符")

// 一条 SELECT 固定同一读快照。当前账本没有记录、发送中、只有登记回执、两端结果
// 不符都不能证明未执行。连快照之后才出现的对象也保留核对项，绝不反向建单。
const laterFacts = `SELECT 'mandate',t.id,hex(r.fingerprint),
 CASE WHEN m.status IN ('revoked','withdrawn') AND t.phase='stopped' THEN m.status ELSE 'unknown' END,''
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id
 UNION ALL SELECT 'reply',ticket_id,key,CASE WHEN state='sent' AND receipt_id<>'' THEN 'sent' ELSE 'unknown' END,receipt_id FROM outbox
 UNION ALL SELECT 'call',c.ticket_id,c.call_id,
 CASE WHEN c.state='completed' AND l.state='completed' AND c.result_ref=l.result_ref AND c.result_ref<>'' THEN 'completed' ELSE 'unknown' END,coalesce(c.result_ref,'')
 FROM tool_calls c LEFT JOIN local_receipts l ON c.call_id=l.call_id AND c.ticket_id=l.ticket_id AND c.operation_id=l.operation_id AND c.fingerprint=l.fingerprint
 UNION ALL SELECT 'cloud_evidence',ticket_id,id,CASE WHEN state='available' THEN 'missing' ELSE state END,'' FROM cloud_evidence
 UNION ALL SELECT 'evidence',ticket_id,patch_digest,'missing','' FROM reports WHERE status='ready'`

// ReconcileRestore 只接受仍可用的同源活动账本。补记已撤权、已发生的事实，不从
// 另一个时间点的 valid 或 pending 推断当前许可。返回 nil 仅说明本次比对已入账。
func (s *Store) ReconcileRestore(ctx context.Context, current *Store) error {
	if s.snapshotID == "" || current == nil || current.snapshotID != "" || current.origin != s.origin {
		return errReview
	}
	current.lifecycle.RLock()
	defer current.lifecycle.RUnlock()
	if current.closed {
		return errReview
	}
	rows, err := current.reader.QueryContext(ctx, laterFacts)
	if err != nil {
		return err
	}
	defer rows.Close()
	// 分批落入隔离账本；不在原账本的写事务内做核对。
	var items []RestoreCheck
	for rows.Next() {
		var c RestoreCheck
		if err = rows.Scan(&c.Kind, &c.TicketID, &c.Subject, &c.Status, &c.Proof); err != nil {
			return err
		}
		if c.Status == "unknown" {
			c.Proof = ""
		}
		items = append(items, c)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for len(items) > 0 {
		batch := items[:min(64, len(items))]
		err = s.transact(ctx, func(tx *sql.Tx) error {
			for _, c := range batch {
				if err := c.apply(tx); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
		items = items[len(batch):]
	}
	return nil
}

func (c RestoreCheck) apply(tx *sql.Tx) error {
	var err error
	switch c.Status {
	case "inaccessible", "purged":
		if c.Kind == "cloud_evidence" {
			_, err = tx.Exec("UPDATE cloud_evidence SET state=? WHERE ticket_id=? AND id=? AND state<>'purged'", c.Status, c.TicketID, c.Subject)
		}
	case "revoked", "withdrawn":
		// 不能据撤权倒推快照中已登记的调用没有启动。
		_, err = tx.Exec(`UPDATE tickets SET phase='stopped',epoch=epoch+1 WHERE id=? AND phase<>'stopped' AND mandate_id IN
 (SELECT m.id FROM mandates m JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id WHERE hex(r.fingerprint)=?)`, c.TicketID, c.Subject)
		if err == nil {
			_, err = tx.Exec(`UPDATE mandates SET status=? WHERE id=(SELECT mandate_id FROM tickets WHERE id=? AND phase='stopped')`, c.Status, c.TicketID)
		}
	case "sent":
		_, err = tx.Exec(`UPDATE outbox SET state='sent',reason='reconciled',receipt_id=?,revision=revision+1,failures=0,next_ms=0 WHERE key=? AND ticket_id=? AND state<>'sent'`, c.Proof, c.Subject, c.TicketID)
	case "completed":
		var registered bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM local_receipts WHERE call_id=? AND ticket_id=?)`, c.Subject, c.TicketID).Scan(&registered)
		if err == nil && registered {
			err = setCallState(tx, c.Subject, "completed", c.Proof)
		}
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO restore_checks(kind,ticket_id,subject,status,proof) VALUES(?,?,?,?,?)
 ON CONFLICT(kind,ticket_id,subject) DO UPDATE SET status=excluded.status,proof=excluded.proof
 WHERE restore_checks.status IN ('unknown','missing','pending') OR (excluded.kind='cloud_evidence' AND restore_checks.status='inaccessible' AND excluded.status='purged')`, c.Kind, c.TicketID, c.Subject, c.Status, c.Proof)
	return err
}

var restoreRef = regexp.MustCompile(`^[a-zA-Z0-9_:-]{1,128}$`)

// NoteRestoreFact 仅接收 Engine 已核准的原费用请求或清理凭据引用。没有金额释放、
// 证据复活或解锁语义。单个请求已结算不表示没有其他请求；F02/F04 各自负责完整核验。
func (s *Store) NoteRestoreFact(ctx context.Context, snapshot string, c RestoreCheck) error {
	if snapshot == "" || snapshot != s.snapshotID || c.TicketID <= 0 || !restoreRef.MatchString(c.Proof) {
		return errReview
	}
	switch c.Kind {
	case "charge":
		if !restoreRef.MatchString(c.Subject) || c.Status != "pending" && c.Status != "settled" {
			return errReview
		}
	case "evidence":
		if !digestPattern.MatchString(c.Subject) || c.Status != "purged" {
			return errReview
		}
	default:
		return errReview
	}
	return s.transact(ctx, func(tx *sql.Tx) error {
		var known bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM restore_checks WHERE ticket_id=? AND (kind='mandate' AND ?='charge' OR kind='evidence' AND subject=? AND ?='evidence'))`, c.TicketID, c.Kind, c.Subject, c.Kind).Scan(&known); err != nil {
			return err
		}
		if !known {
			return errReview
		}
		var state, proof string
		err := tx.QueryRow("SELECT status,proof FROM restore_checks WHERE kind=? AND ticket_id=? AND subject=?", c.Kind, c.TicketID, c.Subject).Scan(&state, &proof)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if state == c.Status && proof == c.Proof {
			return nil
		}
		if state != "" && state != "missing" && !(state == "pending" && c.Status == "settled") {
			return errReview
		}
		return c.apply(tx)
	})
}
