package store

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"

	"sovra/internal/protocol"
	"sovra/internal/provider"
)

var (
	ErrRoleSession = errors.New("角色进程与原工作、配置、会话或尝试不符")
	ErrRoleUnknown = errors.New("原角色输入或会话尚未核清，不能新增工具动作")
)

// RoleSession 只由受信 Runner 装配；不是消息 DTO、执行许可或第二份会话账本。
// 原请求、Binding、客户端检查点和 Assignment 均在既有 Store 重读。
type RoleSession struct {
	Request       provider.UsageRequest
	SessionID     string
	ClientVersion string
	Resume        bool
	Assignment    protocol.Assignment
}

func (r RoleSession) Clone() RoleSession {
	r.Request.Binding.Profile.Routes = slices.Clone(r.Request.Binding.Profile.Routes)
	if r.Request.Binding.Profile.Forwarded != nil {
		flag := *r.Request.Binding.Profile.Forwarded
		r.Request.Binding.Profile.Forwarded = &flag
	}
	return r
}

type roleSessionContext struct{}
type roleSessionValue struct {
	check func() error
	role  RoleSession
	live  context.Context
}

// WithRoleSession 约束原 Worker 的 Plan、Record 与 Execute。模型 JSON 不能构造
// 此上下文；最终 withCall 在原事务内核对，而非将先前只读结果兑现为许可。
func WithRoleSession(ctx context.Context, role RoleSession) context.Context {
	return WithRoleSessionLifetime(ctx, role, nil)
}

// live 只约束尚未交付的动作；原 DispatchLocal 已进入 dispatching 后，
// 完成事实使用原调用及独立上下文保存，不把断桥或取消当成工具退出。
func WithRoleSessionLifetime(ctx context.Context, role RoleSession, live context.Context) context.Context {
	return WithRoleSessionVerifier(ctx, role, live, nil)
}

// check 是受信本机原句柄的有界复核，不允许网络、正文或嵌套账本操作。
func WithRoleSessionVerifier(ctx context.Context, role RoleSession, live context.Context, check func() error) context.Context {
	return context.WithValue(ctx, roleSessionContext{}, roleSessionValue{check: check, role: role.Clone(), live: live})
}

func (s *Store) checkRoleSession(ctx context.Context, tx *sql.Tx, role RoleSession, input, starting bool) error {
	r := role.Request
	if r.Validate() != nil {
		return ErrRoleSession
	}
	known, err := loadUsageRequest(ctx, tx, r.Target.RequestID)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(known, r) {
		return ErrRoleSession
	}
	var trigger int64
	if err = tx.QueryRowContext(ctx, "SELECT trigger_id FROM provider_bindings WHERE work_id=? AND role=? AND revision=?",
		r.Target.WorkID, r.Target.Role, r.Target.BindingRevision).Scan(&trigger); err != nil {
		return err
	}
	work, denied, err := s.work(ctx, tx, WorkRef{TriggerID: trigger})
	if err != nil {
		return err
	}
	if denied || work.ID != r.Target.WorkID {
		return ErrRoleSession
	}
	if r.Target.Role == "worker" {
		if role.Assignment.TicketID != work.TicketID || work.TicketID == 0 {
			return ErrRoleSession
		}
		if err = currentWorker(tx, role.Assignment); err != nil {
			return err
		}
	} else if role.Assignment != (protocol.Assignment{}) {
		return ErrRoleSession
	}
	if r.Target.Client == "codex" {
		if !provider.CodexVersionSupported(role.ClientVersion) {
			return provider.ErrCodexIncompatible
		}
		key := provider.CodexKeyFor(r)
		if err = s.codexCurrent(ctx, tx, key); err != nil {
			return err
		}
		state, _, err := loadCodex(ctx, tx, key)
		if err != nil {
			return err
		}
		if state.Blocked != "" || state.OpenState == "failed" || state.ThreadID != role.SessionID {
			return ErrRoleSession
		}
		if state.Revision == 0 {
			if role.Resume || role.SessionID != "" || input {
				return ErrRoleUnknown
			}
			return nil
		}
		if starting && !role.Resume || state.ThreadID == "" {
			return ErrRoleUnknown
		}
		if input {
			if state.OpenState != "opened" {
				return ErrRoleUnknown
			}
			for _, receipt := range state.Inputs {
				if receipt.Target == r.Target && receipt.ThreadID == role.SessionID && receipt.Delivery == "accepted" {
					return nil
				}
			}
			return ErrRoleUnknown
		}
		return nil
	}
	if _, err = (provider.ClaudeConnection{SessionID: role.SessionID, ClientVersion: role.ClientVersion, Resume: role.Resume}).Args(); err != nil {
		return err
	}
	key := provider.ClaudeKeyFor(r)
	if err = s.claudeCurrent(ctx, tx, key); err != nil {
		return err
	}
	state, _, err := loadClaude(ctx, tx, key)
	if err != nil {
		return err
	}
	if state.Blocked != "" || state.OpenState == "failed" || state.SessionID != "" && state.SessionID != role.SessionID {
		return ErrRoleSession
	}
	if starting && (state.Revision > 0 && !role.Resume || state.Revision == 0 && role.Resume) {
		return ErrRoleUnknown
	}
	if input {
		if state.SessionID != role.SessionID || state.OpenState != "confirmed" {
			return ErrRoleUnknown
		}
		for _, receipt := range state.Inputs {
			if receipt.Target == r.Target && receipt.SessionID == role.SessionID && receipt.Delivery == "accepted" {
				return nil
			}
		}
		return ErrRoleUnknown
	}
	return nil
}

// CheckRoleSession 不创建或更新身份。仍走普通 write，恢复库连重复检查也拒绝。
// input=false 只允许建立受控连接；input=true 还须有该原请求的正向接收证据。
func (s *Store) CheckRoleSession(ctx context.Context, role RoleSession, input bool) error {
	return s.write(ctx, func(tx *sql.Tx) error { return s.checkRoleSession(ctx, tx, role, input, !input) })
}

// ResolveRoleSession 仅从该原请求的精确客户端键取得首次 Codex thread。
// 没有消息提供的目标、最近会话搜索或替代会话；不产生输入或改变恢复方式。
func (s *Store) ResolveRoleSession(ctx context.Context, role RoleSession) (RoleSession, error) {
	next := role.Clone()
	err := s.write(ctx, func(tx *sql.Tx) error {
		if next.SessionID == "" {
			if next.Request.Validate() != nil || next.Request.Target.Client != "codex" {
				return ErrRoleSession
			}
			state, _, err := loadCodex(ctx, tx, provider.CodexKeyFor(next.Request))
			if err != nil {
				return err
			}
			if state.ThreadID == "" || state.OpenState != "opened" {
				return ErrRoleUnknown
			}
			next.SessionID = state.ThreadID
		}
		return s.checkRoleSession(ctx, tx, next, false, false)
	})
	if err != nil {
		return RoleSession{}, err
	}
	return next, nil
}
