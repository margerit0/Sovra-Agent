package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"strings"

	"sovra/internal/protocol"
	"sovra/internal/provider"
)

type PullTarget struct {
	Repository, HeadRepository, HeadBranch, BaseBranch, HeadSHA, BaseSHA, ResultRevision string
	RepositoryID, HeadRepositoryID                                                       int64
}

var pullRepo = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_][a-z0-9._-]*$`)
var pullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)
var pullBranch = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,100}$`)

func (t PullTarget) Valid() bool {
	for _, b := range []string{t.HeadBranch, t.BaseBranch} {
		if !pullBranch.MatchString(b) || strings.Contains(b, "..") || strings.Contains(b, "//") || strings.HasSuffix(b, "/") || strings.HasSuffix(b, ".lock") {
			return false
		}
	}
	return pullRepo.MatchString(t.Repository) && pullRepo.MatchString(t.HeadRepository) && pullSHA.MatchString(t.HeadSHA) && pullSHA.MatchString(t.BaseSHA) && digestPattern.MatchString(t.ResultRevision) && t.RepositoryID > 0 && t.HeadRepositoryID > 0
}
func (t PullTarget) Ref() string { b, _ := json.Marshal(t); return protocol.Digest(b) }

type PullDelivery struct {
	EffectID, ReplyKey, State, ReceiptID, URL string
	Target                                    PullTarget
	Reply                                     Reply
	Revision, GrantRevision                   int64
	Attempted, Allowed                        bool
}

