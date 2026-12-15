package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"sovra/internal/domain"
	"sovra/internal/protocol"
)

var attentionName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_./-]{0,150}$`)

// 只有结构化事实进入回复；原文、日志和模型自由文本不进入此记录。
type AttentionContent struct {
	Options                             []string
	Awaiting                            int
	Action, Target, Phase               string
	Received, Consumed                  int64
	Verified                            bool
	QuestionID, Kind, Resource, PauseID string
}
type WorkIntent struct{ Action, Target string }
type QuestionRequest struct {
	TicketID, TriggerID     int64
	PauseID, Kind, Resource string
}
type Question struct {
	ID, PauseID, Kind, Resource, State, ReplyKey string
	TicketID, TriggerID                          int64
	Destination                                  Destination
}

const questionSQL = `SELECT q.question_id,coalesce(q.ticket_id,0),q.trigger_id,q.pause_id,q.kind,q.resource,q.state,
 q.source,q.repository,q.thread,q.audience,coalesce(c.key,'') FROM questions q LEFT JOIN attention_content c ON c.question_id=q.question_id `

func scanQuestion(row interface{ Scan(...any) error }) (Question, error) {
	var q Question
	err := row.Scan(&q.ID, &q.TicketID, &q.TriggerID, &q.PauseID, &q.Kind, &q.Resource, &q.State,
		&q.Destination.Source, &q.Destination.Repository, &q.Destination.Thread, &q.Destination.Audience, &q.ReplyKey)
	return q, err
}
func (s *Store) Questions(ctx context.Context, ticket int64) ([]Question, error) {
	rows, err := s.reader.QueryContext(ctx, questionSQL+`WHERE coalesce(q.ticket_id,0)=? ORDER BY q.rowid`, ticket)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Question
	for rows.Next() {
		q, e := scanQuestion(rows)
		if e != nil {
			return nil, e
		}
		all = append(all, q)
	}
	return all, rows.Err()
}

// 身份与归属从已保存的事件推导，Gate 的旧决定只作定位，当前规则另核。
func attentionEvent(ctx context.Context, tx *sql.Tx, trigger, ticket int64) (domain.Event, error) {
	e, err := loadEvent(ctx, tx, trigger)
	if err != nil {
		return e, err
	}
	_, p, err := currentPolicy(ctx, tx)
	if err != nil {
		return e, err
	}
	if e.AuthorKind != domain.Human || domain.Gate(p, e, domain.History{Owned: true}).Route != domain.FollowUp {
		return e, protocol.ErrDenied
	}
	var ok bool
	err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id
 JOIN decisions d ON d.id=m.decision_id JOIN triggers r ON r.id=d.trigger_id
 WHERE t.id=? AND m.status='valid' AND t.phase<>'stopped' AND m.requester=? AND m.source=?
 AND m.repository=? AND m.scope=? AND m.strength>=? AND r.thread=?
 AND (r.id=? OR EXISTS(SELECT 1 FROM worker_inputs i WHERE i.ticket_id=t.id AND i.trigger_id=?)))`,
		ticket, e.AuthorID, e.Key.Source, e.Key.Repository, e.Scope, e.Strength, e.Thread, trigger, trigger).Scan(&ok)
	if err == nil && !ok {
		err = protocol.ErrDenied
	}
	return e, err
}

func enqueueAttention(tx *sql.Tx, trigger, ticket int64, d Destination, kind string, c AttentionContent) (Reply, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return Reply{}, err
	}
	var turn int64
	if err = tx.QueryRow(`INSERT INTO main_turns(trigger_id,ticket_id,outcome,question_ref,result_ref)
 VALUES(?,nullif(?,0),?,?,?) RETURNING seq`, trigger, ticket, kind, c.QuestionID, protocol.Digest(raw)).Scan(&turn); err != nil {
		return Reply{}, err
	}
	key := rand.Text()
	_, err = tx.Exec(`INSERT INTO outbox(key,turn,ticket_id,trigger_id,kind,source,repository,thread,audience,version,attempted)
 VALUES(?,?,nullif(?,0),?,?,?,?,?,?,?,0)`, key, turn, ticket, trigger, kind, d.Source, d.Repository, d.Thread, d.Audience, protocol.Digest(raw))
	if err != nil {
		return Reply{}, err
	}
	if _, err = tx.Exec(`INSERT INTO attention_content VALUES(?,?,nullif(?,''))`, key, string(raw), c.QuestionID); err != nil {
		return Reply{}, err
	}
	return scanReply(tx.QueryRow(replySQL+`WHERE o.key=?`, key))
}

