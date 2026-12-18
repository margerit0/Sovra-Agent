package local

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/source/github"
	"sovra/internal/store"
)

// Input 只由宿主登记的来源给出。Target 和控制引用须来自原对话归属，不能猜最近一单。
type Input struct {
	Issue                       github.Issue
	Position, Target            int64
	CallID, PauseID, QuestionID string
}

func (*Input) UnmarshalJSON([]byte) error { return ErrDisabled }

type RoleSpec struct {
	Ref       string
	Choice    provider.SelectionInput
	Allowed   []provider.Route
	Quota     string
	SessionID string
	Observe   func(context.Context) (provider.Observation, error)
	Handle    func(context.Context, RoleCall) (RoleResult, error)
}

// RoleCall 的对象全部来自同一 App 的原账本。适配器没有自由选择目标或回复的入口。
type RoleCall struct {
	Ledger      *store.Store
	Session     *runner.Session
	Role        store.RoleSession
	Preparation store.Preparation
	Dispatch    store.Dispatch
	Assessment  store.Assessment
	Worker      *engine.Worker
	Workspace   *runner.Workspace
	Tools       *engine.ToolRoute
	Text        string
}

type RoleResult struct {
	Proposal store.Proposal
	Report   engine.Report
}

type ControlSpec struct {
	Name        string
	Credentials control.Credentials
	Bindings    *control.Bindings
	View        store.TicketView
	Baseline    func(int64) string
	Review      func(int64) engine.ResumePlan
	Settings    func(string, string) (store.Settings, bool)
	Signal      func(string) bool
	Devices     func(context.Context, string) (protocol.Device, bool)
}

// Host 是受信 Go 能力，不是可加载的 DTO。独立程序不提供默认 Host。
type Host struct {
	LedgerRef, SourceRef, ProjectRef, ControlRef string
	Location                                     store.Location
	Project                                      engine.Project
	Policy                                       domain.Policy
	Maintainer                                   domain.Principal
	RunnerID                                     string
	SessionRoot                                  runner.SessionRoot
	Launch                                       runner.ProcessLauncher
	Next                                         func(context.Context) (Input, error)
	Channel                                      engine.Channel
	Router, Worker                               RoleSpec
	Control                                      ControlSpec
	Isolated                                     bool
	Engine                                       *EngineHost
	Runner                                       *RunnerHost
}

func (*Host) UnmarshalJSON([]byte) error    { return ErrDisabled }
func (Host) Format(s fmt.State, _ rune)     { _, _ = io.WriteString(s, "local.Host") }
func (RoleCall) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "local.RoleCall") }

type Result struct {
	Outcome store.Outcome
	Control engine.IntentResult
}

type App struct {
	config     Config
	host       Host
	ledger     *store.Store
	scheduler  *engine.Scheduler
	runner     *runner.SessionSupervisor
	endpoint   *control.Endpoint
	control    sync.Mutex
	generation uint64
	context    context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	life       sync.RWMutex
	source     sync.Mutex
	issue      sync.Mutex
	closed     bool
	remote     *remoteWorkspace
}

func (*App) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "local.App") }

func copyProfile(p *provider.Profile) *provider.Profile {
	if p == nil {
		return nil
	}
	n := *p
	n.Routes = slices.Clone(p.Routes)
	if p.Forwarded != nil {
		flag := *p.Forwarded
		n.Forwarded = &flag
	}
	return &n
}

func copyRole(r RoleSpec) RoleSpec {
	r.Choice.Task = copyProfile(r.Choice.Task)
	r.Choice.RoleDefault = copyProfile(r.Choice.RoleDefault)
	r.Choice.External = copyProfile(r.Choice.External)
	r.Choice.Native = copyProfile(r.Choice.Native)
	r.Allowed = slices.Clone(r.Allowed)
	return r
}

