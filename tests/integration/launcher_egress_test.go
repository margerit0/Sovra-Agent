package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestLauncherEgressCheckCannotReceiveBusiness(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "")
			var launches atomic.Int32
			launch := launcherPurpose(t, h, bridgeLauncher(t, bridgeInit(), false, &launches), runner.LaunchIdentity, nil)
			v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			must(t, err)
			bridgeCleanup(t, s)
			report, err := s.ReadIdentity(t.Context())
			must(t, err)
			if !report.Confirmed || report.Route != h.role.Request.Binding.Profile.Routes[0] {
				t.Fatal(report)
			}
			peer := b16FinalPeer(t, "", "")
			if _, err := runner.NewRunModelExit(t.Context(), s, report.Route, func() (store.Preparation, string) {
				t.Fatal("身份检查执行业务观测")
				return store.Preparation{}, ""
			}); err == nil {
				t.Fatal("身份检查产生业务出口")
			}
			frame := `{"id":1,"method":"turn/start","params":{"input":[{"type":"text","text":"synthetic-business"}]}}`
			if client == "claude" {
				frame = `{"type":"user","message":{"role":"user","content":"synthetic-business"}}`
			}
			err = s.Stream().Send(t.Context(), []byte(frame))
			if err == nil {
				got := bridgeAwait(t, s.Directory(), "input-count")
				t.Fatal("检查阶段实收业务输入", got)
			}
			if _, err := os.Stat(filepath.Join(s.Directory(), "input-count")); !os.IsNotExist(err) {
				t.Fatal("检查阶段模型收到内容", err)
			}
			peer.count(t, "model", 0, "")
		})
	}
}

func TestLauncherEgressNoAccountAndUncontrolledStartup(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"no-account", "identity-conflict", "retry", "fallback", "proxy"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				delivery := ""
				if mode == "no-account" {
					delivery = "accepted"
				}
				h := bridgeSetup(t, client, "worker", delivery)
				var launches atomic.Int32
				purpose := runner.LaunchBusiness
				if mode == "no-account" {
					purpose = runner.LaunchNoAccount
				}
				steps := bridgeInit()
				if mode == "no-account" {
					steps = append(steps, bridgeOperation(1, "check-forged-tool", protocol.Read, h.workspace.Ref().Base, ""))
				}
				launch := launcherPurpose(t, h, bridgeLauncher(t, steps, false, &launches), purpose, func(e *runner.ProcessEvidence) {
					switch mode {
					case "identity-conflict":
						e.Egress.IdentityConfirmed = false
					case "retry":
						e.Egress.RetryControlled = false
					case "fallback":
						e.Egress.FallbackControlled = false
					case "proxy":
						e.Egress.ProxyControlled = false
					}
				})
				peer := b16FinalPeer(t, "", "")
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				if mode != "no-account" {
					if s != nil || !errors.Is(err, runner.ErrSessionDisabled) {
						t.Fatal("不可约束运行仍开放输入", err)
					}
					var failure *runner.LaunchError
					if !errors.As(err, &failure) {
						t.Fatal(err)
					}
					deadline := time.Now().Add(5 * time.Second)
					for failure.Diagnostic().Cleanup != "confirmed" && time.Now().Before(deadline) {
						time.Sleep(5 * time.Millisecond)
					}
					if failure.Diagnostic().Cleanup != "confirmed" {
						t.Fatal("不可控启动未取原退出", failure.Diagnostic())
					}
				} else {
					must(t, err)
					bridgeCleanup(t, s)
					frame := `{"id":1,"method":"initialize","params":{}}`
					if client == "claude" {
						frame = `{"type":"control_request","request_id":"check","request":{"subtype":"initialize"}}`
					}
					must(t, s.Stream().Send(t.Context(), []byte(frame)))
					_, err = s.Stream().Receive(t.Context())
					must(t, err)
					bridgeAwait(t, s.Directory(), "step-2")
					if s.Bridge().Stats().Registered != 0 {
						t.Fatal("检查进程复用了历史输入工具许可")
					}
					if _, err = s.ReadIdentity(t.Context()); !errors.Is(err, runner.ErrSessionDisabled) {
						t.Fatal("无账号检查提升为身份准入", err)
					}
					if _, err = runner.NewRunModelExit(t.Context(), s, h.role.Request.Binding.Profile.Routes[0], func() (store.Preparation, string) {
						t.Fatal("无账号执行了业务观测")
						return store.Preparation{}, ""
					}); err == nil {
						t.Fatal("无账号生成业务出口")
					}
					if _, err = os.Stat(filepath.Join(s.Directory(), "input-count")); !os.IsNotExist(err) {
						t.Fatal("无账号阶段模型实收", err)
					}
				}
				peer.count(t, "model", 0, "")
				count(t, inspect(t, h.loc), "tool_calls", 0)
			})
		}
	}
}