// 同一输入只能选择一种答复语义。重投不会创建新主会话轮次或发送键。
func (s *Store) Attend(ctx context.Context, trigger int64, intent WorkIntent, query bool) (Reply, error) {
	if trigger <= 0 || !query && (intent.Action != "edit" && intent.Action != "verify" || !attentionName.MatchString(intent.Target)) {
		return Reply{}, protocol.ErrDenied
	}
	var r Reply
	err := s.write(ctx, func(tx *sql.Tx) error {
		kind := "request_confirmation"
		if query {
			kind = "status_answer"
		}
		var key, oldKind, action, target string
		err := tx.QueryRow(`SELECT key,kind,action,target FROM attention_requests WHERE trigger_id=?`, trigger).Scan(&key, &oldKind, &action, &target)
		if err == nil {
			if oldKind != kind || action != intent.Action || target != intent.Target {
				return protocol.ErrConflict
			}
			r, err = scanReply(tx.QueryRow(replySQL+`WHERE o.key=?`, key))
			return err
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		o, err := outcome(ctx, tx, trigger)
		if err != nil {
			return err
		}
		e, err := attentionEvent(ctx, tx, trigger, o.TicketID)
		if err != nil {
			return err
		}
		if e.Kind != domain.Comment {
			return protocol.ErrDenied
		}
		content := AttentionContent{Action: intent.Action, Target: intent.Target}
		if query {
			err = tx.QueryRow(`SELECT CASE WHEN pause_id<>'' THEN 'paused' ELSE phase END,
 (SELECT count(*) FROM worker_inputs WHERE ticket_id=t.id),
 (SELECT count(*) FROM worker_inputs WHERE ticket_id=t.id AND consumed_by IS NOT NULL),
 phase='closed' AND NOT EXISTS(SELECT 1 FROM worker_inputs WHERE ticket_id=t.id AND consumed_by IS NULL)
 AND EXISTS(SELECT 1 FROM reports WHERE ticket_id=t.id AND instruction_rev=t.instruction_rev AND status='ready' AND verdict='passed')
 FROM tickets t WHERE id=?`, o.TicketID).Scan(&content.Phase, &content.Received, &content.Consumed, &content.Verified)
			if err != nil {
				return err
			}
		}
		r, err = enqueueAttention(tx, trigger, o.TicketID, Destination{e.Key.Source, e.Key.Repository, e.Thread, e.AuthorID}, kind, content)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO attention_requests VALUES(?,?,?,?,?)`, trigger, kind, intent.Action, intent.Target, r.Key)
		return err
	})
	return r, err
}

func askQuestion(tx *sql.Tx, r QuestionRequest, d Destination, options []string) (Question, error) {
	var id string
	err := tx.QueryRow(`SELECT question_id FROM question_requests WHERE trigger_id=? AND kind=? AND resource=? AND pause_id=?`,
		r.TriggerID, r.Kind, r.Resource, r.PauseID).Scan(&id)
	if err == nil {
		return scanQuestion(tx.QueryRow(questionSQL+`WHERE q.question_id=?`, id))
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Question{}, err
	}
	q, err := scanQuestion(tx.QueryRow(questionSQL+`WHERE q.state='open' AND (q.ticket_id=? OR
 (?=0 AND q.ticket_id IS NULL AND q.source=? AND q.repository=? AND q.thread=? AND q.audience=?))`, r.TicketID, r.TicketID, d.Source, d.Repository, d.Thread, d.Audience))
	if errors.Is(err, sql.ErrNoRows) {
		id = rand.Text()
		_, err = tx.Exec(`INSERT INTO questions(question_id,ticket_id,trigger_id,pause_id,kind,resource,source,repository,thread,audience,state)
 VALUES(?,nullif(?,0),?,?,?,?,?,?,?,?,'open')`, id, r.TicketID, r.TriggerID, r.PauseID, r.Kind, r.Resource, d.Source, d.Repository, d.Thread, d.Audience)
		if err != nil {
			return Question{}, err
		}
		_, err = enqueueAttention(tx, r.TriggerID, r.TicketID, d, "question", AttentionContent{QuestionID: id, Kind: r.Kind, Resource: r.Resource, PauseID: r.PauseID, Options: options})
		if err != nil {
			return Question{}, err
		}
		q, err = scanQuestion(tx.QueryRow(questionSQL+`WHERE q.question_id=?`, id))
	}
	if err != nil {
		return Question{}, err
	}
	_, err = tx.Exec(`INSERT INTO question_requests VALUES(?,?,?,?,?)`, r.TriggerID, r.Kind, r.Resource, r.PauseID, q.ID)
	return q, err
}

// 仅明确的人工作用才问。状态标签不自动生成问题；障碍引用须来自已提交的主记录。
func (s *Store) AskQuestion(ctx context.Context, r QuestionRequest) (Question, error) {
	if r.TicketID <= 0 || !attentionName.MatchString(r.Resource) ||
		(r.Kind != "permission" && r.Kind != "resource" && r.Kind != "workspace" && r.Kind != "verification") {
		return Question{}, protocol.ErrDenied
	}
	var q Question
	err := s.write(ctx, func(tx *sql.Tx) error {
		e, err := attentionEvent(ctx, tx, r.TriggerID, r.TicketID)
		if err != nil {
			return err
		}
		var valid bool
		err = tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM main_turns WHERE ticket_id=? AND question_ref=?
 AND seq=(SELECT max(seq) FROM main_turns WHERE ticket_id=? AND outcome NOT IN ('request_confirmation','status_answer','question')))
 AND EXISTS(SELECT 1 FROM tickets WHERE id=? AND pause_id=?)`, r.TicketID, r.Resource, r.TicketID, r.TicketID, r.PauseID).Scan(&valid)
		if err != nil {
			return err
		}
		if !valid {
			return protocol.ErrDenied
		}
		q, err = askQuestion(tx, r, Destination{e.Key.Source, e.Key.Repository, e.Thread, e.AuthorID}, nil)
		return err
	})
	return q, err
}

