package control

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/store"
)

// ProviderAdmin 由 Engine 装配。维护者独立登记，不能从工单权限、观测或请求推断。
// Resolve 只查已登记的配置。Check 在事务外被动观测，改选时必须等冻结提交后再调用。
type ProviderAdmin struct {
	Ledger     *store.Store
	Maintainer string
	Resolve    func(context.Context, string) (provider.Profile, error)
	Check      func(context.Context, provider.InspectTarget) (store.SwitchCheck, error)
	Allowed    func(context.Context, store.WorkRef, string, provider.InspectTarget) ([]provider.Route, error)
}

type ProfileRef struct {
	RunnerID, Role, ProfileID string
	Revision                  int64
}
type SelectionArgs struct {
	Work store.WorkRef
	ProfileRef
}
type GrantArgs struct {
	GrantID, ProfileID string
	Routes             []provider.Route
	Scope              []provider.GrantScope
}
type BudgetArgs struct {
	ProfileID string
	Rule      provider.BudgetRule
}
type UsageArgs struct {
	Work            store.WorkRef
	Role, RequestID string
}
type BindingArgs struct {
	Work store.WorkRef
	Role string
}
type PreferenceArgs struct{ RunnerID, Role string }
type Lookup struct{ ID string }

// ProviderQuery 只读请求使用按内容计算的独立编号，换目标或修订必须重新计算。
// 无需为查看另写账本，重复核对仍然读当前事实。
func ProviderQuery(action string, expected int64, args any) (Request, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return Request{}, ErrDenied
	}
	q := Request{Action: action, Expected: expected, Args: raw}
	q.ID = queryID(q)
	return q, nil
}
func queryID(q Request) string {
	q.ID = ""
	body, _ := json.Marshal(q)
	hash := sha256.Sum256(body)
	return "q-" + hex.EncodeToString(hash[:24])
}

func (a ProviderAdmin) Routes() map[string]Handler {
	routes := make(map[string]Handler)
	for _, action := range []string{"inspect", "binding", "usage", "showGrant", "showBudget", "showPreference"} {
		routes[action] = a.handle(true)
	}
	for _, action := range []string{"assign", "switch", "preference", "grant", "narrow", "revoke", "budget"} {
		routes[action] = a.handle(false)
	}
	return routes
}

func (a ProviderAdmin) handle(read bool) Handler {
	return func(ctx context.Context, c Call) (json.RawMessage, error) {
		if a.Ledger == nil || !c.actor.Human() || c.actor.ID != a.Maintainer || !provider.ValidAlias(c.ID) {
			return nil, ErrDenied
		}
		if read {
			if c.ID != queryID(c.Request) {
				return nil, ErrDenied
			}
			data, err := a.view(ctx, c)
			if err != nil {
				return nil, ErrDenied
			}
			return json.Marshal(data)
		}
		if strings.HasPrefix(c.ID, "q-") {
			return nil, ErrDenied
		}
		who, err := provider.TrustManagementIdentity(c.actor.ID, true)
		if err != nil {
			return nil, ErrDenied
		}
		admin := provider.WithManagementIdentity(store.WithManagementFingerprint(ctx, c.fingerprint), who)
		data, err := a.change(ctx, admin, c)
		if err != nil {
			for _, known := range []error{ErrDenied, provider.ErrStaleRevision, provider.ErrIDConflict, provider.ErrBudgetRule, provider.ErrGrantChange, provider.ErrSwitchTarget, store.ErrUsageDenied, sql.ErrNoRows} {
				if errors.Is(err, known) {
					return nil, ErrDenied
				}
			}
			return nil, ErrUnknown
		}
		return json.Marshal(data)
	}
}

func (a ProviderAdmin) resolve(ctx context.Context, id string) (provider.Profile, error) {
	if a.Resolve == nil || !provider.ValidAlias(id) {
		return provider.Profile{}, ErrDenied
	}
	p, err := a.Resolve(ctx, id)
	if err != nil || p.ID != id {
		return provider.Profile{}, ErrDenied
	}
	return p, nil
}
func (a ProviderAdmin) target(ctx context.Context, in ProfileRef) (provider.Profile, provider.InspectTarget, error) {
	p, err := a.resolve(ctx, in.ProfileID)
	t := provider.InspectTarget{RunnerID: in.RunnerID, Role: in.Role, Client: p.Client, ProfileID: in.ProfileID, ProfileRevision: in.Revision}
	if err == nil {
		_, err = provider.Inspect(t, p, nil)
	}
	if err != nil {
		return provider.Profile{}, provider.InspectTarget{}, ErrDenied
	}
	return p, t, nil
}

