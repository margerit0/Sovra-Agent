package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

const roleText = "修复登录"

func rolePreparation(h bridgeHarness) store.Preparation {
	r := h.role.Request
	_, o := bindingFixture(r.Target.ProfileID)
	o.Client, o.ClientVersion = r.Target.Client, h.role.ClientVersion
	return store.Preparation{Ref: store.WorkRef{TicketID: h.w.Assignment().TicketID}, Target: r.Target, Assignment: h.role.Assignment, Observation: &o, Allowed: r.Binding.Profile.Routes, Quota: "available"}
}

func TestB07RoleExit(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"valid", "unapproved", "disabled", "stop"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				h := bridgeSetup(t, client, "worker", "")
				in := rolePreparation(h)
				d, err := engine.Prepare(ctx, h.s, in, roleText)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				session := bridgeStart(t, h, bridgeInit(), false)
				route := in.Allowed[0]
				if mode == "unapproved" {
					route.AccountRef = "other"
				}
				exit := runner.NewSyntheticModelExit(route, func() (store.Preparation, string) {
					if mode == "stop" {
						must(t, h.s.Revoke(ctx, in.Ref.TicketID))
					}
					return in, roleText
				})
				if mode == "disabled" {
					exit = nil
				}
				must(t, session.Stream().Send(ctx, []byte(`{"fixture_accept":true}`)))
				role, err := runner.OpenSyntheticRole(ctx, session, in.Observation)
				must(t, err)
				result, err := role.Dispatch(ctx, d, exit)
				if mode != "valid" {
					if err == nil && result.State != "not_sent" {
						t.Fatal(result)
					}
					if exit != nil && exit.Count() != 0 {
						t.Fatal("错误接收方")
					}
					// 同一有序管道回显后再检查收件计数。
					must(t, session.Stream().Send(ctx, []byte(`{"echo":"barrier"}`)))
					_, err = session.Stream().Receive(ctx)
					must(t, err)
					if _, err = os.Stat(filepath.Join(session.Directory(), "input-count")); !os.IsNotExist(err) {
						t.Fatal("未获准角色收到输入")
					}
					return
				}
				must(t, err)
				if result.State != "sent" || role.Receipt(ctx, d.Target) == nil {
					t.Fatal("把写入当成协议送达", result)
				}
				_, err = role.Receive(ctx)
				must(t, err)
				must(t, role.Receipt(ctx, d.Target))
				count := bridgeAwait(t, session.Directory(), "input-count")
				u, err := role.Reconcile(ctx, d.Target, nil)
				must(t, err)
				if count != "1" || exit.Count() != 1 || u.Delivery != "sent" || u.Business != "unknown" || u.State != "pending" {
					t.Fatalf("协议实收 %s，固定接收方 %d，发送 %s，业务 %s，用量 %s", count, exit.Count(), u.Delivery, u.Business, u.State)
				}
			})
		}
	}
}

func roleChoice(client, role string) (provider.SelectionInput, *provider.Observation) {
	choice, o := bindingFixture(role + "-profile")
	if client == "claude" {
		choice, o = claudeItBinding(role + "-profile")
	}
	choice.Role, choice.Client = role, client
	return choice, &o
}
func playRole(t *testing.T, h bridgeHarness, in store.Preparation, d store.Dispatch, text string) (*runner.Session, *runner.SyntheticRole, *runner.ModelExit) {
	t.Helper()
	ctx := t.Context()
	session := bridgeStart(t, h, bridgeInit(), false)
	must(t, session.Stream().Send(ctx, []byte(`{"fixture_accept":true}`)))
	role, err := runner.OpenSyntheticRole(ctx, session, in.Observation)
	must(t, err)
	exit := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { return in, text })
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _, _ = role.Dispatch(ctx, d, exit) })
	}
	wg.Wait()
	if exit.Count() != 1 || exit.Last() != d.Target {
		t.Fatal("实际接收方或次数不符", exit.Count())
	}
	_, err = role.Receive(ctx)
	must(t, err)
	must(t, role.Receipt(ctx, d.Target))
	if got := bridgeAwait(t, session.Directory(), "input-count"); got != "1" {
		t.Fatal(got)
	}
	return session, role, exit
}

