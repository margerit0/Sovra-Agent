package engine

import (
	"context"
	"sovra/internal/provider"
	"sovra/internal/store"
)

// ProviderRecovery 仅供受信控制面。Checkpoint 是已提交的进度和待核引用，
// 不能把在途调用、客户端回显或费用记录解释成测试结论。
type ProviderRecovery struct {
	Dispatch   store.Dispatch
	Checkpoint store.Checkpoint
}

func RecoverProvider(ctx context.Context, s *store.Store, in store.Preparation, text string) (ProviderRecovery, error) {
	var result ProviderRecovery
	t := in.Target
	u, err := s.Usage(ctx, t.RequestID)
	if err != nil {
		return result, err
	}
	fp, err := provider.InputFingerprint(t.Client, text)
	if err != nil || t != u.Request.Target || fp != t.Fingerprint {
		return result, store.ErrUsageConflict
	}
	w, err := s.Work(ctx, in.Ref)
	if err != nil {
		return result, err
	}
	if w.ID != t.WorkID || w.TicketID != in.Ref.TicketID {
		return result, store.ErrUsageConflict
	}
	if w.TicketID != 0 {
		result.Checkpoint, err = s.WorkerCheckpoint(ctx, w.TicketID)
		if err != nil {
			return ProviderRecovery{}, err
		}
	}
	// 已交接或可能已发只查原请求。不能用迟到证据解除绑定暂停。
	if u.Delivery == "not_called" || u.Delivery == "not_sent" {
		if _, err = s.RecheckBinding(ctx, in.Ref, t.Role, t.RunnerID, t.BindingRevision, in.Observation); err != nil {
			return ProviderRecovery{}, err
		}
	}
	result.Dispatch, err = Prepare(ctx, s, in, text)
	if err != nil {
		return ProviderRecovery{}, err
	}
	if w.TicketID != 0 && result.Dispatch.Decision == "prepared" && (result.Dispatch.Inputs.Cursor != result.Checkpoint.Cursor || result.Dispatch.Instruction != result.Checkpoint.Instruction) {
		return ProviderRecovery{}, store.ErrStale
	}
	return result, nil
}

// ProviderEval 由原 Eval 领取和提交。即使第一次无可用配置、尚未登记用量，
// 也按原 Trigger 固定评估操作。回调只返回当前尝试的结构化业务建议。
type ProviderEval struct {
	Ledger      *store.Store
	Choice      provider.SelectionInput
	Preparation store.Preparation
	RequestID   string
	Text        string
	Review      func(context.Context, store.Assessment, store.Preparation, store.Dispatch) (store.Proposal, error)
}

func (p ProviderEval) Eval(ctx context.Context, id int64) (store.Outcome, error) {
	return (Evaluator{Ledger: p.Ledger, Router: func(ctx context.Context, a store.Assessment) (store.Proposal, error) {
		in := p.Preparation
		in.Ref = store.WorkRef{TriggerID: id}
		in.Eval = a.Ref
		if p.Choice.Role != "router" || p.Review == nil {
			return store.Proposal{}, store.ErrUsageDenied
		}
		var d store.Dispatch
		if in.Target.RequestID != "" {
			if in.Target.Role != "router" || in.Target.RunnerID != p.Choice.RunnerID || in.Target.RequestID != p.RequestID {
				return store.Proposal{}, store.ErrUsageConflict
			}
			recovered, err := RecoverProvider(ctx, p.Ledger, in, p.Text)
			if err != nil {
				return store.Proposal{}, err
			}
			d = recovered.Dispatch
		} else {
			sel, err := p.Ledger.Bind(ctx, in.Ref, p.Choice, in.Observation)
			if err != nil {
				return store.Proposal{}, err
			}
			b := sel.Binding
			if b.State != "bound" {
				return store.Proposal{}, store.ErrUsageDenied
			}
			fp, err := provider.InputFingerprint(b.Profile.Client, p.Text)
			if err != nil {
				return store.Proposal{}, err
			}
			r, err := p.Ledger.RecordUsageRequest(ctx, in.Ref, provider.UsageRequestInput{RequestID: p.RequestID, Role: b.Role, RunnerID: b.RunnerID, BindingRevision: b.Revision, OperationID: "assess", Fingerprint: fp})
			if err != nil {
				return store.Proposal{}, err
			}
			in.Target = r.Target
			d, err = Prepare(ctx, p.Ledger, in, p.Text)
			if err != nil {
				return store.Proposal{}, err
			}
		}
		if d.Decision != "prepared" {
			return store.Proposal{}, store.ErrUsageDenied
		}
		proposal, err := p.Review(ctx, a, in, d)
		if err != nil {
			return store.Proposal{}, err
		}
		u, err := p.Ledger.Usage(ctx, in.Target.RequestID)
		if err != nil {
			return store.Proposal{}, err
		}
		if u.Delivery != "sent" || u.DeliveryProof.Ref != d.PreparationID || u.Frozen || u.Business != "completed" {
			return store.Proposal{}, store.ErrUsageDenied
		}
		return proposal, nil
	}}).Eval(ctx, id)
}
