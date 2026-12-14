package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"

	"sovra/internal/domain"
	"sovra/internal/provider"
)

const maxClaudeCheckpointBytes = 1 << 20

func loadClaude(ctx context.Context, db rowReader, key provider.ClaudeKey) (provider.ClaudeCheckpoint, string, error) {
	var revision int64
	var data string
	err := db.QueryRowContext(ctx, "SELECT revision,checkpoint FROM provider_claude_sessions WHERE work_id=? AND role=? AND binding_revision=?",
		key.WorkID, key.Role, key.BindingRevision).Scan(&revision, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return provider.ClaudeCheckpoint{Key: key}, "", nil
	}
	if err != nil {
		return provider.ClaudeCheckpoint{}, "", err
	}
	var state provider.ClaudeCheckpoint
	if len(data) > maxClaudeCheckpointBytes || json.Unmarshal([]byte(data), &state) != nil || state.Validate() != nil || state.Key != key || state.Revision != revision {
		return provider.ClaudeCheckpoint{}, "", provider.ErrClaudeProtocol
	}
	return state, data, nil
}

// LoadClaude 仅供受信 Engine 查询历史；它不提供当前执行权或恢复库的写入能力。
func (s *Store) LoadClaude(ctx context.Context, key provider.ClaudeKey) (provider.ClaudeCheckpoint, error) {
	if err := key.Validate(); err != nil {
		return provider.ClaudeCheckpoint{}, err
	}
	state, _, err := loadClaude(ctx, s.reader, key)
	return state, err
}

func normalizeClaude(s provider.ClaudeCheckpoint) provider.ClaudeCheckpoint {
	s = s.Clone()
	if len(s.Inputs) == 0 {
		s.Inputs = nil
	}
	if len(s.Permissions) == 0 {
		s.Permissions = nil
	}
	if len(s.Tools) == 0 {
		s.Tools = nil
	}
	if len(s.ToolResults) == 0 {
		s.ToolResults = nil
	}
	if len(s.Results) == 0 {
		s.Results = nil
	}
	for i := range s.Permissions {
		if len(s.Permissions[i].InputUUIDs) == 0 {
			s.Permissions[i].InputUUIDs = nil
		}
	}
	for i := range s.Tools {
		if len(s.Tools[i].InputUUIDs) == 0 {
			s.Tools[i].InputUUIDs = nil
		}
	}
	for i := range s.Results {
		if len(s.Results[i].InputUUIDs) == 0 {
			s.Results[i].InputUUIDs = nil
		}
		if len(s.Results[i].RequestIDs) == 0 {
			s.Results[i].RequestIDs = nil
		}
	}
	return s
}