func TestB07RoleJourney(t *testing.T) {
	for _, router := range []string{"codex", "claude"} {
		for _, worker := range []string{"codex", "claude"} {
			t.Run(router+"-"+worker, func(t *testing.T) {
				ctx := t.Context()
				loc, s := setup(t)
				root, err := runner.AllowSessionRoot(filepath.Join(t.TempDir(), "roles"))
				must(t, err)
				h := bridgeHarness{loc: loc, s: s, root: root}
				trigger := record(t, s, issue(), 1).ID
				choice, obs := roleChoice(router, "router")
				eval := engine.ProviderEval{Ledger: s, Choice: choice, RequestID: "assess", Text: roleText, Preparation: store.Preparation{Observation: obs, Allowed: obs.PossibleRoutes, Quota: "available"}}
				eval.Review = func(ctx context.Context, a store.Assessment, in store.Preparation, d store.Dispatch) (store.Proposal, error) {
					u, err := s.Usage(ctx, "assess")
					must(t, err)
					h.role = store.RoleSession{Request: u.Request, ClientVersion: obs.ClientVersion}
					if router == "claude" {
						h.role.SessionID = claudeItSession
					}
					routerSession, r, _ := playRole(t, h, in, d, roleText)
					u, err = r.Reconcile(ctx, d.Target, nil)
					must(t, err)
					if u.Business != "unknown" || u.State != "pending" {
						t.Fatal(u)
					}
					_, err = r.Reconcile(ctx, d.Target, &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "decision", Ref: "suggestion", Time: time.Now(), Kind: "result", Business: "completed"})
					must(t, err)
					must(t, routerSession.Close())
					_, err = routerSession.Wait(ctx)
					must(t, err)
					return allow(ctx, a)
				}
				o, err := eval.Eval(ctx, trigger)
				must(t, err)
				if o.TicketID == 0 {
					t.Fatal(o)
				}
				h.workspace = bound(t, sampleRepo(t))
				q, err := engine.NewScheduler(s, 1)
				must(t, err)
				must(t, q.Enqueue(o.TicketID, h.workspace.Ref(), domain.Placement{RunnerID: "local-1", SessionRef: "logical-worker"}))
				h.w, err = q.Next(ctx)
				must(t, err)
				follow := change(t, s)
				ref := store.WorkRef{TicketID: o.TicketID}
				choice, obs = roleChoice(worker, "worker")
				_, err = s.Bind(ctx, ref, choice, obs)
				must(t, err)
				text := "停全量测试，只跑登录模块"
				fp, err := provider.InputFingerprint(worker, text)
				must(t, err)
				req, err := s.RecordUsageRequest(ctx, ref, provider.UsageRequestInput{Role: "worker", RunnerID: "local-1", BindingRevision: 1, RequestID: "follow", OperationID: runner.RoleInputOperation(1, follow.TriggerID), Fingerprint: fp})
				must(t, err)
				h.role = store.RoleSession{Request: req, Assignment: h.w.Assignment(), ClientVersion: obs.ClientVersion}
				if worker == "claude" {
					h.role.SessionID = "33333333-3333-4333-8333-333333333333"
				}
				in := rolePreparation(h)
				d, err := engine.Prepare(ctx, s, in, text)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				session, r, exit := playRole(t, h, in, d, text)
				h.role.SessionID = session.Identity().SessionID
				input := runner.RoleInput{Context: ctx, Ledger: s, Role: h.role}
				_, err = h.w.DeliverInput(ctx, 1, time.Now(), input)
				must(t, err)
				cp, err := s.WorkerCheckpoint(ctx, o.TicketID)
				must(t, err)
				if cp.Cursor != 0 || cp.Progress != "" {
					t.Fatal("送达推进处理", cp)
				}
				must(t, h.w.Progress(ctx, store.Progress{Position: 1, TriggerID: follow.TriggerID, Ref: "reviewed", Pending: "login"}))
				cp, err = s.WorkerCheckpoint(ctx, o.TicketID)
				must(t, err)
				if cp.Cursor != 1 || cp.Pending != "login" {
					t.Fatal(cp)
				}
				e := &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "invoice", Ref: "worker", Time: time.Now(), Kind: "usage", Scope: "request", ActualRoute: &in.Allowed[0]}
				for range 2 {
					u, err := r.Reconcile(ctx, d.Target, e)
					must(t, err)
					if u.SourceState != "verified" || u.Business != "unknown" || u.Amount != nil {
						t.Fatal(u)
					}
				}
				routerUsage, err := s.Usage(ctx, "assess")
				must(t, err)
				if routerUsage.SourceState != "pending" || routerUsage.Business != "completed" || exit.Count() != 1 {
					t.Fatal(routerUsage, exit.Count())
				}
				bad := in.Allowed[0]
				bad.AccountRef = "wrong"
				e.ID, e.ActualRoute = "contradiction", &bad
				u, err := r.Reconcile(ctx, d.Target, e)
				must(t, err)
				if !u.Frozen || r.Receipt(ctx, d.Target) == nil {
					t.Fatal(u)
				}
				_, err = s.RecordUsageRequest(ctx, ref, provider.UsageRequestInput{Role: "worker", RunnerID: "local-1", BindingRevision: 1, RequestID: "later", OperationID: "later", Fingerprint: fp})
				if err == nil {
					t.Fatal("冻结后仍能新增请求")
				}
			})
		}
	}
}

