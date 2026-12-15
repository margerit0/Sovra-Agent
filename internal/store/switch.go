package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"sovra/internal/domain"
	"sovra/internal/provider"
)

type SwitchChange struct {
	Ref    WorkRef
	Target provider.SwitchTarget
}

func (*SwitchChange) UnmarshalJSON([]byte) error { return provider.ErrSwitchTarget }

type SwitchCheck struct {
	Observation *provider.Observation
	Quota       string
	Failed      bool
}

func (*SwitchCheck) UnmarshalJSON([]byte) error { return provider.ErrSwitchTarget }

// State 描述原管理操作；Selection 始终是该角色最后提交的当前选择。
// 历史操作重投只返回事实，不能兑现当时的检查或重新应用旧目标。
type SwitchResult struct {
	OperationID, State, Reason, NextAction string
	PreviousRevision, AppliedRevision      int64
	Selection                              provider.Selection
}

type switchAuthority struct {
	TicketID, MandateID, PolicyRevision, Epoch, Instruction int64
	EvalID, AttemptID, Purpose                              string
}

type switchRecord struct {
	Target    provider.SwitchTarget
	Authority switchAuthority
	StartedAt time.Time
}

const switchAction = "核对指定角色的原调用、隔离和目标授权后再次明确改选；普通核对、外部默认或重启不能解除本次暂停。"

func pauseForSwitch(b *provider.Selection, code string) {
	b.Binding.State, b.Inspection.Status = "paused", "unverified"
	if b.Inspection.Observed != nil {
		b.Inspection.Observed.Constrained = false
	}
	if !slices.ContainsFunc(b.Inspection.Diagnostics, func(d provider.Diagnostic) bool { return d.Code == code }) {
		b.Inspection.Diagnostics = append(b.Inspection.Diagnostics, provider.Diagnostic{Code: code, NextAction: switchAction})
	}
}

func bindingHold(ctx context.Context, db rowReader, work, role string, revision int64) (string, string, error) {
	var id, state, reason string
	err := db.QueryRowContext(ctx, `SELECT h.operation_id,s.state,s.reason FROM provider_binding_holds h
 JOIN provider_switches s ON s.operation_id=h.operation_id WHERE h.work_id=? AND h.role=? AND h.revision=?`, work, role, revision).Scan(&id, &state, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if state == "checking" {
		reason = "switch_pending"
	}
	if state != "checking" && state != "paused" || reason == "" {
		return "", "", ErrUsageDenied
	}
	return id, reason, nil
}

func appendBindingCheck(ctx context.Context, tx *sql.Tx, b provider.Selection) error {
	data, err := json.Marshal(b.Inspection)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO provider_binding_checks(work_id,role,revision,state,inspection) VALUES(?,?,?,?,?)",
		b.Binding.WorkID, b.Binding.Role, b.Binding.Revision, b.Binding.State, string(data))
	return err
}

func (s *Store) switchAuthority(ctx context.Context, tx *sql.Tx, w Work, role string) (switchAuthority, error) {
	var a switchAuthority
	if w.TicketID == 0 {
		if role != "router" {
			return a, ErrUsageDenied
		}
		err := tx.QueryRowContext(ctx, "SELECT eval_id,attempt_id,policy_rev FROM evals WHERE trigger_id=? AND status='running'", w.TriggerID).Scan(&a.EvalID, &a.AttemptID, &a.PolicyRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return a, ErrUsageDenied
		}
		if err != nil {
			return a, err
		}
		rev, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return a, err
		}
		e, err := loadEvent(ctx, tx, w.TriggerID)
		if err != nil {
			return a, err
		}
		g, err := gate(ctx, tx, p, e)
		if err != nil {
			return a, err
		}
		if rev != a.PolicyRevision || g.Route != domain.Assess {
			return a, ErrUsageDenied
		}
		a.Purpose = "assess"
		return a, nil
	}
	var strength domain.Strength
	err := tx.QueryRowContext(ctx, `SELECT t.id,m.id,m.policy_rev,t.epoch,t.instruction_rev,m.strength
 FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 WHERE t.id=? AND d.trigger_id=? AND d.state='accepted' AND m.status='valid' AND t.phase IN ('queued','running','reconciling')`, w.TicketID, w.TriggerID).
		Scan(&a.TicketID, &a.MandateID, &a.PolicyRevision, &a.Epoch, &a.Instruction, &strength)
	if errors.Is(err, sql.ErrNoRows) {
		return a, ErrUsageDenied
	}
	if err != nil {
		return a, err
	}
	switch {
	case role == "router":
		a.Purpose = "progress"
	case strength == domain.Patch:
		a.Purpose = "repair"
	case strength == domain.Read:
		a.Purpose = "read"
	default:
		return a, ErrUsageDenied
	}
	return a, nil
}

