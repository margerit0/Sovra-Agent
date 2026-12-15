package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"

	"sovra/internal/provider"
)

var (
	ErrUsageConflict = errors.New("原请求或证据标识已用于不同事实")
	ErrUsageDenied   = errors.New("原工作或配置路径当前不可登记新请求")
)

func usageTarget(b provider.Binding, in provider.UsageRequestInput) provider.UsageTarget {
	return provider.UsageTarget{RequestID: in.RequestID, WorkID: b.WorkID, Role: in.Role, OperationID: in.OperationID,
		Fingerprint: in.Fingerprint, BindingRevision: in.BindingRevision, RunnerID: in.RunnerID,
		Client: b.Profile.Client, ProfileID: b.Profile.ID, ProfileRevision: b.Profile.Revision}
}

// 从不可覆盖的原 Binding 取配置；请求不维护第二套当前配置或选择服务。
func loadUsageRequest(ctx context.Context, db rowReader, id string) (provider.UsageRequest, error) {
	var r provider.UsageRequest
	b := &r.Binding
	var profile string
	err := db.QueryRowContext(ctx, `SELECT r.request_id,r.operation_id,r.fingerprint,b.work_id,b.role,b.revision,b.runner_id,b.layer,b.profile,r.binding_state
 FROM provider_usage_requests r JOIN provider_bindings b ON b.work_id=r.work_id AND b.role=r.role AND b.revision=r.binding_revision
 WHERE r.request_id=?`, id).Scan(&r.Target.RequestID, &r.Target.OperationID, &r.Target.Fingerprint,
		&b.WorkID, &b.Role, &b.Revision, &b.RunnerID, &b.Layer, &profile, &b.State)
	if err != nil {
		return provider.UsageRequest{}, err
	}
	if err = json.Unmarshal([]byte(profile), &b.Profile); err != nil {
		return provider.UsageRequest{}, provider.ErrUsage
	}
	r.Target.WorkID, r.Target.Role, r.Target.BindingRevision, r.Target.RunnerID = b.WorkID, b.Role, b.Revision, b.RunnerID
	r.Target.Client, r.Target.ProfileID, r.Target.ProfileRevision = b.Profile.Client, b.Profile.ID, b.Profile.Revision
	if err = r.Validate(); err != nil {
		return provider.UsageRequest{}, err
	}
	return r, nil
}

func loadUsage(ctx context.Context, db rowReader, r provider.UsageRequest) (provider.Usage, error) {
	var data string
	err := db.QueryRowContext(ctx, "SELECT usage FROM provider_usage_checks WHERE request_id=? ORDER BY id DESC LIMIT 1", r.Target.RequestID).Scan(&data)
	if err != nil {
		return provider.Usage{}, err
	}
	var u provider.Usage
	if json.Unmarshal([]byte(data), &u) != nil || u.Validate() != nil || !reflect.DeepEqual(u.Request, r) {
		return provider.Usage{}, provider.ErrUsage
	}
	return u, nil
}

func insertUsageCheck(ctx context.Context, tx *sql.Tx, id string, variant int64, u provider.Usage) (int64, error) {
	data, err := json.Marshal(u)
	if err != nil {
		return 0, err
	}
	var seq int64
	err = tx.QueryRowContext(ctx, "INSERT INTO provider_usage_checks(request_id,evidence_variant,usage) VALUES(?,nullif(?,0),?) RETURNING id",
		id, variant, string(data)).Scan(&seq)
	return seq, err
}