func TestLauncherEgressBusinessOnceAndUnknown(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"valid", "received"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				in := rolePreparation(h)
				d, err := engine.Prepare(t.Context(), h.s, in, roleText)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				var launches atomic.Int32
				v, err := runner.NewSessionSupervisor(h.s, h.root, launcherOriginal(t, h, bridgeLauncher(t, bridgeInit(), false, &launches), nil))
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				must(t, s.Stream().Send(t.Context(), []byte(`{"fixture_accept":true}`)))
				role, err := runner.OpenRole(t.Context(), s, in.Observation)
				must(t, err)
				peerMode := ""
				if mode == "received" {
					peerMode = mode
				}
				peer := b16FinalPeer(t, peerMode, "")
				out, err := runner.NewRunModelExit(t.Context(), s, in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
				must(t, err)
				must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
				r, err := role.Dispatch(t.Context(), d, out)
				if mode == "valid" {
					must(t, err)
					if r.State != "sent" || out.Count() != 1 {
						t.Fatal(r, out.Count())
					}
					_, err = role.Receive(t.Context())
					must(t, err)
					must(t, role.Receipt(t.Context(), d.Target))
					if bridgeAwait(t, s.Directory(), "input-count") != "1" {
						t.Fatal("原角色协议输入不是一次")
					}
				} else {
					if r.State != "unknown" || !errors.Is(err, protocol.ErrUnknown) || out.Count() != 0 {
						t.Fatal("缺回执未保留未知", r, err, out.Count())
					}
					if _, err = os.Stat(filepath.Join(s.Directory(), "input-count")); !os.IsNotExist(err) {
						t.Fatal("未知后回放原输入", err)
					}
					u, err := h.s.Usage(t.Context(), d.Target.RequestID)
					must(t, err)
					if u.Delivery != "possible" || u.Business != "unknown" {
						t.Fatal(u)
					}
				}
				peer.count(t, "model", 1, d.Target.RequestID)
				_, _ = role.Dispatch(t.Context(), d, out)
				peer.count(t, "model", 1, d.Target.RequestID)
				if mode == "received" {
					must(t, s.Close())
					_, err = s.Wait(t.Context())
					must(t, err)
					must(t, h.s.Close())
					reopened, err := store.Open(t.Context(), h.loc)
					must(t, err)
					t.Cleanup(func() { _ = reopened.Close() })
					u, err := reopened.Usage(t.Context(), d.Target.RequestID)
					must(t, err)
					if u.Delivery != "possible" {
						t.Fatal("重开丢失原占用", u)
					}
					retry := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { t.Fatal("未知重投触发新观测"); return in, roleText })
					_, _ = engine.Send(t.Context(), reopened, d, retry)
					if retry.Count() != 0 {
						t.Fatal("未知在重开后重放")
					}
					peer.count(t, "model", 1, d.Target.RequestID)
				}
			})
		}
	}
}

func TestLauncherEgressReceiveBeforeRevocation(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "")
			in := rolePreparation(h)
			d, err := engine.Prepare(t.Context(), h.s, in, roleText)
			must(t, err)
			var launches atomic.Int32
			v, err := runner.NewSessionSupervisor(h.s, h.root, launcherOriginal(t, h, bridgeLauncher(t, bridgeInit(), false, &launches), nil))
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
			must(t, err)
			bridgeCleanup(t, s)
			peer := b16FinalPeer(t, "ordered", "")
			out, err := runner.NewRunModelExit(t.Context(), s, in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
			must(t, err)
			must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			type sent struct {
				result store.SendResult
				err    error
			}
			done := make(chan sent, 1)
			go func() { r, e := engine.Send(ctx, h.s, d, out); done <- sent{r, e} }()
			b14Await(t, peer.root, "authorized")
			revoked := make(chan error, 1)
			go func() { revoked <- h.s.Revoke(ctx, in.Ref.TicketID) }()
			must(t, os.WriteFile(filepath.Join(peer.root, "release"), []byte("receive"), 0600))
			r := <-done
			must(t, r.err)
			must(t, <-revoked)
			if r.result.State != "sent" || out.Count() != 1 {
				t.Fatal("接收先完成的原事实丢失", r.result)
			}
			peer.count(t, "model", 1, d.Target.RequestID)
			_, _ = engine.Send(t.Context(), h.s, d, out)
			peer.count(t, "model", 1, d.Target.RequestID)
		})
	}
}

func TestLauncherEgressRunBindingAtFinalReceiver(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"identity-conflict", "retry-uncontrolled", "proxy-changed", "revoked"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "")
				in := rolePreparation(h)
				d, err := engine.Prepare(t.Context(), h.s, in, roleText)
				must(t, err)
				if d.Decision != "prepared" {
					t.Fatal(d)
				}
				var changed atomic.Bool
				var launches atomic.Int32
				launch := launcherOriginal(t, h, bridgeLauncher(t, bridgeInit(), false, &launches), func(e *runner.ProcessEvidence) {
					if changed.Load() {
						switch mode {
						case "identity-conflict":
							e.Egress.Route.AccountRef = "other-account"
						case "retry-uncontrolled":
							e.Egress.RetryControlled = false
						case "proxy-changed":
							e.Egress.ProxyControlled = false
						}
					}
				})
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				peer := b16FinalPeer(t, "", "")
				out, err := runner.NewRunModelExit(t.Context(), s, in.Allowed[0], func() (store.Preparation, string) {
					if mode == "revoked" {
						must(t, h.s.Revoke(t.Context(), in.Ref.TicketID))
					} else {
						changed.Store(true)
					}
					return in, roleText
				})
				must(t, err)
				must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
				result, err := engine.Send(t.Context(), h.s, d, out)
				if result.State == "sent" || out.Count() != 0 {
					peer.count(t, "model", 0, d.Target.RequestID)
					t.Fatal("未核原启动身份仍向最终接收方发送", result, err, out.Count())
				}
				peer.count(t, "model", 0, d.Target.RequestID)
			})
		}
	}
}
