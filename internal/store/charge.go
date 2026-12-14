package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"sovra/internal/provider"
)

// Window 以规则时区划分自然周期，用 UTC 表示左闭右开边界。
// ID 与原请求中的配置 ID 一起标识窗口，规则修订不参与。
type Window struct{ Start, End time.Time }

func (w Window) ID() string {
	if w.Start.IsZero() {
		return ""
	}
	return fmt.Sprintf("window:%d:%d", w.Start.Unix(), w.End.Unix())
}

// dayBoundary 取当地日期首次到达的瞬间。零点跳时取跳时后的首刻，
// 零点重复取第一次。逐段使用 UTC 偏移，避免 time.Date 对缺失零点的回退。
func dayBoundary(zone *time.Location, y int, m time.Month, d int) time.Time {
	midnight := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for cursor := midnight.Add(-36 * time.Hour); cursor.Before(midnight.Add(36 * time.Hour)); {
		local := cursor.In(zone)
		_, offset := local.Zone()
		_, end := local.ZoneBounds()
		candidate := midnight.Add(-time.Duration(offset) * time.Second)
		if candidate.Before(cursor) {
			candidate = cursor
		}
		if end.IsZero() || candidate.Before(end) {
			return candidate
		}
		if !end.After(cursor) {
			break
		}
		cursor = end.UTC()
	}
	return time.Time{}
}

func BudgetWindow(p provider.BudgetPolicy, at time.Time) (Window, error) {
	if err := p.Validate(); err != nil {
		return Window{}, err
	}
	if p.Mode == "off" {
		return Window{}, nil
	}
	zone, err := time.LoadLocation(p.Timezone)
	if err != nil {
		return Window{}, err
	}
	local := at.In(zone)
	y, m, d := local.Date()
	days, months := 1, 0
	switch p.Period {
	case "week":
		d -= (int(local.Weekday()) + 6) % 7
		days = 7
	case "month":
		d, days, months = 1, 0, 1
	}
	// 独立计算两个日界，不能按固定 24 小时相加。
	start := dayBoundary(zone, y, m, d)
	end := dayBoundary(zone, y, m+time.Month(months), d+days)
	if at.Before(start) || !at.Before(end) || start.IsZero() {
		return Window{}, provider.ErrBudgetRule
	}
	return Window{start, end}, nil
}

// ReserveCharge 仅供受信 Engine 核对单次费用。预留不产生发送权。
// 时间在取得写锁后读取，实际准备须复用事务内的 reserveCharge。
func (s *Store) ReserveCharge(ctx context.Context, ref WorkRef, purpose string, f provider.BudgetFacts) (provider.BudgetDecision, error) {
	var d provider.BudgetDecision
	err := s.write(ctx, func(tx *sql.Tx) error {
		var err error
		d, err = s.reserveCharge(ctx, tx, ref, purpose, f, time.Now().UTC())
		return err
	})
	if err != nil {
		return provider.BudgetDecision{}, err
	}
	return d, nil
}

type chargeTotals struct {
	spent, held       int64
	gap, incompatible bool
}

func (v *chargeTotals) add(total *int64, n int64) {
	if n > math.MaxInt64-*total {
		*total = math.MaxInt64
		v.incompatible = true
		return
	}
	*total += n
}

// 相交旧窗口整笔计入一次。off 没有日历规则，按原调用时刻归期。
// 逐项核对单位并防止整数溢出，既不转成浮点数也不让 SQLite SUM 溢出。
func chargeHistory(ctx context.Context, tx *sql.Tx, p provider.BudgetPolicy, w Window, id string) (chargeTotals, error) {
	var v chargeTotals
	err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM provider_charge_gaps WHERE profile_id=?)", p.ProfileID).Scan(&v.gap)
	if err != nil {
		return v, err
	}
	rows, err := tx.QueryContext(ctx, `
 SELECT currency,precision,actual,hold,uncertain FROM provider_charges
 WHERE profile_id=?1 AND request_id<>?2 AND (released=0 OR uncertain=1)
 AND end_utc>?3 AND start_utc<?4
 UNION ALL
 SELECT currency,precision,actual,hold,uncertain FROM provider_charges
 WHERE profile_id=?1 AND request_id<>?2 AND (released=0 OR uncertain=1)
 AND start_utc IS NULL AND booked_utc>=?3 AND booked_utc<?4
 UNION ALL
 SELECT currency,precision,extra_spent,extra_held,0 FROM provider_budget_windows
 WHERE profile_id=?1 AND end_utc>?3 AND start_utc<?4 AND (extra_spent>0 OR extra_held>0)`,
		p.ProfileID, id, w.Start.Unix(), w.End.Unix())
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var currency sql.NullString
		var precision, actual, hold sql.NullInt64
		var uncertain bool
		if err = rows.Scan(&currency, &precision, &actual, &hold, &uncertain); err != nil {
			return v, err
		}
		if uncertain {
			v.gap = true
		}
		if !actual.Valid && !hold.Valid {
			v.gap = true
			continue
		}
		if currency.String != p.Currency || !precision.Valid || precision.Int64 != int64(*p.Precision) {
			v.incompatible = true
			continue
		}
		v.add(&v.spent, actual.Int64)
		v.add(&v.held, hold.Int64)
	}
	return v, rows.Err()
}

