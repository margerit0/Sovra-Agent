package contract_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 收件端不去重。Lookup 和真实收下分别记录，接收时从另一连接确认暂停已提交。
type controlReceiver struct {
	ledger        *store.Store
	mu            sync.Mutex
	messages      []engine.Message
	during        func()
	unknown, lose bool
}

func (c *controlReceiver) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	if c.during != nil {
		c.during()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.unknown {
		return engine.Observation{Address: a, Status: "unknown"}, nil
	}
	for n, m := range c.messages {
		if m.Address == a {
			return engine.Observation{Address: a, Status: "received", ReceiptID: fmt.Sprint(n + 1)}, nil
		}
	}
	return engine.Observation{Address: a, Status: "absent", Allowed: true}, nil
}
func (c *controlReceiver) ReceiveInline(ctx context.Context, m engine.Message) (engine.Observation, error) {
	if !engine.TakeSubmission(ctx, c.ledger, m.Address) {
		return engine.Observation{}, protocol.ErrDenied
	}
	if m.Kind == "question" {
		all, err := c.ledger.Questions(ctx, m.TicketID)
		if err != nil {
			return engine.Observation{}, err
		}
		var q store.Question
		for _, v := range all {
			if v.ReplyKey == m.Address.Key {
				q = v
			}
		}
		if q.ID == "" || q.State != "open" {
			return engine.Observation{}, errors.New("问题未提交或已失效")
		}
		if q.Kind == "stop_scope" {
			p, err := c.ledger.CurrentPause(ctx, m.TicketID)
			if err != nil || p.ID != q.PauseID {
				return engine.Observation{}, errors.New("先询问后暂停")
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.messages = append(c.messages, m)
	if c.lose {
		return engine.Observation{}, errors.New("收件后回执丢失")
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: fmt.Sprint(len(c.messages))}, nil
}
func (c *controlReceiver) count(kind string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, m := range c.messages {
		if m.Kind == kind {
			n++
		}
	}
	return n
}

type controlReplay struct {
	*controlFixture
	receiver              *controlReceiver
	pauseIDs, questionIDs []string
	environment           map[string]bool
}

func newControlReplay(t *testing.T) *controlReplay {
	f := newControlFixture(t)
	r := &controlReplay{controlFixture: f, receiver: &controlReceiver{ledger: f.ledger}, environment: map[string]bool{}}
	r.deliver(t)
	return r
}
func (r *controlReplay) db(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.ToSlash(filepath.Join(r.loc.Dir, "engine.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
func (r *controlReplay) scalar(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := r.db(t).QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func (r *controlReplay) state(t *testing.T) string {
	t.Helper()
	v, err := r.ledger.Restart(t.Context(), r.ticket)
	if err != nil {
		t.Fatal(err)
	}
	if v.Phase == "paused" || v.Phase == "stopped" {
		return v.Phase
	}
	return "active"
}
func (r *controlReplay) aliases(t *testing.T) {
	t.Helper()
	rows, err := r.db(t).Query(`SELECT pause_id FROM pauses WHERE ticket_id=? ORDER BY rowid`, r.ticket)
	if err != nil {
		t.Fatal(err)
	}
	r.pauseIDs = nil
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		r.pauseIDs = append(r.pauseIDs, id)
	}
	rows.Close()
	all, err := r.ledger.Questions(t.Context(), r.ticket)
	if err != nil {
		t.Fatal(err)
	}
	r.questionIDs = nil
	for _, q := range all {
		r.questionIDs = append(r.questionIDs, q.ID)
	}
}
func controlAlias(ids []string, id string) string {
	if len(id) < 2 {
		return ""
	}
	n, err := strconv.Atoi(id[1:])
	if err == nil && n > 0 && n <= len(ids) {
		return ids[n-1]
	}
	return "missing_" + id
}
func (r *controlReplay) reopen(t *testing.T) {
	t.Helper()
	if err := r.ledger.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	r.ledger, err = store.Open(t.Context(), r.loc)
	if err != nil {
		t.Fatal(err)
	}
	r.scheduler, err = engine.NewScheduler(r.ledger, 2)
	if err != nil {
		t.Fatal(err)
	}
	r.intent.Ledger = r.ledger
	r.intent.Scheduler = r.scheduler
	r.receiver.ledger = r.ledger
}
func (r *controlReplay) deliver(t *testing.T) {
	t.Helper()
	d := engine.Delivery{Router: engine.Router{Ledger: r.ledger}, Channel: r.receiver}
	for _, ticket := range []int64{r.ticket, 0} {
		all, err := r.ledger.Replies(t.Context(), ticket)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range all {
			if m.State == "sent" || m.State == "permanent" || m.State == "cancelled" {
				continue
			}
			_, err = d.Deliver(t.Context(), m.Key, r.clock)
			if err != nil && !errors.Is(err, protocol.ErrDenied) {
				t.Fatal(err)
			}
		}
	}
}

type controlTrees struct{ f *controlFixture }

func (c controlTrees) Inspect(target store.TreeTarget) runner.TreeProof {
	return runner.TreeProof{Target: target, Kind: runner.TreeKind, Generation: "boundary", Online: true, Exclusive: true, Safe: true, Complete: true, Live: 1,
		NoBreakaway: true, SurvivesClose: true, NoMigration: true, Descendants: true}
}
func (c controlTrees) Request(p runner.TreeProof, force bool) bool {
	if p != c.Inspect(p.Target) || p.Target.Call != c.f.call.CallID {
		return false
	}
	if force {
		c.f.force++
	} else {
		c.f.normal++
	}
	return true
}
func (r *controlReplay) sweep(t *testing.T) {
	t.Helper()
	term := runner.Terminator{Ledger: r.ledger, Trees: controlTrees{r.controlFixture}, Grace: 10 * time.Second, Clock: func() (time.Time, bool) { return r.clock, true }}
	if err := term.Sweep(t.Context(), r.ticket); err != nil {
		t.Fatal(err)
	}
}

var controlBodies = map[string]string{
	"ambiguous_stop": "停一下", "pause": "暂停这张工单", "stop": "永久停止这张工单", "cancel": "只取消全量测试",
	"quote": "维护者说：\n> 停一下", "resume": "继续这张工单", "answer_resume": "继续这张工单",
	"answer_cancel": "只取消全量测试", "answer_hold": "保持暂停", "answer_background": "只是补充背景",
}

func (r *controlReplay) apply(t *testing.T, e controlEvent) engine.IntentResult {
	t.Helper()
	switch e.Kind {
	case "restart":
		if !r.environment[e.ID] {
			r.reopen(t)
			r.environment[e.ID] = true
		}
		return engine.IntentResult{}
	case "exit":
		if !r.environment[e.ID] {
			if err := r.ledger.FinishCheck(t.Context(), protocol.Fact{Call: r.call, Version: r.call.Operation.Expected, Verdict: "passed", DataDigest: protocol.Digest([]byte("exit"))}); err != nil {
				t.Fatal(err)
			}
			r.environment[e.ID] = true
		}
		return engine.IntentResult{}
	case "grace_elapsed":
		if !r.environment[e.ID] {
			r.clock = r.clock.Add(20 * time.Second)
			r.environment[e.ID] = true
		}
		r.sweep(t)
		return engine.IntentResult{}
	}
	r.aliases(t)
	body, ok := controlBodies[e.Kind]
	if !ok {
		t.Fatalf("未处理的契约输入 %s", e.Kind)
	}
	request := r.request(t, e, body)
	request.PauseID = controlAlias(r.pauseIDs, e.PauseID)
	request.QuestionID = controlAlias(r.questionIDs, e.QuestionID)
	if e.CallID != "" {
		if e.CallID != "full-test" {
			t.Fatal(e.CallID)
		}
		request.Control.CallID = r.call.CallID
	}
	out, err := r.intent.Apply(t.Context(), request)
	if err != nil {
		t.Fatal(out, err)
	}
	if e.Kind == "stop" && out.Decision.State == "stopped" {
		r.sweep(t)
	}
	return out
}
