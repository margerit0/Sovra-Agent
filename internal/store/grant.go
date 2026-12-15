package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"sovra/internal/provider"
)

func loadPaidGrant(ctx context.Context, db rowReader, id string) (provider.PaidGrant, error) {
	var grantID, profileID, state, data string
	var revision int64
	err := db.QueryRowContext(ctx, "SELECT grant_id,profile_id,revision,state,record FROM provider_paid_grants WHERE grant_id=?", id).
		Scan(&grantID, &profileID, &revision, &state, &data)
	if err != nil {
		return provider.PaidGrant{}, err
	}
	return decodePaidGrant(grantID, profileID, state, revision, data)
}

func decodePaidGrant(grantID, profileID, state string, revision int64, data string) (provider.PaidGrant, error) {
	var g provider.PaidGrant
	if json.Unmarshal([]byte(data), &g) != nil || g.Validate() != nil ||
		g.ID != grantID || g.ProfileID != profileID || g.Revision != revision || g.State != state {
		return provider.PaidGrant{}, provider.ErrGrantChange
	}
	return g, nil
}

func loadBudgetPolicy(ctx context.Context, db rowReader, id string) (provider.BudgetPolicy, error) {
	var p provider.BudgetPolicy
	var profileID, data string
	var revision int64
	err := db.QueryRowContext(ctx, "SELECT profile_id,revision,record FROM provider_budget_policies WHERE profile_id=?", id).
		Scan(&profileID, &revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		p = provider.BudgetPolicy{ProfileID: id, BudgetRule: provider.BudgetRule{Mode: "off"}}
		if err := p.Validate(); err != nil {
			return provider.BudgetPolicy{}, err
		}
		return p, nil
	}
	if err != nil {
		return provider.BudgetPolicy{}, err
	}
	if json.Unmarshal([]byte(data), &p) != nil || p.Validate() != nil ||
		p.ProfileID != profileID || p.Revision != revision || p.Revision == 0 {
		return provider.BudgetPolicy{}, provider.ErrBudgetRule
	}
	return p, nil
}

type managementOperation struct {
	ID, Actor, Kind, Target, ProfileID, Fingerprint string
	ExpectedRevision                                int64
}

type managementKey struct{}

// WithManagementFingerprint 将直接入口的原始意图与规范化领域意图一起查重。
// 原内部调用保持原摘要，迁移不重新解释历史操作。
func WithManagementFingerprint(ctx context.Context, digest [32]byte) context.Context {
	return context.WithValue(ctx, managementKey{}, digest)
}

