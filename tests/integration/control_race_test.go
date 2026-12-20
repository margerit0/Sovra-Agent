package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 传输函数已返回，实际接收被推迟到撤权之后。
type delayedChannel struct {
	pending  func()
	received int
}

func (c *delayedChannel) Lookup(ctx context.Context, a engine.Address) (engine.Observation, error) {
	return engine.Observation{Address: a, Status: "not_visible", Allowed: true}, nil
}
func (c *delayedChannel) Send(ctx context.Context, m engine.Message) (engine.Observation, error) {
	c.pending = func() { c.received++ }
	return engine.Observation{}, context.DeadlineExceeded
}
func TestB08Unordered(t *testing.T) {
	_, s := setup(t)
	id, r := queued(t, s)
	must(t, s.SetControls(t.Context(), stopRequest(id).Actor, 0, nil))
	q, e := engine.NewScheduler(s, 1)
	must(t, e)
	api := control.Tickets{Scheduler: q, View: func(domain.Principal, int64) (bool, bool) { return true, false }}
	ch := &delayedChannel{}
	if _, err := (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: ch}).Deliver(t.Context(), r.Key, time.Now()); err != protocol.ErrDenied {
		t.Fatal(err)
	}
	runTicket(t, api, "owner", "stop 1", true, false)
	if ch.pending != nil {
		ch.pending()
	}
	if ch.received != 0 {
		t.Fatal("撤权后渠道实收", ch.received)
	}
}

func TestB08ConversationGate(t *testing.T) {
	_, s := setup(t)
	id, _ := queued(t, s)
	i := issue()
	i.Kind = domain.Comment
	i.EventID = "stop"
	i.Body = "永久停止这张工单"
	i.Scope = "wrong.json"
	trigger := record(t, s, i, 2).ID
	c := stopRequest(id)
	c.Actor.ID = i.Author.ID
	must(t, s.SetControls(t.Context(), c.Actor, 0, nil))
	c.Source = i.Source
	c.EventID = i.EventID
	c.Repository = i.Repository
	c.Thread = "42"
	c.Direct = false
	r, _ := (engine.Intent{Ledger: s}).Apply(t.Context(), engine.Intervention{TriggerID: trigger, Control: c})
	if r.Decision.State != "denied" {
		t.Fatal("范围不符的事件绕过 Gate", r.Decision)
	}
}

func TestB08LateChannel(t *testing.T) {
	loc, s := setup(t)
	id, r := queued(t, s)
	req := stopRequest(id)
	must(t, s.SetControls(t.Context(), req.Actor, 0, nil))
	ch := &orderedInbox{lose: true}
	deliver := func() string {
		state, _ := (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: ch}).Deliver(t.Context(), r.Key, time.Now().Add(time.Duration(ch.queries)*time.Hour))
		return state.State
	}
	if state := deliver(); state != "unknown" || len(ch.received) != 1 {
		t.Fatal(state, len(ch.received))
	}
	_, err := engine.Stop(t.Context(), s, req)
	must(t, err)
	must(t, s.Close())
	s = start(t, loc)
	ch.hidden = true
	if state := deliver(); state != "unknown" || ch.queries != 2 || len(ch.received) != 1 {
		t.Fatal(state, ch.queries, len(ch.received))
	}
	ch.hidden = false
	if state := deliver(); state != "sent" || ch.queries != 3 || len(ch.received) != 1 {
		t.Fatal("重开后未按原键补记实收", state, ch.queries, len(ch.received))
	}
}

type orderedInbox struct {
	lose, hidden bool
	before       func()
	queries      int
	received     []engine.Message
}

func (c *orderedInbox) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	c.queries++
	if c.before != nil {
		c.before()
	}
	if c.hidden {
		return engine.Observation{Address: a, Status: "not_visible", Allowed: true}, nil
	}
	for _, m := range c.received {
		if a == m.Address {
			return engine.Observation{Address: a, Status: "received", ReceiptID: "original"}, nil
		}
	}
	return engine.Observation{Address: a, Status: "absent", Allowed: true}, nil
}
func (c *orderedInbox) ReceiveInline(_ context.Context, m engine.Message) (engine.Observation, error) {
	c.received = append(c.received, m)
	if c.lose {
		return engine.Observation{}, context.DeadlineExceeded
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: "original"}, nil
}

// 在同一张工单上准备三份旧请求。工作区以文件内容为准，模型数固定接收方，
// 渠道记录收到的完整键。准备记录和发送方的返回值都不能充当接收证明。
type controlJourney struct {
	x         *exitCase
	api       control.Tickets
	dir       string
	worker    *engine.Worker
	workspace *runner.Workspace
	edit      protocol.Receipt
	dispatch  store.Dispatch
	model     *runner.ModelExit
	channel   *orderedInbox
	reply     store.Reply
}