// RecordUsageRequest 只固定原身份。登记、配置 bound 或工单存在都不证明已经调用。
// 无客户端或外部动作；重复也经 write，因此历史恢复库不能取得写入能力。
func (s *Store) RecordUsageRequest(ctx context.Context, ref WorkRef, input provider.UsageRequestInput) (provider.UsageRequest, error) {
	var result provider.UsageRequest
	err := s.write(ctx, func(tx *sql.Tx) error {
		w, denied, err := s.work(ctx, tx, ref)
		if err != nil {
			return err
		}
		old, err := loadUsageRequest(ctx, tx, input.RequestID)
		if err == nil {
			if old.Target.WorkID != w.ID || old.Target != usageTarget(old.Binding, input) {
				return ErrUsageConflict
			}
			result = old
			return nil // 仅返回已登记身份，即使已停止或冻结也不重新授权。
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		binding, _, err := loadBinding(ctx, tx, w.ID, input.Role)
		if err != nil {
			return err
		}
		result = provider.UsageRequest{Binding: binding.Binding, Target: usageTarget(binding.Binding, input)}
		if err = result.Validate(); err != nil {
			return err
		}
		var duplicate bool
		err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_usage_requests WHERE work_id=? AND role=? AND operation_id=?)",
			w.ID, input.Role, input.OperationID).Scan(&duplicate)
		if err != nil {
			return err
		}
		if duplicate {
			return ErrUsageConflict
		}
		frozen, err := usageFrozen(ctx, tx, w.ID, input.Role, input.BindingRevision)
		if err != nil {
			return err
		}
		if denied || frozen || binding.Binding.State != "bound" {
			return ErrUsageDenied
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_usage_requests(request_id,work_id,role,binding_revision,binding_state,operation_id,fingerprint)
 VALUES(?,?,?,?,?,?,?)`, input.RequestID, w.ID, input.Role, input.BindingRevision, binding.Binding.State, input.OperationID, input.Fingerprint)
		if err != nil {
			return err
		}
		u, err := provider.Reconcile(result, nil, nil)
		if err != nil {
			return err
		}
		_, err = insertUsageCheck(ctx, tx, input.RequestID, 0, u)
		return err
	})
	if err != nil {
		return provider.UsageRequest{}, err
	}
	return result, nil
}

// Usage 只读最后一次核对，包括恢复库中的历史；不授予发送或费用许可。
func (s *Store) Usage(ctx context.Context, id string) (provider.Usage, error) {
	r, err := loadUsageRequest(ctx, s.reader, id)
	if err != nil {
		return provider.Usage{}, err
	}
	return loadUsage(ctx, s.reader, r)
}

// ReconcileUsage 接收已核准、已脱敏的事实，不读取日志或外部配置，也不调用模型。
// 规范化及指纹在写事务外；事务只重读原身份、证据键和有界摘要，并追加全部变化。
// 停止后的原请求仍可补账；新请求、当前执行权与最终发送始终独立。
func (s *Store) ReconcileUsage(ctx context.Context, id string, evidence *provider.UsageEvidence) (provider.Usage, error) {
	var e *provider.UsageEvidence
	var data, digest string
	if evidence != nil {
		normal, err := provider.NormalizeUsageEvidence(*evidence)
		if err != nil {
			return provider.Usage{}, err
		}
		normal.ConflictingID = false // 此标志只来自本次账本查重，不能由调用方代填。
		encoded, err := json.Marshal(normal)
		if err != nil {
			return provider.Usage{}, err
		}
		sum := sha256.Sum256(encoded)
		data, digest, e = string(encoded), hex.EncodeToString(sum[:]), &normal
	}
	var result provider.Usage
	// 与 DispatchLocal 的最终有界交付排序；冻结不能越过已核权的本机接收点。
	// 规范化在锁外，锁内仅短 write；桥流、进程等待及长任务不使用此入口。
	s.outlets.Lock()
	defer s.outlets.Unlock()
	err := s.write(ctx, func(tx *sql.Tx) error {
		r, err := loadUsageRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		prior, err := loadUsage(ctx, tx, r)
		if err != nil {
			return err
		}
		if e == nil {
			result, err = provider.Reconcile(r, &prior, nil)
			return err
		}
		if e.Target != r.Target {
			return provider.ErrUsageIdentity
		}
		var owner string
		err = tx.QueryRowContext(ctx, "SELECT request_id FROM provider_usage_evidence_keys WHERE source=? AND evidence_id=?", e.Source, e.ID).Scan(&owner)
		if err == nil && owner != id {
			return ErrUsageConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		knownKey := err == nil
		if !knownKey {
			if _, err = tx.ExecContext(ctx, "INSERT INTO provider_usage_evidence_keys(source,evidence_id,request_id) VALUES(?,?,?)", e.Source, e.ID, id); err != nil {
				return err
			}
		} else {
			var exists bool
			err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_usage_evidence WHERE source=? AND evidence_id=? AND digest=?)", e.Source, e.ID, digest).Scan(&exists)
			if err != nil {
				return err
			}
			if exists {
				result = prior
				return nil
			}
			e.ConflictingID = true
		}
		result, err = provider.Reconcile(r, &prior, e)
		if err != nil {
			return err
		}
		if err = reconcileSend(ctx, tx, prior, result, *e); err != nil {
			return err
		}
		if result.Delivery == "sent" && result.ActualRoute != nil {
			var data string
			err = tx.QueryRowContext(ctx, "SELECT coalesce((SELECT route FROM provider_sends WHERE request_id=? AND state='sent'),'')", id).Scan(&data)
			if err != nil {
				return err
			}
			if data != "" {
				var receiver provider.Route
				if json.Unmarshal([]byte(data), &receiver) != nil || result.CheckReceiver(receiver) != nil {
					return provider.ErrUsage
				}
			}
		}
		if err = reconcileCharge(ctx, tx, &result, *e); err != nil {
			return err
		}
		var variant int64
		err = tx.QueryRowContext(ctx, "INSERT INTO provider_usage_evidence(source,evidence_id,request_id,digest,evidence) VALUES(?,?,?,?,?) RETURNING id",
			e.Source, e.ID, id, digest, data).Scan(&variant)
		if err != nil {
			return err
		}
		seq, err := insertUsageCheck(ctx, tx, id, variant, result)
		if err != nil {
			return err
		}
		if result.Frozen {
			return freezeUsage(ctx, tx, result.Request, seq)
		}
		return nil
	})
	if err != nil {
		return provider.Usage{}, err
	}
	return result, nil
}

type UsageEntry struct {
	ID       int64                   `json:"id"`
	Evidence *provider.UsageEvidence `json:"evidence"`
	Usage    provider.Usage          `json:"usage"`
}

// UsageHistory 有限分页，释放读快照后返回。首次登记也保留 not_called 的原结论。
func (s *Store) UsageHistory(ctx context.Context, id string, after int64, limit int) ([]UsageEntry, error) {
	if after < 0 || limit < 1 || limit > 100 {
		return nil, provider.ErrUsage
	}
	r, err := loadUsageRequest(ctx, s.reader, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT c.id,e.evidence,c.usage FROM provider_usage_checks c
 LEFT JOIN provider_usage_evidence e ON e.id=c.evidence_variant WHERE c.request_id=? AND c.id>? ORDER BY c.id LIMIT ?`, id, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []UsageEntry{}
	for rows.Next() {
		var item UsageEntry
		var evidence sql.NullString
		var usage string
		if err = rows.Scan(&item.ID, &evidence, &usage); err != nil {
			return nil, err
		}
		if json.Unmarshal([]byte(usage), &item.Usage) != nil || item.Usage.Validate() != nil || !reflect.DeepEqual(item.Usage.Request, r) {
			return nil, provider.ErrUsage
		}
		if evidence.Valid {
			item.Evidence = new(provider.UsageEvidence)
			if json.Unmarshal([]byte(evidence.String), item.Evidence) != nil || item.Evidence.Target != r.Target {
				return nil, provider.ErrUsage
			}
		}
		page = append(page, item)
	}
	return page, rows.Err()
}

func usageFrozen(ctx context.Context, db rowReader, work, role string, revision int64) (bool, error) {
	var frozen bool
	err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_usage_freezes WHERE work_id=? AND role=? AND binding_revision=?)", work, role, revision).Scan(&frozen)
	return frozen, err
}

func pauseForUsage(result *provider.Selection) {
	result.Binding.State, result.Inspection.Status = "paused", "unverified"
	if result.Inspection.Observed != nil {
		result.Inspection.Observed.Constrained = false
	}
	for _, d := range result.Inspection.Diagnostics {
		if d.Code == "evidence_mismatch" {
			return
		}
	}
	result.Inspection.Diagnostics = append(result.Inspection.Diagnostics, provider.Diagnostic{
		Code: "evidence_mismatch", NextAction: "原请求证据存在差异，该角色的原绑定路径已冻结；核对历史和已发请求，不重发补证或自动解冻。"})
}

func freezeUsage(ctx context.Context, tx *sql.Tx, r provider.UsageRequest, seq int64) error {
	t := r.Target
	inserted, err := tx.ExecContext(ctx, `INSERT INTO provider_usage_freezes(work_id,role,binding_revision,request_id,check_id) VALUES(?,?,?,?,?)
 ON CONFLICT(work_id,role,binding_revision) DO NOTHING`, t.WorkID, t.Role, t.BindingRevision, t.RequestID, seq)
	if err != nil {
		return err
	}
	n, err := inserted.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	b, _, err := loadBindingRevision(ctx, tx, t.WorkID, t.Role, t.BindingRevision)
	if err != nil {
		return err
	}
	pauseForUsage(&b)
	data, err := json.Marshal(b.Inspection)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO provider_binding_checks(work_id,role,revision,state,inspection) VALUES(?,?,?,?,?)",
		t.WorkID, t.Role, t.BindingRevision, b.Binding.State, string(data))
	return err
}
