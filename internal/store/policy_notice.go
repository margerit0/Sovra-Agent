package store

import (
	"database/sql"
	"strconv"

	"sovra/internal/domain"
)

type mandateBasis struct {
	source, repository, thread, requester, scope, basis, rule string
	strength                                                  domain.Strength
}

func (m mandateBasis) valid(p domain.Policy) bool {
	if !p.Valid() || !p.Watches(m.thread) || p.Disqualified || p.Delisted || m.source != p.Source || m.repository != p.Repository || m.scope != p.Scope || m.requester != p.Requester || m.strength > p.MaxStrength {
		return false
	}
	switch m.basis {
	case "explicit_allowlist":
		return true
	case "inferred":
		return p.Auto && !p.RuleDisabled && m.rule == p.RuleID
	default:
		return false
	}
}

// 只通知本次从满足变为不满足的在办单。未排入确认的先登记，随确认按版本顺序出队。
func policyChanges(tx *sql.Tx, rev int64, old, next domain.Policy) error {
	rows, err := tx.Query(`SELECT t.id,m.source,m.repository,r.thread,m.requester,m.scope,m.basis,m.rule_id,m.strength
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 JOIN triggers r ON r.id=d.trigger_id WHERE m.status='valid' AND t.phase NOT IN ('closed','stopped') ORDER BY t.id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var m mandateBasis
		if err = rows.Scan(&id, &m.source, &m.repository, &m.thread, &m.requester, &m.scope, &m.basis, &m.rule, &m.strength); err != nil {
			return err
		}
		if m.valid(old) && !m.valid(next) {
			ids = append(ids, id)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err = tx.Exec("INSERT INTO policy_notices(ticket_id,revision) VALUES(?,?)", id, rev); err != nil {
			return err
		}
		if err = emitNotices(tx, id); err != nil {
			return err
		}
	}
	return nil
}

func emitNotices(tx *sql.Tx, id int64) error {
	rows, err := tx.Query(`SELECT n.revision,o.trigger_id,o.source,o.repository,o.thread,o.audience
 FROM policy_notices n JOIN outbox o USING(ticket_id) WHERE n.ticket_id=? AND n.reply_key IS NULL
 AND o.kind='confirmation' ORDER BY n.revision`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	var revs []int64
	var trigger int64
	var dest Destination
	for rows.Next() {
		var rev int64
		if err = rows.Scan(&rev, &trigger, &dest.Source, &dest.Repository, &dest.Thread, &dest.Audience); err != nil {
			return err
		}
		revs = append(revs, rev)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, rev := range revs {
		r, err := enqueueAttention(tx, trigger, id, dest, "status_answer", AttentionContent{Kind: "policy_change", Resource: strconv.FormatInt(rev, 10)})
		if err != nil {
			return err
		}
		if _, err = tx.Exec("UPDATE policy_notices SET reply_key=? WHERE ticket_id=? AND revision=?", r.Key, id, rev); err != nil {
			return err
		}
	}
	return nil
}
