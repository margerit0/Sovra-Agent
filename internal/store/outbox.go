package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

type Destination struct{ Source, Repository, Thread, Audience string }
type Turn struct {
	Seq, EvalPosition, TriggerID, TicketID int64
	Outcome, QuestionRef, ResultRef        string
}
type Reply struct {
	Key                         string
	Turn, TicketID, TriggerID   int64
	Destination                 Destination
	Kind, Scope, Version, State string
	EventID                     string
	Base                        string
	Strength                    domain.Strength
}

// 同一条确认意图只转换一次；受众、目标对话和工单一律从原接单关系派生。
func enqueue(tx *sql.Tx, turn, ticket int64, kind, version string) error {
	var key string
	return tx.QueryRow(`INSERT INTO outbox(key,turn,ticket_id,trigger_id,kind,source,repository,thread,audience,version,attempted)
 SELECT ?,u.seq,t.id,r.id,?,r.source,r.repository,r.thread,m.requester,?,0
 FROM tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 JOIN triggers r ON r.id=d.trigger_id JOIN main_turns u ON u.trigger_id=r.id AND u.ticket_id=t.id
 JOIN confirmation_intents c ON c.trigger_id=r.id AND c.ticket_id=t.id
 WHERE t.id=? AND u.seq=? AND m.status='valid' AND t.phase NOT IN ('paused','stopped')
 RETURNING key`, rand.Text(), kind, version, ticket, turn).Scan(&key)
}

// RouteNext 提交一轮及其待发意图。前面仍有未决评估时不越过缺口。
func (s *Store) RouteNext(ctx context.Context) (bool, error) {
	advanced := false
	err := s.write(ctx, func(tx *sql.Tx) error {
		var t Turn
		var status, mandate string
		err := tx.QueryRow(`SELECT e.position,e.trigger_id,e.status,coalesce(d.state,'unavailable'),coalesce(c.ticket_id,0),coalesce(m.status,'')
 FROM evals e LEFT JOIN decisions d ON d.eval_id=e.eval_id LEFT JOIN mandates m ON m.decision_id=d.id
 LEFT JOIN confirmation_intents c ON c.trigger_id=d.trigger_id
 WHERE e.position>coalesce((SELECT max(eval_position) FROM main_turns),0) ORDER BY e.position LIMIT 1`).Scan(&t.EvalPosition, &t.TriggerID, &status, &t.Outcome, &t.TicketID, &mandate)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if status == "running" {
			return nil
		}
		err = tx.QueryRow(`INSERT INTO main_turns(eval_position,trigger_id,ticket_id,outcome) VALUES(?,?,nullif(?,0),?) RETURNING seq`, t.EvalPosition, t.TriggerID, t.TicketID, t.Outcome).Scan(&t.Seq)
		if err != nil {
			return err
		}
		advanced = true
		if t.Outcome != "accepted" {
			return nil
		}
		state := "cancelled"
		if mandate == "valid" {
			if err = enqueue(tx, t.Seq, t.TicketID, "confirmation", ""); err != nil {
				return err
			}
			state = "queued"
		}
		var id int64
		err = tx.QueryRow(`UPDATE confirmation_intents SET state=? WHERE trigger_id=? AND ticket_id=? AND state IN ('pending','cancelled') RETURNING id`, state, t.TriggerID, t.TicketID).Scan(&id)
		if err != nil || state != "queued" {
			return err
		}
		return emitNotices(tx, t.TicketID)
	})
	return advanced && err == nil, err
}

func (s *Store) Turns(ctx context.Context, after int64) ([]Turn, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT seq,coalesce(eval_position,0),trigger_id,coalesce(ticket_id,0),outcome,question_ref,result_ref FROM main_turns WHERE seq>? ORDER BY seq LIMIT 100`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []Turn
	for rows.Next() {
		var t Turn
		if err = rows.Scan(&t.Seq, &t.EvalPosition, &t.TriggerID, &t.TicketID, &t.Outcome, &t.QuestionRef, &t.ResultRef); err != nil {
			return nil, err
		}
		turns = append(turns, t)
	}
	return turns, rows.Err()
}

const replySQL = `SELECT o.key,o.turn,coalesce(o.ticket_id,0),o.trigger_id,r.event_id,o.source,o.repository,o.thread,o.audience,o.kind,coalesce(m.scope,r.scope),o.version,o.state,coalesce(m.strength,r.strength),coalesce((SELECT b.base_ref FROM workspace_bindings b WHERE b.ticket_id=t.id AND o.kind='delivery'),'') FROM outbox o JOIN triggers r ON r.id=o.trigger_id LEFT JOIN tickets t ON t.id=o.ticket_id LEFT JOIN mandates m ON m.id=t.mandate_id `

func scanReply(row interface{ Scan(...any) error }) (Reply, error) {
	var r Reply
	d := &r.Destination
	err := row.Scan(&r.Key, &r.Turn, &r.TicketID, &r.TriggerID, &r.EventID, &d.Source, &d.Repository, &d.Thread, &d.Audience, &r.Kind, &r.Scope, &r.Version, &r.State, &r.Strength, &r.Base)
	return r, err
}

// Replies 仅返回内部队列事实，不是当前发送或读取正文许可。
func (s *Store) Replies(ctx context.Context, ticket int64) ([]Reply, error) {
	rows, err := s.reader.QueryContext(ctx, replySQL+`WHERE coalesce(o.ticket_id,0)=? ORDER BY o.turn LIMIT 100`, ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var v []Reply
	for rows.Next() {
		r, err := scanReply(rows)
		if err != nil {
			return nil, err
		}
		v = append(v, r)
	}
	return v, rows.Err()
}
func (s *Store) VisibleReply(ctx context.Context, key string, d Destination) (Reply, error) {
	if s.snapshotID != "" {
		return Reply{}, ErrRestoring
	}
	r, err := scanReply(s.reader.QueryRowContext(ctx, replySQL+`WHERE o.key=?`, key))
	if errors.Is(err, sql.ErrNoRows) || err == nil && r.Destination != d {
		return Reply{}, protocol.ErrDenied
	}
	if err != nil {
		return r, err
	}
	if attentionKind(r.Kind) {
		valid, allowed, e := attentionDelivery(ctx, s.reader, r)
		if e != nil {
			return Reply{}, e
		}
		if !valid || !allowed {
			return Reply{}, protocol.ErrDenied
		}
	} else {
		var valid bool
		err = s.reader.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=? AND t.pause_id='' AND m.status='valid' AND t.phase NOT IN ('paused','stopped'))`, r.TicketID).Scan(&valid)
		if err != nil {
			return Reply{}, err
		}
		if !valid {
			return Reply{}, protocol.ErrDenied
		}
	}
	return r, nil
}
