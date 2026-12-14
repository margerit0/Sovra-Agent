package provider

import "errors"

// SelectionInput 是受信 Engine 为一个角色提供的初始选择，不发现设备配置。
// nil 表示该层未指定；非 nil 即使不可用也不能跳过。Native 同样必须由接入端
// 提供稳定引用，不能从客户端名称虚构登录、账户或原生订阅。
// Client 在首次选择前确定；Router 留空时取 Codex，Worker 须明确指定。
type SelectionInput struct {
	RunnerID    string
	Role        string
	Client      string
	Task        *Profile
	RoleDefault *Profile
	External    *Profile
	Native      *Profile
}

// Binding 固定同一工作、同一角色的配置快照。Revision 是绑定修订，与配置
// Profile.Revision 分开；T024 创建初版与复核，T035 按旧版追加明确的改选。
// bound/paused 只描述元数据核对，不是执行权、费用许可或最终出口放行。
type Binding struct {
	WorkID   string  `json:"work_id"`
	Role     string  `json:"role"`
	Revision int64   `json:"revision"`
	RunnerID string  `json:"runner_id"`
	Layer    string  `json:"layer"`
	Profile  Profile `json:"profile"`
	State    string  `json:"state"`
}

type Selection struct {
	Binding    Binding    `json:"binding"`
	Inspection Inspection `json:"inspection"`
}

var errInvalidSelection = errors.New("工作、角色或配置选择无效")

func validRole(role string) bool { return role == "router" || role == "worker" }

func (b Binding) target() InspectTarget {
	return InspectTarget{RunnerID: b.RunnerID, Role: b.Role, Client: b.Profile.Client,
		ProfileID: b.Profile.ID, ProfileRevision: b.Profile.Revision}
}

// Validate 只校验已固定记录的结构，不证明来源、当前可用性或权限。
func (b Binding) Validate() error {
	if !validAlias(b.WorkID) || !validRole(b.Role) || b.Revision < 1 || b.State != "bound" && b.State != "paused" {
		return errInvalidSelection
	}
	switch b.Layer {
	case "task", "role", "external", "native":
	default:
		return errInvalidSelection
	}
	_, err := Inspect(b.target(), b.Profile, nil)
	return err
}

// Select 只计算选择及本次核对；持久化和并发首次绑定由权威 Store 完成。
// existing 必须来自账本。已有绑定完全忽略新的偏好和配置内容，仅核对原快照。
// 所有输入和返回的可变字段均不共享；没有网络、文件或凭据脚本入口。
func Select(workID string, input SelectionInput, existing *Binding, observation *Observation) (Selection, error) {
	if !validAlias(workID) || !validRole(input.Role) || !validAlias(input.RunnerID) {
		return Selection{}, errInvalidSelection
	}
	var b Binding
	if existing != nil {
		b = *existing
		if err := b.Validate(); err != nil || b.WorkID != workID || b.Role != input.Role {
			return Selection{}, errInvalidSelection
		}
	} else {
		client := input.Client
		if client == "" && input.Role == "router" {
			client = "codex"
		}
		if !validClient(client) {
			return Selection{}, errInvalidSelection
		}
		var chosen *Profile
		var layer string
		for _, item := range []struct {
			layer   string
			profile *Profile
		}{{"task", input.Task}, {"role", input.RoleDefault}, {"external", input.External}, {"native", input.Native}} {
			if item.profile != nil {
				chosen, layer = item.profile, item.layer
				break
			}
		}
		if chosen == nil || chosen.Client != client {
			return Selection{}, errInvalidSelection
		}
		b = Binding{WorkID: workID, Role: input.Role, Revision: 1, RunnerID: input.RunnerID, Layer: layer, Profile: *chosen, State: "paused"}
		if err := b.Validate(); err != nil {
			return Selection{}, err
		}
	}
	// Inspect 已负责复制容器；再生成单独的 Inspection，避免视图与固定快照共享。
	missing, err := Inspect(b.target(), b.Profile, nil)
	if err != nil {
		return Selection{}, err
	}
	b.Profile = missing.Expected
	b.State = "paused"
	var check Inspection
	if input.RunnerID != b.RunnerID {
		check, _ = Inspect(b.target(), b.Profile, nil)
		check.Diagnostics = []Diagnostic{{"runner_changed", "在原设备复核固定配置；换机须另行证明相同身份，不能按同名配置或当前默认继承。"}}
	} else {
		check, err = Inspect(b.target(), b.Profile, observation)
		if err != nil {
			// 错对象、不受信或含敏感字段的观测不能进入显示或账本；保留原选择。
			check, _ = Inspect(b.target(), b.Profile, nil)
			code, action := "observation_invalid", "重新提供已归一化的脱敏设备观测；不回显原值或尝试低优先级配置。"
			switch {
			case errors.Is(err, errUntrustedObservation):
				code, action = "observation_untrusted", "由受信接入端核实观测来源，不能接受 JSON 自报身份。"
			case errors.Is(err, errObservationMismatch):
				code, action = "observation_mismatch", "在指定设备复核原客户端、配置 ID 和修订，不能用新的默认选择代替。"
			}
			check.Diagnostics = []Diagnostic{{code, action}}
		}
	}
	if check.Status == "observed" {
		b.State = "bound"
	}
	return Selection{Binding: b, Inspection: check}, nil
}