func (h Host) validate(c Config) error {
	if c.Validate() != nil {
		return ErrConfig
	}
	if !h.Isolated || !h.Maintainer.Human() || h.Next == nil || h.Channel == nil || h.Launch == nil ||
		!h.Control.Bindings.Bound(h.Maintainer) || h.Control.Name == "" || h.Control.View == nil || !h.Control.Credentials.Isolated ||
		len(h.Control.Credentials.Certificate.Certificate) != 1 || h.Control.Credentials.Certificate.PrivateKey == nil ||
		c.LedgerRef != h.LedgerRef || c.SourceRef != h.SourceRef || c.ProjectRef != h.ProjectRef || c.ControlRef != h.ControlRef ||
		c.Repository != h.Project.Repository || c.Scope != h.Project.Scope || !h.Policy.Valid() ||
		h.Policy.Repository != c.Repository || h.Policy.Scope != c.Scope || !refPattern.MatchString(h.RunnerID) {
		return ErrDisabled
	}
	if _, ok := h.Channel.(interface {
		ReceiveInline(context.Context, engine.Message) (engine.Observation, error)
	}); !ok {
		return ErrDisabled
	}
	for _, item := range []struct {
		name   string
		config RoleConfig
		spec   RoleSpec
	}{{"router", c.Router, h.Router}, {"worker", c.Worker, h.Worker}} {
		r := item.spec
		if r.Ref != item.config.ConfigRef || r.Observe == nil || r.Handle == nil || r.Choice.Role != item.name ||
			r.Choice.RunnerID != h.RunnerID || r.Choice.Client != item.config.Client {
			return ErrDisabled
		}
		selected, err := provider.Select("local-validation", r.Choice, nil, nil)
		if err != nil || selected.Binding.Profile.ID != r.Ref || selected.Binding.Profile.Client != item.config.Client {
			return ErrDisabled
		}
	}
	return nil
}

// Open 先核对宿主，再取得唯一 Engine 锁。重开不覆盖已有规则、许可和并发修订。
func Open(ctx context.Context, c Config, h Host) (*App, error) {
	if h.Engine != nil || h.Runner != nil {
		return nil, ErrDisabled
	}
	return open(ctx, c, h, false, nil)
}

func open(ctx context.Context, c Config, h Host, cloud bool, remote *remoteWorkspace) (*App, error) {
	if err := h.validate(c); err != nil {
		return nil, err
	}
	h.Router, h.Worker = copyRole(h.Router), copyRole(h.Worker)
	h.Location.ExcludedRoots = slices.Clone(h.Location.ExcludedRoots)
	s, err := store.Open(ctx, h.Location)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = s.Close()
		}
	}()
	if _, err = s.SourceRevision(ctx, h.Policy); errors.Is(err, store.ErrNoPolicy) {
		_, err = s.SetPolicy(ctx, 0, h.Policy)
	}
	if err != nil && !errors.Is(err, protocol.ErrDenied) {
		return nil, err
	}
	if !s.Maintainer(ctx, h.Maintainer) {
		if err = s.SetControls(ctx, h.Maintainer, 0, nil); err != nil {
			return nil, ErrDisabled
		}
	}
	q, err := engine.NewScheduler(s, c.Slots)
	if err != nil {
		return nil, err
	}
	v, err := runner.NewSessionSupervisor(s, h.SessionRoot, h.Launch)
	if err != nil {
		return nil, err
	}
	api := control.Tickets{Scheduler: q, View: h.Control.View, Baseline: h.Control.Baseline,
		Review: h.Control.Review, Settings: h.Control.Settings, Signal: h.Control.Signal}
	routes := api.Routes()
	continuity := control.ContinuityAdmin{Deployment: engine.Deployment{Ledger: s, Cloud: cloud}, Maintainer: h.Maintainer.ID,
		View: h.Control.View, Devices: h.Control.Devices}
	for name, handler := range continuity.Routes() {
		routes[name] = handler
	}
	ep, err := control.Listen(h.Control.Name, h.Control.Credentials, h.Control.Bindings, routes)
	if err != nil {
		return nil, err
	}
	live, cancel := context.WithCancel(ctx)
	a := &App{config: c, host: h, ledger: s, scheduler: q, runner: v, endpoint: ep, generation: 1, context: live, cancel: cancel, done: make(chan struct{}), remote: remote}
	go func() {
		defer close(a.done)
		for live.Err() == nil {
			_ = ep.Serve(live)
			_ = ep.Close()
			a.control.Lock()
			a.endpoint = nil
			if live.Err() != nil {
				a.control.Unlock()
				return
			}
			// Windows 管道是单请求入口，完成后按同一身份重新建立下一接收窗口。
			// 不重发已收到的动作；重新监听失败时停止本次装配。
			next, err := control.Listen(h.Control.Name, h.Control.Credentials, h.Control.Bindings, routes)
			if err != nil {
				a.cancel()
				a.control.Unlock()
				return
			}
			ep, a.endpoint = next, next
			a.generation++
			a.control.Unlock()
		}
	}()
	success = true
	return a, nil
}

func (a *App) Ledger() *store.Store         { return a.ledger }
func (a *App) Scheduler() *engine.Scheduler { return a.scheduler }

