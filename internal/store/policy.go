package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"sovra/internal/domain"
)

var (
	ErrStale    = errors.New("评估尝试或策略修订已失效")
	ErrNoPolicy = errors.New("尚未设置准入规则")
)

func currentPolicy(ctx context.Context, tx rowReader) (int64, domain.Policy, error) {
	var rev int64
	var p domain.Policy
	var conditions string
	err := tx.QueryRowContext(ctx, `SELECT revision,rule_id,enabled,source,agent_id,requester,repository,scope,max_strength,conditions
 FROM policy_versions ORDER BY revision DESC LIMIT 1`).Scan(&rev, &p.RuleID, &p.Enabled, &p.Source, &p.AgentID, &p.Requester, &p.Repository, &p.Scope, &p.MaxStrength, &conditions)
	if err == nil {
		err = json.Unmarshal([]byte(conditions), &p.Conditions)
	}
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoPolicy
	}
	return rev, p, err
}

// SetPolicy 仅供 Engine 安装受信配置，不能以对话或 Router 输出调用。
// 修订单调递增，即使恢复原配置也不能恢复旧评估的效力。
func (s *Store) SetPolicy(ctx context.Context, expected int64, p domain.Policy) (int64, error) {
	s.sourceGate.Lock()
	defer s.sourceGate.Unlock()
	if !p.Valid() {
		return 0, errors.New("准入规则不完整")
	}
	var rev int64
	err := s.write(ctx, func(tx *sql.Tx) error {
		return replacePolicy(ctx, tx, expected, p, &rev)

	})
	if err != nil {
		return 0, err
	}
	return rev, nil
}

func replacePolicy(ctx context.Context, tx *sql.Tx, expected int64, p domain.Policy, rev *int64) error {
	if !p.Valid() {
		return ErrStale
	}
	current, old, err := currentPolicy(ctx, tx)
	if err != nil && !errors.Is(err, ErrNoPolicy) {
		return err
	}
	if current != expected {
		return ErrStale
	}
	data, err := json.Marshal(p.Conditions)
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO policy_versions(rule_id,enabled,source,agent_id,requester,repository,scope,max_strength,conditions)
 VALUES(?,?,?,?,?,?,?,?,?) RETURNING revision`, p.RuleID, p.Enabled, p.Source, p.AgentID, p.Requester, p.Repository, p.Scope, p.MaxStrength, string(data)).Scan(rev)
	if err != nil {
		return err
	}
	if err = invalidateRunning(tx, "policy_changed"); err != nil {
		return err
	}
	return policyChanges(tx, *rev, old, p)
}

// 每个原事件只有一个待办位置；不复制 Trigger，不触碰已提交的决定和 Mandate。
func invalidateRunning(tx *sql.Tx, reason string) error {
	if _, err := tx.Exec(`UPDATE evals SET status='unavailable',reason=? WHERE status='running'`, reason); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE triggers SET state='pending',reason=? WHERE state='evaluating'`, reason)
	return err
}
