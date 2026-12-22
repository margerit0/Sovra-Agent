package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/provider"
)

type SendResult struct {
	State, Reason, NextAction string
	Budget                    provider.BudgetDecision
}

// SyntheticReceiver 是隔离测试的最终接收方。默认只在进程内计数；
// 显式 Go 宿主可连接固定无账号管道，没有二次队列、重试、联网或自由回调。
type SyntheticReceiver struct {
	route provider.Route
	count atomic.Int64
	last  atomic.Pointer[provider.UsageTarget]
	mu    sync.Mutex
	pipe  *syntheticPipe
	used  bool
}

func NewSyntheticReceiver(route provider.Route) *SyntheticReceiver {
	return &SyntheticReceiver{route: route}
}
func (r *SyntheticReceiver) Count() int64 { return r.count.Load() }

func (r *SyntheticReceiver) Last() provider.UsageTarget {
	if t := r.last.Load(); t != nil {
		return *t
	}
	return provider.UsageTarget{}
}

// 接收实际文本，按该客户端的输入协议独立核对。接收时刻决定费用归期。
func (r *SyntheticReceiver) accept(ctx context.Context, t provider.UsageTarget, text string, w Window, period string) (time.Time, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.used = true
	fp, err := provider.InputFingerprint(t.Client, text)
	if err != nil || fp != t.Fingerprint || ctx.Err() != nil || w.ID() != period {
		return time.Time{}, "not_sent"
	}
	at := time.Now().UTC()
	if !w.End.IsZero() && (at.Before(w.Start) || !at.Before(w.End)) {
		return time.Time{}, "not_sent"
	}
	if r.pipe != nil {
		var state string
		at, state = r.pipe.receive(ctx, t, text, w, period)
		if state != "sent" {
			return at, state
		}
	}
	r.last.Store(&t)
	r.count.Add(1)
	return at, "sent"
}

func canDispatch(u provider.Usage, sending string) bool {
	if u.Business != "unknown" || u.HasUsage || u.Frozen {
		return false
	}
	if sending == "" {
		return u.Delivery == "not_called"
	}
	return u.Delivery == "possible" && u.DeliveryProof.Source == "model_exit" && u.DeliveryProof.Ref == sending
}

// 只把受信本机观察到的交付事实追加到原用量历史。订阅交接不制造费用缺口。
func recordDelivery(ctx context.Context, tx *sql.Tx, u provider.Usage, d Dispatch, state string, at time.Time, receiver provider.Route) error {
	e := provider.UsageEvidence{Trusted: true, Source: "model_exit", ID: state + ":" + d.PreparationID, Ref: d.PreparationID,
		Target: d.Target, Kind: "delivery", Delivery: state, Time: at}
	next, err := provider.Reconcile(u.Request, &u, &e)
	if err != nil {
		return err
	}
	// 用量可能先于发送回执落账。两种到达顺序都须核对固定接收方。
	if state == "sent" && next.ActualRoute != nil {
		if err = next.CheckReceiver(receiver); err != nil {
			return err
		}
	}
	if d.Grant.Required && state != "possible" {
		if err = reconcileCharge(ctx, tx, &next, e); err != nil {
			return err
		}
	}
	seq, err := insertUsageCheck(ctx, tx, d.Target.RequestID, 0, next)
	if err == nil && next.Frozen {
		return freezeUsage(ctx, tx, u.Request, seq)
	}
	return err
}

