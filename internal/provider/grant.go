package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Windows 与 Linux 使用同一份 IANA 时区后备资料。
)

var (
	ErrManagementDenied = errors.New("费用管理需要受信维护者的明确意图")
	ErrGrantChange      = errors.New("费用许可的目标、路径、范围或变更无效")
	ErrGrantDenied      = errors.New("当前场景没有完整有效的费用许可")
	ErrBudgetRule       = errors.New("预算规则不完整、无效或缺少主动选择证据")
	ErrStaleRevision    = errors.New("stale_revision：供应商管理修订已失效")
	ErrIDConflict       = errors.New("id_conflict：管理操作号已用于不同意图")
)

// ManagementIdentity 是受信 Go 接入端的能力，不是模型或网络消息 DTO。
// 实际主体认证归 T038；调用者必须先证明人工身份及维护权限，才可创建此值。
// 缺省、同系统账号、设备信任及工单权限均不能产生该能力。
type ManagementIdentity struct {
	actor      string
	maintainer bool
}

func (ManagementIdentity) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "provider.ManagementIdentity")
}

func TrustManagementIdentity(actor string, maintainer bool) (ManagementIdentity, error) {
	if !validAlias(actor) {
		return ManagementIdentity{}, ErrManagementDenied
	}
	return ManagementIdentity{actor: actor, maintainer: maintainer}, nil
}

type managementContext struct{}

func WithManagementIdentity(ctx context.Context, identity ManagementIdentity) context.Context {
	return context.WithValue(ctx, managementContext{}, identity)
}

func ManagementActor(ctx context.Context) (string, error) {
	id, ok := ctx.Value(managementContext{}).(ManagementIdentity)
	if !ok || !id.maintainer || !validAlias(id.actor) {
		return "", ErrManagementDenied
	}
	return id.actor, nil
}

// GrantScope 是一个完整使用场景，不把不同条目的各列取并集。
type GrantScope struct {
	Role    string `json:"role"`
	Project string `json:"project"`
	Purpose string `json:"purpose"`
}

// PaidGrant 仅表示费用范围。它不提供 Policy、Mandate、尝试或实际出口能力。
type PaidGrant struct {
	ID          string       `json:"grant_id"`
	ProfileID   string       `json:"profile_id"`
	Routes      []Route      `json:"routes"`
	Scope       []GrantScope `json:"scope"`
	State       string       `json:"state"`
	Revision    int64        `json:"revision"`
	Actor       string       `json:"actor"`
	EffectiveAt time.Time    `json:"effective_at"`
}

// GrantChange 只由已经核权的管理入口映射，不接受自报 actor、状态或生效时间。
type GrantChange struct {
	OperationID      string       `json:"operation_id"`
	Action           string       `json:"action"`
	GrantID          string       `json:"grant_id"`
	ProfileID        string       `json:"profile_id"`
	ExpectedRevision int64        `json:"expected_revision"`
	Routes           []Route      `json:"routes"`
	Scope            []GrantScope `json:"scope"`
}

func (*GrantChange) UnmarshalJSON([]byte) error { return ErrGrantChange }

type PaidUse struct {
	ProfileID string
	Scope     GrantScope
	Routes    []Route
}

// GrantMatch 是当时的领域结论；不能缓存为可离线兑现的发送许可。
type GrantMatch struct {
	Required bool   `json:"required"`
	GrantID  string `json:"grant_id,omitempty"`
	Revision int64  `json:"revision,omitempty"`
}

func validProject(project string) bool {
	if len(project) > 128 {
		return false
	}
	if !strings.Contains(project, "/") {
		return validAlias(project)
	}
	parts := strings.Split(project, "/")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		if !validAlias(strings.ReplaceAll(part, ".", "_")) || strings.Contains(part, ":") {
			return false
		}
	}
	return true
}

func validGrantScope(scope GrantScope) bool {
	return validRole(scope.Role) && validProject(scope.Project) && validAlias(scope.Purpose)
}

func validGrantScopes(scopes []GrantScope) bool {
	return len(scopes) > 0 && len(scopes) <= 256 && !slices.ContainsFunc(scopes, func(s GrantScope) bool { return !validGrantScope(s) })
}

