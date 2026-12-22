package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"sovra/internal/provider"
	"sovra/internal/store"
)

type LaunchPurpose string

const (
	LaunchNoAccount LaunchPurpose = "no_account"
	LaunchIdentity  LaunchPurpose = "identity"
	LaunchBusiness  LaunchPurpose = "business"
)

// RunEgressEvidence 仅来自同一原句柄的受信核验，不是客户端或模型 DTO。
type RunEgressEvidence struct {
	Purpose                                                             LaunchPurpose
	HandleRef                                                           string
	Route                                                               provider.Route
	IdentityReadOnly, IdentityConfirmed, NoModel, NetworkDisabled       bool
	ReceiverFixed, RetryControlled, FallbackControlled, ProxyControlled bool
}

func (RunEgressEvidence) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "runner.RunEgressEvidence")
}
func (*RunEgressEvidence) UnmarshalJSON([]byte) error { return ErrSessionDisabled }

func runRoute(r provider.Route) bool {
	return launchAlias(r.Service) && launchAlias(r.AccountRef) && (r.Billing == "subscription" || r.Billing == "extra_paid" || r.Billing == "metered")
}
func checkRunEgress(spec LaunchSpec, e RunEgressEvidence, handle string) error {
	if e.Purpose != spec.Purpose || e.HandleRef != handle {
		return store.ErrRoleSession
	}
	switch spec.Purpose {
	case LaunchNoAccount:
		if !e.NoModel || !e.NetworkDisabled || e.IdentityConfirmed {
			return ErrSessionDisabled
		}
	case LaunchIdentity:
		if !e.NoModel || !e.IdentityReadOnly || !e.IdentityConfirmed || e.Route != spec.IdentityRoute {
			return ErrSessionDisabled
		}
	case LaunchBusiness:
		if e.NoModel || !e.IdentityReadOnly || !e.IdentityConfirmed || e.Route != spec.IdentityRoute || !e.ReceiverFixed || !e.RetryControlled || !e.FallbackControlled || !e.ProxyControlled {
			return ErrSessionDisabled
		}
	default:
		return ErrSessionDisabled
	}
	return nil
}

type IdentityReport struct {
	Purpose                           LaunchPurpose
	RunnerID, Role, Client, ProfileID string
	ProfileRevision                   int64
	Route                             provider.Route
	Confirmed                         bool
}

func (s *Session) ReadIdentity(ctx context.Context) (IdentityReport, error) {
	if ctx.Err() != nil {
		return IdentityReport{}, ctx.Err()
	}
	if s == nil || s.process.trust == nil || s.process.trust.spec.Purpose != LaunchIdentity {
		return IdentityReport{}, ErrSessionDisabled
	}
	if err := s.checkProcess(); err != nil {
		return IdentityReport{}, err
	}
	spec := s.process.trust.spec
	return IdentityReport{Purpose: spec.Purpose, RunnerID: spec.RunnerID, Role: spec.Role, Client: spec.Client, ProfileID: spec.ProfileID, ProfileRevision: spec.ProfileRevision, Route: spec.IdentityRoute, Confirmed: true}, nil
}

