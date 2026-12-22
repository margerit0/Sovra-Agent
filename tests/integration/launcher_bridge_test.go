package integration_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestLauncherBridgeBindingBeforeRegistration(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, mode := range []string{"wrong-bridge", "cross-role", "disconnect", "revoked", "builtin-bypass"} {
			t.Run(client+"/"+mode, func(t *testing.T) {
				h := bridgeSetup(t, client, "worker", "accepted")
				steps := append(bridgeInit(), bridgeStep{Gate: "request-now"}, bridgeOperation(1, "bound-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				if mode == "builtin-bypass" {
					steps[3] = bridgeStep{Frame: bridgeFrame(1, "tools/call", map[string]any{"name": "shell", "arguments": map[string]any{"command": "synthetic"}}), Reply: true}
				}
				var launches atomic.Int32
				var changed atomic.Bool
				launch := launcherOriginal(t, h, bridgeLauncher(t, steps, false, &launches), func(e *runner.ProcessEvidence) {
					if !changed.Load() {
						return
					}
					if mode == "wrong-bridge" {
						e.HandleRef = "replaced-bridge:creation"
					}
					if mode == "cross-role" {
						e.Identity.Role = "router"
					}
				})
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: h.w, Workspace: h.workspace})
				must(t, err)
				bridgeCleanup(t, s)
				bridgeAwait(t, s.Directory(), "step-1")
				changed.Store(true)
				if mode == "disconnect" {
					must(t, s.Close())
					bridgeClosed(t, s)
				}
				if mode == "revoked" {
					must(t, h.s.Revoke(t.Context(), h.role.Assignment.TicketID))
				}
				must(t, os.WriteFile(filepath.Join(s.Directory(), "request-now"), []byte("go"), 0600))
				if mode == "wrong-bridge" || mode == "cross-role" {
					bridgeClosed(t, s)
				} else if mode != "disconnect" {
					bridgeAwait(t, s.Directory(), "step-3")
				}
				if s.Bridge().Stats().Registered != 0 {
					t.Fatal("错误桥或角色登记了原操作", s.Bridge().Stats())
				}
				count(t, inspect(t, h.loc), "tool_calls", 0)
				bridgeNoEffect(t, h, s)
			})
		}
	}
}

func TestLauncherBridgeLegalOnceAndRouterEmpty(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, role := range []string{"worker", "router"} {
			t.Run(client+"/"+role, func(t *testing.T) {
				h := bridgeSetup(t, client, role, "accepted")
				steps := append(bridgeInit(), bridgeStep{Frame: bridgeFrame("list", "tools/list", nil), Reply: true}, bridgeOperation(1, "legal-original", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
				var launches atomic.Int32
				launch := launcherOriginal(t, h, bridgeLauncher(t, steps, false, &launches), nil)
				v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
				must(t, err)
				opts := runner.SessionOptions{Role: h.role}
				if role == "worker" {
					opts.Worker, opts.Workspace = h.w, h.workspace
				}
				s, err := v.Start(t.Context(), opts)
				must(t, err)
				bridgeCleanup(t, s)
				call := bridgeAwait(t, s.Directory(), "step-3")
				if role == "worker" {
					result, err := s.Bridge().Execute(t.Context(), call)
					must(t, err)
					if result.Call.CallID != call || string(result.Data) != "" || s.Bridge().Stats().Executed != 1 {
						t.Fatal("合法桥交付不符", result, s.Bridge().Stats())
					}
					_, err = s.Bridge().Execute(t.Context(), call)
					if !errors.Is(err, protocol.ErrConsumed) {
						t.Fatal("原工具重放", err)
					}
					state, err := s.Bridge().State(t.Context(), call)
					must(t, err)
					if state.State != "completed" || s.Bridge().Stats().Executed != 1 {
						t.Fatal(state)
					}
					count(t, inspect(t, h.loc), "tool_calls WHERE state='completed'", 1)
					data, err := os.ReadFile(filepath.Join(h.dir, "labels.json"))
					must(t, err)
					if string(data) != "{\"login\":\"Sign in\"}\n" {
						t.Fatal("独立工作区实收不符", string(data))
					}
				} else {
					if s.Bridge().Stats().Registered != 0 {
						t.Fatal("Router 获取工具")
					}
					count(t, inspect(t, h.loc), "tool_calls", 0)
					bridgeNoEffect(t, h, s)
				}
				must(t, s.Close())
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				exit, err := s.Wait(ctx)
				must(t, err)
				if !exit.Confirmed || !exit.Role.Confirmed || !exit.Bridge.Confirmed {
					t.Fatal("原角色与桥退出缺证", exit)
				}
			})
		}
	}
}

type launcherBeforeWorker struct {
	runner.BridgeWorker
	before func()
}

func (w *launcherBeforeWorker) Execute(ctx context.Context, r protocol.Receipt, effect func() (string, error)) error {
	w.before()
	return w.BridgeWorker.Execute(ctx, r, effect)
}

func TestLauncherBridgeFinalBindingBarrier(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			h := bridgeSetup(t, client, "worker", "accepted")
			var changed atomic.Bool
			worker := &launcherBeforeWorker{BridgeWorker: h.w, before: func() { changed.Store(true) }}
			steps := append(bridgeInit(), bridgeOperation(1, "late-bound", protocol.Edit, runner.Digest([]byte(original)), "Sign in"))
			var launches atomic.Int32
			launch := launcherOriginal(t, h, bridgeLauncher(t, steps, false, &launches), func(e *runner.ProcessEvidence) {
				if changed.Load() {
					e.BridgeHandleRef = "replaced:bridge"
				}
			})
			v, err := runner.NewSessionSupervisor(h.s, h.root, launch)
			must(t, err)
			s, err := v.Start(t.Context(), runner.SessionOptions{Role: h.role, Worker: worker, Workspace: h.workspace})
			must(t, err)
			bridgeCleanup(t, s)
			call := bridgeAwait(t, s.Directory(), "step-2")
			_, err = s.Bridge().Execute(t.Context(), call)
			if !errors.Is(err, store.ErrRoleSession) {
				t.Fatal("最终原桥替换没有阻断", err)
			}
			bridgeNoEffect(t, h, s)
			if s.Bridge().Stats().Executed != 0 {
				t.Fatal("替换后新增接收")
			}
		})
	}
}
