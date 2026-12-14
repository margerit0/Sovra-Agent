package domain

// Phase 沿用 F01 的持久值。active 业务阶段中只有 running 持有执行权，
// queued 等待首派，reconciling 等待核对。暂停独立于业务阶段。
type Phase string

const (
	Queued      Phase = "queued"
	Running     Phase = "running"
	Reconciling Phase = "reconciling"
	Waiting     Phase = "waiting"
	Review      Phase = "review"
	Blocked     Phase = "blocked"
	Failed      Phase = "failed"
	Closed      Phase = "closed"
	Stopped     Phase = "stopped"
)

// Placement 只记录 Engine 指定的逻辑位置，不参与分配名额或授予权限。
// 零值表示尚未绑定会话、设备和名额，兼容原全本地派工。
type Placement struct {
	SessionRef, RunnerID string
	Slot                 string
}

func (p Placement) Valid() bool {
	if p == (Placement{}) {
		return true
	}
	return validID(p.SessionRef) && validID(p.RunnerID) && (p.Slot == "" || p.Slot == "ordinary" || p.Slot == "human")
}
