package integration_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type b16Deployment struct {
	x        *b09Suite
	engine   *local.EngineApp
	runner   *local.RunnerApp
	journal  *runner.LocalJournal
	root     string
	original string
	tools    *runner.Workspace
}

func b16Deploy(t *testing.T, router, worker, mode string, connect bool) *b16Deployment {
	t.Helper()
	x := b09New(t, router, worker, mode)
	d := &b16Deployment{x: x, original: x.host.Project.Directory}
	var err error
	d.tools, err = runner.Bind(t.Context(), d.original, x.config.Repository, x.config.Scope, x.host.Project.Check)
	must(t, err)
	d.root = filepath.Join(t.TempDir(), "原设备 记录")
	d.journal, err = runner.OpenLocalJournal(d.root, "pc")
	must(t, err)
	x.host.Project.Directory = "" // Engine 没有原工作区目录或备用检出。
	x.host.RunnerID = "cloud"
	for _, spec := range []*local.RoleSpec{&x.host.Router, &x.host.Worker} {
		spec.Choice.RunnerID = "cloud"
		observe := spec.Observe
		spec.Observe = func(ctx context.Context) (provider.Observation, error) {
			o, err := observe(ctx)
			o.RunnerID = "cloud"
			return o, err
		}
	}
	ca := testcert.New(t)
	service, pc := ca.Issue(t, "engine.test"), ca.Issue(t, "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	x.host.Engine = &local.EngineHost{Ref: "paired", Certificate: service, Roots: ca.Roots, Listener: ln, Isolated: true,
		Remote: local.RemoteWorkspace{Ref: d.tools.Ref(), Device: "pc", Open: func(ctx context.Context, s *store.Store, a protocol.Assignment, conn net.Conn, gen int64) (*runner.RemoteTool, error) {
			old, err := s.WorkspaceWriter(ctx, a.TicketID)
			if errors.Is(err, sql.ErrNoRows) {
				// 首次绑定没有记录。BindWriter 会在同一事务核对唯一原工作区。
				old = store.WorkspaceBinding{}
			} else if err != nil {
				return nil, err
			}
			if _, _, err = d.tools.BindWriter(ctx, s, a, "pc", gen, old); err != nil {
				return nil, err
			}
			if _, err = (engine.Deployment{Cloud: true, Ledger: s}).Reconnect(ctx, conn, a.TicketID, d.journal); err != nil {
				return nil, err
			}
			return runner.NewRemoteTool(s, d.tools, "pc", gen, d.journal)
		}}}
	d.engine, err = local.OpenEngine(t.Context(), local.EngineConfig{Config: x.config, TransportRef: "paired"}, x.host)
	must(t, err)
	x.app, x.inbox.ledger = d.engine.App, d.engine.Ledger()
	must(t, d.engine.Ledger().Pair(t.Context(), 0, protocol.Device{ID: "pc", CertRef: protocol.Digest(pc.Leaf.Raw), TrustRev: 1, Roles: []string{}, Workspaces: []string{d.tools.Ref().ID}}))
	endpoint, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, pc)
	must(t, err)
	if connect {
		d.runner, err = local.OpenRunner(t.Context(), local.RunnerConfig{Version: 1, ConnectionRef: "paired", DeviceRef: "pc", JournalRef: "journal"},
			&local.RunnerHost{ConnectionRef: "paired", Device: "pc", JournalRef: "journal", Endpoint: endpoint, Journal: d.journal, Isolated: true,
				Capabilities: protocol.Capabilities{TrustRev: 1, Roles: []string{}, Workspaces: []string{d.tools.Ref().ID}}})
		must(t, err)
		wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		for {
			gen, err := d.engine.ConnectionGeneration("pc")
			if err == nil && gen == d.runner.Generation() {
				break
			}
			select {
			case <-wait.Done():
				t.Fatal("Engine 未登记 Runner 接收窗口", wait.Err())
			case <-time.After(time.Millisecond):
			}
		}
	}
	t.Cleanup(func() {
		if d.runner != nil {
			_ = d.runner.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = d.runner.Wait(ctx)
			cancel()
		}
		must(t, d.engine.Close())
		must(t, d.journal.Close())
	})
	return d
}