// ControlGeneration 仅供宿主核对接收窗口，不是身份、提交或执行证明。
func (a *App) ControlGeneration() uint64 {
	a.control.Lock()
	defer a.control.Unlock()
	return a.generation
}

func (a *App) Close() error {
	a.cancel()
	a.control.Lock()
	ep := a.endpoint
	a.endpoint = nil
	a.control.Unlock()
	if ep != nil {
		_ = ep.Close()
	}
	a.life.Lock()
	defer a.life.Unlock()
	if a.closed {
		return nil
	}
	a.closed = true
	<-a.done
	return a.ledger.Close()
}

// Step 从固定来源取一条输入。控制不等待业务评估或模型，普通请求按源顺序串行。
func (a *App) Step(ctx context.Context) (Result, error) {
	a.life.RLock()
	defer a.life.RUnlock()
	if a.closed || a.context.Err() != nil {
		return Result{}, ErrDisabled
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.context, cancel)
	defer func() { stop(); cancel() }()
	input, err := a.next(ctx)
	if err != nil {
		return Result{}, err
	}
	event, id, err := a.register(ctx, input)
	if err != nil {
		return Result{}, err
	}
	if event.Kind == domain.Comment && input.Target > 0 {
		return a.intervene(ctx, input, event, id)
	}
	a.issue.Lock()
	defer a.issue.Unlock()
	return a.prepare(ctx, id, event)
}

func (a *App) next(ctx context.Context) (Input, error) {
	a.source.Lock()
	defer a.source.Unlock()
	return a.host.Next(ctx)
}

func (a *App) register(ctx context.Context, input Input) (domain.Event, int64, error) {
	event, err := input.Issue.Event()
	if err != nil || event.Key.Source != a.host.Policy.Source || event.Key.Repository != a.config.Repository || event.Scope != a.config.Scope || input.Position < 1 {
		return domain.Event{}, 0, protocol.ErrDenied
	}
	rec, err := a.ledger.Record(ctx, event, input.Position)
	if err != nil {
		return domain.Event{}, 0, err
	}
	return event, rec.ID, nil
}

func (a *App) intervene(ctx context.Context, input Input, event domain.Event, id int64) (Result, error) {
	by := domain.Principal{ID: event.AuthorID, Kind: event.AuthorKind, Verified: input.Issue.Author.Verified}
	visible, _ := a.host.Control.View(by, input.Target)
	c := domain.Control{Source: event.Key.Source, EventID: event.Key.EventID, Actor: by, Ticket: input.Target,
		Repository: event.Key.Repository, Thread: event.Thread, Visible: visible, CallID: input.CallID, PauseID: input.PauseID}
	if err := a.ledger.ControlVersions(ctx, &c); err != nil {
		return Result{}, err
	}
	r := engine.Intervention{Control: c, TriggerID: id, QuestionID: input.QuestionID, PauseID: input.PauseID}
	if a.host.Control.Baseline != nil {
		r.Baseline = a.host.Control.Baseline(input.Target)
	}
	if a.host.Control.Review != nil {
		r.Plan = a.host.Control.Review(input.Target)
	}
	controlled, err := (engine.Intent{Ledger: a.ledger, Scheduler: a.scheduler, Signal: a.host.Control.Signal}).Apply(ctx, r)
	return Result{Outcome: store.Outcome{TriggerID: id, TicketID: input.Target, State: "controlled"}, Control: controlled}, err
}

func (a *App) preparation(ctx context.Context, spec RoleSpec) (store.Preparation, error) {
	o, err := spec.Observe(ctx)
	if err != nil {
		return store.Preparation{}, err
	}
	return store.Preparation{Observation: &o, Allowed: slices.Clone(spec.Allowed), Quota: spec.Quota}, nil
}

