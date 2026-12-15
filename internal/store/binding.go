package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"sovra/internal/provider"
)

// WorkRef 指向已登记事件或由 Eval 接受的工单；若两者都有，必须指向同一工作。
// 不接受客户端会话 ID，也不创建 Trigger、Ticket 或 Mandate。
type WorkRef struct {
	TriggerID int64
	TicketID  int64
}

type Work struct {
	ID        string
	TriggerID int64
	TicketID  int64
}

var errWorkRef = errors.New("工作引用无效或事件与工单不匹配")

func (s *Store) work(ctx context.Context, db rowReader, ref WorkRef) (Work, bool, error) {
	if ref.TriggerID < 0 || ref.TicketID < 0 || ref.TriggerID == 0 && ref.TicketID == 0 {
		return Work{}, false, errWorkRef
	}
	var w Work
	var state, phase, mandate string
	where, id := "r.id=?", ref.TriggerID
	if ref.TicketID != 0 {
		where, id = "t.id=?", ref.TicketID
	}
	err := db.QueryRowContext(ctx, `SELECT r.id,coalesce(t.id,0),r.state,coalesce(t.phase,''),coalesce(m.status,'')
 FROM triggers r LEFT JOIN decisions d ON d.trigger_id=r.id LEFT JOIN mandates m ON m.decision_id=d.id
 LEFT JOIN tickets t ON t.mandate_id=m.id
 WHERE `+where, id).
		Scan(&w.TriggerID, &w.TicketID, &state, &phase, &mandate)
	if err != nil {
		return Work{}, false, err
	}
	if ref.TriggerID != 0 && w.TriggerID != ref.TriggerID {
		return Work{}, false, errWorkRef
	}
	// origin 在迁移 007 一次生成并由快照保留；重投、重启和转单均不生成新工作键。
	w.ID = "work:" + s.origin + ":" + strconv.FormatInt(w.TriggerID, 10)
	denied := state != "pending" && state != "evaluating" && state != "accepted" ||
		state == "accepted" && (w.TicketID == 0 || phase == "stopped" || mandate != "valid")
	return w, denied, nil
}

// Work 只解析原有关系，返回稳定的账本工作键；不是授权检查或接单操作。
func (s *Store) Work(ctx context.Context, ref WorkRef) (Work, error) {
	w, _, err := s.work(ctx, s.reader, ref)
	return w, err
}

func loadBinding(ctx context.Context, db rowReader, workID, role string) (provider.Selection, string, error) {
	result, prior, err := loadBindingRevision(ctx, db, workID, role, 0)
	if err != nil {
		return result, prior, err
	}
	_, code, err := bindingHold(ctx, db, workID, role, result.Binding.Revision)
	if err != nil {
		return provider.Selection{}, "", err
	}
	if code != "" {
		pauseForSwitch(&result, code)
	}
	return result, prior, nil
}

// 旧用量和迟到差异始终引用原修订。当前选择只取最高版及该版的核对。
func loadBindingRevision(ctx context.Context, db rowReader, workID, role string, revision int64) (provider.Selection, string, error) {
	var result provider.Selection
	b := &result.Binding
	var profile, inspection string
	err := db.QueryRowContext(ctx, `SELECT b.work_id,b.role,b.revision,b.runner_id,b.layer,b.profile,c.state,c.inspection
 FROM provider_bindings b LEFT JOIN provider_binding_checks c ON c.id=(
 SELECT max(id) FROM provider_binding_checks WHERE work_id=b.work_id AND role=b.role AND revision=b.revision)
 WHERE b.work_id=? AND b.role=? AND (?=0 OR b.revision=?) ORDER BY b.revision DESC LIMIT 1`, workID, role, revision, revision).
		Scan(&b.WorkID, &b.Role, &b.Revision, &b.RunnerID, &b.Layer, &profile, &b.State, &inspection)
	if err != nil {
		return provider.Selection{}, "", err
	}
	if err = json.Unmarshal([]byte(profile), &b.Profile); err == nil {
		err = b.Validate()
	}
	if err == nil {
		err = json.Unmarshal([]byte(inspection), &result.Inspection)
	}
	if err != nil {
		return provider.Selection{}, "", errors.New("配置绑定或核对记录不完整")
	}
	return result, inspection, nil
}

// Binding 返回最后一次已提交的核对事实，仅供受信 Engine 审计。它可能已过时，
// 包括从恢复库读取的结果；不能据此发送、恢复授权或宣称当前设备仍可用。
func (s *Store) Binding(ctx context.Context, ref WorkRef, role string) (provider.Selection, error) {
	if role != "router" && role != "worker" {
		return provider.Selection{}, errWorkRef
	}
	w, _, err := s.work(ctx, s.reader, ref)
	if err != nil {
		return provider.Selection{}, err
	}
	b, _, err := loadBinding(ctx, s.reader, w.ID, role)
	return b, err
}