func newControlJourney(t *testing.T) *controlJourney {
	return newControlJourneyBilling(t, "subscription")
}

func newControlJourneyBilling(t *testing.T, billing string) *controlJourney {
	t.Helper()
	ctx := t.Context()
	loc, s := setup(t)
	id, r := queued(t, s)
	must(t, s.SetControls(ctx, stopRequest(id).Actor, 0, nil))
	q, err := engine.NewScheduler(s, 1)
	must(t, err)
	j := &controlJourney{dir: sampleRepo(t), reply: r, channel: &orderedInbox{}, api: control.Tickets{Scheduler: q, View: func(domain.Principal, int64) (bool, bool) { return true, false }}}
	j.workspace, err = runner.Bind(ctx, j.dir, issue().Repository, issue().Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, err)
	j.worker, err = engine.Assign(ctx, s, id, j.workspace.Ref())
	must(t, err)
	read, err := j.worker.Tool(ctx, j.workspace, "read", protocol.Read, j.workspace.Ref().Base, "")
	must(t, err)
	call, err := j.worker.Plan(ctx, protocol.Operation{ID: "edit", Action: protocol.Edit, Expected: read.Version, Parameter: runner.Digest([]byte("Sign in"))})
	must(t, err)
	j.edit, err = j.worker.Claim(ctx, "edit-message", call)
	must(t, err)
	x := &exitCase{s: s, loc: loc, p: policy()}
	x.in.Ref = store.WorkRef{TriggerID: 1, TicketID: id}
	x.in.Assignment = j.worker.Assignment()
	x.bind(t, "worker", billing, "req", "codex")
	if billing == "metered" {
		x.paid(t)
	}
	j.x = x
	j.dispatch = x.run(t, "prepared", "")
	j.model = x.exit(nil, x.profile.Routes[0])
	return j
}
func (j *controlJourney) message(t *testing.T, body string) engine.Intervention {
	return j.messageID(t, body, "intervene")
}

func (j *controlJourney) messageID(t *testing.T, body, eventID string) engine.Intervention {
	return j.messageAt(t, body, eventID, 2)
}

func (j *controlJourney) messageAt(t *testing.T, body, eventID string, position int64) engine.Intervention {
	i := issue()
	i.Kind = domain.Comment
	i.EventID = eventID
	i.Body = body
	i.Author.ID = "owner"
	c := stopRequest(1)
	c.Direct = false
	c.Source = i.Source
	c.Repository = i.Repository
	c.Thread = "42"
	c.EventID = i.EventID
	return engine.Intervention{TriggerID: record(t, j.x.s, i, position).ID, Control: c}
}
func (j *controlJourney) start(ctx context.Context) {
	_, _ = j.workspace.Run(ctx, j.worker, j.edit, "Sign in")
	_, _ = engine.Send(ctx, j.x.s, j.dispatch, j.model)
	_, _ = (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: j.channel}).Deliver(ctx, j.reply.Key, time.Now())
}
func (j *controlJourney) check(t *testing.T, want int) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(j.dir, issue().Scope))
	must(t, err)
	expected := original
	if want == 1 {
		expected = strings.Replace(original, "Sing in", "Sign in", 1)
	}
	if string(data) != expected || j.model.Count() != int64(want) || len(j.channel.received) != want {
		t.Fatalf("want %d, workspace=%q model=%d channel=%d", want, data, j.model.Count(), len(j.channel.received))
	}
	if want == 1 && (j.model.Last() != j.dispatch.Target || j.channel.received[0].Address.Key != j.reply.Key) {
		t.Fatal("接收目标不符")
	}
	t.Logf("工作区 %q 模型 %d 渠道 %d", data, j.model.Count(), len(j.channel.received))
}
func TestB08Order(t *testing.T) {
	// A、B 是同一条暂停消息的两次投递，X 为三个已准备出口，S 为本机永久停止。
	var visit func(string, string)
	visit = func(prefix, remaining string) {
		if remaining != "" {
			for k := range remaining {
				visit(prefix+remaining[k:k+1], remaining[:k]+remaining[k+1:])
			}
			return
		}
		t.Run(prefix, func(t *testing.T) {
			j := newControlJourney(t)
			msg := j.message(t, "停一下")
			ctx := t.Context()
			for _, step := range prefix {
				switch step {
				case 'A', 'B':
					_, err := (engine.Intent{Ledger: j.x.s}).Apply(ctx, msg)
					must(t, err)
				case 'S':
					runTicket(t, j.api, "owner", "stop 1", true, false)
				case 'X':
					j.start(ctx)
				}
			}
			want := 0
			if prefix[0] == 'X' {
				want = 1
			}
			j.check(t, want)
			db := inspect(t, j.x.loc)
			count(t, db, "tickets WHERE phase='stopped'", 1)
			count(t, db, "control_events WHERE decision='stopped'", 1)
			count(t, db, "control_events WHERE event_id='intervene'", 1)
			pauses := 1
			if strings.IndexByte(prefix, 'S') < strings.IndexAny(prefix, "AB") {
				pauses = 0
			}
			count(t, db, "pauses", pauses)
			count(t, db, "questions", pauses)
			j.start(ctx)
			j.check(t, want)
		})
	}
	visit("", "ABXS")
}