func managementFingerprint(ctx context.Context, actor string, change any) (string, error) {
	if fp, ok := ctx.Value(managementKey{}).([32]byte); ok {
		change = struct {
			Request [32]byte
			Intent  any
		}{fp, change}
	}
	data, err := json.Marshal(struct {
		Actor  string
		Change any
	}{actor, change})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// 同一操作号跨管理动作唯一。重复只能返回当前修订，不兑现历史许可。
func knownManagementOperation(ctx context.Context, tx *sql.Tx, op managementOperation) (int64, error) {
	var old managementOperation
	var applied int64
	err := tx.QueryRowContext(ctx, `SELECT operation_id,actor,kind,target,profile_id,expected_revision,applied_revision,fingerprint
 FROM provider_management_operations WHERE operation_id=?`, op.ID).
		Scan(&old.ID, &old.Actor, &old.Kind, &old.Target, &old.ProfileID, &old.ExpectedRevision, &applied, &old.Fingerprint)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if old != op || applied < 1 {
		return 0, provider.ErrIDConflict
	}
	return applied, nil
}

func recordManagementOperation(ctx context.Context, tx *sql.Tx, op managementOperation, revision int64, at time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO provider_management_operations
 (operation_id,actor,kind,target,profile_id,expected_revision,applied_revision,fingerprint,effective_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		op.ID, op.Actor, op.Kind, op.Target, op.ProfileID, op.ExpectedRevision, revision, op.Fingerprint, at.Format(time.RFC3339Nano))
	return err
}

// ChangePaidGrant 只供受信 Go 管理入口使用，不接受模型身份或启动任何外部动作。
// Profile 由该入口明确提供，复用原 Profile 类型；不发现、认证或另存配置。
// 当前修订、CAS、原操作键与历史在同一短 write 中提交，普通重投仍受恢复保护。
func (s *Store) ChangePaidGrant(ctx context.Context, profile provider.Profile, input provider.GrantChange) (provider.PaidGrant, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return provider.PaidGrant{}, err
	}
	p, change, err := provider.NormalizeGrantChange(profile, input)
	if err != nil {
		return provider.PaidGrant{}, err
	}
	digest, err := managementFingerprint(ctx, actor, change)
	if err != nil {
		return provider.PaidGrant{}, err
	}
	op := managementOperation{ID: change.OperationID, Actor: actor, Kind: change.Action, Target: change.GrantID,
		ProfileID: change.ProfileID, ExpectedRevision: change.ExpectedRevision, Fingerprint: digest}
	var result provider.PaidGrant
	err = s.write(ctx, func(tx *sql.Tx) error {
		applied, err := knownManagementOperation(ctx, tx, op)
		if err != nil {
			return err
		}
		current, err := loadPaidGrant(ctx, tx, change.GrantID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var old *provider.PaidGrant
		if err == nil {
			old = &current
		}
		if applied != 0 {
			if old == nil || old.ProfileID != change.ProfileID || old.Revision < applied {
				return provider.ErrGrantChange
			}
			result = old.Clone()
			return nil
		}
		result, err = provider.RevisePaidGrant(p, change, old, actor, time.Now().UTC())
		if err != nil {
			return err
		}
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if old == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO provider_paid_grants(grant_id,profile_id,revision,state,record) VALUES(?,?,?,?,?)",
				result.ID, result.ProfileID, result.Revision, result.State, string(data))
		} else {
			var updated sql.Result
			updated, err = tx.ExecContext(ctx, "UPDATE provider_paid_grants SET revision=?,state=?,record=? WHERE grant_id=? AND profile_id=? AND revision=?",
				result.Revision, result.State, string(data), result.ID, result.ProfileID, change.ExpectedRevision)
			if err == nil {
				n, rowsErr := updated.RowsAffected()
				err = rowsErr
				if err == nil && n != 1 {
					err = provider.ErrStaleRevision
				}
			}
		}
		if err != nil {
			return err
		}
		if err = recordManagementOperation(ctx, tx, op, result.Revision, result.EffectiveAt); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO provider_paid_grant_history(grant_id,revision,operation_id,record) VALUES(?,?,?,?)",
			result.ID, result.Revision, op.ID, string(data))
		return err
	})
	if err != nil {
		return provider.PaidGrant{}, err
	}
	return result.Clone(), nil
}

// SetBudgetPolicy 只维护规则，不能重置用量、在途或未知费用。未选模式默认严格；
// 仅提醒每次修订都要有本次明确选择，不能从旧规则继承。没有窗口、预留或发送。
func (s *Store) SetBudgetPolicy(ctx context.Context, profile provider.Profile, input provider.BudgetChange) (provider.BudgetPolicy, error) {
	return s.setBudgetPolicy(ctx, profile, input, time.Now)
}

// 仅包内测试可替换时钟。公开入口始终在取得写锁、重读当前修订后取系统时间。
func (s *Store) setBudgetPolicy(ctx context.Context, profile provider.Profile, input provider.BudgetChange, now func() time.Time) (provider.BudgetPolicy, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return provider.BudgetPolicy{}, err
	}
	p, change, err := provider.NormalizeBudgetChange(profile, input)
	if err != nil {
		return provider.BudgetPolicy{}, err
	}
	digest, err := managementFingerprint(ctx, actor, change)
	if err != nil {
		return provider.BudgetPolicy{}, err
	}
	op := managementOperation{ID: change.OperationID, Actor: actor, Kind: "budget", Target: change.ProfileID,
		ProfileID: change.ProfileID, ExpectedRevision: change.ExpectedRevision, Fingerprint: digest}
	var result provider.BudgetPolicy
	err = s.write(ctx, func(tx *sql.Tx) error {
		applied, err := knownManagementOperation(ctx, tx, op)
		if err != nil {
			return err
		}
		old, err := loadBudgetPolicy(ctx, tx, change.ProfileID)
		if err != nil {
			return err
		}
		if applied != 0 {
			if old.Revision < applied {
				return provider.ErrBudgetRule
			}
			result = old.Clone()
			return nil
		}
		result, err = provider.ReviseBudgetPolicy(p, change, &old, actor, now().UTC())
		if err != nil {
			return err
		}
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		if old.Revision == 0 {
			_, err = tx.ExecContext(ctx, "INSERT INTO provider_budget_policies(profile_id,revision,record) VALUES(?,?,?)",
				result.ProfileID, result.Revision, string(data))
		} else {
			var updated sql.Result
			updated, err = tx.ExecContext(ctx, "UPDATE provider_budget_policies SET revision=?,record=? WHERE profile_id=? AND revision=?",
				result.Revision, string(data), result.ProfileID, change.ExpectedRevision)
			if err == nil {
				n, rowsErr := updated.RowsAffected()
				err = rowsErr
				if err == nil && n != 1 {
					err = provider.ErrStaleRevision
				}
			}
		}
		if err != nil {
			return err
		}
		if err = recordManagementOperation(ctx, tx, op, result.Revision, result.EffectiveAt); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO provider_budget_history(profile_id,revision,operation_id,record) VALUES(?,?,?,?)",
			result.ProfileID, result.Revision, op.ID, string(data))
		return err
	})
	if err != nil {
		return provider.BudgetPolicy{}, err
	}
	return result.Clone(), nil
}