func (s *Store) beginSend(ctx context.Context, t provider.UsageTarget, id string) (Dispatch, error) {
	var d Dispatch
	err := s.write(ctx, func(tx *sql.Tx) error {
		var data string
		err := tx.QueryRowContext(ctx, "SELECT record FROM provider_dispatches WHERE request_id=? AND decision='prepared'", t.RequestID).Scan(&data)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUsageDenied
		}
		if err != nil {
			return err
		}
		if json.Unmarshal([]byte(data), &d) != nil || id == "" || d.PreparationID != id || d.Target != t || d.Decision != "prepared" || d.Observed == nil {
			return ErrUsageConflict
		}
		current, _, err := loadBinding(ctx, tx, t.WorkID, t.Role)
		if err != nil {
			return err
		}
		if current.Binding.Revision != t.BindingRevision || current.Binding.State != "bound" {
			return ErrUsageDenied
		}
		r, err := loadUsageRequest(ctx, tx, t.RequestID)
		if err != nil {
			return err
		}
		u, err := loadUsage(ctx, tx, r)
		if err != nil {
			return err
		}
		if r.Target != t || !canDispatch(u, "") {
			return ErrUsageConflict
		}
		at := time.Now().UTC()
		if err = recordDelivery(ctx, tx, u, d, "possible", at, provider.Route{}); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_sends(preparation_id,request_id,state,prepared,started_utc,intent_check)
 VALUES(?1,?2,'sending',?3,?4,(SELECT max(id) FROM provider_usage_checks WHERE request_id=?2))`, id, t.RequestID, data, at.Unix())
		return err
	})
	return d, err
}

// 外部 possible 可能不改变用量摘要。意图之后的任何新事实都必须单独核对。
func unchangedIntent(ctx context.Context, tx *sql.Tx, d Dispatch) (bool, error) {
	var ok bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM provider_sends WHERE preparation_id=?1
 AND request_id=?2 AND state='sending' AND intent_check=(SELECT max(id) FROM provider_usage_checks WHERE request_id=?2))`, d.PreparationID, d.Target.RequestID).Scan(&ok)
	return ok, err
}

func (s *Store) recheckSend(ctx context.Context, tx *sql.Tx, old Dispatch, in Preparation, route provider.Route, fp string) (Dispatch, error) {
	d := Dispatch{Target: old.Target}
	unchanged, err := unchangedIntent(ctx, tx, old)
	if err != nil {
		return d, err
	}
	if !unchanged {
		d.pause("outcome_unknown", "已收到新的原调用事实，请先核对。")
		return d, nil
	}
	if in.Target != old.Target || fp != old.Target.Fingerprint {
		d.pause("content_changed", "核对原请求、操作和过滤后的正文，重新准备。")
		return d, nil
	}
	w, denied, err := s.work(ctx, tx, in.Ref)
	if err != nil {
		return d, err
	}
	if !denied && w.ID == old.Target.WorkID {
		err = d.authorize(ctx, tx, w, in)
		if err != nil && !errors.Is(err, ErrStale) && !errors.Is(err, protocol.ErrDenied) {
			return d, err
		}
		denied = err != nil
	}
	if denied || w.ID != old.Target.WorkID || d.PolicyRevision != old.PolicyRevision || d.MandateID != old.MandateID || d.TicketID != old.TicketID ||
		d.AttemptID != old.AttemptID || d.Epoch != old.Epoch || d.Instruction != old.Instruction || d.Purpose != old.Purpose || d.Inputs != old.Inputs {
		d.pause("work_denied", "重新核对当前授权、指令与执行尝试。")
		return d, nil
	}
	r, err := loadUsageRequest(ctx, tx, old.Target.RequestID)
	if err != nil {
		return d, err
	}
	if r.Target != old.Target {
		return d, ErrUsageConflict
	}
	err = s.checkDispatch(ctx, tx, in, r, &d, time.Now().UTC(), old.PreparationID)
	if errors.Is(err, ErrUsageConflict) {
		d.pause("bound_unknown", "核对原期间的预留和整次上界。")
		return d, nil
	}
	if err != nil || d.Decision != "prepared" {
		return d, err
	}
	switch {
	case d.Observed.ObservedAt.Before(old.Observed.ObservedAt) || !sameCandidates(d.Observed.PossibleRoutes, old.Observed.PossibleRoutes) || !slices.Contains(d.Observed.PossibleRoutes, route):
		d.pause("route_unapproved", "核对完整候选和固定接收方。")
	case d.Grant != old.Grant:
		d.pause("grant_denied", "按当前费用许可重新准备。")
	case d.BudgetRevision != old.BudgetRevision || d.PeriodID != old.PeriodID || d.Basis != old.Basis:
		d.pause("bound_unknown", "按当前预算规则和期间重新准备。")
	}
	return d, nil
}