// 在工具登记后、模型意图提交后和渠道查询期间同时挂起。撤权提交后
// 再放行三个调用栈，使旧许可和已经构造的参数都必须经过最后一次复核。
type heldEdit struct {
	*engine.Worker
	before func()
}

func (h heldEdit) Execute(ctx context.Context, r protocol.Receipt, effect func() (string, error)) error {
	h.before()
	return h.Worker.Execute(ctx, r, effect)
}

func (j *controlJourney) stopFromThread(t *testing.T) {
	msg := j.message(t, "永久停止这张工单")
	for range 2 {
		r, err := (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), msg)
		must(t, err)
		if r.Decision.State != "stopped" {
			t.Fatal(r.Decision)
		}
	}
	db := inspect(t, j.x.loc)
	count(t, db, "evals WHERE reason='stop' AND status='committed'", 1)
	count(t, db, "control_events WHERE decision='stopped'", 1)
	count(t, db, "mandates WHERE status='withdrawn'", 1)
}

func TestB08BeforeFinalCheck(t *testing.T) {
	j := newControlJourney(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	ready := make(chan struct{}, 3)
	release := make(chan struct{})
	hold := func() {
		ready <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	j.channel.before = hold
	j.model = j.x.exit(hold, j.x.profile.Routes[0])
	wg.Go(func() { _, _ = j.workspace.Run(ctx, heldEdit{j.worker, hold}, j.edit, "Sign in") })
	wg.Go(func() { _, _ = engine.Send(ctx, j.x.s, j.dispatch, j.model) })
	wg.Go(func() {
		_, _ = (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: j.channel}).Deliver(ctx, j.reply.Key, time.Now())
	})
	defer func() { cancel(); wg.Wait() }()
	for range 3 {
		select {
		case <-ready:
		case <-ctx.Done():
			t.Fatal("三个出口未到屏障")
		}
	}
	j.stopFromThread(t)
	close(release)
	wg.Wait()
	must(t, ctx.Err())
	j.check(t, 0)
}

func TestB08AfterFinalCheck(t *testing.T) {
	j := newControlJourney(t)
	ctx := t.Context()
	db := j.x.db(t)
	// 三端实收后截断本地回执提交。停止、重开和旧调用均不能重做。
	_, err := db.Exec(`CREATE TRIGGER lost_edit BEFORE UPDATE ON tool_calls WHEN new.action='edit' AND new.state='completed' BEGIN SELECT RAISE(ABORT,'lost'); END;
 CREATE TRIGGER lost_model BEFORE UPDATE ON provider_sends WHEN new.state='sent' BEGIN SELECT RAISE(ABORT,'lost'); END;
 CREATE TRIGGER lost_channel BEFORE UPDATE ON outbox WHEN new.state='sent' BEGIN SELECT RAISE(ABORT,'lost'); END;`)
	must(t, err)
	j.start(ctx)
	j.check(t, 1)
	count(t, db, "tool_calls WHERE state='dispatching'", 1)
	count(t, db, "provider_sends WHERE state='sending'", 1)
	count(t, db, "outbox WHERE state='sending'", 1)
	_, err = db.Exec("DROP TRIGGER lost_edit; DROP TRIGGER lost_model; DROP TRIGGER lost_channel")
	must(t, err)
	must(t, db.Close())
	j.stopFromThread(t)
	must(t, j.x.s.Close())
	j.x.s = start(t, j.x.loc)
	if err = j.x.s.DispatchLocal(ctx, j.edit, func() (string, error) { t.Fatal("重复写入"); return "", nil }); err == nil {
		t.Fatal("放行旧调用")
	}
	_, _ = engine.Send(ctx, j.x.s, j.dispatch, j.model)
	_, err = j.x.s.ReconcileUsage(ctx, "req", deliveryFact(j.dispatch, "sent", j.dispatch.PreparationID))
	must(t, err)
	d, err := (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: j.channel}).Deliver(ctx, j.reply.Key, time.Now().Add(time.Hour))
	must(t, err)
	if d.State != "sent" {
		t.Fatal(d.State)
	}
	db = inspect(t, j.x.loc)
	count(t, db, "tickets WHERE phase='stopped'", 1)
	count(t, db, "tool_calls WHERE state='unknown'", 1)
	count(t, db, "provider_sends WHERE state='sent'", 1)
	j.check(t, 1)
}