func (a *App) role(ctx context.Context, spec RoleSpec, call RoleCall) (result RoleResult, err error) {
	u, err := a.ledger.Usage(ctx, call.Dispatch.Target.RequestID)
	if err != nil {
		return result, err
	}
	in := call.Preparation
	in.Target = call.Dispatch.Target
	position, err := a.ledger.PlaceRole(ctx, in, []store.RoleSite{{Device: a.host.RunnerID,
		Slots: a.config.Slots, Observation: in.Observation, Allowed: in.Allowed, Quota: in.Quota}}, "", time.Now())
	if err != nil {
		return result, err
	}
	if position.Reason != "" {
		return result, fmt.Errorf("%w: %s", store.ErrRoleUnknown, position.Reason)
	}
	if position.Device != a.host.RunnerID || position.Assignment != in.Assignment {
		return result, protocol.ErrDenied
	}
	call.Ledger = a.ledger
	call.Role = store.RoleSession{Request: u.Request, Assignment: call.Preparation.Assignment,
		ClientVersion: call.Preparation.Observation.ClientVersion, SessionID: spec.SessionID}
	options := runner.SessionOptions{Role: call.Role}
	if u.Request.Target.Role == "worker" {
		options.Worker, options.Workspace = call.Worker, call.Workspace
		if call.Tools != nil {
			options.Worker, options.Workspace = call.Tools, nil
		}
	}
	session, err := a.runner.Start(ctx, options)
	if err != nil {
		return result, err
	}
	call.Session = session
	defer func() {
		_ = session.Close()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_, wait := session.Wait(cleanup)
		err = errors.Join(err, wait)
	}()
	result, err = spec.Handle(ctx, call)
	if err != nil {
		return result, err
	}
	u, err = a.ledger.Usage(ctx, call.Dispatch.Target.RequestID)
	if err != nil {
		return result, err
	}
	if u.Delivery != "sent" || u.DeliveryProof.Ref != call.Dispatch.PreparationID || u.Business != "completed" || u.Frozen {
		return RoleResult{}, store.ErrRoleUnknown
	}
	call.Role.SessionID = session.Identity().SessionID
	if err = a.ledger.CheckRoleSession(ctx, call.Role, true); err != nil {
		return RoleResult{}, err
	}
	return result, nil
}

func (a *App) prepare(ctx context.Context, id int64, event domain.Event) (Result, error) {
	in, err := a.preparation(ctx, a.host.Router)
	if err != nil {
		return Result{}, err
	}
	request := "local-router-" + strconv.FormatInt(id, 10)
	if u, e := a.ledger.Usage(ctx, request); e == nil {
		in.Target = u.Request.Target
	} else if !errors.Is(e, sql.ErrNoRows) {
		return Result{}, e
	}
	eval := engine.ProviderEval{Ledger: a.ledger, Choice: a.host.Router.Choice, Preparation: in, RequestID: request, Text: event.Body}
	eval.Review = func(ctx context.Context, assessment store.Assessment, in store.Preparation, d store.Dispatch) (store.Proposal, error) {
		result, err := a.role(ctx, a.host.Router, RoleCall{Assessment: assessment, Preparation: in, Dispatch: d, Text: event.Body})
		return result.Proposal, err
	}
	o, err := eval.Eval(ctx, id)
	result := Result{Outcome: o}
	if err != nil || o.State != "accepted" {
		return result, err
	}
	router := engine.Router{Ledger: a.ledger}
	if err = router.Sync(ctx); err != nil {
		return result, err
	}
	pending, err := a.ledger.AwaitingAssignment(ctx, o.TicketID)
	if err != nil {
		return result, err
	}
	if !pending {
		return result, a.Flush(ctx, o.TicketID, time.Now())
	}
	replies, err := a.ledger.Replies(ctx, o.TicketID)
	if err != nil {
		return result, err
	}
	if len(replies) == 0 {
		return result, store.ErrThreadBusy
	}
	delivery := engine.Delivery{Router: router, Channel: a.host.Channel}
	sent, err := delivery.Deliver(ctx, replies[0].Key, time.Now())
	if err != nil {
		return result, err
	}
	if sent.State != "sent" {
		return result, store.ErrRoleUnknown
	}
	if source, ok := a.host.Channel.(interface {
		CheckWork(context.Context, store.Reply) error
	}); ok {
		if err = source.CheckWork(ctx, replies[0]); err != nil {
			return result, err
		}
	}
	original, err := a.ledger.WorkInput(ctx, o.TicketID, id)
	if err != nil || original != event || original.Strength != domain.Patch {
		return result, protocol.ErrDenied
	}
	p := a.host.Project
	var b *runner.Workspace
	var workspace protocol.Workspace
	if a.remote != nil {
		workspace = a.remote.ref
	} else {
		b, err = runner.Bind(ctx, p.Directory, p.Repository, p.Scope, p.Check)
		if err != nil {
			return result, err
		}
		workspace = b.Ref()
	}
	if err = a.scheduler.Enqueue(o.TicketID, workspace, domain.Placement{RunnerID: a.host.RunnerID, SessionRef: "local-worker-" + strconv.FormatInt(o.TicketID, 10)}); err != nil {
		return result, err
	}
	w, err := a.scheduler.Next(ctx)
	if err != nil {
		return result, err
	}
	if w == nil || w.Assignment().TicketID != o.TicketID {
		return result, store.ErrThreadBusy
	}
	var tools *engine.ToolRoute
	if a.remote != nil {
		tools, err = a.remote.open(ctx, a.ledger, w.Assignment())
		if err != nil {
			return result, err
		}
	}
	in, err = a.preparation(ctx, a.host.Worker)
	if err != nil {
		return result, err
	}
	in.Ref, in.Assignment = store.WorkRef{TicketID: o.TicketID}, w.Assignment()
	sel, err := a.ledger.Bind(ctx, in.Ref, a.host.Worker.Choice, in.Observation)
	if err != nil {
		return result, err
	}
	if sel.Binding.State != "bound" {
		return result, store.ErrRoleUnknown
	}
	fingerprint, err := provider.InputFingerprint(sel.Binding.Profile.Client, original.Body)
	if err != nil {
		return result, err
	}
	u, err := a.ledger.RecordUsageRequest(ctx, in.Ref, provider.UsageRequestInput{Role: "worker", RunnerID: a.host.RunnerID,
		BindingRevision: sel.Binding.Revision, RequestID: "local-worker-" + strconv.FormatInt(id, 10), OperationID: "proposal", Fingerprint: fingerprint})
	if err != nil {
		return result, err
	}
	in.Target = u.Target
	d, err := engine.Prepare(ctx, a.ledger, in, original.Body)
	if err != nil {
		return result, err
	}
	if d.Decision != "prepared" {
		return result, store.ErrRoleUnknown
	}
	worked, err := a.role(ctx, a.host.Worker, RoleCall{Preparation: in, Dispatch: d, Worker: w, Workspace: b, Tools: tools, Text: original.Body})
	if err != nil {
		return result, err
	}
	if worked.Report.Assignment != w.Assignment() {
		return result, protocol.ErrDenied
	}
	if tools != nil {
		err = router.SubmitTool(ctx, tools, worked.Report)
	} else {
		err = router.Submit(ctx, b, worked.Report)
	}
	if err != nil {
		return result, err
	}
	return result, a.Flush(ctx, o.TicketID, time.Now())
}