func readPull(ctx context.Context, db rowReader, effect string) (PullDelivery, error) {
	p := PullDelivery{EffectID: effect}
	var raw, ref string
	err := db.QueryRowContext(ctx, `SELECT d.reply_key,d.target_ref,d.target,d.revision,d.state,d.attempted,d.receipt_ref,d.url,coalesce(g.revision,0)
 FROM pull_deliveries d LEFT JOIN pull_grants g USING(effect_id) WHERE d.effect_id=?`, effect).Scan(&p.ReplyKey, &ref, &raw, &p.Revision, &p.State, &p.Attempted, &p.ReceiptID, &p.URL, &p.GrantRevision)
	if err != nil {
		return p, err
	}
	if json.Unmarshal([]byte(raw), &p.Target) != nil || !p.Target.Valid() || ref != p.Target.Ref() {
		return p, protocol.ErrDenied
	}
	p.Reply, err = scanReply(db.QueryRowContext(ctx, replySQL+" WHERE o.key=?", p.ReplyKey))
	return p, err
}
func pullAllowed(ctx context.Context, tx *sql.Tx, p PullDelivery) (bool, error) {
	var ok bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM outbox o JOIN tickets t ON t.id=o.ticket_id JOIN mandates m ON m.id=t.mandate_id
 JOIN reports f ON f.turn=o.turn JOIN pull_grants g ON g.effect_id=?
 WHERE o.key=? AND o.kind='delivery' AND m.status='valid' AND t.phase='closed' AND t.pause_id='' AND NOT EXISTS(SELECT 1 FROM global_hold)
 AND f.status='ready' AND f.instruction_rev=t.instruction_rev AND f.patch_digest=o.version AND g.enabled=1 AND g.revision=?)`, p.EffectID, p.ReplyKey, p.GrantRevision).Scan(&ok)
	if err != nil || !ok {
		return false, err
	}
	_, policy, err := currentPolicy(ctx, tx)
	if err != nil {
		return false, err
	}
	r := p.Reply
	return policy.Enabled && !policy.Disqualified && !policy.Delisted && policy.Watches(r.Destination.Thread) && policy.Source == r.Destination.Source && policy.Repository == r.Destination.Repository && policy.Requester == r.Destination.Audience && policy.Scope == r.Scope && policy.MaxStrength >= r.Strength, nil
}
func (s *Store) PreparePull(ctx context.Context, key string, target PullTarget) (PullDelivery, error) {
	if !target.Valid() {
		return PullDelivery{}, protocol.ErrDenied
	}
	effect := protocol.Digest([]byte(key + "\x00" + target.Ref()))
	var p PullDelivery
	err := s.write(ctx, func(tx *sql.Tx) error {
		r, err := scanReply(tx.QueryRowContext(ctx, replySQL+" WHERE o.key=?", key))
		if err != nil {
			return err
		}
		if r.Kind != "delivery" || r.Version != target.ResultRevision || r.Destination.Repository != target.Repository {
			return protocol.ErrDenied
		}
		var exists string
		err = tx.QueryRow("SELECT effect_id FROM pull_deliveries WHERE reply_key=?", key).Scan(&exists)
		if err == nil {
			if exists != effect {
				return protocol.ErrConflict
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			raw, _ := json.Marshal(target)
			_, err = tx.Exec("INSERT INTO pull_deliveries(effect_id,reply_key,target_ref,target) VALUES(?,?,?,?)", effect, key, target.Ref(), string(raw))
		}
		if err != nil {
			return err
		}
		p, err = readPull(ctx, tx, effect)
		return err
	})
	return p, err
}
func (s *Store) SetPullGrant(ctx context.Context, operation, effect string, expected int64, enabled bool) (int64, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil || !provider.ValidAlias(operation) || expected < 0 {
		return 0, protocol.ErrDenied
	}
	s.sourceGate.Lock()
	defer s.sourceGate.Unlock()
	raw, _ := json.Marshal([]any{actor, effect, expected, enabled})
	fingerprint := protocol.Digest(raw)
	var revision int64
	err = s.write(ctx, func(tx *sql.Tx) error {
		p, err := readPull(ctx, tx, effect)
		if err != nil {
			return err
		}
		var saved string
		err = tx.QueryRow("SELECT fingerprint FROM pull_grant_changes WHERE operation_id=?", operation).Scan(&saved)
		if err == nil {
			if saved != fingerprint {
				return protocol.ErrConflict
			}
			revision = p.GrantRevision
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if p.GrantRevision != expected {
			return protocol.ErrDenied
		}
		revision = expected + 1
		_, err = tx.Exec("INSERT INTO pull_grants VALUES(?,?,?,?) ON CONFLICT(effect_id) DO UPDATE SET revision=excluded.revision,actor=excluded.actor,enabled=excluded.enabled", effect, revision, actor, enabled)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO pull_grant_changes VALUES(?,?,?,?,?)", operation, actor, effect, fingerprint, revision)
		return err
	})
	return revision, err
}
func (s *Store) CheckPull(ctx context.Context, effect string) (PullDelivery, error) {
	var p PullDelivery
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = readPull(ctx, tx, effect)
		if err != nil {
			return err
		}
		p.Allowed, err = pullAllowed(ctx, tx, p)
		return err
	})
	return p, err
}

type PullResolution struct{ State, ReceiptID, URL string }

func persistPull(tx *sql.Tx, p *PullDelivery, out PullResolution) error {
	if out.State != "sending" && out.State != "sent" && out.State != "unknown" && out.State != "held" {
		return protocol.ErrDenied
	}
	p.State, p.ReceiptID, p.URL = out.State, out.ReceiptID, out.URL
	p.Revision++
	if out.State == "sending" {
		p.Attempted = true
	}
	_, err := tx.Exec("UPDATE pull_deliveries SET revision=?,state=?,attempted=?,receipt_ref=?,url=? WHERE effect_id=?", p.Revision, p.State, p.Attempted, p.ReceiptID, p.URL, p.EffectID)
	return err
}

// 最终发送沿用 F01 的原工单锁、出口锁、当前授权与意图先提交规则。
func (s *Store) ResolvePull(ctx context.Context, prior PullDelivery, out PullResolution, send func() PullResolution) (PullDelivery, error) {
	f := s.fence(prior.Reply.TicketID)
	f.Lock()
	defer f.Unlock()
	s.outlets.RLock()
	defer s.outlets.RUnlock()
	s.sourceGate.RLock()
	defer s.sourceGate.RUnlock()
	var p PullDelivery
	submit := false
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		p, err = readPull(ctx, tx, prior.EffectID)
		if err != nil {
			return err
		}
		if p.Revision != prior.Revision || p.State == "sent" {
			return nil
		}
		if p.Reply != prior.Reply || p.Target != prior.Target {
			return protocol.ErrConflict
		}
		p.Allowed, err = pullAllowed(ctx, tx, p)
		if err != nil {
			return err
		}
		if out.State == "sending" {
			if !p.Allowed || send == nil {
				out = PullResolution{State: "held"}
			} else {
				submit = true
			}
		}
		return persistPull(tx, &p, out)
	})
	if err != nil || !submit {
		return p, err
	}
	result := send()
	err = s.write(context.WithoutCancel(ctx), func(tx *sql.Tx) error { return persistPull(tx, &p, result) })
	return p, err
}

func (s *Store) PublishedPull(ctx context.Context, key string, destination Destination) (string, error) {
	if _, err := s.VisibleReply(ctx, key, destination); err != nil {
		return "", err
	}
	var link string
	err := s.reader.QueryRowContext(ctx, "SELECT url FROM pull_deliveries WHERE reply_key=? AND state='sent'", key).Scan(&link)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return link, err
}