func (a ProviderAdmin) view(ctx context.Context, c Call) (any, error) {
	s := a.Ledger
	switch c.Action {
	case "inspect":
		var in ProfileRef
		if decode(c.Args, &in) != nil || c.Expected != in.Revision || a.Check == nil {
			return nil, ErrDenied
		}
		p, t, err := a.target(ctx, in)
		if err != nil {
			return nil, err
		}
		check, err := a.Check(ctx, t)
		if err != nil || check.Failed {
			return provider.Inspect(t, p, nil)
		}
		return provider.Inspect(t, p, check.Observation)
	case "binding":
		var in BindingArgs
		if decode(c.Args, &in) != nil {
			return nil, ErrDenied
		}
		b, err := s.Binding(ctx, in.Work, in.Role)
		if err == nil && b.Binding.Revision == c.Expected {
			return b, nil
		}
	case "showPreference":
		var in PreferenceArgs
		if decode(c.Args, &in) != nil {
			return nil, ErrDenied
		}
		p, err := s.Preference(ctx, in.RunnerID, in.Role)
		if err == nil && p.Revision == c.Expected {
			return p, nil
		}
	case "showGrant", "showBudget":
		var in Lookup
		if decode(c.Args, &in) != nil || !provider.ValidAlias(in.ID) {
			return nil, ErrDenied
		}
		if c.Action == "showGrant" {
			g, err := s.PaidGrant(ctx, in.ID)
			if err == nil && g.Revision == c.Expected {
				return g, nil
			}
		} else {
			b, err := s.BudgetPolicy(ctx, in.ID)
			if err == nil && b.Revision == c.Expected {
				return b, nil
			}
		}
	case "usage":
		var in UsageArgs
		if decode(c.Args, &in) != nil || !provider.ValidAlias(in.RequestID) {
			return nil, ErrDenied
		}
		w, err := s.Work(ctx, in.Work)
		if err != nil {
			return nil, ErrDenied
		}
		u, err := s.Usage(ctx, in.RequestID)
		t := u.Request.Target
		if err == nil && t.WorkID == w.ID && t.Role == in.Role && t.BindingRevision == c.Expected {
			// 不向管理会话传递原输入摘要、证据引用或客户端声明。
			return struct {
				State, Delivery, Business, SourceState, AmountState string
				Actual                                              *provider.Route
				Amount, Estimate                                    *provider.UsageAmount
				Frozen                                              bool
			}{u.State, u.Delivery, u.Business, u.SourceState, u.AmountState, u.ActualRoute, u.Amount, u.Estimate, u.Frozen}, nil
		}
	}
	return nil, ErrDenied
}

func (a ProviderAdmin) change(ctx, admin context.Context, c Call) (any, error) {
	s := a.Ledger
	switch c.Action {
	case "grant", "narrow", "revoke":
		var in GrantArgs
		if decode(c.Args, &in) != nil {
			return nil, ErrDenied
		}
		p := provider.Profile{ID: in.ProfileID}
		if c.Action == "grant" {
			var err error
			p, err = a.resolve(ctx, in.ProfileID)
			if err != nil {
				return nil, err
			}
		}
		// 原配置失联也能收窄和撤销。
		return s.ChangePaidGrant(admin, p, provider.GrantChange{OperationID: c.ID, ExpectedRevision: c.Expected, Action: c.Action,
			GrantID: in.GrantID, ProfileID: in.ProfileID, Routes: in.Routes, Scope: in.Scope})
	case "budget":
		var in BudgetArgs
		if decode(c.Args, &in) != nil {
			return nil, ErrDenied
		}
		p, err := a.resolve(ctx, in.ProfileID)
		if err != nil {
			return nil, err
		}
		return s.SetBudgetPolicy(admin, p, provider.BudgetChange{OperationID: c.ID, ExpectedRevision: c.Expected, ProfileID: in.ProfileID, Rule: in.Rule})
	case "preference":
		var in ProfileRef
		if decode(c.Args, &in) != nil {
			return nil, ErrDenied
		}
		pref := store.Preference{RunnerID: in.RunnerID, Role: in.Role, Revision: c.Expected}
		if in.ProfileID != "" || in.Revision != 0 {
			p, _, err := a.target(ctx, in)
			if err != nil {
				return nil, err
			}
			pref.Profile = &p
		}
		return s.SetPreference(admin, c.ID, pref)
	case "assign", "switch":
		var in SelectionArgs
		if decode(c.Args, &in) != nil || a.Check == nil {
			return nil, ErrDenied
		}
		p, t, err := a.target(ctx, in.ProfileRef)
		if err != nil {
			return nil, err
		}
		if c.Action == "assign" {
			if c.Expected != 0 {
				return nil, ErrDenied
			}
			check, err := a.Check(ctx, t)
			if err != nil || check.Failed {
				check.Observation = nil
			}
			return s.AssignProfile(admin, c.ID, in.Work, in.RunnerID, in.Role, p, check.Observation)
		}
		if a.Allowed == nil {
			return nil, ErrDenied
		}
		allowed, err := a.Allowed(ctx, in.Work, in.Role, t)
		if err != nil {
			return nil, ErrDenied
		}
		target := provider.SwitchTarget{OperationID: c.ID, Role: in.Role, ExpectedRevision: c.Expected, RunnerID: in.RunnerID, Profile: p, Allowed: allowed}
		return engine.Switch(admin, s, store.SwitchChange{Ref: in.Work, Target: target}, func(context.Context) (store.SwitchCheck, error) { return a.Check(ctx, t) })
	}
	return nil, ErrDenied
}