func (s *Store) QuestionState(ctx context.Context, id, state string) error {
	if state != "expired" && state != "superseded" {
		return protocol.ErrDenied
	}
	var ticket int64
	if err := s.reader.QueryRowContext(ctx, `SELECT coalesce(ticket_id,0) FROM questions WHERE question_id=?`, id).Scan(&ticket); err != nil {
		return err
	}
	f := s.fence(ticket)
	f.Lock()
	defer f.Unlock()
	return s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE questions SET state=? WHERE question_id=? AND state='open'`, state, id)
		return err
	})
}

func attentionKind(kind string) bool {
	return kind == "request_confirmation" || kind == "status_answer" || kind == "question"
}

// 有效问题与发送权限分别核对。暂停允许说明状态；永久停止和失效问题不能补发。
func attentionDelivery(ctx context.Context, db rowReader, r Reply) (bool, bool, error) {
	if r.Kind == "question" {
		q, err := scanQuestion(db.QueryRowContext(ctx, questionSQL+`JOIN outbox o ON o.key=c.key WHERE o.key=?`, r.Key))
		if err != nil {
			return false, false, err
		}
		if q.Kind == "target" || q.Kind == "stop_scope" {
			var held bool
			err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM global_hold)`).Scan(&held)
			if err != nil {
				return false, false, err
			}
			if held || q.State != "open" {
				return false, false, nil
			}
			e, err := loadEvent(ctx, db, q.TriggerID)
			if err != nil {
				return false, false, err
			}
			pRev, _, err := currentPolicy(ctx, db)
			if err != nil {
				return false, false, err
			}
			var gRev int64
			if err = db.QueryRowContext(ctx, `SELECT coalesce(max(revision),0) FROM control_rules`).Scan(&gRev); err != nil {
				return false, false, err
			}
			c := domain.Control{Source: q.Destination.Source, EventID: e.Key.EventID, Repository: q.Destination.Repository, Thread: q.Destination.Thread, Ticket: q.TicketID,
				Actor: domain.Principal{ID: e.AuthorID, Kind: e.AuthorKind, Verified: true}, Action: "pause", Visible: true, Explicit: true, PolicyRev: pRev, GrantRev: gRev}
			if q.Kind == "target" {
				allowed, e := targetAudience(ctx, db, c)
				return true, allowed, e
			}
			ok, err := questionCurrent(ctx, db, c, q.ID, q.PauseID)
			if err != nil || !ok {
				return false, false, err
			}
			d, err := evaluateControl(ctx, db, c)
			return true, d.State == "authorized", err
		}
	}
	var valid bool
	err := db.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM global_hold) AND
 EXISTS(SELECT 1 FROM tickets t JOIN mandates m ON m.id=t.mandate_id WHERE t.id=? AND m.status='valid' AND t.phase<>'stopped')
 AND (?<>'question' OR EXISTS(SELECT 1 FROM attention_content c JOIN questions q ON q.question_id=c.question_id
 JOIN tickets t ON t.id=q.ticket_id WHERE c.key=? AND q.state='open' AND q.pause_id=t.pause_id))`, r.TicketID, r.Kind, r.Key).Scan(&valid)
	if err != nil || !valid {
		return valid, false, err
	}
	_, p, err := currentPolicy(ctx, db)
	if err != nil {
		return false, false, err
	}
	allowed := p.Watches(r.Destination.Thread) && !p.Disqualified && !p.Delisted && p.Source == r.Destination.Source && p.Repository == r.Destination.Repository && p.Scope == r.Scope && p.Requester == r.Destination.Audience && p.MaxStrength >= r.Strength
	return true, allowed, nil
}

func (s *Store) AttentionContent(ctx context.Context, key string, d Destination) (AttentionContent, error) {
	var c AttentionContent
	r, err := s.VisibleReply(ctx, key, d)
	if err != nil {
		return c, err
	}
	if !attentionKind(r.Kind) {
		return c, protocol.ErrDenied
	}
	var raw string
	err = s.reader.QueryRowContext(ctx, `SELECT data FROM attention_content WHERE key=?`, key).Scan(&raw)
	if err != nil {
		return c, err
	}
	if protocol.Digest([]byte(raw)) != r.Version {
		return c, protocol.ErrDenied
	}
	err = json.Unmarshal([]byte(raw), &c)
	return c, err
}