// 检查进程只接收有限的无业务协议消息；不接受正文、线程输入或刷新身份。
func (s *Session) checkInspectionFrame(frame []byte) error {
	if s.process.trust == nil {
		return ErrSessionDisabled
	}
	if s.process.trust.spec.Purpose == LaunchBusiness {
		return nil
	}
	if validateMCPJSON(frame) != nil {
		return ErrSessionProtocol
	}
	if s.Identity().Client == "codex" {
		m, err := mcpObject(frame, "jsonrpc", "id", "method", "params")
		if err != nil {
			return ErrSessionDisabled
		}
		var method string
		if json.Unmarshal(m["method"], &method) != nil {
			return ErrSessionDisabled
		}
		switch method {
		case "initialize":
			if m["params"] != nil {
				if _, err = mcpObject(m["params"], "clientInfo", "capabilities"); err != nil {
					return ErrSessionDisabled
				}
			}
		case "initialized":
			if m["params"] != nil {
				if _, err = mcpObject(m["params"]); err != nil {
					return ErrSessionDisabled
				}
			}
		case "account/read":
			if s.process.trust.spec.Purpose != LaunchIdentity {
				return ErrSessionDisabled
			}
			p, err := mcpObject(m["params"], "refreshToken")
			if err != nil || string(p["refreshToken"]) != "false" {
				return ErrSessionDisabled
			}
		default:
			return ErrSessionDisabled
		}
		return nil
	}
	m, err := mcpObject(frame, "type", "request_id", "request")
	if err != nil {
		return ErrSessionDisabled
	}
	var kind string
	if json.Unmarshal(m["type"], &kind) != nil || kind != "control_request" {
		return ErrSessionDisabled
	}
	p, err := mcpObject(m["request"], "subtype")
	var subtype string
	if err != nil || json.Unmarshal(p["subtype"], &subtype) != nil || subtype != "initialize" {
		return ErrSessionDisabled
	}
	return nil
}

// ModelExit 只支持固定隔离接收方。没有客户端、代理、后台任务或重发入口。
// inspect 在意图提交后由受信接入端提供本轮过滤后的正文和独立观测。
type ModelExit struct {
	receiver *store.SyntheticReceiver
	inspect  func() (store.Preparation, string)
	session  *Session
	route    provider.Route
}

func NewSyntheticModelExit(route provider.Route, inspect func() (store.Preparation, string)) *ModelExit {
	return &ModelExit{receiver: store.NewSyntheticReceiver(route), inspect: inspect, route: route}
}

// NewRunModelExit 复用固定合成接收方验证生产控制逻辑；不提供原版或代理出口。
// 真实角色装配使用同一运行和最后核验，不由普通配置选择测试替身。
func NewRunModelExit(ctx context.Context, s *Session, route provider.Route, inspect func() (store.Preparation, string)) (*ModelExit, error) {
	if s == nil || s.process.trust == nil || s.process.trust.spec.Purpose != LaunchBusiness || route != s.process.trust.spec.IdentityRoute || inspect == nil {
		return nil, ErrSessionDisabled
	}
	if err := s.checkProcess(); err != nil {
		return nil, err
	}
	e := NewSyntheticModelExit(route, inspect)
	e.session = s
	return e, nil
}

func (e *ModelExit) Last() provider.UsageTarget { return e.receiver.Last() }

func (e *ModelExit) Count() int64 { return e.receiver.Count() }

func (e *ModelExit) ConnectSyntheticPipe(input, output *os.File) error {
	if e == nil || e.receiver == nil {
		return store.ErrUsageDenied
	}
	return e.receiver.ConnectSyntheticPipe(input, output)
}

func (e *ModelExit) Deliver(ctx context.Context, s *store.Store, d store.Dispatch) (store.SendResult, error) {
	if e == nil {
		return store.SendResult{}, store.ErrUsageDenied
	}
	return e.deliver(ctx, s, d, e.inspect)
}
func (e *ModelExit) deliver(ctx context.Context, s *store.Store, d store.Dispatch, inspect func() (store.Preparation, string)) (store.SendResult, error) {
	if e == nil || s == nil || inspect == nil || e.receiver == nil || e.inspect == nil {
		return store.SendResult{}, store.ErrUsageDenied
	}
	var checks []func() error
	if e.session != nil {
		if s != e.session.supervisor.ledger || e.route != e.session.process.trust.spec.IdentityRoute {
			return store.SendResult{}, store.ErrRoleSession
		}
		if err := e.session.checkProcess(); err != nil {
			return store.SendResult{}, err
		}
		checks = append(checks, func() error {
			role := e.session.bridge.roleSnapshot()
			role.Request.Target = d.Target
			if roleIdentity(role) != e.session.Identity() {
				return store.ErrRoleSession
			}
			return e.session.checkBridgeBoundary()
		})
	}
	return s.SendModel(ctx, d.Target, d.PreparationID, e.receiver, inspect, checks...)
}
