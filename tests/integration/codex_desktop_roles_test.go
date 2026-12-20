package integration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"sovra/internal/engine"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

const desktopRoleCodexVersion = "0.179.0-alpha.5.1"

func desktopRoleSetup(t *testing.T, name, version string) (bridgeHarness, store.Preparation, store.Dispatch) {
	t.Helper()
	h := bridgeSetup(t, "codex", name, "")
	ref := store.WorkRef{TicketID: h.w.Assignment().TicketID}
	request, err := h.s.RecordUsageRequest(t.Context(), ref, provider.UsageRequestInput{Role: name, RunnerID: "local-1",
		BindingRevision: h.role.Request.Target.BindingRevision, RequestID: "desktop-" + name,
		OperationID: "model-desktop", Fingerprint: provider.CodexInputFingerprint(roleText)})
	must(t, err)
	h.role.Request, h.role.ClientVersion = request, version
	in := rolePreparation(h)
	dispatch, err := engine.Prepare(t.Context(), h.s, in, roleText)
	must(t, err)
	if dispatch.Decision != "prepared" {
		t.Fatal(dispatch)
	}
	return h, in, dispatch
}

func desktopRoleExit(t *testing.T, session *runner.Session) {
	t.Helper()
	must(t, session.Stream().Send(t.Context(), []byte(`{"fixture_exit":0}`)))
	exit, err := session.Wait(t.Context())
	if err != nil || !exit.Confirmed || exit.Code != 0 {
		t.Fatal("独立原角色进程退出未证明", exit, err)
	}
	must(t, session.Close())
}

func TestCodexDesktopRoleVersion(t *testing.T) {
	for _, version := range []string{provider.CodexProtocolVersion, desktopRoleCodexVersion} {
		for _, name := range []string{"router", "worker"} {
			t.Run(version+"/"+name, func(t *testing.T) {
				h, in, dispatch := desktopRoleSetup(t, name, version)
				session := bridgeStart(t, h, bridgeInit(), false)
				role, err := runner.OpenSyntheticRole(t.Context(), session, in.Observation)
				must(t, err)
				if version == desktopRoleCodexVersion {
					var settings map[string]string
					if json.Unmarshal([]byte(bridgeAwait(t, session.Directory(), "codex-settings-transcript")), &settings) != nil ||
						settings["reviewer"] != "user" || settings["policy"] != "untrusted" || settings["sandbox"] != "readOnly" {
						t.Fatal("独立接收端没有核原审批和沙箱设置", settings)
					}
				}
				must(t, session.Stream().Send(t.Context(), []byte(`{"fixture_accept":true}`)))
				exit := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
				result, err := role.Dispatch(t.Context(), dispatch, exit)
				must(t, err)
				if result.State != "sent" || role.Receipt(t.Context(), dispatch.Target) == nil {
					t.Fatal("写入替代了原协议接收", result)
				}
				_, err = role.Receive(t.Context())
				must(t, err)
				must(t, role.Receipt(t.Context(), dispatch.Target))
				for range 2 {
					result, err = role.Dispatch(t.Context(), dispatch, exit)
					// 已发送意图按原契约明确拒绝；只核原接收，不再交付。
					if !errors.Is(err, store.ErrUsageConflict) || result.State == "sent" {
						t.Fatal("重复意图没有明确拒绝", result, err)
					}
				}
				if exit.Count() != 1 || bridgeAwait(t, session.Directory(), "input-count") != "1" {
					t.Fatal("原输入三投导致重复接收", exit.Count())
				}
				usage, err := role.Reconcile(t.Context(), dispatch.Target, nil)
				must(t, err)
				if usage.Delivery != "sent" || usage.Business != "unknown" || usage.State != "pending" || usage.Amount != nil {
					t.Fatal("合成协议回执冒充处理、身份或用量", usage)
				}
				must(t, h.s.Revoke(t.Context(), h.w.Assignment().TicketID))
				result, err = role.Dispatch(t.Context(), dispatch, exit)
				if err == nil && result.State == "sent" || exit.Count() != 1 || bridgeAwait(t, session.Directory(), "input-count") != "1" {
					t.Fatal("撤权后旧调用推进", result, err)
				}
				bridgeNoEffect(t, h, session)
				desktopRoleExit(t, session)
			})
		}
	}
}

func TestCodexDesktopRoleStopBeforeInput(t *testing.T) {
	for _, name := range []string{"router", "worker"} {
		t.Run(name, func(t *testing.T) {
			h, in, dispatch := desktopRoleSetup(t, name, desktopRoleCodexVersion)
			session := bridgeStart(t, h, bridgeInit(), false)
			role, err := runner.OpenSyntheticRole(t.Context(), session, in.Observation)
			must(t, err)
			must(t, h.s.Revoke(t.Context(), h.w.Assignment().TicketID))
			exit := runner.NewSyntheticModelExit(in.Allowed[0], func() (store.Preparation, string) { return in, roleText })
			result, err := role.Dispatch(t.Context(), dispatch, exit)
			if err == nil && result.State == "sent" || exit.Count() != 0 {
				t.Fatal("停止先到仍执行输入", result, err)
			}
			// 同一独立进程的有序屏障先证明其已读完前面的消息。
			must(t, session.Stream().Send(t.Context(), []byte(`{"echo":"stopped-barrier"}`)))
			_, err = session.Stream().Receive(t.Context())
			must(t, err)
			if _, err = os.Stat(filepath.Join(session.Directory(), "input-count")); !os.IsNotExist(err) {
				t.Fatal("停止后的独立接收不是零", err)
			}
			bridgeNoEffect(t, h, session)
			desktopRoleExit(t, session)
		})
	}
}

func TestCodexDesktopRoleUnknownVersionBeforeLaunch(t *testing.T) {
	for _, version := range []string{"0.179.0", "0.179.0-alpha.5.2", "0.177.1+unknown", "latest"} {
		for _, name := range []string{"router", "worker"} {
			t.Run(version+"/"+name, func(t *testing.T) {
				h := bridgeSetup(t, "codex", name, "")
				h.role.ClientVersion = version
				var launches atomic.Int32
				supervisor, err := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncher(t, bridgeInit(), false, &launches))
				must(t, err)
				options := runner.SessionOptions{Role: h.role}
				if name == "worker" {
					options.Worker, options.Workspace = h.w, h.workspace
				}
				_, err = supervisor.Start(t.Context(), options)
				if !errors.Is(err, provider.ErrCodexIncompatible) || launches.Load() != 0 {
					t.Fatal("未知版本启动了进程", err, launches.Load())
				}
				checkpoint, err := h.s.LoadCodex(t.Context(), provider.CodexKeyFor(h.role.Request))
				must(t, err)
				if checkpoint.Revision != 0 || checkpoint.OpenState != "" || len(checkpoint.Inputs) != 0 {
					t.Fatal("未知版本产生协议事实", fmt.Sprint(checkpoint))
				}
			})
		}
	}
}
