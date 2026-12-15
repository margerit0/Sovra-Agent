package provider

import (
	"errors"
	"reflect"
	"regexp"
	"slices"
	"time"
)

// UsageTarget 是账本固定的原请求身份，不接受会话名、当前默认或模型自报身份。
type UsageTarget struct {
	RequestID       string `json:"request_id"`
	WorkID          string `json:"work_id"`
	Role            string `json:"role"`
	OperationID     string `json:"operation_id"`
	Fingerprint     string `json:"fingerprint"`
	BindingRevision int64  `json:"binding_revision"`
	RunnerID        string `json:"runner_id"`
	Client          string `json:"client"`
	ProfileID       string `json:"profile_id"`
	ProfileRevision int64  `json:"profile_revision"`
}

// UsageRequest 仅关联原工作和当时绑定，不是 prepare/send，也不授予消费许可。
type UsageRequest struct {
	Target  UsageTarget `json:"target"`
	Binding Binding     `json:"binding"`
}

// UsageRequestInput 由受信 Engine 提供；设备及修订仍须与原账本绑定匹配。
type UsageRequestInput struct {
	RequestID, Role, OperationID, Fingerprint, RunnerID string
	BindingRevision                                     int64
}

// UsageAmount 用非负整数及明确精度表示金额，nil 才是未知。估算不作为结算。
type UsageAmount struct {
	Units     int64  `json:"units"`
	Currency  string `json:"currency"`
	Precision int    `json:"precision"`
	Basis     string `json:"basis"`
}

// UsageEvidence 只能由受信采集上下文提供，不能从客户端原文或模型直接反序列化授信。
// delivery/result/usage 分开：用量或业务结果都不能自行证明模型发送。
type UsageEvidence struct {
	Trusted       bool         `json:"-"`
	ConflictingID bool         `json:"-"` // 仅 Store 在查到同源同号的另一变体时设置，保持拒绝性。
	Source        string       `json:"source"`
	ID            string       `json:"evidence_id"`
	Target        UsageTarget  `json:"target"`
	Kind          string       `json:"kind"`
	Delivery      string       `json:"delivery,omitempty"`
	Business      string       `json:"business,omitempty"`
	Scope         string       `json:"scope,omitempty"`
	ActualRoute   *Route       `json:"actual_route"`
	PoolRoutes    []Route      `json:"pool_routes"`
	Amount        *UsageAmount `json:"amount"`
	Time          time.Time    `json:"time"`
	Ref           string       `json:"ref"`
}

type UsageProof struct {
	Source string `json:"source"`
	ID     string `json:"evidence_id"`
	Ref    string `json:"ref"`
}

type UsageDifference struct {
	Code     string     `json:"code"`
	Evidence UsageProof `json:"evidence"`
	Previous UsageProof `json:"previous"`
}

type UsageRouteClaim struct {
	Route Route      `json:"route"`
	Proof UsageProof `json:"proof"`
}

// Usage 是本次核对视图，历史由 Store 逐次追加。它不能驱动 Ticket 进度或发送。
// ReportedAmount 是发送尚未确认时的金额声明，Amount 才是已核对的请求级结算。
type Usage struct {
	Request              UsageRequest      `json:"request"`
	State                string            `json:"state"`
	Delivery             string            `json:"delivery"`
	Business             string            `json:"business"`
	SourceState          string            `json:"source_state"`
	AmountState          string            `json:"amount_state"`
	ActualRoute          *Route            `json:"actual_route"`
	PoolRoutes           []Route           `json:"pool_routes"`
	UnverifiedPoolRoutes []Route           `json:"unverified_pool_routes"`
	Amount               *UsageAmount      `json:"amount"`
	Estimate             *UsageAmount      `json:"estimate"`
	ReportedAmount       *UsageAmount      `json:"reported_amount"`
	Frozen               bool              `json:"frozen"`
	Differences          []UsageDifference `json:"differences"`
	Diagnostics          []Diagnostic      `json:"diagnostics"`
	HasUsage             bool              `json:"has_usage"`
	CallClaimed          bool              `json:"call_claimed"`
	PoolAmountSeen       bool              `json:"pool_amount_seen"`
	DeliveryProof        UsageProof        `json:"delivery_proof"`
	BusinessProof        UsageProof        `json:"business_proof"`
	OriginProof          UsageProof        `json:"origin_proof"`
	PoolProof            UsageProof        `json:"pool_proof"`
	AmountProof          UsageProof        `json:"amount_proof"`
	RouteClaims          []UsageRouteClaim `json:"route_claims"` // 每种已知字段形状至多保留首条，不拼接各列。
}

