package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/provider"
)

// Preparation 由受信 Engine 按原操作装配。Allowed 是本次内容获准披露的
// 完整路径集合，独立于配置、设备观测和费用许可。Quota 来自设备核对。
type Preparation struct {
	Ref         WorkRef
	Target      provider.UsageTarget
	Eval        EvalRef
	Assignment  protocol.Assignment
	Allowed     []provider.Route
	Observation *provider.Observation
	Quota       string
	Facts       provider.BudgetFacts
}

func (*Preparation) UnmarshalJSON([]byte) error { return ErrUsageDenied }

// InputPosition 只保存原账本位置，不复制追问正文。记录已收和未明，
// 即使指令版本没有变化，消费或送达变化也必须重新核对。
type InputPosition struct {
	Cursor, Last, Delivered, Unknown int64
}

func (d *Dispatch) inputPosition(tx *sql.Tx) error {
	return tx.QueryRow(`SELECT count(consumed_by),coalesce(max(pos),0),
 count(*) FILTER(WHERE delivery='delivered'),count(*) FILTER(WHERE delivery='unknown')
 FROM worker_inputs WHERE ticket_id=?`, d.TicketID).Scan(&d.Inputs.Cursor, &d.Inputs.Last, &d.Inputs.Delivered, &d.Inputs.Unknown)
}

// Dispatch 是当时的核对结论，没有发送权。Reserved 仅表示本次新增预留。
type Dispatch struct {
	Inputs        InputPosition
	PreparationID string
	provider.BudgetDecision
	Target                              provider.UsageTarget
	Purpose                             string
	PolicyRevision, TicketID, MandateID int64
	AttemptID                           string
	Epoch, Instruction                  int64
	Grant                               provider.GrantMatch
	BudgetRevision                      int64
	PeriodID                            string
	Observed                            *provider.ObservationView
}

func (d *Dispatch) pause(code, action string) {
	d.BudgetDecision = provider.BudgetDecision{Decision: "paused", Reason: code, NextAction: action}
}