func TestB07RoleUnknown(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			ctx := t.Context()
			h := bridgeSetup(t, client, "worker", "")
			in := rolePreparation(h)
			d, err := engine.Prepare(ctx, h.s, in, roleText)
			must(t, err)
			first := bridgeStart(t, h, bridgeInit(), false)
			r, err := runner.OpenSyntheticRole(ctx, first, in.Observation)
			must(t, err)
			exit := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
			result, err := r.Dispatch(ctx, d, exit)
			must(t, err)
			if result.State != "sent" || bridgeAwait(t, first.Directory(), "input-count") != "1" || r.Receipt(ctx, d.Target) == nil {
				t.Fatal(result)
			}
			h.role.SessionID = first.Identity().SessionID
			must(t, first.Close())
			_, err = first.Wait(ctx)
			must(t, err)
			h.role.Resume = true
			second := bridgeStart(t, h, bridgeInit(), false)
			resumed, err := runner.OpenSyntheticRole(ctx, second, in.Observation)
			must(t, err)
			if _, err = resumed.Dispatch(ctx, d, exit); err == nil || exit.Count() != 1 || resumed.Receipt(ctx, d.Target) == nil {
				t.Fatal("未明回执重发或误确认")
			}
			must(t, second.Close())
			_, err = second.Wait(ctx)
			must(t, err)
			must(t, h.s.Close())
			s := start(t, h.loc)
			u, err := s.Usage(ctx, d.Target.RequestID)
			must(t, err)
			if u.Delivery != "sent" || u.Business != "unknown" || u.State != "pending" {
				t.Fatal(u)
			}
		})
	}
}

func TestB07RolePaidBarrier(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, before := range []bool{true, false} {
			name := "late"
			if before {
				name = "revoked"
			}
			t.Run(client+"/"+name, func(t *testing.T) {
				// 只验证原会话的费用撤权与迟到顺序；使用同一合成时钟，
				// 许可生效前拒绝保留为独立反例，生产时间校验不变。
				synctest.Test(t, func(t *testing.T) {
					ctx := t.Context()
					x := exitWork(t, "router", "metered", domain.Patch, client)
					x.paid(t)
					u, err := x.s.Usage(ctx, "req")
					must(t, err)
					root, err := runner.AllowSessionRoot(filepath.Join(t.TempDir(), "roles"))
					must(t, err)
					h := bridgeHarness{s: x.s, loc: x.loc, root: root, role: store.RoleSession{Request: u.Request, ClientVersion: provider.CodexProtocolVersion}}
					if client == "claude" {
						h.role.ClientVersion = provider.ClaudeProtocolVersion
						h.role.SessionID = claudeItSession
					}
					x.in.Observation.ClientVersion = h.role.ClientVersion
					d := x.run(t, "prepared", "")
					session := bridgeStart(t, h, bridgeInit(), false)
					must(t, session.Stream().Send(ctx, []byte(`{"fixture_accept":true}`)))
					r, err := runner.OpenSyntheticRole(ctx, session, x.in.Observation)
					must(t, err)
					exit := x.exit(func() {
						if before {
							x.revoke(t)
						}
					}, x.in.Allowed[0])
					result, err := r.Dispatch(ctx, d, exit)
					must(t, err)
					if before {
						if result.State != "not_sent" || exit.Count() != 0 || result.Reason != "grant_denied" {
							t.Fatal(result)
						}
						must(t, session.Stream().Send(ctx, []byte(`{"echo":"barrier"}`)))
						_, err = session.Stream().Receive(ctx)
						must(t, err)
						if _, err = os.Stat(filepath.Join(session.Directory(), "input-count")); !os.IsNotExist(err) {
							t.Fatal("撤权后收到输入")
						}
						return
					}
					if result.State != "sent" || exit.Count() != 1 {
						t.Fatal(result)
					}
					x.revoke(t)
					_, err = r.Receive(ctx)
					must(t, err)
					// 池内两个账户都获准，迟到账单若指向另一账户也不能核销。
					e := &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "cost", Ref: "invoice", Time: time.Now(), Kind: "usage", Scope: "request", ActualRoute: &x.in.Allowed[1], Amount: &provider.UsageAmount{Units: 97, Currency: "USD", Precision: 2, Basis: "settled"}}
					for range 2 {
						u, err = r.Reconcile(ctx, d.Target, e)
						must(t, err)
					}
					if !u.Frozen || u.SourceState != "mismatch" || exit.Count() != 1 {
						t.Fatal(u)
					}
					exitCount(t, x.db(t), "SELECT actual FROM provider_charges WHERE hold IS NULL", 97)
				})
			})
		}
	}
}