// 以下只读入口供受信内部审计，T038 负责对外读取权限。旧记录没有活动授权语义。
func (s *Store) PaidGrant(ctx context.Context, id string) (provider.PaidGrant, error) {
	return loadPaidGrant(ctx, s.reader, id)
}

func (s *Store) BudgetPolicy(ctx context.Context, profileID string) (provider.BudgetPolicy, error) {
	return loadBudgetPolicy(ctx, s.reader, profileID)
}

type PaidGrantEntry struct {
	Grant       provider.PaidGrant `json:"grant"`
	OperationID string             `json:"operation_id"`
	Action      string             `json:"action"`
}

func (s *Store) PaidGrantHistory(ctx context.Context, id string, after int64, limit int) ([]PaidGrantEntry, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, provider.ErrGrantChange
	}
	if _, err := loadPaidGrant(ctx, s.reader, id); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT h.revision,h.operation_id,o.kind,o.actor,o.applied_revision,h.record
 FROM provider_paid_grant_history h JOIN provider_management_operations o ON o.operation_id=h.operation_id
 WHERE h.grant_id=? AND h.revision>? ORDER BY h.revision LIMIT ?`, id, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []PaidGrantEntry{}
	for rows.Next() {
		var entry PaidGrantEntry
		var revision, applied int64
		var data, actor string
		if err = rows.Scan(&revision, &entry.OperationID, &entry.Action, &actor, &applied, &data); err != nil {
			return nil, err
		}
		g := &entry.Grant
		if json.Unmarshal([]byte(data), g) != nil || g.Validate() != nil || g.ID != id || g.Revision != revision ||
			applied != revision || g.Actor != actor || entry.Action != "grant" && entry.Action != "narrow" && entry.Action != "revoke" {
			return nil, provider.ErrGrantChange
		}
		page = append(page, entry)
	}
	return page, rows.Err()
}

type BudgetPolicyEntry struct {
	Policy      provider.BudgetPolicy `json:"policy"`
	OperationID string                `json:"operation_id"`
}

func (s *Store) BudgetPolicyHistory(ctx context.Context, profileID string, after int64, limit int) ([]BudgetPolicyEntry, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, provider.ErrBudgetRule
	}
	if _, err := loadBudgetPolicy(ctx, s.reader, profileID); err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT h.revision,h.operation_id,o.kind,o.actor,o.applied_revision,h.record
 FROM provider_budget_history h JOIN provider_management_operations o ON o.operation_id=h.operation_id
 WHERE h.profile_id=? AND h.revision>? ORDER BY h.revision LIMIT ?`, profileID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []BudgetPolicyEntry{}
	for rows.Next() {
		var entry BudgetPolicyEntry
		var revision, applied int64
		var kind, data, actor string
		if err = rows.Scan(&revision, &entry.OperationID, &kind, &actor, &applied, &data); err != nil {
			return nil, err
		}
		p := &entry.Policy
		if json.Unmarshal([]byte(data), p) != nil || p.Validate() != nil || p.ProfileID != profileID ||
			p.Revision != revision || applied != revision || p.Actor != actor || kind != "budget" {
			return nil, provider.ErrBudgetRule
		}
		page = append(page, entry)
	}
	return page, rows.Err()
}

// CheckPaidGrant 在原工作/Binding 上作当前费用匹配，不接收替换项目或配置。
// purpose 由受信 Engine 明确给出，不能直接采用模型字段。返回值没有发送能力，
// 最终 Policy/Mandate、当前尝试、费用上界与出口先后仍归 T031–T034。
func (s *Store) CheckPaidGrant(ctx context.Context, ref WorkRef, role, purpose string) (provider.GrantMatch, error) {
	var result provider.GrantMatch
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		result, err = s.checkPaidGrant(ctx, tx, ref, role, purpose, nil, time.Now().UTC())
		return err
	})
	if err != nil {
		return provider.GrantMatch{}, err
	}
	return result, nil
}