func claudeMonotonic(old, next provider.ClaudeCheckpoint, action string) error {
	if old.SessionID != "" && old.SessionID != next.SessionID || old.Blocked != "" && old.Blocked != next.Blocked ||
		old.OpenState == "confirmed" && next.OpenState != "confirmed" && next.OpenState != "failed" || old.OpenState == "failed" && next.OpenState != "failed" {
		return provider.ErrClaudeMismatch
	}
	if action == "event" || action == "blocked" {
		if len(next.Inputs) != len(old.Inputs) {
			return provider.ErrClaudeProtocol // 迟到事实不能创建新的输入意图。
		}
	}
	for _, prior := range old.Inputs {
		i := slices.IndexFunc(next.Inputs, func(r provider.ClaudeInputReceipt) bool { return r.Target.RequestID == prior.Target.RequestID })
		if i < 0 || next.Inputs[i].Target != prior.Target || next.Inputs[i].UUID != prior.UUID || next.Inputs[i].SessionID != prior.SessionID ||
			prior.Delivery == "accepted" && next.Inputs[i].Delivery != "accepted" {
			return provider.ErrClaudeMismatch
		}
	}
	for _, a := range next.Permissions {
		i := slices.IndexFunc(old.Permissions, func(p provider.ClaudePermission) bool { return p.RequestID == a.RequestID })
		if i < 0 {
			if a.State != "pending" || a.Cancelled {
				return provider.ErrClaudeProtocol
			}
			continue
		}
		prior := old.Permissions[i]
		if a.Digest != prior.Digest || a.InputDigest != prior.InputDigest || a.SessionID != prior.SessionID || a.ToolUseID != prior.ToolUseID || a.ToolName != prior.ToolName ||
			prior.State != "pending" && a.State != prior.State || prior.Cancelled && !a.Cancelled ||
			prior.PrimaryInputUUID != "" && a.PrimaryInputUUID != prior.PrimaryInputUUID ||
			len(prior.InputUUIDs) != 0 && !slices.Equal(prior.InputUUIDs, a.InputUUIDs) {
			return provider.ErrClaudeMismatch
		}
		if a.State == "denied" && prior.State == "pending" && action != "permission_reply" {
			return provider.ErrClaudeProtocol
		}
	}
	for _, prior := range old.Permissions {
		if !slices.ContainsFunc(next.Permissions, func(a provider.ClaudePermission) bool { return a.RequestID == prior.RequestID }) {
			return provider.ErrClaudeMismatch
		}
	}
	for _, prior := range old.Tools {
		i := slices.IndexFunc(next.Tools, func(t provider.ClaudeTool) bool { return t.ToolUseID == prior.ToolUseID })
		if i < 0 || next.Tools[i].SessionID != prior.SessionID || next.Tools[i].Name != prior.Name || next.Tools[i].Digest != prior.Digest ||
			prior.PrimaryInputUUID != "" && next.Tools[i].PrimaryInputUUID != prior.PrimaryInputUUID ||
			len(prior.InputUUIDs) != 0 && !slices.Equal(prior.InputUUIDs, next.Tools[i].InputUUIDs) {
			return provider.ErrClaudeMismatch
		}
	}
	for _, prior := range old.ToolResults {
		i := slices.IndexFunc(next.ToolResults, func(r provider.ClaudeToolResult) bool { return r.ToolUseID == prior.ToolUseID })
		if i < 0 || !reflect.DeepEqual(prior, next.ToolResults[i]) {
			return provider.ErrClaudeMismatch
		}
	}
	for _, prior := range old.Results {
		i := slices.IndexFunc(next.Results, func(r provider.ClaudeResult) bool {
			return prior.UUID != "" && r.UUID == prior.UUID || prior.UUID == "" && r.UUID == "" && r.Digest == prior.Digest
		})
		if i < 0 || !reflect.DeepEqual(prior, next.Results[i]) {
			return provider.ErrClaudeMismatch
		}
	}
	return nil
}

func (s *Store) claudeCurrent(ctx context.Context, tx *sql.Tx, key provider.ClaudeKey) error {
	var triggerID int64
	if err := tx.QueryRowContext(ctx, "SELECT trigger_id FROM provider_bindings WHERE work_id=? AND role=? AND revision=?",
		key.WorkID, key.Role, key.BindingRevision).Scan(&triggerID); err != nil {
		return err
	}
	w, denied, err := s.work(ctx, tx, WorkRef{TriggerID: triggerID})
	if err != nil {
		return err
	}
	if denied || w.ID != key.WorkID {
		return provider.ErrClaudeDenied
	}
	if w.TicketID == 0 {
		_, p, err := currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		e, err := loadEvent(ctx, tx, triggerID)
		if err != nil {
			return err
		}
		admission, err := gate(ctx, tx, p, e)
		if err != nil {
			return err
		}
		if admission.Route != domain.Assess {
			return provider.ErrClaudeDenied
		}
	}
	b, _, err := loadBinding(ctx, tx, key.WorkID, key.Role)
	if err != nil {
		return err
	}
	frozen, err := usageFrozen(ctx, tx, key.WorkID, key.Role, key.BindingRevision)
	if err != nil {
		return err
	}
	if b.Binding.Revision != key.BindingRevision || b.Binding.State != "bound" || frozen {
		return provider.ErrClaudeDenied
	}
	return nil
}