func TestB07RoleSwitchOnce(t *testing.T) {
	ctx := t.Context()
	h := bridgeSetup(t, "codex", "worker", "")
	in := rolePreparation(h)
	d, err := engine.Prepare(ctx, h.s, in, roleText)
	must(t, err)
	steps := append(bridgeInit(), bridgeStep{Gate: "accepted"}, bridgeOperation(1, "read-once", protocol.Read, h.workspace.Ref().Base, ""))
	open := func(in store.Preparation, d store.Dispatch) (*runner.Session, *runner.SyntheticRole, string) {
		session := bridgeStart(t, h, steps, false)
		must(t, session.Stream().Send(ctx, []byte(`{"fixture_accept":true}`)))
		role, err := runner.OpenSyntheticRole(ctx, session, in.Observation)
		must(t, err)
		out := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
		result, err := role.Dispatch(ctx, d, out)
		must(t, err)
		if result.State != "sent" || out.Count() != 1 {
			t.Fatal(result)
		}
		_, err = role.Receive(ctx)
		must(t, err)
		must(t, role.Receipt(ctx, d.Target))
		must(t, os.WriteFile(filepath.Join(session.Directory(), "accepted"), []byte("go"), 0600))
		return session, role, bridgeAwait(t, session.Directory(), "step-3")
	}
	first, old, call := open(in, d)
	if call == "" {
		t.Fatal("原工具未登记")
	}
	_, err = first.Bridge().Execute(ctx, call)
	must(t, err)
	must(t, first.Close())
	_, err = first.Wait(ctx)
	must(t, err)
	p := switchProfile("claude", "subscription")
	target := switchChange(&exitCase{in: in}, "switch", "worker", p)
	target.Target.RunnerID = "local-1"
	obs := switchObservation(p)
	obs.RunnerID = "local-1"
	obs.ClientVersion = provider.ClaudeProtocolVersion
	switched, err := engine.Switch(exitManager(t), h.s, target, func(context.Context) (store.SwitchCheck, error) {
		obs.ObservedAt = time.Now()
		return store.SwitchCheck{Observation: obs, Quota: "available"}, nil
	})
	must(t, err)
	switchBound(t, switched, p)
	req, err := h.s.RecordUsageRequest(ctx, in.Ref, provider.UsageRequestInput{Role: "worker", RunnerID: "local-1", BindingRevision: 2, RequestID: "new", OperationID: "handoff", Fingerprint: provider.ClaudeInputFingerprint(roleText)})
	must(t, err)
	h.role = store.RoleSession{Assignment: in.Assignment, Request: req, SessionID: claudeItSession, ClientVersion: obs.ClientVersion}
	in.Target, in.Allowed, in.Observation = req.Target, p.Routes, obs
	next, err := engine.Prepare(ctx, h.s, in, roleText)
	must(t, err)
	second, _, again := open(in, next)
	if again != "" && again != call {
		t.Fatal("改选重建工具", again)
	}
	if _, err = second.Bridge().Execute(ctx, call); err == nil {
		t.Fatal("改选重跑工具")
	}
	if first.Bridge().Stats().Executed != 1 || second.Bridge().Stats().Executed != 0 {
		t.Fatal(first.Bridge().Stats(), second.Bridge().Stats())
	}
	count(t, inspect(t, h.loc), "tool_calls WHERE state='completed'", 1)
	count(t, inspect(t, h.loc), "local_receipts WHERE state='completed'", 1)
	e := &provider.UsageEvidence{Target: d.Target, Trusted: true, Source: "audit", ID: "old", Ref: "old", Time: time.Now(), Kind: "usage", Scope: "request", ActualRoute: &d.Observed.PossibleRoutes[0]}
	u, err := old.Reconcile(ctx, d.Target, e)
	must(t, err)
	current, err := h.s.Usage(ctx, "new")
	must(t, err)
	if u.SourceState != "verified" || current.SourceState != "pending" || current.Request.Target.BindingRevision != 2 {
		t.Fatal(u, current)
	}
}
