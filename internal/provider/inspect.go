// Package provider 核对角色的配置及设备观测，不从客户端名称推断授权或扣费来源。
package provider

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Route 是完整的接收方、账户代号与计费组合，不能拆列匹配。
// Service 和 AccountRef 必须由受信接入端归一化为非敏感代号，不能传 URL、邮箱或密钥。
// 尚不能确认的服务或账户留空，未知计费显式使用 unknown。
type Route struct {
	Service    string `json:"service"`
	AccountRef string `json:"account_ref"`
	Billing    string `json:"billing"`
}

// Profile 是 Engine 选定的预期配置；它不提供执行权或费用许可。
// ID 是稳定代号，不是配置名称、代理地址或设备内的文件路径。
type Profile struct {
	ID        string  `json:"profile_id"`
	Revision  int64   `json:"revision"`
	Client    string  `json:"client"`
	Manager   string  `json:"manager"`
	Forwarded *bool   `json:"forwarded"` // nil 表示尚未确定，不能默认为直连。
	Routes    []Route `json:"routes"`
}

// InspectTarget 由已核权的 Engine 指定。本层不解析角色默认选择，也不核发任何许可。
type InspectTarget struct {
	RunnerID        string `json:"runner_id"`
	Role            string `json:"role"`
	Client          string `json:"client"`
	ProfileID       string `json:"profile_id"`
	ProfileRevision int64  `json:"profile_revision"`
}

// Observation 是设备内接入端归一化后的快照，不是原始客户端配置或不受信消息 DTO。
// Trusted 仅能由核实 Runner 来源的调用方设置；JSON 自报的标志无效。
// LocalRef 留在设备内；Inspect 不解析或读取它，也不返回它。
// 版本必须为归一化版本号，证据引用只允许不含下载凭证的代号。接入端负责去除原始
// 凭据、环境值、邮箱和日志；这里的字段校验不是任意秘密的自动识别器。
type Observation struct {
	Trusted         bool      `json:"-"`
	LocalRef        string    `json:"-"`
	ReadProblem     string    `json:"-"` // 仅受信接入端的固定读取失败码，不是实际观测字段。
	RunnerID        string    `json:"runner_id"`
	ProfileID       string    `json:"profile_id"`
	ProfileRevision int64     `json:"profile_revision"`
	Client          string    `json:"client"`
	ClientVersion   string    `json:"client_version"`
	Manager         string    `json:"manager"`
	Forwarded       *bool     `json:"forwarded"`
	AuthClass       string    `json:"auth_class"`
	PossibleRoutes  []Route   `json:"possible_routes"`
	Constrained     bool      `json:"constrained"`
	EvidenceRef     string    `json:"evidence_ref"`
	ObservedAt      time.Time `json:"observed_at"`
}

// ObservationView 单独列出可返回的字段，格式化整个值也不暴露 LocalRef。
// Constrained 是校验后保留的受信设备声明，不是发送许可或真实出口持续有效的证明。
type ObservationView struct {
	RunnerID        string    `json:"runner_id"`
	ProfileID       string    `json:"profile_id"`
	ProfileRevision int64     `json:"profile_revision"`
	Client          string    `json:"client"`
	ClientVersion   string    `json:"client_version"`
	Manager         string    `json:"manager"`
	Forwarded       *bool     `json:"forwarded"`
	AuthClass       string    `json:"auth_class"`
	PossibleRoutes  []Route   `json:"possible_routes"`
	Constrained     bool      `json:"constrained"`
	EvidenceRef     string    `json:"evidence_ref"`
	ObservedAt      time.Time `json:"observed_at"`
}

type Diagnostic struct {
	Code       string `json:"code"`
	NextAction string `json:"next_action"`
}

// Inspection 只供获准的维护者查看。observed 是配置观测完整，不是订阅已核实；
// Usage 始终为 not_called。实际用量、绑定及发送前复核属于后续操作。
type Inspection struct {
	Target      InspectTarget    `json:"target"`
	Expected    Profile          `json:"expected"`
	Observed    *ObservationView `json:"observed"`
	Status      string           `json:"status"`
	Usage       string           `json:"usage"`
	Diagnostics []Diagnostic     `json:"diagnostics"`
}

