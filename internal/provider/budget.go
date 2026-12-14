package provider

import (
	"errors"
	"slices"
	"sync"
)

var ErrBudgetEvidence = errors.New("预算证据的目标、期间、金额或出处无效")

// BudgetEvidence 由受信 Go 接入端组装。每组金额共用这一份单位和精度，
// PeriodID 是账本给出的当期引用，不能用规则修订代替。Proof 只保留脱敏出处。
type BudgetEvidence struct {
	Target                     UsageTarget
	PolicyRevision             int64
	PeriodID, Period, Timezone string
	Currency                   string
	Precision                  *int
	Proof                      UsageProof
}

// 费用事实与证明均嵌入此类型，禁止从模型消息、配置文件等反序列化授信。
func (*BudgetEvidence) UnmarshalJSON([]byte) error { return ErrBudgetEvidence }

func (e BudgetEvidence) matches(target UsageTarget, p BudgetPolicy, periodID string) bool {
	return e.Target == target && e.PolicyRevision == p.Revision &&
		validAlias(periodID) && e.PeriodID == periodID && e.Period == p.Period && e.Timezone == p.Timezone &&
		e.Currency == p.Currency && e.Precision != nil && *e.Precision == *p.Precision &&
		validAlias(e.Proof.Source) && validAlias(e.Proof.ID) && validAlias(e.Proof.Ref)
}

// BudgetFacts 的 Spent 是本期已结算额，Held 只含其他请求的预留。
// Forecast 是含本次的全期预测总额。nil 表示未知，缺证不能用零替代。
type BudgetFacts struct {
	BudgetEvidence
	Spent, Held, Forecast *int64
	HistoryComplete       bool
	Bound                 *CallBound
	HardLimit             *HardLimit
}

// CallBound 的 Upper 是整次共同上界，不能将各条可选路径的独立报价拼接成证明。
// 每项都须证实已覆盖，包括能证明该项不会发生费用的情况。
type CallBound struct {
	BudgetEvidence
	Routes                 []Route
	Upper                  *int64
	Input, Output          bool
	InternalCalls, Retries bool
	Fallbacks, Surcharges  bool
}

// HardLimit 由可同步拒绝超额的受信出口证明。Spent 和 Held 来自同一限额，
// 已计入机制切换前的费用和其他请求，不能从配置的名义上限推断剩余余额。
type HardLimit struct {
	BudgetEvidence
	Routes                            []Route
	Limit, Spent, Held                *int64
	AllExits                          bool
	IncludesPrior, IncludesConcurrent bool
	RejectsExcess, NonBypassable      bool
}

// BudgetDecision 仅供后续事务复核。Reserved 是建议新增的预留，尚未写入。
// 即使返回 prepared 也不代表已核权、已准备调用或可以发送。
type BudgetDecision struct {
	Decision, Reason, Basis string
	NextAction              string
	Reserved                int64
	notice                  *BudgetNotice
}

type BudgetNotice struct {
	ProfileID, RequestID string
	PolicyRevision       int64
	Proof                UsageProof
	Code                 string
	Limit                int64
	Currency             string
	Precision            int
	Settled, Forecast    *int64
	MayExceed            bool
}

// BudgetNotices 的零值可用，由调用端在一批核对及其重投间共享。
type BudgetNotices struct{ seen sync.Map }

// Take 并发重投时仅首次返回独立快照。引用地址变化不改变证据身份。
// 它不投递消息，也不能替代后续账本中的持久去重。
func (n *BudgetNotices) Take(d BudgetDecision) *BudgetNotice {
	if d.notice == nil {
		return nil
	}
	notice := *d.notice
	key := struct {
		profile, request, source, id string
		revision                     int64
	}{notice.ProfileID, notice.RequestID, notice.Proof.Source, notice.Proof.ID, notice.PolicyRevision}
	if _, duplicate := n.seen.LoadOrStore(key, struct{}{}); duplicate {
		return nil
	}
	notice.Settled, notice.Forecast = copyUnits(notice.Settled), copyUnits(notice.Forecast)
	return &notice
}

func copyUnits(v *int64) *int64 {
	if v == nil {
		return nil
	}
	return new(*v)
}

func advisoryBudget(p BudgetPolicy, f BudgetFacts) BudgetDecision {
	d := BudgetDecision{Decision: "prepared", Basis: "advisory"}
	limit := *p.Limit
	if !f.HistoryComplete {
		f.Forecast = nil
	} // 局部小计不能代表全期预测。
	reached := f.Spent != nil && *f.Spent >= limit || f.Forecast != nil && *f.Forecast >= limit
	switch {
	case reached && f.Forecast == nil:
		d.Reason = "advisory_both"
	case reached:
		d.Reason = "advisory_threshold"
	case f.Forecast == nil:
		d.Reason = "advisory_unknown"
	default:
		return d
	}
	d.notice = &BudgetNotice{ProfileID: p.ProfileID, RequestID: f.Target.RequestID, PolicyRevision: p.Revision,
		Proof: f.Proof, Code: d.Reason, Limit: limit, Currency: p.Currency, Precision: *p.Precision,
		Settled: copyUnits(f.Spent), Forecast: copyUnits(f.Forecast), MayExceed: true}
	return d
}

