package runner

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"sovra/internal/provider"
	"sovra/internal/store"
)

// SyntheticRole 仅供受信的无账号回放进程。唯一模型出口为固定的同步接收方。
// 本机进程回放已交接的输入，协议回执不提供发送、处理或费用证明。
type SyntheticRole struct {
	session *Session
	ledger  *store.Store
	codex   *provider.Codex
	claude  *provider.Claude
	send    sync.Mutex
}
type Role = SyntheticRole

func OpenRole(ctx context.Context, s *Session, o *provider.Observation) (*Role, error) {
	if s == nil || s.process.trust == nil || s.process.trust.spec.Purpose != LaunchBusiness {
		return nil, ErrSessionDisabled
	}
	return OpenSyntheticRole(ctx, s, o)
}

// OpenSyntheticRole 使用主管已经核过的进程身份。恢复只能显式打开原会话。
// 初始化期间的非预期协议顺序保守阻断，不批准工具、不重发输入。
func OpenSyntheticRole(ctx context.Context, s *Session, o *provider.Observation) (*SyntheticRole, error) {
	if s == nil || s.supervisor == nil || s.bridge == nil {
		return nil, ErrSessionDisabled
	}
	if s.process.trust == nil || s.process.trust.spec.Purpose != LaunchBusiness {
		return nil, ErrSessionDisabled
	}
	original := s.bridge.roleSnapshot()
	if err := s.checkProcess(); err != nil {
		return nil, err
	}
	r := original.Request
	if o == nil || o.ClientVersion != original.ClientVersion {
		return nil, store.ErrRoleSession
	}
	checked, err := provider.Select(r.Target.WorkID, provider.SelectionInput{RunnerID: r.Target.RunnerID, Role: r.Target.Role}, &r.Binding, o)
	if err != nil || checked.Binding.State != "bound" {
		return nil, store.ErrRoleSession
	}
	role := &SyntheticRole{session: s, ledger: s.supervisor.ledger}
	switch r.Target.Client {
	case "codex":
		c, err := provider.NewCodex(ctx, provider.CodexOptions{Request: r, ClientVersion: original.ClientVersion, Stream: s.Stream(), Journal: role.ledger})
		if err != nil {
			return nil, err
		}
		if err = c.Initialize(ctx); err != nil {
			return nil, err
		}
		if _, err = c.Receive(ctx); err != nil {
			return nil, err
		}
		if err = c.OpenThread(ctx, original.SessionID); err != nil {
			return nil, err
		}
		if _, err = c.Receive(ctx); err != nil {
			return nil, err
		}
		if err = s.AttachOriginal(ctx); err != nil {
			return nil, err
		}
		role.codex = c
	case "claude":
		c, err := provider.NewClaude(ctx, provider.ClaudeOptions{Request: r, Observation: o, Stream: s.Stream(), Journal: role.ledger})
		if err != nil {
			return nil, err
		}
		if err = c.Initialize(ctx); err != nil {
			return nil, err
		}
		for range 2 {
			if _, err = c.Receive(ctx); err != nil {
				return nil, err
			}
		}
		if c.Snapshot().OpenState != "confirmed" {
			return nil, store.ErrRoleUnknown
		}
		role.claude = c
	default:
		return nil, ErrSessionDisabled
	}
	return role, nil
}

// Dispatch 复用原准备轮次和即时观测，不能另传进程正文或指定另一接收方。
// 即使回放失败，也返回已经取得的发送事实。后续只查原请求。
func (r *SyntheticRole) Dispatch(ctx context.Context, d store.Dispatch, exit *ModelExit) (store.SendResult, error) {
	if r == nil || r.session == nil || exit == nil || exit.receiver == nil || exit.inspect == nil {
		return store.SendResult{}, ErrSessionDisabled
	}
	r.send.Lock()
	if err := r.session.bridge.checkSession(); err != nil {
		r.send.Unlock()
		return store.SendResult{}, err
	}
	defer r.send.Unlock()
	role := r.session.bridge.roleSnapshot()
	u, err := r.ledger.Usage(ctx, d.Target.RequestID)
	if err != nil {
		return store.SendResult{}, err
	}
	request := u.Request
	role.Request = request
	if request.Target != d.Target || roleIdentity(role) != r.session.Identity() {
		return store.SendResult{}, store.ErrRoleSession
	}
	if _, err = r.ledger.ResolveRoleSession(ctx, role); err != nil {
		return store.SendResult{}, err
	}
	// 带位置的追问须属于当前尝试所在设备及同一工单的下一条输入。
	// 发出前 Store 仍按原准备记录重核输入位置与执行权。
	if a := role.Assignment; a.TicketID != 0 {
		if a.Placement.RunnerID != "" && a.Placement.RunnerID != d.Target.RunnerID {
			return store.SendResult{}, store.ErrRoleSession
		}
		if strings.HasPrefix(d.Target.OperationID, "input:") {
			var pos, trigger int64
			if _, err = fmt.Sscanf(d.Target.OperationID, "input:%d:%d", &pos, &trigger); err != nil || d.Target.OperationID != RoleInputOperation(pos, trigger) || a.Placement.SessionRef == "" {
				return store.SendResult{}, store.ErrRoleSession
			}
			ticket, position, err := r.ledger.InputOwner(ctx, trigger)
			if err != nil || ticket != a.TicketID || position != pos || pos != d.Inputs.Cursor+1 || pos <= d.Inputs.Delivered {
				return store.SendResult{}, store.ErrRoleSession
			}
		}
	}
	var text string
	if exit.session != nil && exit.session != r.session {
		return store.SendResult{}, store.ErrRoleSession
	}
	result, err := exit.deliver(ctx, r.ledger, d, func() (store.Preparation, string) {
		in, body := exit.inspect()
		select {
		case <-r.session.done:
			return store.Preparation{}, ""
		default:
		}
		if in.Assignment != role.Assignment || in.Observation == nil || in.Observation.ClientVersion != role.ClientVersion || r.session.checkDirectory() != nil {
			return store.Preparation{}, ""
		}
		text = body
		return in, body
	})
	if err != nil || result.State != "sent" {
		return result, err
	}
	if r.codex != nil {
		_, err = r.codex.DeliverInput(ctx, request, text, r.codex.Snapshot().ActiveTurnID)
	} else {
		_, err = r.claude.DeliverInput(ctx, request, text)
	}
	return result, err
}