// SaveClaude 所有普通写入都经 write。原请求、CAS、当前工作及冻结在同一事务核对；
// JSON 和正文处理在事务外，不建立第二套配置、工作身份、用量或执行权。
func (s *Store) SaveClaude(ctx context.Context, request provider.UsageRequest, next provider.ClaudeCheckpoint, action string) (provider.ClaudeCheckpoint, error) {
	if request.Validate() != nil || request.Target.Client != "claude" || next.Key != provider.ClaudeKeyFor(request) {
		return provider.ClaudeCheckpoint{}, provider.ErrUsageIdentity
	}
	if next.Validate() != nil || next.Revision == math.MaxInt64 || !slices.Contains([]string{"initialize", "input", "permission_reply", "recheck", "event", "blocked"}, action) {
		return provider.ClaudeCheckpoint{}, provider.ErrClaudeProtocol
	}
	next = normalizeClaude(next)
	priorJSON, err := json.Marshal(next)
	if err != nil || len(priorJSON) > maxClaudeCheckpointBytes {
		return provider.ClaudeCheckpoint{}, provider.ErrClaudeProtocol
	}
	committed := next.Clone()
	committed.Revision++
	data, err := json.Marshal(committed)
	if err != nil || len(data) > maxClaudeCheckpointBytes {
		return provider.ClaudeCheckpoint{}, provider.ErrClaudeProtocol
	}
	var result provider.ClaudeCheckpoint
	err = s.write(ctx, func(tx *sql.Tx) error {
		r, err := loadUsageRequest(ctx, tx, request.Target.RequestID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(r, request) {
			return provider.ErrUsageIdentity
		}
		old, oldData, err := loadClaude(ctx, tx, next.Key)
		if err != nil {
			return err
		}
		if old.Revision != next.Revision {
			return provider.ErrClaudeStale
		}
		if action != "event" && action != "blocked" || old.Revision == 0 {
			if err = s.claudeCurrent(ctx, tx, next.Key); err != nil {
				return err
			}
		}
		if err := claudeMonotonic(old, next, action); err != nil {
			return err
		}
		for _, input := range next.Inputs {
			known, err := loadUsageRequest(ctx, tx, input.Target.RequestID)
			if err != nil {
				return err
			}
			if known.Target != input.Target || provider.ClaudeKeyFor(known) != next.Key {
				return provider.ErrUsageIdentity
			}
		}
		if oldData == string(priorJSON) {
			result = old
			return nil
		}
		key := next.Key
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_claude_sessions(work_id,role,binding_revision,revision,checkpoint) VALUES(?,?,?,?,?)
 ON CONFLICT(work_id,role,binding_revision) DO UPDATE SET revision=excluded.revision,checkpoint=excluded.checkpoint`,
			key.WorkID, key.Role, key.BindingRevision, committed.Revision, string(data))
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_claude_checks(work_id,role,binding_revision,revision,request_id,action,checkpoint) VALUES(?,?,?,?,?,?,?)`,
			key.WorkID, key.Role, key.BindingRevision, committed.Revision, request.Target.RequestID, action, string(data))
		result = committed
		return err
	})
	if err != nil {
		return provider.ClaudeCheckpoint{}, err
	}
	return result, nil
}

type ClaudeEntry struct {
	ID         int64                     `json:"id"`
	RequestID  string                    `json:"request_id"`
	Action     string                    `json:"action"`
	Checkpoint provider.ClaudeCheckpoint `json:"checkpoint"`
}

// ClaudeHistory 有限分页，返回前释放读快照；历史不提升为活动 Engine。
func (s *Store) ClaudeHistory(ctx context.Context, key provider.ClaudeKey, after int64, limit int) ([]ClaudeEntry, error) {
	if key.Validate() != nil || after < 0 || limit < 1 || limit > 100 {
		return nil, provider.ErrClaudeProtocol
	}
	rows, err := s.reader.QueryContext(ctx, "SELECT id,request_id,action,checkpoint FROM provider_claude_checks WHERE work_id=? AND role=? AND binding_revision=? AND id>? ORDER BY id LIMIT ?",
		key.WorkID, key.Role, key.BindingRevision, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	page := []ClaudeEntry{}
	for rows.Next() {
		var entry ClaudeEntry
		var data string
		if err = rows.Scan(&entry.ID, &entry.RequestID, &entry.Action, &data); err != nil {
			return nil, err
		}
		if len(data) > maxClaudeCheckpointBytes || json.Unmarshal([]byte(data), &entry.Checkpoint) != nil || entry.Checkpoint.Validate() != nil || entry.Checkpoint.Key != key {
			return nil, provider.ErrClaudeProtocol
		}
		page = append(page, entry)
	}
	return page, rows.Err()
}