// DecideBudget 只计算原请求在当前配置下的金额条件。调用端独立检查工作、
// 路由、付费许可及证据来源，必须从权威账本取得当前规则和期间。
func DecideBudget(request UsageRequest, p BudgetPolicy, periodID string, f BudgetFacts) (BudgetDecision, error) {
	if request.Validate() != nil || request.Binding.State != "bound" || p.ProfileID != request.Target.ProfileID {
		return BudgetDecision{}, ErrUsageIdentity
	}
	if err := p.Validate(); err != nil {
		return BudgetDecision{}, err
	}
	if p.Mode == "off" {
		return BudgetDecision{Decision: "prepared", Basis: "off"}, nil
	}
	valid := f.matches(request.Target, p, periodID) && nonnegative(f.Spent) && nonnegative(f.Held)
	if p.Mode == "advisory" {
		if !valid || !nonnegative(f.Forecast) {
			return BudgetDecision{}, ErrBudgetEvidence
		}
		return advisoryBudget(p, f), nil
	}
	unknown := BudgetDecision{Decision: "paused", Reason: "bound_unknown", NextAction: "核对原请求、本期费用证据、计量单位及完整候选路径。"}
	if !valid || !completeRoutes(request.Binding.Profile.Routes) {
		return unknown, nil
	}
	exhausted := BudgetDecision{Decision: "paused", Reason: "budget_exhausted", NextAction: "核对本期已用、在途和剩余额度，额度不足时暂停本次付费请求。"}
	// 只采纳一份完整证明。外部硬限额有独立的全期计数，不能比本地已知费用少。
	if h := f.HardLimit; h != nil {
		unknown.NextAction = "核对同一期间所有出口的强制限额，以及此前支出和并发在途的计入情况。"
		if f.Bound != nil || !h.matches(request.Target, p, periodID) || !coversRoutes(h.Routes, request.Binding.Profile.Routes) ||
			!h.AllExits || !h.IncludesPrior || !h.IncludesConcurrent || !h.RejectsExcess || !h.NonBypassable ||
			h.Limit == nil || *h.Limit < 0 || *h.Limit > *p.Limit || !accountsFor(h.Spent, f.Spent) || !accountsFor(h.Held, f.Held) {
			return unknown, nil
		}
		remaining := available(*h.Limit, *h.Spent, *h.Held)
		if remaining == 0 {
			return exhausted, nil
		}
		// 没有独立的单次上界，保守占用全部可用余额。
		return BudgetDecision{Decision: "prepared", Basis: "hard_limit", Reserved: remaining}, nil
	}
	if !f.HistoryComplete || f.Spent == nil || f.Held == nil {
		unknown.NextAction = "补齐本期历史支出和其他请求的在途预留。"
		return unknown, nil
	}
	remaining := available(*p.Limit, *f.Spent, *f.Held)
	if remaining == 0 {
		return exhausted, nil
	}
	b := f.Bound
	if b == nil || !b.matches(request.Target, p, periodID) || !coversRoutes(b.Routes, request.Binding.Profile.Routes) ||
		b.Upper == nil || *b.Upper < 0 || !b.Input || !b.Output || !b.InternalCalls || !b.Retries || !b.Fallbacks || !b.Surcharges {
		unknown.NextAction = "核对整次费用上界，确认覆盖输入、输出、内部调用、重试、备用路径和附加费。"
		return unknown, nil
	}
	if *b.Upper > remaining {
		return exhausted, nil
	}
	return BudgetDecision{Decision: "prepared", Basis: "local", Reserved: *b.Upper}, nil
}

func nonnegative(v *int64) bool { return v == nil || *v >= 0 }

func coversRoutes(routes, original []Route) bool {
	return validRoutes(routes) && completeRoutes(routes) && slices.Equal(normalizeRoutes(routes), normalizeRoutes(original))
}

// 金额都已校验为非负数。先比较再扣减，S+H 和 S+H+U 均不需要相加。
func available(limit, spent, held int64) int64 {
	if spent >= limit || held >= limit-spent {
		return 0
	}
	return limit - spent - held
}

func accountsFor(total, known *int64) bool {
	return total != nil && *total >= 0 && (known == nil || *total >= *known)
}