func normalizeGrantScopes(scopes []GrantScope) []GrantScope {
	scopes = slices.Clone(scopes)
	slices.SortFunc(scopes, func(a, b GrantScope) int {
		for _, pair := range [][2]string{{a.Role, b.Role}, {a.Project, b.Project}, {a.Purpose, b.Purpose}} {
			if order := strings.Compare(pair[0], pair[1]); order != 0 {
				return order
			}
		}
		return 0
	})
	return slices.Compact(scopes)
}

func validPaidRoutes(routes []Route) bool {
	return validRoutes(routes) && completeRoutes(routes) && !slices.ContainsFunc(routes, func(r Route) bool {
		return r.Billing != "metered" && r.Billing != "extra_paid"
	})
}

func validEffective(at time.Time) bool {
	return !at.IsZero() && at.UTC().Year() >= 1 && at.UTC().Year() <= 9999
}

func managementProfile(p Profile) (Profile, error) {
	check, err := Inspect(InspectTarget{RunnerID: "management", Role: "router", Client: p.Client, ProfileID: p.ID,
		ProfileRevision: p.Revision}, p, nil)
	if err != nil {
		return Profile{}, ErrGrantChange
	}
	p = check.Expected
	p.Routes = normalizeRoutes(p.Routes)
	return p, nil
}

// NormalizeGrantChange 校验原意图和稳定目标，不让后来配置元数据重新解释重投。
// 新授权的完整 Profile 校验在 RevisePaidGrant 中完成；收窄和撤销只需原身份。
func NormalizeGrantChange(profile Profile, change GrantChange) (Profile, GrantChange, error) {
	p := profile
	if !validAlias(p.ID) || len(p.Routes) > 256 || !validAlias(change.OperationID) || !validAlias(change.GrantID) ||
		change.ProfileID != p.ID || change.ExpectedRevision < 0 {
		return Profile{}, GrantChange{}, ErrGrantChange
	}
	p.Routes, p.Forwarded = slices.Clone(p.Routes), cloneFlag(p.Forwarded)
	switch change.Action {
	case "grant", "narrow":
		if !validPaidRoutes(change.Routes) || !validGrantScopes(change.Scope) {
			return Profile{}, GrantChange{}, ErrGrantChange
		}
		change.Routes, change.Scope = normalizeRoutes(change.Routes), normalizeGrantScopes(change.Scope)
	case "revoke":
		if len(change.Routes) != 0 || len(change.Scope) != 0 {
			return Profile{}, GrantChange{}, ErrGrantChange
		}
		change.Routes, change.Scope = nil, nil
	default:
		return Profile{}, GrantChange{}, ErrGrantChange
	}
	return p, change, nil
}

func (g PaidGrant) Clone() PaidGrant {
	g.Routes, g.Scope = slices.Clone(g.Routes), slices.Clone(g.Scope)
	return g
}

func (g PaidGrant) Validate() error {
	if !validAlias(g.ID) || !validAlias(g.ProfileID) || g.Revision < 1 || !validAlias(g.Actor) || !validEffective(g.EffectiveAt) ||
		g.State != "active" && g.State != "revoked" || !validPaidRoutes(g.Routes) || !validGrantScopes(g.Scope) {
		return ErrGrantChange
	}
	return nil
}