// PrepareDispatch 只复核 T026 已登记的业务操作。写锁内不调用设备、
// 模型或外部回调，提交未确认时不返回任何成功或预留结论。
func (s *Store) PrepareDispatch(ctx context.Context, in Preparation, fingerprint string) (Dispatch, error) {
	var d Dispatch
	err := s.write(ctx, func(tx *sql.Tx) error {
		r, err := loadUsageRequest(ctx, tx, in.Target.RequestID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUsageConflict
		}
		if err != nil {
			return err
		}
		if r.Target != in.Target || r.Target.Fingerprint != fingerprint {
			return ErrUsageConflict
		}
		w, denied, err := s.work(ctx, tx, in.Ref)
		if err != nil {
			return err
		}
		if w.ID != r.Target.WorkID {
			return ErrUsageConflict
		}
		d.Target = r.Target
		if !denied {
			err = d.authorize(ctx, tx, w, in)
			if err != nil && !errors.Is(err, ErrStale) && !errors.Is(err, protocol.ErrDenied) {
				return err
			}
			denied = err != nil
		}
		if denied {
			// 旧尝试不能覆盖当前尝试的诊断或准备记录。
			d.pause("work_denied", "核对原事件的当前评估或工单授权与执行尝试，已停止的工单不得恢复。")
			return nil
		}
		var purpose string
		var record string
		err = tx.QueryRowContext(ctx, "SELECT purpose,record FROM provider_dispatches WHERE request_id=?", r.Target.RequestID).Scan(&purpose, &record)
		if err == nil && purpose != d.Purpose {
			return ErrUsageConflict
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		if err == nil {
			var old Dispatch
			if json.Unmarshal([]byte(record), &old) != nil || old.Target != d.Target {
				return ErrUsageConflict
			}
			if old.Inputs.Cursor != d.Inputs.Cursor || old.Inputs.Last != d.Inputs.Last || old.Instruction != d.Instruction || old.PolicyRevision != d.PolicyRevision {
				d.pause("input_changed", "原操作对应的输入或规则已变化，请按最新位置核对工作。")
				return nil
			}
		}
		at := time.Now().UTC()
		if err = s.checkDispatch(ctx, tx, in, r, &d, at, ""); err != nil {
			return err
		}
		if d.Decision == "prepared" {
			d.PreparationID = rand.Text()
		}
		// 新增值只属于本次返回。当前占用及其证明仍以 T032 账本为准。
		snapshot := d
		snapshot.Reserved = 0
		data, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_dispatches(request_id,purpose,decision,checked_utc,record)
 VALUES(?,?,?,?,?) ON CONFLICT(request_id) DO UPDATE SET decision=excluded.decision,
 checked_utc=excluded.checked_utc,record=excluded.record WHERE record<>excluded.record`,
			r.Target.RequestID, d.Purpose, d.Decision, at.Unix(), string(data))
		return err
	})
	if err != nil {
		return Dispatch{}, err
	}
	return d, nil
}

func (d *Dispatch) authorize(ctx context.Context, tx *sql.Tx, w Work, in Preparation) error {
	if w.TicketID == 0 {
		if d.Target.Role != "router" || in.Assignment != (protocol.Assignment{}) {
			return ErrStale
		}
		id, rev, err := active(ctx, tx, in.Eval)
		if err != nil {
			return err
		}
		current, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		if id != w.TriggerID || rev != current {
			return ErrStale
		}
		e, err := loadEvent(ctx, tx, id)
		if err != nil {
			return err
		}
		g, err := gate(ctx, tx, p, e)
		if err != nil {
			return err
		}
		if g.Route != domain.Assess {
			return ErrStale
		}
		d.Purpose, d.PolicyRevision, d.AttemptID = "assess", rev, in.Eval.AttemptID
		return nil
	}
	if in.Ref.TicketID != w.TicketID || in.Eval != (EvalRef{}) {
		return ErrStale
	}
	// 已接单不随当前准入规则改选。Router 不借用 Worker 的尝试。
	err := tx.QueryRowContext(ctx, `SELECT m.id,m.policy_rev,t.epoch,t.instruction_rev
 FROM runnable_tickets t JOIN mandates m ON m.id=t.mandate_id JOIN decisions d ON d.id=m.decision_id
 WHERE t.id=? AND d.trigger_id=? AND d.state='accepted' AND m.status='valid'
 AND t.phase IN ('queued','running','reconciling')`, w.TicketID, w.TriggerID).
		Scan(&d.MandateID, &d.PolicyRevision, &d.Epoch, &d.Instruction)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrStale
	}
	if err != nil {
		return err
	}
	d.TicketID = w.TicketID
	if err = d.inputPosition(tx); err != nil {
		return err
	}
	if d.Target.Role == "router" {
		if in.Assignment != (protocol.Assignment{}) {
			return ErrStale
		}
		d.Purpose = "progress"
		return nil
	}
	if in.Assignment.TicketID != w.TicketID {
		return ErrStale
	}
	if err = currentWorker(tx, in.Assignment); err != nil {
		return err
	}
	d.AttemptID = in.Assignment.AttemptID
	switch in.Assignment.Strength {
	case domain.Patch:
		d.Purpose = "repair"
	case domain.Read:
		d.Purpose = "read"
	default:
		return ErrStale
	}
	return nil
}

// T027/T028 保存的输入回执不证明计费，但已交接或结果不明时也不能重新准备。
func priorInput(ctx context.Context, tx *sql.Tx, r provider.UsageRequest) (bool, error) {
	if r.Target.Client == "codex" {
		state, _, err := loadCodex(ctx, tx, provider.CodexKeyFor(r))
		if err != nil {
			return false, err
		}
		for _, v := range state.Inputs {
			if v.Target == r.Target || v.Delivery == "unknown" {
				return true, nil
			}
		}
		return state.Blocked != "" || state.OpenState == "failed", nil
	}
	state, _, err := loadClaude(ctx, tx, provider.ClaudeKeyFor(r))
	if err != nil {
		return false, err
	}
	for _, v := range state.Inputs {
		if v.Target == r.Target || v.Delivery == "unknown" {
			return true, nil
		}
	}
	return state.Blocked != "" || state.OpenState == "failed", nil
}

func (s *Store) checkDispatch(ctx context.Context, tx *sql.Tx, in Preparation, r provider.UsageRequest, d *Dispatch, at time.Time, sending string) error {
	t := r.Target
	var elsewhere bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM role_sessions WHERE attempt_id=? AND device_id<>?)", d.AttemptID, t.RunnerID).Scan(&elsewhere); err != nil {
		return err
	}
	if elsewhere {
		d.pause("runner_changed", "原调用不能交给另一台设备。")
		return nil
	}
	frozen, err := usageFrozen(ctx, tx, t.WorkID, t.Role, t.BindingRevision)
	if err != nil {
		return err
	}
	if frozen {
		d.pause("evidence_mismatch", "原角色路径已冻结，请核对原请求的差异和费用记录。")
		return nil
	}
	b, _, err := loadBinding(ctx, tx, t.WorkID, t.Role)
	if err != nil {
		return err
	}
	if b.Binding.Revision != t.BindingRevision {
		d.pause("binding_changed", "原角色已经改选，新调用须使用当前修订另行准备；旧操作只供核账。")
		return nil
	}
	_, hold, err := bindingHold(ctx, tx, t.WorkID, t.Role, t.BindingRevision)
	if err != nil {
		return err
	}
	if hold != "" {
		d.pause("switch_pending", switchAction)
		return nil
	}
	u, err := loadUsage(ctx, tx, r)
	if err != nil {
		return err
	}
	prior, err := priorInput(ctx, tx, r)
	if err != nil {
		return err
	}
	if sending == "" && u.Delivery == "not_sent" && !prior && !u.HasUsage && u.Business == "unknown" && !u.Frozen {
		// 仅本出口有明确未发证明的旧轮次允许重准备。原证据与检查历史不变。
		var proven bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_sends WHERE request_id=? AND preparation_id=? AND state='not_sent')", t.RequestID, u.DeliveryProof.Ref).Scan(&proven); err != nil {
			return err
		}
		if proven {
			u, err = provider.Reconcile(r, nil, nil)
			if err != nil {
				return err
			}
			if _, err = insertUsageCheck(ctx, tx, t.RequestID, 0, u); err != nil {
				return err
			}
		}
	}
	if prior || !canDispatch(u, sending) {
		d.pause("outcome_unknown", "核对原请求、会话输入和用量记录，不重复交付。")
		return nil
	}
	if d.Target.Role == "worker" && d.Inputs.Unknown != 0 {
		d.pause("input_unknown", "先向原会话核对未明输入，不重放。")
		return nil
	}
	if err = d.checkRoutes(b, in); err != nil || d.Decision == "paused" {
		return err
	}

	d.Grant, err = s.checkPaidGrant(ctx, tx, in.Ref, t.Role, d.Purpose, &t, at)
	if errors.Is(err, provider.ErrGrantDenied) {
		d.pause("grant_denied", "核对本配置、项目、角色和用途下覆盖全部付费候选的有效许可。")
		return nil
	}
	if err != nil {
		return err
	}
	if !d.Grant.Required {
		d.BudgetDecision = provider.BudgetDecision{Decision: "prepared", Basis: "subscription"}
		return nil
	}
	facts := in.Facts
	if facts.Target == (provider.UsageTarget{}) {
		facts.Target = t
	}
	if facts.Target != t {
		return ErrUsageConflict
	}
	policy, err := loadBudgetPolicy(ctx, tx, t.ProfileID)
	if err != nil {
		return err
	}
	d.BudgetRevision = policy.Revision
	if policy.Mode != "off" {
		w, err := BudgetWindow(policy, at)
		if err != nil {
			return err
		}
		d.PeriodID = w.ID()
	}
	d.BudgetDecision, err = s.checkCharge(ctx, tx, in.Ref, d.Purpose, facts, at, sending)
	if errors.Is(err, provider.ErrBudgetEvidence) {
		d.pause("bound_unknown", "核对原请求的预算证据、期间和单位。")
		return nil
	}
	return err
}

func (d *Dispatch) checkRoutes(b provider.Selection, in Preparation) error {
	t := d.Target
	current, err := provider.Select(t.WorkID, provider.SelectionInput{Role: t.Role, RunnerID: t.RunnerID}, &b.Binding, in.Observation)
	if err != nil {
		return err
	}
	if current.Binding.State != "bound" {
		diag := current.Inspection.Diagnostics[0]
		switch diag.Code {
		case "route_mismatch":
			diag.Code = "route_unapproved"
		case "isolation_unverified":
			diag.Code = "isolation_lost"
		}
		d.pause(diag.Code, diag.NextAction)
		return nil
	}
	view := current.Inspection.Observed
	last := b.Inspection.Observed
	if b.Binding.State != "bound" || last == nil || !last.Constrained || b.Binding.Revision != t.BindingRevision ||
		view.ObservedAt.Before(last.ObservedAt) || !sameCandidates(last.PossibleRoutes, view.PossibleRoutes) {
		d.pause("isolation_lost", "在原设备重新核对绑定和全部候选路径，不能沿用旧核对。")
		return nil
	}
	d.Observed = view
	for _, route := range view.PossibleRoutes {
		if len(in.Allowed) > 256 || !slices.Contains(in.Allowed, route) {
			d.pause("route_unapproved", "核对该角色和本次内容获准使用的全部服务、账户和计费组合。")
			return nil
		}
	}
	switch in.Quota {
	case "available":
	case "exhausted":
		d.pause("quota_exhausted", "恢复指定配置的额度，不能自动改走其他计费路径。")
	default:
		d.pause("quota_unknown", "在原设备核实当前额度状态。")
	}
	return nil
}

// 顺序和重复项不改变候选集合。费用检查只读原 Binding 最近核实的集合。
func sameCandidates(a, b []provider.Route) bool {
	for _, r := range a {
		if !slices.Contains(b, r) {
			return false
		}
	}
	for _, r := range b {
		if !slices.Contains(a, r) {
			return false
		}
	}
	return true
}
