package provider

import (
	"errors"
	"math"
	"slices"
	"strings"
)

var ErrSwitchTarget = errors.New("指定角色的改选意图无效")

// SwitchTarget 只由受信维护入口装配。Allowed 是目标角色获准接收的完整
// 路径集合，既不由配置推断，也不代替下一次正文的披露或费用检查。
type SwitchTarget struct {
	OperationID      string
	Role             string
	ExpectedRevision int64
	RunnerID         string
	Profile          Profile
	Allowed          []Route
}

func (*SwitchTarget) UnmarshalJSON([]byte) error { return ErrSwitchTarget }

func orderedRoutes(routes []Route) []Route {
	routes = slices.Clone(routes)
	slices.SortFunc(routes, func(a, b Route) int {
		if n := strings.Compare(a.Service, b.Service); n != 0 {
			return n
		}
		if n := strings.Compare(a.AccountRef, b.AccountRef); n != 0 {
			return n
		}
		return strings.Compare(a.Billing, b.Billing)
	})
	return slices.Compact(routes)
}

func NormalizeSwitchTarget(in SwitchTarget) (SwitchTarget, error) {
	if !validAlias(in.OperationID) || !validRole(in.Role) || !validAlias(in.RunnerID) ||
		in.ExpectedRevision < 1 || in.ExpectedRevision == math.MaxInt64 || !validRoutes(in.Allowed) {
		return SwitchTarget{}, ErrSwitchTarget
	}
	inspection, err := Inspect(InspectTarget{RunnerID: in.RunnerID, Role: in.Role, Client: in.Profile.Client,
		ProfileID: in.Profile.ID, ProfileRevision: in.Profile.Revision}, in.Profile, nil)
	if err != nil {
		return SwitchTarget{}, ErrSwitchTarget
	}
	in.Profile = inspection.Expected
	in.Profile.Routes = orderedRoutes(in.Profile.Routes)
	in.Allowed = orderedRoutes(in.Allowed)
	return in, nil
}