// RoleEvent 保留两套协议各自的关联键及控制请求，不自动执行或批准。
type RoleEvent struct {
	Codex  *provider.CodexEvent
	Claude *provider.ClaudeEvent
}

func (r *SyntheticRole) Receive(ctx context.Context) (RoleEvent, error) {
	if r.codex != nil {
		event, err := r.codex.Receive(ctx)
		return RoleEvent{Codex: &event}, err
	}
	event, err := r.claude.Receive(ctx)
	return RoleEvent{Claude: &event}, err
}

// Receipt 重新核对精确请求的客户端检查点。缺回执不能通过再次输入探测。
func (r *SyntheticRole) Receipt(ctx context.Context, t provider.UsageTarget) error {
	role := r.session.bridge.roleSnapshot()
	u, err := r.ledger.Usage(ctx, t.RequestID)
	if err != nil {
		return err
	}
	role.Request = u.Request
	if roleIdentity(role) != r.session.Identity() || t != role.Request.Target {
		return store.ErrRoleSession
	}
	if u.Delivery != "sent" || u.Frozen {
		return store.ErrRoleUnknown
	}
	return r.ledger.CheckRoleSession(ctx, role, true)
}

// Reconcile 与进程存活无关。旧证据只进入原角色的原请求，不能唤醒尝试。
func (r *SyntheticRole) Reconcile(ctx context.Context, t provider.UsageTarget, e *provider.UsageEvidence) (provider.Usage, error) {
	role := r.session.bridge.roleSnapshot()
	role.Request.Target = t
	if roleIdentity(role) != r.session.Identity() {
		return provider.Usage{}, store.ErrRoleSession
	}
	u, err := r.ledger.Usage(ctx, t.RequestID)
	if err != nil {
		return provider.Usage{}, err
	}
	if u.Request.Target != t {
		return provider.Usage{}, store.ErrUsageConflict
	}
	return r.ledger.ReconcileUsage(ctx, t.RequestID, e)
}

// RoleInputOperation 固定原输入的业务键。工单内位置不因换进程而改变。
func RoleInputOperation(position, trigger int64) string {
	return fmt.Sprintf("input:%d:%d", position, trigger)
}

// RoleInput 适配 Engine 的 InputSession。投递和重启查询都只核对原协议
// 的收件记录，不在工单锁内向进程写入，也不提交进展。
type RoleInput struct {
	Context context.Context
	Ledger  *store.Store
	Role    store.RoleSession
}

func (r RoleInput) Deliver(i store.Input) store.InputResult { return r.Lookup(i) }
func (r RoleInput) Lookup(i store.Input) store.InputResult {
	a := r.Role.Assignment
	req := r.Role.Request
	t := req.Target
	if r.Context == nil || r.Ledger == nil || t.Role != "worker" || i.TicketID != a.TicketID || i.Session == "" || i.Session != a.Placement.SessionRef || i.Runner != a.Placement.RunnerID || i.Runner != t.RunnerID || t.OperationID != RoleInputOperation(i.Position, i.TriggerID) {
		return store.Uncertain
	}
	w, err := r.Ledger.Work(r.Context, store.WorkRef{TicketID: i.TicketID})
	if err != nil || w.ID != t.WorkID {
		return store.Uncertain
	}
	u, err := r.Ledger.Usage(r.Context, t.RequestID)
	if err != nil || u.Request.Target != t || u.Delivery != "sent" || u.Frozen {
		return store.Uncertain
	}
	if t.Client == "codex" {
		cp, err := r.Ledger.LoadCodex(r.Context, provider.CodexKeyFor(u.Request))
		if err == nil && cp.Blocked == "" && cp.ThreadID == r.Role.SessionID {
			for _, receipt := range cp.Inputs {
				if receipt.Target == t && receipt.Delivery == "accepted" {
					return store.Received
				}
			}
		}
	} else {
		cp, err := r.Ledger.LoadClaude(r.Context, provider.ClaudeKeyFor(u.Request))
		if err == nil && cp.Blocked == "" && cp.SessionID == r.Role.SessionID {
			for _, receipt := range cp.Inputs {
				if receipt.Target == t && receipt.Delivery == "accepted" {
					return store.Received
				}
			}
		}
	}
	return store.Uncertain
}