// at 由 Store 在取得写锁后采样，同次许可和预算判定不可各自读钟。
// 同一写事务复核原工作和完整许可。费用预留还要求原绑定与该工作一致。
func (s *Store) checkPaidGrant(ctx context.Context, tx *sql.Tx, ref WorkRef, role, purpose string, original *provider.UsageTarget, at time.Time) (provider.GrantMatch, error) {
	if role != "router" && role != "worker" {
		return provider.GrantMatch{}, provider.ErrGrantDenied
	}
	work, denied, err := s.work(ctx, tx, ref)
	if err != nil {
		return provider.GrantMatch{}, err
	}
	if denied {
		return provider.GrantMatch{}, provider.ErrGrantDenied
	}
	selected, _, err := loadBinding(ctx, tx, work.ID, role)
	if errors.Is(err, sql.ErrNoRows) {
		return provider.GrantMatch{}, provider.ErrGrantDenied
	}
	if err != nil {
		return provider.GrantMatch{}, err
	}
	b, check := selected.Binding, selected.Inspection
	if original != nil && (work.ID != original.WorkID || b.Revision != original.BindingRevision || b.Profile.ID != original.ProfileID) {
		return provider.GrantMatch{}, provider.ErrUsageIdentity
	}
	frozen, err := usageFrozen(ctx, tx, work.ID, role, b.Revision)
	if err != nil {
		return provider.GrantMatch{}, err
	}
	if frozen || b.State != "bound" || check.Status != "observed" || check.Observed == nil || !reflect.DeepEqual(check.Expected, b.Profile) {
		return provider.GrantMatch{}, provider.ErrGrantDenied
	}
	view := check.Observed
	target := provider.InspectTarget{RunnerID: b.RunnerID, Role: role, Client: b.Profile.Client,
		ProfileID: b.Profile.ID, ProfileRevision: b.Profile.Revision}
	o := provider.Observation{Trusted: true, RunnerID: view.RunnerID, ProfileID: view.ProfileID, ProfileRevision: view.ProfileRevision,
		Client: view.Client, ClientVersion: view.ClientVersion, Manager: view.Manager, Forwarded: view.Forwarded,
		AuthClass: view.AuthClass, PossibleRoutes: view.PossibleRoutes, Constrained: view.Constrained,
		EvidenceRef: view.EvidenceRef, ObservedAt: view.ObservedAt}
	verified, err := provider.Inspect(target, b.Profile, &o)
	if err != nil || verified.Status != "observed" || check.Target != target {
		return provider.GrantMatch{}, provider.ErrGrantDenied
	}
	event, err := loadEvent(ctx, tx, work.TriggerID)
	if err != nil {
		return provider.GrantMatch{}, err
	}
	return matchPaidUse(ctx, tx, provider.PaidUse{ProfileID: b.Profile.ID,
		Scope: provider.GrantScope{Role: role, Project: event.Key.Repository, Purpose: purpose}, Routes: view.PossibleRoutes}, at)
}

// 原绑定和改选目标共同读取当前单条完整许可，不先把新目标写成活动配置。
func matchPaidUse(ctx context.Context, tx *sql.Tx, use provider.PaidUse, at time.Time) (provider.GrantMatch, error) {
	rows, err := tx.QueryContext(ctx, "SELECT grant_id,profile_id,state,revision,record FROM provider_paid_grants WHERE profile_id=? AND state='active' ORDER BY grant_id LIMIT 257", use.ProfileID)
	if err != nil {
		return provider.GrantMatch{}, err
	}
	var grants []provider.PaidGrant
	for rows.Next() {
		if len(grants) == 256 {
			rows.Close()
			return provider.GrantMatch{}, provider.ErrGrantDenied
		}
		var id, profileID, state, data string
		var revision int64
		if err = rows.Scan(&id, &profileID, &state, &revision, &data); err != nil {
			rows.Close()
			return provider.GrantMatch{}, err
		}
		g, err := decodePaidGrant(id, profileID, state, revision, data)
		if err != nil {
			rows.Close()
			return provider.GrantMatch{}, err
		}
		grants = append(grants, g)
	}
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return provider.GrantMatch{}, err
	}
	return provider.MatchPaidGrant(use, grants, at)
}