// SendModel 先占用本轮唯一意图，再由受信接入端提供交接处的最新输入。
// 不向调用方返回可延迟兑现的令牌。只有本次调用栈能抵达接收点。
func (s *Store) SendModel(ctx context.Context, t provider.UsageTarget, id string, receiver *SyntheticReceiver, inspect func() (Preparation, string), checks ...func() error) (SendResult, error) {
	if receiver == nil || inspect == nil {
		return SendResult{}, ErrUsageDenied
	}
	old, err := s.beginSend(ctx, t, id)
	if err != nil {
		return SendResult{}, err
	}
	unknown := SendResult{State: "unknown", Reason: "outcome_unknown", NextAction: "核对本轮交接和费用，禁止重发。"}
	in, text := inspect()
	fp, _ := provider.InputFingerprint(t.Client, text)
	var d Dispatch
	var at time.Time
	var window Window
	var received string
	// beginSend 已经通过恢复库保护。只有此处持有写连接到合成接收完成。
	err = s.transactThen(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = s.recheckSend(ctx, tx, old, in, receiver.route, fp)
		if err == nil && d.Decision == "prepared" {
			for _, check := range checks {
				if check == nil || check() != nil {
					d.pause("run_unverified", "复核原运行身份与最终出口；禁止重放。")
					break
				}
			}
		}
		if err != nil || d.Decision != "prepared" || d.PeriodID == "" {
			return err
		}
		p, err := loadBudgetPolicy(ctx, tx, t.ProfileID)
		if err != nil {
			return err
		}
		window, err = BudgetWindow(p, time.Now().UTC())
		return err
	}, func() {
		if d.Decision != "prepared" {
			return
		}
		at, received = receiver.accept(ctx, t, text, window, d.PeriodID)
		if received == "not_sent" {
			d.pause("bound_unknown", "交接中断或跨期，请重新核对。")
		}
	})
	if err != nil {
		return unknown, err
	}
	result := SendResult{State: "sent", Budget: d.BudgetDecision}
	if d.Decision != "prepared" {
		at = time.Now().UTC()
		result = SendResult{State: "not_sent", Reason: d.Reason, NextAction: d.NextAction}
	} else if received == "unknown" {
		at = time.Now().UTC()
		result = unknown
	}
	err = s.write(ctx, func(tx *sql.Tx) error {
		r, err := loadUsageRequest(ctx, tx, t.RequestID)
		if err != nil {
			return err
		}
		u, err := loadUsage(ctx, tx, r)
		if err != nil {
			return err
		}
		var route any
		if result.State == "sent" {
			data, err := json.Marshal(receiver.route)
			if err != nil {
				return err
			}
			route = string(data)
		} else {
			unchanged, err := unchangedIntent(ctx, tx, old)
			if err != nil {
				return err
			}
			blocked, err := priorInput(ctx, tx, r)
			if err != nil {
				return err
			}
			if !unchanged || blocked || !canDispatch(u, id) || d.Reason == "outcome_unknown" || d.Reason == "evidence_mismatch" {
				result = unknown
			}
		}
		if result.State != "unknown" {
			if err = recordDelivery(ctx, tx, u, old, result.State, at, receiver.route); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE provider_sends SET state=?,finished_utc=?,route=?,reason=? WHERE preparation_id=? AND state='sending'", result.State, at.Unix(), route, result.Reason, id)
		return err
	})
	if err != nil {
		return unknown, err
	}
	if received == "unknown" {
		return result, protocol.ErrUnknown
	}
	return result, nil
}

// 外部证据仍先由原账本去重。旧轮次、尚未离开交接点的发送者和有冲突
// 的证据都不能释放当前占用。已发送事实可迟到，不重做任何业务操作。
func reconcileSend(ctx context.Context, tx *sql.Tx, prior, next provider.Usage, e provider.UsageEvidence) error {
	if e.Kind != "delivery" || e.Delivery == "possible" {
		return nil
	}
	id := e.Target.RequestID
	if e.Delivery == "sent" {
		_, err := tx.ExecContext(ctx, "UPDATE provider_sends SET state='sent',finished_utc=?,reason='' WHERE request_id=? AND state IN ('sending','unknown')", e.Time.Unix(), id)
		return err
	}
	var anySend bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_sends WHERE request_id=?)", id).Scan(&anySend); err != nil {
		return err
	}
	if !anySend || next.Frozen {
		return nil
	}
	if !canDispatch(prior, e.Ref) || next.Delivery != "not_sent" {
		return ErrUsageConflict
	}
	blocked, err := priorInput(ctx, tx, prior.Request)
	if err != nil {
		return err
	}
	if blocked {
		return ErrUsageConflict
	}
	res, err := tx.ExecContext(ctx, "UPDATE provider_sends SET state='not_sent',finished_utc=?,reason='' WHERE request_id=? AND preparation_id=? AND state='unknown'", e.Time.Unix(), id, e.Ref)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrUsageConflict
	}
	return err
}