func TestB16CloudJourney(t *testing.T) {
	for _, pair := range b09Pairs() {
		t.Run(pair.router+"-"+pair.worker, func(t *testing.T) {
			d := b16Deploy(t, pair.router, pair.worker, "", true)
			for range 3 {
				d.x.source.push(local.Input{Issue: issue(), Position: 1})
				out, err := d.engine.Step(t.Context())
				must(t, err)
				if out.Outcome.TicketID != 1 || out.Outcome.State != "accepted" {
					t.Fatal(out)
				}
			}
			d.x.actual(t, 1, 1, 5, 2)
			entries, err := os.ReadDir(d.root)
			must(t, err)
			wireCount := 0
			for _, entry := range entries {
				if !strings.HasPrefix(entry.Name(), "wire-") {
					continue
				}
				wireCount++
				raw, err := os.ReadFile(filepath.Join(d.root, entry.Name()))
				must(t, err)
				var record struct{ Message protocol.Envelope }
				must(t, json.Unmarshal(raw, &record))
				var request protocol.ToolRequest
				must(t, json.Unmarshal(record.Message.Body, &request))
				if record.Message.Generation != d.runner.Generation() || request.Ticket != "1" || request.Call == "" || request.Request == "" || strings.Contains(string(raw), d.original) {
					t.Fatal("原设备登记没有关联原业务键或泄露路径")
				}
			}
			if wireCount != 5 {
				t.Fatal("三投改变了原设备实际收件数", wireCount)
			}
			countDB := inspect(t, d.x.host.Location)
			count(t, countDB, "control_messages WHERE kind='request_tool'", 5)
			count(t, countDB, "tool_calls WHERE state='completed'", 5)
			got, err := os.ReadFile(filepath.Join(d.original, "labels.json"))
			must(t, err)
			if string(got) != strings.Replace(original, "Sing in", "Sign in", 1) || sampleGit(t, d.x.clone, "status", "--porcelain") != "" {
				t.Fatal("原设备未完成修改或误写对照目录")
			}
			t.Logf("原设备 WSS 持久收件 %d、原工具 5、角色各 1、原对话 2；连接代次 %d", wireCount, d.runner.Generation())
		})
	}
}

func TestB16CloudUnavailable(t *testing.T) {
	for _, mode := range []string{"no-peer", "closed-peer", "worker-fail", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			fixtureMode := mode
			if mode == "no-peer" || mode == "closed-peer" {
				fixtureMode = ""
			}
			d := b16Deploy(t, "codex", "claude", fixtureMode, mode != "no-peer")
			if mode == "closed-peer" {
				_ = d.runner.Close()
				_ = d.engine.Disconnect("pc")
			}
			d.x.source.push(local.Input{Issue: issue(), Position: 1})
			_, err := d.engine.Step(t.Context())
			if err == nil {
				t.Fatal("不可用路径被冒充完成")
			}
			if (mode == "no-peer" || mode == "closed-peer") && !errors.Is(err, runner.ErrWaitingDevice) {
				t.Fatal("缺少原设备原因", err)
			}
			w := 0
			if mode == "unknown" {
				w = 1
			}
			d.x.actual(t, 1, w, 0, 1)
			count(t, inspect(t, d.x.host.Location), "reports", 0)
			data, e := os.ReadFile(filepath.Join(d.original, "labels.json"))
			must(t, e)
			if string(data) != original {
				t.Fatal("等待或未知时新增了工作区写入")
			}
		})
	}
}

func TestB16CloudIdentityAndSingleEngine(t *testing.T) {
	d := b16Deploy(t, "claude", "codex", "", true)
	if second, err := store.Open(t.Context(), d.x.host.Location); err == nil {
		_ = second.Close()
		t.Fatal("失联设备或另一启动取得了第二份 Engine 写权")
	}
	if _, err := local.OpenRunner(t.Context(), local.RunnerConfig{Version: 1, ConnectionRef: "other", DeviceRef: "pc", JournalRef: "journal"}, nil); err == nil {
		t.Fatal("配置引用授予了设备身份")
	}
	for _, name := range []string{"identity", "tools", "isolation", "reference", "workspace"} {
		t.Run(name, func(t *testing.T) {
			x := b09New(t, "codex", "claude", "")
			h := x.host
			h.Project.Directory = ""
			transport := *d.x.host.Engine
			h.Engine = &transport
			switch name {
			case "identity":
				h.Maintainer.Verified = false
			case "tools":
				h.Engine.Remote.Open = nil
			case "isolation":
				h.Engine.Isolated = false
			case "reference":
				h.Engine.Ref = "forged"
			case "workspace":
				h.Project.Directory = d.original
			}
			if app, err := local.OpenEngine(t.Context(), local.EngineConfig{Config: x.config, TransportRef: "paired"}, h); err == nil {
				_ = app.Close()
				t.Fatal("未核准宿主取得了装配能力")
			}
			if _, err := os.Stat(h.Location.Dir); !os.IsNotExist(err) {
				t.Fatal("拒绝前创建了账本")
			}
		})
	}
}

func TestB16DeploymentLocations(t *testing.T) {
	for _, mode := range []string{"local", "loopback"} {
		t.Run(mode, func(t *testing.T) {
			var x *b09Suite
			if mode == "local" {
				x = b09New(t, "codex", "claude", "")
				x.open(t)
			} else {
				x = b16Deploy(t, "codex", "claude", "", true).x
			}
			x.source.push(local.Input{Issue: issue(), Position: 1})
			_, err := x.app.Step(t.Context())
			must(t, err)
			status, err := x.app.Ledger().ContinuityStatus(t.Context(), x.host.Maintainer, x.host.Control.View, 1)
			must(t, err)
			if status.Router != x.host.RunnerID || status.Worker != x.host.RunnerID || status.RouterState != "inactive" || status.WorkerState != "inactive" {
				t.Fatalf("装配位置不能缺失或被设备身份代替：%+v", status)
			}
		})
	}
}