// Flush 只核对原回复，不要求工作区或角色可用，不重派原任务。
func (a *App) Flush(ctx context.Context, ticket int64, now time.Time) error {
	replies, err := a.ledger.Replies(ctx, ticket)
	if err != nil {
		return err
	}
	d := engine.Delivery{Router: engine.Router{Ledger: a.ledger}, Channel: a.host.Channel}
	for _, reply := range replies {
		if reply.State == "cancelled" {
			continue
		}
		if _, err = d.Deliver(ctx, reply.Key, now); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) Run(ctx context.Context) error {
	a.life.RLock()
	defer a.life.RUnlock()
	if a.closed || a.context.Err() != nil {
		return ErrDisabled
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.context, cancel)
	defer func() { stop(); cancel() }()
	// 来源先按顺序保存，再交给唯一业务消费者。控制在接收循环直接仲裁，
	// 不等模型、工作名额或队列。队列仅持有原事件引用，不复制工作或授权。
	type job struct {
		id    int64
		event domain.Event
	}
	var mu sync.Mutex
	var queue []job
	ended := false
	wake := make(chan struct{}, 1)
	done := make(chan error, 1)
	notify := func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	go func() {
		for {
			mu.Lock()
			if len(queue) == 0 {
				finished := ended
				mu.Unlock()
				if finished {
					done <- nil
					return
				}
				select {
				case <-wake:
					continue
				case <-ctx.Done():
					done <- ctx.Err()
					return
				}
			}
			item := queue[0]
			queue[0] = job{}
			queue = queue[1:]
			mu.Unlock()
			a.issue.Lock()
			_, err := a.prepare(ctx, item.id, item.event)
			a.issue.Unlock()
			if err != nil {
				cancel()
				done <- err
				return
			}
		}
	}()
	var first error
	for {
		input, err := a.next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			first = err
			cancel()
			break
		}
		event, id, err := a.register(ctx, input)
		if err != nil {
			first = err
			cancel()
			break
		}
		if event.Kind == domain.Comment && input.Target > 0 {
			if _, err = a.intervene(ctx, input, event, id); err != nil {
				first = err
				cancel()
				break
			}
			continue
		}
		mu.Lock()
		queue = append(queue, job{id, event})
		mu.Unlock()
		notify()
	}
	mu.Lock()
	ended = true
	mu.Unlock()
	notify()
	return errors.Join(first, <-done)
}