func (s *Store) reserveCharge(ctx context.Context, tx *sql.Tx, ref WorkRef, purpose string, f provider.BudgetFacts, at time.Time) (provider.BudgetDecision, error) {
	return s.checkCharge(ctx, tx, ref, purpose, f, at, "")
}

func (s *Store) checkCharge(ctx context.Context, tx *sql.Tx, ref WorkRef, purpose string, f provider.BudgetFacts, at time.Time, sending string) (provider.BudgetDecision, error) {
	var none provider.BudgetDecision
	id := f.Target.RequestID
	r, err := loadUsageRequest(ctx, tx, id)
	if err != nil {
		return none, err
	}
	if r.Target != f.Target {
		return none, provider.ErrUsageIdentity
	}
	match, err := s.checkPaidGrant(ctx, tx, ref, r.Target.Role, purpose, &r.Target, at)
	if err != nil {
		return none, err
	}
	if !match.Required {
		return none, provider.ErrGrantDenied
	}
	u, err := loadUsage(ctx, tx, r)
	if err != nil {
		return none, err
	}
	// 只有尚无任何调用事实的纯预留可以原地换期。possible、已发、
	// 已取消或证据相互矛盾的原请求都不能靠重复预算检查重新占用。
	if !canDispatch(u, sending) {
		return none, ErrUsageConflict
	}
	p, err := loadBudgetPolicy(ctx, tx, r.Target.ProfileID)
	if err != nil {
		return none, err
	}
	w, err := BudgetWindow(p, at)
	if err != nil {
		return none, err
	}

	var oldRev int64
	var oldStart, oldEnd, oldHold sql.NullInt64
	var oldBasis string
	var released bool
	err = tx.QueryRowContext(ctx, "SELECT policy_revision,start_utc,end_utc,hold,basis,released FROM provider_charges WHERE request_id=? AND profile_id=? AND actual IS NULL AND uncertain=0", id, p.ProfileID).
		Scan(&oldRev, &oldStart, &oldEnd, &oldHold, &oldBasis, &released)
	exists := err == nil
	if !exists && !errors.Is(err, sql.ErrNoRows) {
		return none, err
	}
	var v chargeTotals
	if p.Mode != "off" {
		v, err = chargeHistory(ctx, tx, p, w, id)
		if err != nil {
			return none, err
		}
		// 传入快照不能减少本地计数。外部报告额更高表示存在未覆盖的历史。
		if f.Spent != nil && *f.Spent < 0 || f.Held != nil && *f.Held < 0 {
			return none, provider.ErrBudgetEvidence
		}
		if f.Spent != nil && *f.Spent > v.spent || f.Held != nil && *f.Held > v.held {
			if h := f.HardLimit; h != nil && (f.Spent != nil && (h.Spent == nil || *h.Spent < *f.Spent) || f.Held != nil && (h.Held == nil || *h.Held < *f.Held)) {
				return provider.BudgetDecision{Decision: "paused", Reason: "bound_unknown", NextAction: "核对硬限额是否计入全部历史支出和在途费用。"}, nil
			}
			v.gap = true
		}
		f.HistoryComplete = f.HistoryComplete && !v.gap && !v.incompatible
		f.Spent, f.Held = &v.spent, &v.held
		if v.incompatible && p.Mode == "strict" {
			return provider.BudgetDecision{Decision: "paused", Reason: "bound_unknown", NextAction: "核对重叠期间的币种、精度与累计金额。"}, nil
		}
	}
	d, err := provider.DecideBudget(r, p, w.ID(), f)
	if err != nil || d.Decision != "prepared" {
		return d, err
	}
	same := exists && !released && oldRev == p.Revision && (p.Mode == "off" || oldStart.Int64 == w.Start.Unix() && oldEnd.Int64 == w.End.Unix())
	if sending != "" && !same {
		return none, ErrUsageConflict
	}
	if same {
		if oldBasis != d.Basis || oldHold.Int64 != d.Reserved {
			return none, ErrUsageConflict
		}
		d.Reserved = 0
		return d, nil
	}

	var start, end, proof, upper, currency any
	if p.Mode != "off" {
		start, end, currency = w.Start.Unix(), w.End.Unix(), p.Currency
		source := f.Proof
		var extraSpent, extraHeld int64
		switch d.Basis {
		case "local":
			source, upper = f.Bound.Proof, d.Reserved
		case "hard_limit":
			h := f.HardLimit
			source, upper = h.Proof, d.Reserved
			extraSpent, extraHeld = *h.Spent-v.spent, *h.Held-v.held
		}
		data, err := json.Marshal(source)
		if err != nil {
			return none, err
		}
		proof = string(data)
		_, err = tx.ExecContext(ctx, `INSERT INTO provider_budget_windows(profile_id,start_utc,end_utc,extra_spent,extra_held,currency,precision)
 VALUES(?,?,?,?,?,?,?) ON CONFLICT(profile_id,start_utc,end_utc) DO UPDATE SET
 extra_spent=extra_spent+excluded.extra_spent,extra_held=extra_held+excluded.extra_held,
 currency=excluded.currency,precision=excluded.precision
 WHERE excluded.extra_spent>0 OR excluded.extra_held>0`, p.ProfileID, start, end, extraSpent, extraHeld, p.Currency, p.Precision)
		if err != nil {
			return none, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO provider_charges
 (request_id,profile_id,policy_revision,booked_utc,start_utc,end_utc,basis,proof,currency,precision,upper_bound,hold)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
 ON CONFLICT(request_id) DO UPDATE SET released=0,policy_revision=excluded.policy_revision,booked_utc=excluded.booked_utc,
 start_utc=excluded.start_utc,end_utc=excluded.end_utc,basis=excluded.basis,proof=excluded.proof,
 currency=excluded.currency,precision=excluded.precision,upper_bound=excluded.upper_bound,hold=excluded.hold`,
		id, p.ProfileID, p.Revision, at.Unix(), start, end, d.Basis, proof, currency, p.Precision, upper, upper)
	if err != nil {
		return none, err
	}
	return d, nil
}

// reconcileCharge 与原证据、摘要、冻结同事务。结算出处和请求级估算
// 直接沿用 Usage.AmountProof / Estimate，不复制另一套证据历史。
func reconcileCharge(ctx context.Context, tx *sql.Tx, u *provider.Usage, e provider.UsageEvidence) error {
	t := u.Request.Target
	var currency, raw sql.NullString
	var precision, upper, start, end sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT currency,precision,upper_bound,proof,start_utc,end_utc FROM provider_charges
 WHERE request_id=? AND profile_id=?`, t.RequestID, t.ProfileID).Scan(&currency, &precision, &upper, &raw, &start, &end)
	if errors.Is(err, sql.ErrNoRows) {
		if u.Delivery == "sent" || u.Delivery == "possible" || u.CallClaimed || u.Frozen || u.Business != "unknown" {
			_, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO provider_charge_gaps(request_id,profile_id) VALUES(?,?)", t.RequestID, t.ProfileID)
		} else {
			_, err = tx.ExecContext(ctx, "DELETE FROM provider_charge_gaps WHERE request_id=?", t.RequestID)
		}
		return err
	}
	if err != nil {
		return err
	}
	var proof provider.UsageProof
	if raw.Valid && json.Unmarshal([]byte(raw.String), &proof) != nil {
		return provider.ErrBudgetEvidence
	}

	// delivery 的首次 sent 时间是原调用时间。迟到的账单时间不参与归期。
	if e.Kind == "delivery" && e.Delivery == "sent" && u.Delivery == "sent" && u.DeliveryProof.ID == e.ID && u.DeliveryProof.Source == e.Source && !e.ConflictingID {
		at := e.Time.Unix()
		if !start.Valid {
			if _, err = tx.ExecContext(ctx, "UPDATE provider_charges SET booked_utc=? WHERE request_id=?", at, t.RequestID); err != nil {
				return err
			}
		} else if at < start.Int64 || at >= end.Int64 {
			// 越过已核准窗口的交付失去保障，不能拿其他期间的余额补齐。
			if err = u.ChargeMismatch("charge_period", proof); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO provider_charge_gaps(request_id,profile_id) VALUES(?,?)", t.RequestID, t.ProfileID); err != nil {
				return err
			}
		}
	}
	if u.Delivery == "not_sent" && !u.Frozen && u.Business == "unknown" && !u.CallClaimed {
		_, err = tx.ExecContext(ctx, "UPDATE provider_charges SET released=1,hold=NULL WHERE request_id=? AND released=0", t.RequestID)
		return err
	}
	if a := u.Amount; a != nil && u.AmountState == "settled" {
		if currency.Valid && (currency.String != a.Currency || precision.Int64 != int64(a.Precision)) {
			if err = u.ChargeMismatch("charge_unit", proof); err != nil {
				return err
			}
		} else if upper.Valid && a.Units > upper.Int64 {
			if err = u.ChargeMismatch("charge_overrun", proof); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE provider_charges SET actual=?,currency=?,precision=?,hold=NULL
 WHERE request_id=? AND actual IS NULL AND released=0`, a.Units, a.Currency, a.Precision, t.RequestID)
		if err != nil {
			return err
		}
	}
	// 已确认的超界实付仍是可计量的支出。只有事实矛盾才使其他工作的历史不完整。
	uncertain := u.Delivery == "not_sent" && u.Business != "unknown"
	for _, diff := range u.Differences {
		if diff.Code != "charge_overrun" {
			uncertain = true
		}
	}
	if uncertain {
		_, err = tx.ExecContext(ctx, "UPDATE provider_charges SET uncertain=1 WHERE request_id=? AND uncertain=0", t.RequestID)
	}
	return err
}