var (
	errInvalidInspection    = errors.New("配置检查的目标或预期配置无效")
	errInvalidObservation   = errors.New("设备观测字段无效或含不可返回的元数据")
	errUntrustedObservation = errors.New("设备观测来源尚未核实")
	errObservationMismatch  = errors.New("设备观测与指定设备、客户端或配置修订不符")
	versionPattern          = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z][0-9A-Za-z.-]*)?$`)
)

// Inspect 只读取调用方提供的值，不发现文件、不执行凭据钩子、不启动客户端、
// 不刷新身份、不联网、不改变全局配置。参数不得来自模型或未经核实的来源。
// 返回值复制全部可变容器；缺少观测或证据时保留缺口，不回退或以预期填补实际。
func Inspect(target InspectTarget, profile Profile, observation *Observation) (Inspection, error) {
	if !validAlias(target.RunnerID) || !validAlias(target.ProfileID) || target.ProfileRevision < 1 ||
		(target.Role != "router" && target.Role != "worker") || !validClient(target.Client) ||
		profile.ID != target.ProfileID || profile.Revision != target.ProfileRevision || profile.Client != target.Client ||
		!validManager(profile.Manager) || !validRoutes(profile.Routes) {
		return Inspection{}, errInvalidInspection
	}
	profile.Routes = slices.Clone(profile.Routes)
	profile.Forwarded = cloneFlag(profile.Forwarded)
	result := Inspection{Target: target, Expected: profile, Status: "unverified", Usage: "not_called", Diagnostics: []Diagnostic{}}
	if observation == nil {
		result.add("observation_missing", "在指定设备取得该配置的只读观测，不用其他设备或默认配置代替。")
		return result, nil
	}
	o := observation
	if !o.Trusted {
		return Inspection{}, errUntrustedObservation
	}
	if o.ReadProblem != "" {
		d, ok := managedReadProblem(o.ReadProblem)
		if !ok || !validObservationIdentity(o) {
			return Inspection{}, errInvalidObservation
		}
		if !observationMatches(target, o) {
			return Inspection{}, errObservationMismatch
		}
		result.Diagnostics = append(result.Diagnostics, d)
		return result, nil
	}
	if !validObservation(o) {
		return Inspection{}, errInvalidObservation
	}
	if !observationMatches(target, o) {
		return Inspection{}, errObservationMismatch
	}
	result.Observed = &ObservationView{
		RunnerID: o.RunnerID, ProfileID: o.ProfileID, ProfileRevision: o.ProfileRevision, Client: o.Client,
		ClientVersion: o.ClientVersion, Manager: o.Manager, Forwarded: cloneFlag(o.Forwarded), AuthClass: o.AuthClass,
		PossibleRoutes: slices.Clone(o.PossibleRoutes), Constrained: o.Constrained, EvidenceRef: o.EvidenceRef,
		ObservedAt: o.ObservedAt.UTC(),
	}
	if o.EvidenceRef == "" || o.ObservedAt.IsZero() {
		result.add("evidence_missing", "补充该设备的观测时间和脱敏证据引用，不用预期配置冒充证据。")
	}
	if o.ClientVersion == "" {
		result.add("client_version_unknown", "由设备接入端提供已核实的客户端版本；本次检查不启动客户端。")
	}
	if o.Forwarded == nil {
		result.add("forwarding_unknown", "核对该设备是否经过转发，不能根据管理工具名称推断。")
	} else if profile.Forwarded != nil && *o.Forwarded != *profile.Forwarded {
		result.add("configuration_changed", "观测到的转发方式与预期不同，核对原配置后再准备调用。")
	}
	switch o.AuthClass {
	case "unknown":
		result.add("auth_unknown", "在指定设备核对有效认证类别；未知时不刷新身份或试发任务。")
	case "unavailable":
		result.add("auth_unavailable", "在指定设备恢复原认证或转发，然后重新检查。")
	case "conflict":
		result.add("auth_conflict", "核对相互矛盾的认证来源，不自动选择另一账户或计费路径。")
	case "helper_required":
		result.add("auth_check_required", "当前核对依赖凭据脚本或身份刷新；本次不执行，请另行取得只读证据。")
	case "api_key":
		for _, route := range o.PossibleRoutes {
			if route.Billing == "subscription" {
				result.add("auth_conflict", "API 密钥类别不能证明原生套餐归属；核对实际认证与计费组合。")
				break
			}
		}
	}
	if !completeRoutes(profile.Routes) {
		result.add("expected_route_unknown", "先明确预期配置的完整服务、账户和计费组合。")
	}
	if !completeRoutes(o.PossibleRoutes) {
		result.add("route_unknown", "核对所有可能上游、账户和计费方式；只有转发入口或账户池信息不足以确认具体路径。")
	}
	for _, route := range o.PossibleRoutes {
		if completeRoute(route) && !slices.Contains(profile.Routes, route) {
			result.add("route_mismatch", "观测到预期集合外的完整路径；核对配置与备用路由，不能拆列拼接。")
			break
		}
	}
	if !o.Constrained {
		result.add("isolation_unverified", "补充能够限定全部可能路径的设备证据；当前选中项不是隔离能力。")
	}
	if len(result.Diagnostics) == 0 {
		result.Status = "observed"
	} else {
		result.Observed.Constrained = false
	}
	return result, nil
}

func validObservationIdentity(o *Observation) bool {
	return validAlias(o.RunnerID) && validAlias(o.ProfileID) && o.ProfileRevision > 0 && validClient(o.Client)
}

func validObservation(o *Observation) bool {
	return validObservationIdentity(o) && validManager(o.Manager) && validAuthClass(o.AuthClass) && validRoutes(o.PossibleRoutes) &&
		(o.EvidenceRef == "" || validAlias(o.EvidenceRef)) &&
		(o.ClientVersion == "" || len(o.ClientVersion) <= 64 && versionPattern.MatchString(o.ClientVersion)) &&
		o.ObservedAt.Year() >= 1 && o.ObservedAt.Year() <= 9999
}

func observationMatches(target InspectTarget, o *Observation) bool {
	return o.RunnerID == target.RunnerID && o.ProfileID == target.ProfileID &&
		o.ProfileRevision == target.ProfileRevision && o.Client == target.Client
}

func (r *Inspection) add(code, action string) {
	r.Diagnostics = append(r.Diagnostics, Diagnostic{Code: code, NextAction: action})
}

func cloneFlag(v *bool) *bool {
	if v == nil {
		return nil
	}
	copy := *v
	return &copy
}

func validClient(s string) bool { return s == "codex" || s == "claude" }

func validManager(s string) bool {
	return s == "native" || s == "cc_switch" || s == "magpie" || s == "unknown"
}

func validAuthClass(s string) bool {
	switch s {
	case "login", "gateway", "api_key", "unknown", "unavailable", "conflict", "helper_required":
		return true
	}
	return false
}

// validAlias 是代号格式检查及常见误传的防线，不生成代号，也不识别任意凭据。
func validAlias(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i, c := range []byte(s) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		if i == 0 || (c != '-' && c != '_' && c != ':') {
			return false
		}
	}
	lower := strings.ToLower(s)
	for _, prefix := range []string{"sk-", "sk_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxb-", "xoxp-", "bearer:"} {
		if strings.HasPrefix(lower, prefix) {
			return false
		}
	}
	return true
}

func validRoutes(routes []Route) bool {
	if len(routes) > 256 {
		return false
	}
	for _, route := range routes {
		if (route.Service != "" && !validAlias(route.Service)) || (route.AccountRef != "" && !validAlias(route.AccountRef)) {
			return false
		}
		switch route.Billing {
		case "subscription", "extra_paid", "metered", "unknown":
		default:
			return false
		}
	}
	return true
}

func completeRoute(route Route) bool {
	return route.Service != "" && route.AccountRef != "" && route.Billing != "unknown"
}

func completeRoutes(routes []Route) bool {
	if len(routes) == 0 {
		return false
	}
	for _, route := range routes {
		if !completeRoute(route) {
			return false
		}
	}
	return true
}

// ValidAlias 供管理入口核对脱敏的设备和操作代号。
func ValidAlias(s string) bool { return validAlias(s) }