// Bind 在同一短写事务内解析原工作、首次固定配置或复核原快照，并保存脱敏核对。
// 输入来自 Engine/受信接入端；不在事务里做配置发现、网络、模型或身份刷新。
// 并发请求以首个提交为准，后来的偏好不能覆盖已有绑定。失败不返回半份记录。
func (s *Store) Bind(ctx context.Context, ref WorkRef, input provider.SelectionInput, observation *provider.Observation) (provider.Selection, error) {
	return s.bind(ctx, ref, input, observation, "", 0)
}

func (s *Store) bind(ctx context.Context, ref WorkRef, input provider.SelectionInput, observation *provider.Observation, operation string, expected int64) (provider.Selection, error) {
	var result provider.Selection
	err := s.write(ctx, func(tx *sql.Tx) error {
		w, denied, err := s.work(ctx, tx, ref)
		if err != nil {
			return err
		}
		old, priorCheck, err := loadBinding(ctx, tx, w.ID, input.Role)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var existing *provider.Binding
		if err == nil {
			existing = &old.Binding
		}
		if expected != 0 {
			if existing == nil || existing.Revision != expected || existing.RunnerID != input.RunnerID || denied {
				return ErrUsageDenied
			}
			if last := old.Inspection.Observed; last != nil && observation != nil && observation.ObservedAt.Before(last.ObservedAt) {
				return ErrUsageDenied
			}
		}
		if operation != "" {
			op, err := preferenceOperation(ctx, operation, "assign", w.ID+":"+input.Role, 0, input.RunnerID, input.Task)
			if err != nil {
				return err
			}
			known, err := knownManagementOperation(ctx, tx, op)
			if err != nil {
				return err
			}
			if known > 0 {
				if existing == nil {
					return provider.ErrIDConflict
				}
				result = old
				return nil
			}
			if denied {
				return ErrUsageDenied
			}
			if existing != nil {
				return provider.ErrStaleRevision
			}
			if err = recordManagementOperation(ctx, tx, op, 1, time.Now().UTC()); err != nil {
				return err
			}
		}
		if existing == nil && input.Task == nil {
			input, err = withPreference(ctx, tx, input)
			if err != nil {
				return err
			}
		}
		result, err = provider.Select(w.ID, input, existing, observation)
		if err != nil {
			return err
		}
		if denied {
			result.Binding.State = "paused"
			result.Inspection.Status = "unverified"
			if result.Inspection.Observed != nil {
				result.Inspection.Observed.Constrained = false
			}
			result.Inspection.Diagnostics = append(result.Inspection.Diagnostics, provider.Diagnostic{
				Code: "work_denied", NextAction: "原事件未获接单或工单授权已撤回；配置核对不能恢复工单执行权。"})
		}
		b := result.Binding
		_, hold, err := bindingHold(ctx, tx, b.WorkID, b.Role, b.Revision)
		if err != nil {
			return err
		}
		if hold != "" {
			pauseForSwitch(&result, hold)
			b = result.Binding
		}
		frozen, err := usageFrozen(ctx, tx, b.WorkID, b.Role, b.Revision)
		if err != nil {
			return err
		}
		if frozen {
			pauseForUsage(&result)
			b = result.Binding
		}
		if existing == nil {
			profile, err := json.Marshal(b.Profile)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO provider_bindings(work_id,trigger_id,role,revision,runner_id,layer,profile)
 VALUES(?,?,?,?,?,?,?)`, w.ID, w.TriggerID, b.Role, b.Revision, b.RunnerID, b.Layer, string(profile)); err != nil {
				return err
			}
		}
		check, err := json.Marshal(result.Inspection)
		if err != nil {
			return err
		}
		if existing != nil && b.State == old.Binding.State && string(check) == priorCheck {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_binding_checks(work_id,role,revision,state,inspection) VALUES(?,?,?,?,?)`,
			b.WorkID, b.Role, b.Revision, b.State, string(check))
		return err
	})
	if err != nil {
		return provider.Selection{}, err
	}
	return result, nil
}

// RecheckBinding 只复核记录中的原修订，旧恢复请求不能污染改选后的检查结果。
func (s *Store) RecheckBinding(ctx context.Context, ref WorkRef, role, runner string, revision int64, o *provider.Observation) (provider.Selection, error) {
	if revision < 1 {
		return provider.Selection{}, ErrUsageDenied
	}
	return s.bind(ctx, ref, provider.SelectionInput{Role: role, RunnerID: runner}, o, "", revision)
}