var (
	ErrUsage          = errors.New("用量请求或证据字段无效")
	ErrUsageIdentity  = errors.New("用量证据与原请求、设备或绑定修订不符")
	ErrUsageUntrusted = errors.New("用量证据来源尚未核实")
	usageDigest       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func validUsageTarget(t UsageTarget) bool {
	return validAlias(t.RequestID) && validAlias(t.WorkID) && validRole(t.Role) && validAlias(t.OperationID) &&
		usageDigest.MatchString(t.Fingerprint) && t.BindingRevision > 0 && validAlias(t.RunnerID) &&
		validClient(t.Client) && validAlias(t.ProfileID) && t.ProfileRevision > 0
}

func (r UsageRequest) Validate() error {
	t, b := r.Target, r.Binding
	if !validUsageTarget(t) || b.Validate() != nil || t.WorkID != b.WorkID || t.Role != b.Role ||
		t.BindingRevision != b.Revision || t.RunnerID != b.RunnerID || t.Client != b.Profile.Client ||
		t.ProfileID != b.Profile.ID || t.ProfileRevision != b.Profile.Revision {
		return ErrUsageIdentity
	}
	return nil
}

func validAmount(a *UsageAmount) bool {
	if a == nil {
		return true
	}
	if a.Units < 0 || a.Precision < 0 || a.Precision > 9 || len(a.Currency) != 3 || a.Basis != "estimate" && a.Basis != "settled" {
		return false
	}
	for _, c := range []byte(a.Currency) {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

// NormalizeUsageEvidence 仅校验、复制并规范时间及集合，不建立来源信任或补齐字段。
func NormalizeUsageEvidence(e UsageEvidence) (UsageEvidence, error) {
	if !e.Trusted {
		return UsageEvidence{}, ErrUsageUntrusted
	}
	if !validUsageTarget(e.Target) || !validAlias(e.Source) || !validAlias(e.ID) || !validAlias(e.Ref) ||
		e.Time.IsZero() || e.Time.Year() < 1 || e.Time.Year() > 9999 || !validAmount(e.Amount) || !validRoutes(e.PoolRoutes) {
		return UsageEvidence{}, ErrUsage
	}
	if e.ActualRoute != nil && !validRoutes([]Route{*e.ActualRoute}) {
		return UsageEvidence{}, ErrUsage
	}
	noUsage := e.Scope == "" && e.ActualRoute == nil && len(e.PoolRoutes) == 0 && e.Amount == nil
	switch e.Kind {
	case "delivery":
		if e.Delivery != "possible" && e.Delivery != "sent" && e.Delivery != "not_sent" || e.Business != "" || !noUsage {
			return UsageEvidence{}, ErrUsage
		}
	case "result":
		if e.Business != "completed" && e.Business != "failed" || e.Delivery != "" || !noUsage {
			return UsageEvidence{}, ErrUsage
		}
	case "usage":
		if e.Delivery != "" || e.Business != "" || e.Scope != "request" && e.Scope != "pool" ||
			e.Scope == "request" && len(e.PoolRoutes) != 0 || e.Scope == "pool" && e.ActualRoute != nil && e.ActualRoute.AccountRef != "" {
			return UsageEvidence{}, ErrUsage
		}
	default:
		return UsageEvidence{}, ErrUsage
	}
	e.Time, e.ActualRoute, e.Amount = e.Time.UTC(), cloneRoute(e.ActualRoute), cloneAmount(e.Amount)
	e.PoolRoutes = normalizeRoutes(e.PoolRoutes)
	return e, nil
}

func cloneRoute(r *Route) *Route {
	if r == nil {
		return nil
	}
	v := *r
	return &v
}
func cloneAmount(a *UsageAmount) *UsageAmount {
	if a == nil {
		return nil
	}
	v := *a
	return &v
}

func normalizeRoutes(routes []Route) []Route {
	if len(routes) == 0 {
		return nil
	}
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(a, b Route) int {
		for _, pair := range [][2]string{{a.Service, b.Service}, {a.AccountRef, b.AccountRef}, {a.Billing, b.Billing}} {
			if pair[0] < pair[1] {
				return -1
			}
			if pair[0] > pair[1] {
				return 1
			}
		}
		return 0
	})
	return slices.Compact(routes)
}

func cloneUsage(u Usage) Usage {
	u.Request.Binding.Profile.Routes = slices.Clone(u.Request.Binding.Profile.Routes)
	u.Request.Binding.Profile.Forwarded = cloneFlag(u.Request.Binding.Profile.Forwarded)
	u.ActualRoute, u.PoolRoutes = cloneRoute(u.ActualRoute), slices.Clone(u.PoolRoutes)
	u.UnverifiedPoolRoutes = slices.Clone(u.UnverifiedPoolRoutes)
	u.Amount, u.Estimate, u.ReportedAmount = cloneAmount(u.Amount), cloneAmount(u.Estimate), cloneAmount(u.ReportedAmount)
	u.Differences, u.Diagnostics = slices.Clone(u.Differences), slices.Clone(u.Diagnostics)
	u.RouteClaims = slices.Clone(u.RouteClaims)
	return u
}

func compatibleRoute(a, b Route) bool {
	return (a.Service == "" || b.Service == "" || a.Service == b.Service) &&
		(a.AccountRef == "" || b.AccountRef == "" || a.AccountRef == b.AccountRef) &&
		(a.Billing == "unknown" || b.Billing == "unknown" || a.Billing == b.Billing)
}

func routeShape(r Route) int {
	n := 0
	if r.Service != "" {
		n |= 1
	}
	if r.AccountRef != "" {
		n |= 2
	}
	if r.Billing != "unknown" {
		n |= 4
	}
	return n
}

func routeFields(r Route) int {
	n := 0
	if r.Service != "" {
		n++
	}
	if r.AccountRef != "" {
		n++
	}
	if r.Billing != "unknown" {
		n++
	}
	return n
}

func matchesClaims(r Route, claims []UsageRouteClaim) bool {
	return !slices.ContainsFunc(claims, func(c UsageRouteClaim) bool { return !compatibleRoute(r, c.Route) })
}

func (u *Usage) mismatch(code string, proof, previous UsageProof) {
	u.Frozen = true
	// 每种差异保留首个出处，后续所有变体仍由账本历史完整追加，不扩大当前摘要。
	if !slices.ContainsFunc(u.Differences, func(d UsageDifference) bool { return d.Code == code }) {
		u.Differences = append(u.Differences, UsageDifference{code, proof, previous})
	}
}

func (u *Usage) route(r Route, proof UsageProof) {
	allowed := u.Request.Binding.Profile.Routes
	if len(allowed) != 0 && !slices.ContainsFunc(allowed, func(a Route) bool { return compatibleRoute(a, r) }) && routeShape(r) != 0 {
		u.mismatch("route_unapproved", proof, UsageProof{})
		return
	}
	for _, claim := range u.RouteClaims {
		if !compatibleRoute(claim.Route, r) {
			u.mismatch("route_conflict", proof, claim.Proof)
			return
		}
	}
	if completeRoutes(allowed) && !slices.ContainsFunc(allowed, func(a Route) bool { return compatibleRoute(a, r) && matchesClaims(a, u.RouteClaims) }) {
		previous := UsageProof{}
		if len(u.RouteClaims) != 0 {
			previous = u.RouteClaims[0].Proof
		}
		u.mismatch("route_conflict", proof, previous)
		return
	}
	if len(u.PoolRoutes) != 0 && !slices.ContainsFunc(u.PoolRoutes, func(p Route) bool { return compatibleRoute(p, r) }) {
		u.mismatch("pool_conflict", proof, u.PoolProof)
		return
	}
	if !slices.ContainsFunc(u.RouteClaims, func(c UsageRouteClaim) bool { return routeShape(c.Route) == routeShape(r) }) {
		u.RouteClaims = append(u.RouteClaims, UsageRouteClaim{r, proof})
	}
	if u.ActualRoute == nil || routeFields(r) > routeFields(*u.ActualRoute) {
		u.ActualRoute, u.OriginProof = cloneRoute(&r), proof
	}
}

func (u *Usage) pool(routes []Route, proof UsageProof) {
	if len(routes) == 0 {
		return
	}
	allowed := u.Request.Binding.Profile.Routes
	verified := completeRoutes(routes)
	for _, r := range routes {
		if len(allowed) != 0 && !slices.ContainsFunc(allowed, func(a Route) bool { return compatibleRoute(a, r) }) {
			u.mismatch("pool_unapproved", proof, UsageProof{})
			return
		}
		verified = verified && slices.Contains(allowed, r)
	}
	if len(u.RouteClaims) != 0 && !slices.ContainsFunc(routes, func(r Route) bool { return matchesClaims(r, u.RouteClaims) }) {
		u.mismatch("pool_conflict", proof, u.RouteClaims[0].Proof)
		return
	}
	if !verified {
		// 缺字段或原范围未知只保留候选声明，不能推断已核实，也不误报矛盾。
		u.UnverifiedPoolRoutes = slices.Clone(routes)
		return
	}
	if u.ActualRoute != nil && completeRoute(*u.ActualRoute) && !slices.Contains(routes, *u.ActualRoute) {
		u.mismatch("pool_conflict", proof, u.OriginProof)
		return
	}
	if len(u.PoolRoutes) != 0 {
		routes = slices.DeleteFunc(slices.Clone(routes), func(r Route) bool { return !slices.Contains(u.PoolRoutes, r) })
		if len(routes) == 0 {
			u.mismatch("pool_conflict", proof, u.PoolProof)
			return
		}
	}
	u.PoolRoutes = slices.Clone(routes)
	if u.PoolProof.Ref == "" {
		u.PoolProof = proof
	}
}

// Reconcile 只处理一份归一化事实；原请求和 previous 必须来自权威账本。
// Store 独立负责持久去重，事务内只读取原身份与有界摘要，不重读全部证据正文。
// 本函数没有网络、客户端、脚本、费用许可、Ticket 更新或重发入口。
func Reconcile(request UsageRequest, previous *Usage, evidence *UsageEvidence) (Usage, error) {
	if err := request.Validate(); err != nil {
		return Usage{}, err
	}
	u := Usage{Request: request, Delivery: "not_called", Business: "unknown", SourceState: "pending", AmountState: "pending",
		Differences: []UsageDifference{}, Diagnostics: []Diagnostic{}}
	if previous != nil {
		if !reflect.DeepEqual(previous.Request, request) || previous.Validate() != nil {
			return Usage{}, ErrUsageIdentity
		}
		u = *previous
	}
	u = cloneUsage(u)
	if evidence != nil {
		e, err := NormalizeUsageEvidence(*evidence)
		if err != nil {
			return Usage{}, err
		}
		if e.Target != request.Target {
			return Usage{}, ErrUsageIdentity
		}
		proof := UsageProof{e.Source, e.ID, e.Ref}
		if e.ConflictingID {
			u.mismatch("evidence_id_conflict", proof, UsageProof{})
		}
		switch e.Kind {
		case "delivery":
			if u.Delivery == "sent" && e.Delivery == "not_sent" || u.Delivery == "not_sent" && e.Delivery == "sent" {
				u.mismatch("delivery_conflict", proof, u.DeliveryProof)
			} else if u.Delivery == "not_called" || u.Delivery == "possible" && e.Delivery != "possible" {
				u.Delivery, u.DeliveryProof = e.Delivery, proof
			}
			if u.Delivery == "not_sent" && u.CallClaimed {
				u.mismatch("delivery_conflict", proof, u.OriginProof)
			}
		case "result":
			if u.Business == "unknown" {
				u.Business, u.BusinessProof = e.Business, proof
			} else if u.Business != e.Business {
				u.mismatch("business_conflict", proof, u.BusinessProof)
			}
		case "usage":
			u.HasUsage = true
			if e.Scope == "request" && (e.ActualRoute != nil && routeShape(*e.ActualRoute) != 0 || e.Amount != nil && e.Amount.Basis == "settled") {
				u.CallClaimed = true
				if u.Delivery == "not_sent" {
					u.mismatch("delivery_conflict", proof, u.DeliveryProof)
				}
			}
			if e.Scope == "pool" {
				u.pool(e.PoolRoutes, proof)
			}
			if e.ActualRoute != nil {
				u.route(*e.ActualRoute, proof)
			}
			if e.Amount != nil {
				if e.Scope == "pool" {
					u.PoolAmountSeen = true
				} else if e.Amount.Basis == "estimate" {
					u.Estimate = cloneAmount(e.Amount)
				} else if u.ReportedAmount == nil {
					u.ReportedAmount, u.AmountProof = cloneAmount(e.Amount), proof
				} else if *u.ReportedAmount != *e.Amount {
					u.mismatch("amount_conflict", proof, u.AmountProof)
				}
			}
		}
	}
	u.finish()
	return u, nil
}

func (u *Usage) finish() {
	u.SourceState = "pending"
	if u.Delivery == "sent" {
		if u.ActualRoute != nil && completeRoute(*u.ActualRoute) && slices.Contains(u.Request.Binding.Profile.Routes, *u.ActualRoute) {
			u.SourceState = "verified"
		} else if len(u.PoolRoutes) != 0 {
			u.SourceState = "pool_verified"
		}
	}
	u.AmountState = "pending"
	if u.PoolAmountSeen {
		u.AmountState = "pool_only"
	}
	if u.Estimate != nil {
		u.AmountState = "estimated"
	}
	if u.Delivery == "sent" && u.ReportedAmount != nil {
		u.Amount, u.AmountState = cloneAmount(u.ReportedAmount), "settled"
	}
	for _, d := range u.Differences {
		switch d.Code {
		case "route_unapproved", "route_conflict", "pool_unapproved", "pool_conflict":
			u.SourceState = "mismatch"
		case "amount_conflict":
			u.AmountState = "mismatch"
		}
	}
	u.State = "pending"
	if (u.Delivery == "not_called" || u.Delivery == "not_sent") && u.Business == "unknown" && !u.HasUsage {
		u.State = "not_called"
	}
	if u.SourceState == "verified" {
		u.State = "verified"
	}
	u.Diagnostics = []Diagnostic{}
	if u.Frozen {
		u.State = "mismatch"
		u.Diagnostics = append(u.Diagnostics, Diagnostic{"evidence_mismatch", "原请求的证据存在差异；冻结原工作该角色的路径，核对已发请求，不重发补证或自动恢复。"})
	} else if u.State == "pending" {
		u.Diagnostics = append(u.Diagnostics, Diagnostic{"outcome_unknown", "按原请求等待独立发送事实或脱敏用量凭据；未知金额不视作零，核对不重新调用。"})
	}
}

// ChargeMismatch 由原账本在核对已发请求时调用。差异不改写实际金额或来源。
// 同类差异沿用首份出处，后续变体仍走原 UsageHistory。
func (u *Usage) ChargeMismatch(code string, previous UsageProof) error {
	proof := u.AmountProof
	switch code {
	case "charge_period":
		proof = u.DeliveryProof
	case "charge_unit", "charge_overrun":
		if u.Amount == nil {
			return ErrUsage
		}
	default:
		return ErrUsage
	}
	u.mismatch(code, proof, previous)
	u.finish()
	return u.Validate()
}

// Validate 校验账本摘要的结构；历史状态依然不提供当前执行权。
func (u Usage) Validate() error {
	if u.Request.Validate() != nil || !slices.Contains([]string{"not_called", "possible", "sent", "not_sent"}, u.Delivery) ||
		!slices.Contains([]string{"unknown", "completed", "failed"}, u.Business) || !validAmount(u.Amount) ||
		!validAmount(u.Estimate) || !validAmount(u.ReportedAmount) || !validRoutes(u.PoolRoutes) || !validRoutes(u.UnverifiedPoolRoutes) || len(u.RouteClaims) > 8 ||
		u.ActualRoute != nil && !validRoutes([]Route{*u.ActualRoute}) {
		return ErrUsage
	}
	for _, c := range u.RouteClaims {
		if !validRoutes([]Route{c.Route}) || !validAlias(c.Proof.Source) || !validAlias(c.Proof.ID) || !validAlias(c.Proof.Ref) {
			return ErrUsage
		}
	}
	validProof := func(p UsageProof) bool { return validAlias(p.Source) && validAlias(p.ID) && validAlias(p.Ref) }
	if u.Delivery != "not_called" && !validProof(u.DeliveryProof) || u.Business != "unknown" && !validProof(u.BusinessProof) ||
		u.ActualRoute != nil && !validProof(u.OriginProof) || len(u.PoolRoutes) != 0 && (!completeRoutes(u.PoolRoutes) || !validProof(u.PoolProof)) ||
		u.ReportedAmount != nil && (u.ReportedAmount.Basis != "settled" || !validProof(u.AmountProof)) ||
		u.Estimate != nil && u.Estimate.Basis != "estimate" || u.Amount != nil &&
		(u.Delivery != "sent" || u.ReportedAmount == nil || *u.Amount != *u.ReportedAmount) ||
		!u.HasUsage && (u.ActualRoute != nil || len(u.PoolRoutes) != 0 || len(u.UnverifiedPoolRoutes) != 0 || u.Amount != nil || u.ReportedAmount != nil || u.Estimate != nil || u.PoolAmountSeen) ||
		u.Frozen != (len(u.Differences) != 0) {
		return ErrUsage
	}
	for _, d := range u.Differences {
		if !slices.Contains([]string{"route_unapproved", "route_conflict", "pool_unapproved", "pool_conflict", "amount_conflict", "delivery_conflict", "business_conflict", "evidence_id_conflict", "charge_overrun", "charge_unit", "charge_period"}, d.Code) ||
			!validProof(d.Evidence) || d.Previous != (UsageProof{}) && !validProof(d.Previous) {
			return ErrUsage
		}
	}
	derived := u
	derived.finish()
	if u.State != derived.State || u.SourceState != derived.SourceState || u.AmountState != derived.AmountState || !reflect.DeepEqual(u.Amount, derived.Amount) {
		return ErrUsage
	}
	return nil
}

// CheckReceiver 用固定接收方排除矛盾，不据此补全来源或费用证据。
func (u *Usage) CheckReceiver(receiver Route) error {
	if u.Delivery != "sent" || !completeRoute(receiver) {
		return ErrUsage
	}
	if u.ActualRoute != nil && !compatibleRoute(receiver, *u.ActualRoute) {
		u.mismatch("route_conflict", u.OriginProof, u.DeliveryProof)
		u.finish()
	}
	return u.Validate()
}