// BeginSwitch 在受信检查端被调用前封住旧角色。工具端的有界交付沿用 T029
// 出口锁，模型接收与此冻结共用 T034 的唯一写连接。
func (s *Store) BeginSwitch(ctx context.Context, in SwitchChange) (SwitchResult, bool, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return SwitchResult{}, false, err
	}
	target, err := provider.NormalizeSwitchTarget(in.Target)
	if err != nil {
		return SwitchResult{}, false, err
	}
	var result SwitchResult
	var fresh bool
	s.outlets.Lock()
	defer s.outlets.Unlock()
	err = s.write(ctx, func(tx *sql.Tx) error {
		w, denied, err := s.work(ctx, tx, in.Ref)
		if err != nil {
			return err
		}
		digest, err := managementFingerprint(ctx, actor, struct {
			WorkID string
			Target provider.SwitchTarget
		}{w.ID, target})
		if err != nil {
			return err
		}
		op := managementOperation{ID: target.OperationID, Actor: actor, Kind: "switch", Target: w.ID + ":" + target.Role,
			ProfileID: target.Profile.ID, ExpectedRevision: target.ExpectedRevision, Fingerprint: digest}
		known, err := knownManagementOperation(ctx, tx, op)
		if err != nil {
			return err
		}
		if known != 0 {
			var record switchRecord
			var work string
			result, record, work, err = readSwitch(ctx, tx, op.ID, actor)
			if err == nil {
				result.Selection, _, err = loadBinding(ctx, tx, work, record.Target.Role)
			}
			return err
		}
		if denied {
			return ErrUsageDenied
		}
		b, _, err := loadBinding(ctx, tx, w.ID, target.Role)
		if err != nil {
			return err
		}
		if b.Binding.Revision != target.ExpectedRevision {
			return provider.ErrStaleRevision
		}
		hold, _, err := bindingHold(ctx, tx, w.ID, target.Role, target.ExpectedRevision)
		if err != nil {
			return err
		}
		if hold != "" {
			var state string
			if err = tx.QueryRowContext(ctx, "SELECT state FROM provider_switches WHERE operation_id=?", hold).Scan(&state); err != nil {
				return err
			}
			if state == "checking" {
				return provider.ErrStaleRevision
			}
		}
		authority, err := s.switchAuthority(ctx, tx, w, target.Role)
		if err != nil {
			return err
		}
		at := time.Now().UTC()
		data, err := json.Marshal(switchRecord{Target: target, Authority: authority, StartedAt: at})
		if err != nil {
			return err
		}
		if err = recordManagementOperation(ctx, tx, op, target.ExpectedRevision, at); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO provider_switches(operation_id,work_id,role,expected_revision,state,record) VALUES(?,?,?,?,'checking',?)",
			op.ID, w.ID, target.Role, target.ExpectedRevision, string(data)); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO provider_binding_holds(work_id,role,revision,operation_id) VALUES(?,?,?,?)
 ON CONFLICT(work_id,role) DO UPDATE SET revision=excluded.revision,operation_id=excluded.operation_id`, w.ID, target.Role, target.ExpectedRevision, op.ID); err != nil {
			return err
		}
		pauseForSwitch(&b, "switch_pending")
		if err = appendBindingCheck(ctx, tx, b); err != nil {
			return err
		}
		result = SwitchResult{OperationID: op.ID, State: "checking", PreviousRevision: target.ExpectedRevision, AppliedRevision: target.ExpectedRevision, Selection: b}
		fresh = true
		return nil
	})
	if err != nil {
		return SwitchResult{}, false, err
	}
	return result, fresh, nil
}

// 内部持久化格式读取不调用面向外部输入的 UnmarshalJSON。
func readSwitch(ctx context.Context, tx *sql.Tx, id, actor string) (SwitchResult, switchRecord, string, error) {
	type targetData provider.SwitchTarget
	var r SwitchResult
	var raw struct {
		Target    targetData
		Authority switchAuthority
		StartedAt time.Time
	}
	var work, owner, role, data string
	err := tx.QueryRowContext(ctx, `SELECT s.operation_id,s.work_id,s.role,s.expected_revision,s.state,s.reason,s.record,o.actor,o.applied_revision
 FROM provider_switches s JOIN provider_management_operations o ON o.operation_id=s.operation_id WHERE s.operation_id=?`, id).
		Scan(&r.OperationID, &work, &role, &r.PreviousRevision, &r.State, &r.Reason, &data, &owner, &r.AppliedRevision)
	if err != nil {
		return SwitchResult{}, switchRecord{}, "", err
	}
	if owner != actor {
		return SwitchResult{}, switchRecord{}, "", provider.ErrIDConflict
	}
	if json.Unmarshal([]byte(data), &raw) != nil || raw.StartedAt.IsZero() {
		return SwitchResult{}, switchRecord{}, "", ErrUsageDenied
	}
	target, err := provider.NormalizeSwitchTarget(provider.SwitchTarget(raw.Target))
	if err != nil || target.OperationID != id || target.Role != role || target.ExpectedRevision != r.PreviousRevision {
		return SwitchResult{}, switchRecord{}, "", ErrUsageDenied
	}
	if r.State == "paused" {
		r.NextAction = switchAction
	}
	return r, switchRecord{target, raw.Authority, raw.StartedAt}, work, nil
}

func (s *Store) switchUncertain(ctx context.Context, tx *sql.Tx, b provider.Binding, ticket int64) (bool, error) {
	var unknown bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM provider_sends e JOIN provider_usage_requests r ON r.request_id=e.request_id
 WHERE r.work_id=? AND r.role=? AND r.binding_revision=? AND e.state IN ('sending','unknown'))`, b.WorkID, b.Role, b.Revision).Scan(&unknown)
	if err != nil || unknown {
		return unknown, err
	}
	if b.Role == "worker" && ticket != 0 {
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tool_calls WHERE ticket_id=? AND state IN ('dispatching','unknown'))", ticket).Scan(&unknown); err != nil || unknown {
			return unknown, err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT request_id FROM provider_usage_requests WHERE work_id=? AND role=? AND binding_revision=? LIMIT 257", b.WorkID, b.Role, b.Revision)
	if err != nil {
		return false, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	if len(ids) > 256 {
		return true, nil
	}
	known := make(map[provider.UsageTarget]string, len(ids))
	var original provider.UsageRequest
	for _, id := range ids {
		r, err := loadUsageRequest(ctx, tx, id)
		if err != nil {
			return false, err
		}
		u, err := loadUsage(ctx, tx, r)
		if err != nil {
			return false, err
		}
		if u.Delivery == "possible" || u.Delivery == "not_called" && (u.HasUsage || u.CallClaimed || u.Business != "unknown") || u.Delivery == "not_sent" && u.Frozen {
			return true, nil
		}
		known[r.Target], original = u.Delivery, r
	}
	if len(ids) == 0 {
		return false, nil
	}
	// 同修订只有一份客户端检查点，避免对每个请求重复展开整段协议历史。
	if original.Target.Client == "codex" {
		state, _, err := loadCodex(ctx, tx, provider.CodexKeyFor(original))
		if err != nil {
			return false, err
		}
		for _, input := range state.Inputs {
			unknown, err := protocolInputUncertain(known, input.Target, input.Delivery)
			if err != nil || unknown {
				return unknown, err
			}
		}
	} else {
		state, _, err := loadClaude(ctx, tx, provider.ClaudeKeyFor(original))
		if err != nil {
			return false, err
		}
		for _, input := range state.Inputs {
			unknown, err := protocolInputUncertain(known, input.Target, input.Delivery)
			if err != nil || unknown {
				return unknown, err
			}
		}
	}
	return false, nil
}