// RevisePaidGrant 是纯规则；actor 与时间由 Store 在短 write 中从受信上下文取得。
// 只有新身份可扩大授权，收窄保持原身份并严格减少集合，撤销不能被收窄复活。
func RevisePaidGrant(profile Profile, change GrantChange, previous *PaidGrant, actor string, at time.Time) (PaidGrant, error) {
	_, c, err := NormalizeGrantChange(profile, change)
	if err != nil {
		return PaidGrant{}, err
	}
	if !validAlias(actor) || !validEffective(at) {
		return PaidGrant{}, ErrGrantChange
	}
	g := PaidGrant{ID: c.GrantID, ProfileID: c.ProfileID, Revision: 1, State: "active", Actor: actor, EffectiveAt: at.UTC()}
	if previous == nil {
		if c.ExpectedRevision != 0 || c.Action != "grant" {
			return PaidGrant{}, ErrStaleRevision
		}
		p, err := managementProfile(profile)
		if err != nil || slices.ContainsFunc(c.Routes, func(r Route) bool { return !slices.Contains(p.Routes, r) }) {
			return PaidGrant{}, ErrGrantChange
		}
		g.Routes, g.Scope = c.Routes, c.Scope
		return g, nil
	}
	if previous.Validate() != nil || previous.ID != c.GrantID || previous.ProfileID != c.ProfileID {
		return PaidGrant{}, ErrGrantChange
	}
	if previous.Revision != c.ExpectedRevision || previous.Revision == math.MaxInt64 || c.Action == "grant" {
		return PaidGrant{}, ErrStaleRevision
	}
	if previous.State != "active" {
		return PaidGrant{}, ErrGrantDenied
	}
	if at.Before(previous.EffectiveAt) {
		return PaidGrant{}, ErrGrantChange
	}
	g.Revision = previous.Revision + 1
	switch c.Action {
	case "narrow":
		if slices.ContainsFunc(c.Routes, func(r Route) bool { return !slices.Contains(previous.Routes, r) }) ||
			slices.ContainsFunc(c.Scope, func(s GrantScope) bool { return !slices.Contains(previous.Scope, s) }) ||
			len(c.Routes) >= len(normalizeRoutes(previous.Routes)) && len(c.Scope) >= len(normalizeGrantScopes(previous.Scope)) {
			return PaidGrant{}, ErrGrantChange
		}
		g.Routes, g.Scope = c.Routes, c.Scope
	case "revoke":
		g.State, g.Routes, g.Scope = "revoked", slices.Clone(previous.Routes), slices.Clone(previous.Scope)
	}
	return g, nil
}

// MatchPaidGrant 仅消费受信权威记录。即使给出历史，也只检查同一 ID 的最高修订；
// 最新修订撤销或尚未生效时不回退。任一单条许可必须完整覆盖全部付费候选。
func MatchPaidGrant(use PaidUse, grants []PaidGrant, at time.Time) (GrantMatch, error) {
	if !validAlias(use.ProfileID) || !validGrantScope(use.Scope) || !validRoutes(use.Routes) || !completeRoutes(use.Routes) ||
		!validEffective(at) || len(grants) > 256 {
		return GrantMatch{}, ErrGrantDenied
	}
	paid := slices.DeleteFunc(slices.Clone(use.Routes), func(r Route) bool { return r.Billing == "subscription" })
	if len(paid) == 0 {
		return GrantMatch{}, nil
	}
	heads := map[string]PaidGrant{}
	for _, g := range grants {
		if g.Validate() != nil {
			return GrantMatch{}, ErrGrantChange
		}
		g = g.Clone()
		g.Routes, g.Scope = normalizeRoutes(g.Routes), normalizeGrantScopes(g.Scope)
		old, exists := heads[g.ID]
		if exists && (old.ProfileID != g.ProfileID || old.Revision == g.Revision && !reflect.DeepEqual(old, g)) {
			return GrantMatch{}, ErrGrantChange
		}
		if !exists || g.Revision > old.Revision {
			heads[g.ID] = g
		}
	}
	ids := make([]string, 0, len(heads))
	for id := range heads {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		g := heads[id]
		if g.ProfileID == use.ProfileID && g.State == "active" && !at.Before(g.EffectiveAt) && slices.Contains(g.Scope, use.Scope) &&
			!slices.ContainsFunc(paid, func(r Route) bool { return !slices.Contains(g.Routes, r) }) {
			return GrantMatch{Required: true, GrantID: g.ID, Revision: g.Revision}, nil
		}
	}
	return GrantMatch{}, ErrGrantDenied
}

// BudgetRule 只描述规则，不计算金额上界、窗口、预留、结算或发送。
// Limit/Precision 的 nil 保留未设置；显式整数 0 不等于未知。
type BudgetRule struct {
	Mode           string `json:"mode"`
	Limit          *int64 `json:"limit"`
	Currency       string `json:"currency"`
	Precision      *int   `json:"precision"`
	Period         string `json:"period"`
	Timezone       string `json:"timezone"`
	AdvisoryChosen bool   `json:"advisory_chosen"`
}

type BudgetPolicy struct {
	ProfileID string `json:"profile_id"`
	Revision  int64  `json:"revision"`
	BudgetRule
	Actor       string    `json:"actor"`
	EffectiveAt time.Time `json:"effective_at"`
}

type BudgetChange struct {
	OperationID      string     `json:"operation_id"`
	ProfileID        string     `json:"profile_id"`
	ExpectedRevision int64      `json:"expected_revision"`
	Rule             BudgetRule `json:"rule"`
}

func (*BudgetChange) UnmarshalJSON([]byte) error { return ErrBudgetRule }

func (r BudgetRule) clone() BudgetRule {
	if r.Limit != nil {
		limit := *r.Limit
		r.Limit = &limit
	}
	if r.Precision != nil {
		precision := *r.Precision
		r.Precision = &precision
	}
	return r
}

func validBudgetZone(zone string) bool {
	if zone == "" || zone == "Local" || len(zone) > 128 || strings.HasPrefix(zone, "/") || strings.HasSuffix(zone, "/") || strings.Contains(zone, "//") {
		return false
	}
	for _, c := range []byte(zone) {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '/' || c == '_' || c == '+' || c == '-') {
			return false
		}
	}
	_, err := time.LoadLocation(zone)
	return err == nil
}

func normalizeBudgetRule(rule BudgetRule) (BudgetRule, error) {
	r := rule.clone()
	if r.Mode == "" {
		r.Mode = "off"
		if r.Limit != nil {
			r.Mode = "strict"
		}
	}
	if r.Mode == "off" {
		if r.Limit != nil || r.Currency != "" || r.Precision != nil || r.Period != "" || r.Timezone != "" || r.AdvisoryChosen {
			return BudgetRule{}, ErrBudgetRule
		}
		return r, nil
	}
	if r.Mode != "strict" && r.Mode != "advisory" || r.Limit == nil || r.Precision == nil ||
		!validAmount(&UsageAmount{Units: *r.Limit, Currency: r.Currency, Precision: *r.Precision, Basis: "settled"}) ||
		!slices.Contains([]string{"day", "week", "month"}, r.Period) || !validBudgetZone(r.Timezone) ||
		r.AdvisoryChosen != (r.Mode == "advisory") {
		return BudgetRule{}, ErrBudgetRule
	}
	return r, nil
}

func NormalizeBudgetChange(profile Profile, change BudgetChange) (Profile, BudgetChange, error) {
	// 预算不授予路径或费用许可，只依赖受信端明确指定的稳定配置 ID。
	p := Profile{ID: profile.ID}
	if !validAlias(p.ID) || !validAlias(change.OperationID) || change.ProfileID != p.ID || change.ExpectedRevision < 0 {
		return Profile{}, BudgetChange{}, ErrBudgetRule
	}
	rule, err := normalizeBudgetRule(change.Rule)
	if err != nil {
		return Profile{}, BudgetChange{}, err
	}
	change.Rule = rule
	return p, change, nil
}

func (p BudgetPolicy) Clone() BudgetPolicy {
	p.BudgetRule = p.BudgetRule.clone()
	return p
}

func (p BudgetPolicy) Validate() error {
	r, err := normalizeBudgetRule(p.BudgetRule)
	if !validAlias(p.ProfileID) || p.Revision < 0 || err != nil || !reflect.DeepEqual(r, p.BudgetRule) {
		return ErrBudgetRule
	}
	if p.Revision == 0 {
		if p.Mode != "off" || p.Actor != "" || !p.EffectiveAt.IsZero() {
			return ErrBudgetRule
		}
	} else if !validAlias(p.Actor) || !validEffective(p.EffectiveAt) {
		return ErrBudgetRule
	}
	return nil
}

func ReviseBudgetPolicy(profile Profile, change BudgetChange, previous *BudgetPolicy, actor string, at time.Time) (BudgetPolicy, error) {
	_, c, err := NormalizeBudgetChange(profile, change)
	if err != nil {
		return BudgetPolicy{}, err
	}
	if !validAlias(actor) || !validEffective(at) {
		return BudgetPolicy{}, ErrBudgetRule
	}
	var revision int64
	if previous != nil {
		if previous.Validate() != nil || previous.ProfileID != c.ProfileID || previous.Revision > 0 && at.Before(previous.EffectiveAt) {
			return BudgetPolicy{}, ErrBudgetRule
		}
		revision = previous.Revision
	}
	if revision != c.ExpectedRevision || revision == math.MaxInt64 {
		return BudgetPolicy{}, ErrStaleRevision
	}
	return BudgetPolicy{ProfileID: c.ProfileID, Revision: revision + 1, BudgetRule: c.Rule,
		Actor: actor, EffectiveAt: at.UTC()}, nil
}