// 客户端接收不等于已经交给模型出口。只有原请求的独立 sent 事实
// 能允许已接收输入跨修订核账；不能用 accepted 消除在途不确定性。
func protocolInputUncertain(known map[provider.UsageTarget]string, target provider.UsageTarget, delivery string) (bool, error) {
	if delivery == "unknown" {
		return true, nil
	}
	if delivery != "accepted" {
		return false, nil
	}
	state, ok := known[target]
	if !ok {
		return false, provider.ErrUsageIdentity
	}
	return state != "sent", nil
}

func finishSwitchPaused(ctx context.Context, tx *sql.Tx, r *SwitchResult, work string, record switchRecord, code string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE provider_switches SET state='paused',reason=? WHERE operation_id=? AND state='checking'", code, r.OperationID); err != nil {
		return err
	}
	b, _, err := loadBinding(ctx, tx, work, record.Target.Role)
	if err != nil {
		return err
	}
	pauseForSwitch(&b, code)
	if err = appendBindingCheck(ctx, tx, b); err != nil {
		return err
	}
	r.State, r.Reason, r.NextAction, r.Selection = "paused", code, switchAction, b
	return nil
}

func (s *Store) FinishSwitch(ctx context.Context, id string, check SwitchCheck) (SwitchResult, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return SwitchResult{}, err
	}
	var result SwitchResult
	err = s.write(ctx, func(tx *sql.Tx) error {
		r, record, work, err := readSwitch(ctx, tx, id, actor)
		if err != nil {
			return err
		}
		result = r
		if r.State != "checking" {
			result.Selection, _, err = loadBinding(ctx, tx, work, record.Target.Role)
			return err
		}
		fail := func(code string) error { return finishSwitchPaused(ctx, tx, &result, work, record, code) }
		b, _, err := loadBinding(ctx, tx, work, record.Target.Role)
		if err != nil {
			return err
		}
		hold, _, err := bindingHold(ctx, tx, work, record.Target.Role, b.Binding.Revision)
		if err != nil {
			return err
		}
		if b.Binding.Revision != r.PreviousRevision || hold != id {
			return fail("stale_revision")
		}
		var trigger int64
		if err = tx.QueryRowContext(ctx, "SELECT trigger_id FROM provider_bindings WHERE work_id=? AND role=? AND revision=?", work, record.Target.Role, r.PreviousRevision).Scan(&trigger); err != nil {
			return err
		}
		w, denied, err := s.work(ctx, tx, WorkRef{TriggerID: trigger})
		if err != nil {
			return err
		}
		authority, err := s.switchAuthority(ctx, tx, w, record.Target.Role)
		if err != nil && !errors.Is(err, ErrUsageDenied) {
			return err
		}
		if denied || err != nil || w.ID != work || authority != record.Authority {
			return fail("work_denied")
		}
		unknown, err := s.switchUncertain(ctx, tx, b.Binding, w.TicketID)
		if err != nil {
			return err
		}
		if unknown {
			return fail("outcome_unknown")
		}
		if check.Failed {
			return fail("switch_failed")
		}
		target := record.Target
		selected, err := provider.Select(work, provider.SelectionInput{RunnerID: target.RunnerID, Role: target.Role, Client: target.Profile.Client, Task: &target.Profile}, nil, check.Observation)
		if err != nil {
			return fail("isolation_lost")
		}
		if selected.Binding.State != "bound" || selected.Inspection.Observed == nil || selected.Inspection.Observed.ObservedAt.Before(record.StartedAt) || selected.Inspection.Observed.ObservedAt.After(time.Now().UTC()) {
			for _, d := range selected.Inspection.Diagnostics {
				if d.Code == "auth_unavailable" {
					return fail("auth_unavailable")
				}
			}
			return fail("isolation_lost")
		}
		for _, route := range selected.Inspection.Observed.PossibleRoutes {
			if !slices.Contains(target.Allowed, route) {
				return fail("route_unapproved")
			}
		}
		switch check.Quota {
		case "available":
		case "exhausted":
			return fail("quota_exhausted")
		default:
			return fail("quota_unknown")
		}
		event, err := loadEvent(ctx, tx, w.TriggerID)
		if err != nil {
			return err
		}
		_, err = matchPaidUse(ctx, tx, provider.PaidUse{ProfileID: target.Profile.ID, Scope: provider.GrantScope{Role: target.Role, Project: event.Key.Repository, Purpose: authority.Purpose}, Routes: selected.Inspection.Observed.PossibleRoutes}, time.Now().UTC())
		if errors.Is(err, provider.ErrGrantDenied) {
			return fail("grant_denied")
		}
		if err != nil {
			return err
		}
		selected.Binding.Revision = r.PreviousRevision + 1
		data, err := json.Marshal(selected.Binding.Profile)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO provider_bindings(work_id,trigger_id,role,revision,runner_id,layer,profile) VALUES(?,?,?,?,?,?,?)", work, trigger, target.Role, selected.Binding.Revision, target.RunnerID, "task", string(data)); err != nil {
			return err
		}
		if err = appendBindingCheck(ctx, tx, selected); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM provider_binding_holds WHERE operation_id=?", id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE provider_switches SET state='bound',reason='' WHERE operation_id=? AND state='checking'", id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE provider_management_operations SET applied_revision=?,effective_at=? WHERE operation_id=?", selected.Binding.Revision, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
			return err
		}
		result.State, result.AppliedRevision, result.Selection = "bound", selected.Binding.Revision, selected
		return nil
	})
	if err != nil {
		return SwitchResult{}, err
	}
	return result, nil
}

// 最终提交失败只补持久暂停，不回退已确认的新修订。若此写入也失败，冻结
// 保持 checking，活动库重启将其标为 switch_interrupted。
func (s *Store) PauseSwitch(ctx context.Context, id string) (SwitchResult, error) {
	actor, err := provider.ManagementActor(ctx)
	if err != nil {
		return SwitchResult{}, err
	}
	var result SwitchResult
	err = s.write(ctx, func(tx *sql.Tx) error {
		var record switchRecord
		var work string
		var err error
		result, record, work, err = readSwitch(ctx, tx, id, actor)
		if err != nil {
			return err
		}
		if result.State == "checking" {
			return finishSwitchPaused(ctx, tx, &result, work, record, "switch_failed")
		}
		result.Selection, _, err = loadBinding(ctx, tx, work, record.Target.Role)
		return err
	})
	if err != nil {
		return SwitchResult{}, err
	}
	return result, nil
}
