package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/provider"
	"sovra/internal/runner"
	"sovra/internal/store"
	"sovra/tests/processfixture"
)

type b16ModelPipe interface {
	ConnectSyntheticPipe(*os.File, *os.File) error
}

type b16BoundaryRequest struct {
	Kind, Key, Text string
	Target          provider.UsageTarget
	Call            protocol.Call
	Message         engine.Message
}

// 接收端不去重，只在实际执行后追加原键；排队及最终核权后的等待均不计执行。
func TestB16FinalReceiverProcess(t *testing.T) {
	root := os.Getenv("SOVRA_B16_FINAL_ROOT")
	if root == "" {
		return
	}
	must(t, b16FinalReceiver(root))
}

// 固定独立接收进程直接处理原协议；不运行父测试框架，不写 PASS 帧。
// race 仍启用，任何原接收错误或进程退出异常都由父原 Wait 判失败。
func b16FinalReceiverMain() {
	root := os.Getenv("SOVRA_B16_FINAL_ROOT")
	if root == "" {
		return
	}
	if err := b16FinalReceiver(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(93)
	}
	os.Exit(0)
}

func b16FinalReceiver(root string) error {
	mode := os.Getenv("SOVRA_B16_FINAL_MODE")
	var received []b16BoundaryRequest
	if err := os.WriteFile(filepath.Join(root, "received.json"), []byte("[]"), 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "started"), []byte("ready"), 0600); err != nil {
		return err
	}
	d, e := json.NewDecoder(bufio.NewReader(os.Stdin)), json.NewEncoder(os.Stdout)
	for {
		var request b16BoundaryRequest
		if err := d.Decode(&request); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		if request.Target.RequestID != "" {
			request.Kind, request.Key = "model", request.Target.RequestID
			fp, err := provider.InputFingerprint(request.Target.Client, request.Text)
			if err != nil || fp != request.Target.Fingerprint {
				return errors.New("接收端原模型键或正文不一致")
			}
		}
		if err := os.WriteFile(filepath.Join(root, "authorized"), []byte(request.Kind), 0600); err != nil {
			return err
		}
		if mode == "authorized" {
			return b16AwaitMarker(root, "abort")
		}
		if mode == "ordered" {
			if err := b16AwaitMarker(root, "release"); err != nil {
				return err
			}
		}
		if request.Kind == "workspace" {
			file := filepath.Join(os.Getenv("SOVRA_B16_FINAL_WORKSPACE"), "labels.json")
			old, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			if protocol.Digest(old) != request.Call.Operation.Expected || request.Call.Operation.Parameter != protocol.Digest([]byte("Sign in")) {
				return errors.New("最终原工作区版本或参数不一致")
			}
			if err = os.WriteFile(file, []byte(strings.Replace(string(old), "Sing in", "Sign in", 1)), 0600); err != nil {
				return err
			}
		}
		received = append(received, request)
		raw, err := json.Marshal(received)
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(root, "received.json"), raw, 0600); err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(root, "executed"), []byte(request.Kind), 0600); err != nil {
			return err
		}
		if mode == "received" {
			return nil // 已执行但不回执；Engine 不得把 EOF 当成未收。
		}
		receipt := store.SyntheticModelReceipt{Target: request.Target, ReceivedNS: time.Now().UnixNano()}
		if mode == "mismatch" {
			receipt.Target.RequestID = "another-original"
		}
		if err := e.Encode(receipt); err != nil {
			return err
		}
	}
}

func b16AwaitMarker(root, name string) error {
	begin := time.Now()
	for time.Since(begin) < 10*time.Second {
		if _, err := os.Stat(filepath.Join(root, name)); err == nil {
			return nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	return fmt.Errorf("原设备进程未到达 %s", name)
}

type b16BoundaryPeer struct {
	root          string
	input, output *os.File
}

func b16FinalPeer(t *testing.T, mode, workspace string) *b16BoundaryPeer {
	t.Helper()
	exe, err := os.Executable()
	must(t, err)
	p := &b16BoundaryPeer{root: t.TempDir()}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 60*time.Second)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestB16FinalReceiverProcess$")
	processfixture.ConfigureCommand(cmd)
	cmd.Env = []string{"SOVRA_B16_FINAL_ROOT=" + p.root, "SOVRA_B16_FINAL_MODE=" + mode, "SOVRA_B16_FINAL_WORKSPACE=" + workspace,
		"PATH=", "SystemRoot=" + os.Getenv("SystemRoot"), "TEMP=" + p.root, "TMP=" + p.root, "TMPDIR=" + p.root}
	in, err := cmd.StdinPipe()
	must(t, err)
	out, err := cmd.StdoutPipe()
	must(t, err)
	var ok bool
	p.input, ok = in.(*os.File)
	if !ok {
		t.Fatal("输入不是固定进程管道")
	}
	p.output, ok = out.(*os.File)
	if !ok {
		t.Fatal("输出不是固定进程管道")
	}
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	t.Cleanup(func() { _ = p.input.Close(); err := cmd.Wait(); cancel(); must(t, err) })
	b14Await(t, p.root, "started")
	t.Logf("独立无账号最终接收 PID %d", cmd.Process.Pid)
	return p
}

func (p *b16BoundaryPeer) count(t *testing.T, kind string, want int, key string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(p.root, "received.json"))
	must(t, err)
	var actual []b16BoundaryRequest
	must(t, json.Unmarshal(raw, &actual))
	if len(actual) != want || want == 1 && (actual[0].Kind != kind || actual[0].Key != key) {
		t.Fatal("最终接收端次数或原业务键不符", actual, want, key)
	}
}

func (p *b16BoundaryPeer) exchange(request b16BoundaryRequest) error {
	timeout := time.AfterFunc(3*time.Second, func() { _ = p.input.Close(); _ = p.output.Close() })
	defer timeout.Stop()
	if err := json.NewEncoder(p.input).Encode(request); err != nil {
		return err
	}
	var reply store.SyntheticModelReceipt
	return json.NewDecoder(p.output).Decode(&reply)
}

func TestB16FinalModelBoundaries(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		for _, point := range []string{"queued", "authorized", "received"} {
			t.Run(client+"/"+point, func(t *testing.T) {
				x := exitWork(t, "worker", "subscription", domain.Patch, client)
				d := x.run(t, "prepared", "")
				peer := b16FinalPeer(t, point, "")
				out := x.exit(nil, x.profile.Routes[0])
				inInfo, inErr := peer.input.Stat()
				outInfo, outErr := peer.output.Stat()
				if inErr == nil && outErr == nil {
					t.Logf("固定管道：input=%s output=%s，写期限=%v 读期限=%v", inInfo.Mode(), outInfo.Mode(), peer.input.SetWriteDeadline(time.Time{}), peer.output.SetReadDeadline(time.Time{}))
				}
				must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
				if err := out.ConnectSyntheticPipe(peer.input, peer.output); err == nil {
					t.Fatal("可替换固定接收端")
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if point == "queued" {
					must(t, x.s.Revoke(t.Context(), x.in.Ref.TicketID))
				}
				type sent struct {
					result store.SendResult
					err    error
				}
				done := make(chan sent, 1)
				go func() { r, err := engine.Send(ctx, x.s, d, out); done <- sent{r, err} }()
				if point == "authorized" {
					b14Await(t, peer.root, "authorized")
					cancel() // 最终核权后断开交接，接收端尚未执行。
					must(t, os.WriteFile(filepath.Join(peer.root, "abort"), []byte("disconnect"), 0600))
				}
				r := <-done
				if point == "queued" {
					if r.result.State == "sent" {
						t.Fatal("撤权后模型新增接收", r)
					}
				} else if r.result.State != "unknown" {
					t.Fatal("最终交接缺回执未保留未知", r)
				}
				want := 0
				if point == "received" {
					want = 1
				}
				peer.count(t, "model", want, d.Target.RequestID)
				if point != "queued" {
					u, err := x.s.Usage(t.Context(), d.Target.RequestID)
					must(t, err)
					if u.Delivery != "possible" || u.Business != "unknown" || out.Count() != 0 {
						t.Fatal("未获回执被当作发送或业务完成", u, out.Count())
					}
					_, _ = engine.Send(t.Context(), x.s, d, out)
					peer.count(t, "model", want, d.Target.RequestID)
					if point == "received" {
						event := x.event
						event.Key.EventID, event.Kind, event.Body = "boundary-new-goal", domain.Comment, "只验证最新要求，不重放原输入"
						rec, err := x.s.Record(t.Context(), event, 2)
						must(t, err)
						follow, err := (engine.Evaluator{Ledger: x.s, Router: allow}).Eval(t.Context(), rec.ID)
						must(t, err)
						if follow.State != "follow_up" || follow.TicketID != x.in.Ref.TicketID {
							t.Fatal("改令没有留在原单", follow)
						}
					}
					must(t, x.s.Revoke(t.Context(), x.in.Ref.TicketID))
				}
				must(t, x.s.Close())
				x.s = exitOpen(t, x.loc)
				for range 3 {
					r, _ := engine.Send(t.Context(), x.s, d, out)
					if r.State == "sent" {
						t.Fatal("撤权和重启后重发原模型请求")
					}
				}
				peer.count(t, "model", want, d.Target.RequestID)
				t.Logf("%s：独立模型实收 %d，缺回执不重发；撤权及重启后新增 0", point, want)
			})
		}
	}
}

type b16FinalWorld struct {
	x      *b09Suite
	cloud  *b16Deployment
	origin string
}

func b16BoundaryWorld(t *testing.T, mode string) *b16FinalWorld {
	t.Helper()
	if mode == "loopback" {
		d := b16Deploy(t, "codex", "claude", "", true)
		return &b16FinalWorld{x: d.x, cloud: d, origin: d.original}
	}
	x := b09New(t, "codex", "claude", "")
	x.open(t)
	return &b16FinalWorld{x: x, origin: x.host.Project.Directory}
}

func (w *b16FinalWorld) restart(t *testing.T) *store.Store {
	t.Helper()
	if w.cloud == nil {
		must(t, w.x.app.Close())
		w.x.open(t)
	} else {
		_ = w.cloud.runner.Close()
		must(t, w.cloud.engine.Close())
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		must(t, err)
		w.x.host.Engine.Listener = ln
		next, err := local.OpenEngine(t.Context(), local.EngineConfig{Config: w.x.config, TransportRef: "paired"}, w.x.host)
		must(t, err)
		w.x.app = next.App
		t.Cleanup(func() { must(t, next.Close()) })
	}
	return w.x.app.Ledger()
}

func b16BoundaryStop(t *testing.T, s *store.Store, ticket int64) {
	t.Helper()
	d, err := engine.Stop(t.Context(), s, stopRequest(ticket))
	must(t, err)
	if d.State != "stopped" {
		t.Fatal("没有持久停止原单", d)
	}
}

func b16BoundaryFollow(t *testing.T, s *store.Store, ticket int64) {
	t.Helper()
	input := issue()
	input.EventID, input.Kind, input.Body = "boundary-new-goal", domain.Comment, "只验证最新要求，不重放旧操作"
	rec := record(t, s, input, 2)
	follow, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(t.Context(), rec.ID)
	must(t, err)
	if follow.State != "follow_up" || follow.TicketID != ticket {
		t.Fatal("最新输入串单", follow)
	}
	owner, position, err := s.InputOwner(t.Context(), rec.ID)
	must(t, err)
	if owner != ticket || position < 1 {
		t.Fatal("最新输入未保留在原单")
	}
}

func TestB16FinalModelReceiptAndTimeout(t *testing.T) {
	for _, mode := range []string{"normal", "mismatch", "authorized"} {
		t.Run(mode, func(t *testing.T) {
			x := exitWork(t, "worker", "metered", domain.Patch, "codex")
			x.paid(t) // 合成预算账本，不调用付费 API。
			d := x.run(t, "prepared", "")
			peer := b16FinalPeer(t, mode, "")
			out := x.exit(nil, x.profile.Routes[0])
			must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
			begin := time.Now()
			result, err := engine.Send(t.Context(), x.s, d, out)
			want := 1
			if mode == "authorized" {
				want = 0
				if elapsed := time.Since(begin); elapsed < 2*time.Second || elapsed > 5*time.Second {
					t.Fatal("固定管道期限没有实效", elapsed)
				}
				must(t, os.WriteFile(filepath.Join(peer.root, "abort"), []byte("timeout"), 0600))
			}
			if mode == "normal" {
				must(t, err)
				if result.State != "sent" || out.Count() != 1 || out.Last() != d.Target {
					t.Fatal("原最终接收回执未关联", result, out.Count())
				}
			} else if result.State != "unknown" || !errors.Is(err, protocol.ErrUnknown) || out.Count() != 0 {
				t.Fatal("错回执或超时改变原未知事实", result, err)
			}
			peer.count(t, "model", want, d.Target.RequestID)
			_, _ = engine.Send(t.Context(), x.s, d, out)
			peer.count(t, "model", want, d.Target.RequestID)
			must(t, x.s.Revoke(t.Context(), x.in.Ref.TicketID))
			must(t, x.s.Close())
			x.s = exitOpen(t, x.loc)
			_, _ = engine.Send(t.Context(), x.s, d, out)
			peer.count(t, "model", want, d.Target.RequestID)
			exitCount(t, x.db(t), "SELECT hold FROM provider_charges WHERE request_id='req'", 200)
		})
	}
}

func TestB16FinalLateStopOrder(t *testing.T) {
	x := exitWork(t, "worker", "subscription", domain.Patch, "codex")
	d := x.run(t, "prepared", "")
	peer := b16FinalPeer(t, "ordered", "")
	out := x.exit(nil, x.profile.Routes[0])
	must(t, out.ConnectSyntheticPipe(peer.input, peer.output))
	type sent struct {
		result store.SendResult
		err    error
	}
	done := make(chan sent, 1)
	go func() { result, err := engine.Send(t.Context(), x.s, d, out); done <- sent{result, err} }()
	b14Await(t, peer.root, "authorized")
	started, stopped := make(chan struct{}), make(chan error, 1)
	go func() { close(started); stopped <- x.s.Revoke(t.Context(), x.in.Ref.TicketID) }()
	<-started
	select {
	case err := <-stopped:
		t.Fatal("撤权插入最后核权与同步接收之间", err)
	default:
	}
	must(t, os.WriteFile(filepath.Join(peer.root, "release"), []byte("receive"), 0600))
	r := <-done
	must(t, r.err)
	if r.result.State != "sent" {
		t.Fatal("原接收事实丢失", r)
	}
	must(t, <-stopped)
	peer.count(t, "model", 1, d.Target.RequestID)
	u, err := x.s.Usage(t.Context(), d.Target.RequestID)
	must(t, err)
	if u.Delivery != "sent" || u.Business != "unknown" {
		t.Fatal("收件被当作业务验证", u)
	}
	_, _ = engine.Send(t.Context(), x.s, d, out)
	peer.count(t, "model", 1, d.Target.RequestID)
	t.Log("最终核权与同步接收有唯一顺序；后到的撤权保留一次原收件，新增 0")
}

func TestB16FinalWorkspaceBoundaries(t *testing.T) {
	for _, mode := range []string{"local", "loopback"} {
		for _, point := range []string{"queued", "authorized", "received"} {
			t.Run(mode+"/"+point, func(t *testing.T) {
				world := b16BoundaryWorld(t, mode)
				s := world.x.app.Ledger()
				ticket, _ := queued(t, s)
				b, err := runner.Bind(t.Context(), world.origin, world.x.config.Repository, world.x.config.Scope, world.x.host.Project.Check)
				must(t, err)
				worker, err := engine.Assign(t.Context(), s, ticket, b.Ref())
				must(t, err)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var writer store.WorkspaceBinding
				if world.cloud != nil {
					_, writer, err = b.BindWriter(ctx, s, worker.Assignment(), "pc", world.cloud.runner.Generation(), store.WorkspaceBinding{})
					must(t, err)
					ctx = store.WithWorkspaceAction(ctx, &store.WorkspaceAction{Binding: writer})
				}
				old, err := os.ReadFile(filepath.Join(world.origin, "labels.json"))
				must(t, err)
				call, err := worker.Plan(ctx, protocol.Operation{ID: "boundary-edit", Action: protocol.Edit, Expected: protocol.Digest(old), Parameter: protocol.Digest([]byte("Sign in"))})
				must(t, err)
				ack, err := worker.Claim(ctx, "first", call)
				must(t, err)
				peer := b16FinalPeer(t, point, world.origin)
				if point == "queued" {
					b16BoundaryStop(t, s, ticket)
				}
				effect := func() (string, error) {
					if point == "authorized" {
						if world.cloud != nil {
							_ = world.cloud.engine.Disconnect("pc")
						} else {
							cancel()
						}
					}
					if ctx.Err() != nil {
						return "", ctx.Err()
					}
					receive := func() error {
						return peer.exchange(b16BoundaryRequest{Kind: "workspace", Key: call.CallID, Call: call})
					}
					var err error
					if world.cloud != nil {
						err = s.ReplaceWorkspace(ctx, call, receive)
					} else {
						err = receive()
					}
					return "", err // 回执未知时不制造结果摘要。
				}
				err = worker.Execute(ctx, ack, effect)
				if point == "queued" && !errors.Is(err, protocol.ErrDenied) || point != "queued" && !errors.Is(err, protocol.ErrUnknown) {
					t.Fatal("最终工作区保护原因不符", err)
				}
				want := 0
				if point == "received" {
					want = 1
					b16BoundaryFollow(t, s, ticket)
					newData, err := os.ReadFile(filepath.Join(world.origin, "labels.json"))
					must(t, err)
					next, err := worker.Plan(t.Context(), protocol.Operation{ID: "conflicting-edit", Action: protocol.Edit, Expected: protocol.Digest(newData), Parameter: protocol.Digest([]byte("Sign in"))})
					must(t, err)
					nextAck, err := worker.Claim(t.Context(), "next", next)
					must(t, err)
					if err := worker.Execute(ctx, nextAck, effect); !errors.Is(err, protocol.ErrUnknown) {
						t.Fatal("未知期间解开写保护", err)
					}
				}
				peer.count(t, "workspace", want, call.CallID)
				if point != "queued" {
					state, err := s.CallState(t.Context(), call.CallID)
					must(t, err)
					if state != "unknown" {
						t.Fatal("原工具缺回执被当作完成", state)
					}
					_ = worker.Execute(t.Context(), ack, effect)
					b16BoundaryStop(t, s, ticket)
				}
				s = world.restart(t)
				for range 3 {
					if err := s.DispatchLocal(t.Context(), ack, effect); err == nil {
						t.Fatal("重启后旧调用复活")
					}
				}
				peer.count(t, "workspace", want, call.CallID)
				data, err := os.ReadFile(filepath.Join(world.origin, "labels.json"))
				must(t, err)
				wantData := string(old)
				if want == 1 {
					wantData = strings.Replace(wantData, "Sing in", "Sign in", 1)
				}
				if string(data) != wantData {
					t.Fatal("原工作区实际内容不符")
				}
				clone, err := os.ReadFile(filepath.Join(world.x.clone, "labels.json"))
				must(t, err)
				if string(clone) != original {
					t.Fatal("误写对照副本")
				}
				if world.cloud != nil {
					actual, err := s.WorkspaceWriter(t.Context(), ticket)
					must(t, err)
					if actual != writer {
						t.Fatal("未知或重启改变原写权", actual, writer)
					}
				}
				t.Logf("%s %s：原工作区实收 %d；副本、撤权及重启后新增 0", mode, point, want)
			})
		}
	}
}

type b16BoundaryChannel struct {
	ledger  *store.Store
	peer    *b16BoundaryPeer
	before  func()
	calls   int
	unknown bool
}

func (c *b16BoundaryChannel) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	if c.before != nil {
		c.before()
		c.before = nil
	}
	if c.unknown {
		return engine.Observation{Address: a, Status: "not_visible", Allowed: true}, nil
	}
	return engine.Observation{Address: a, Status: "absent", Allowed: true}, nil
}

func (c *b16BoundaryChannel) ReceiveInline(ctx context.Context, m engine.Message) (engine.Observation, error) {
	if !engine.TakeSubmission(ctx, c.ledger, m.Address) {
		return engine.Observation{}, protocol.ErrDenied
	}
	c.calls++
	err := c.peer.exchange(b16BoundaryRequest{Kind: "channel", Key: m.Address.Key, Message: m})
	c.unknown = err != nil
	if err != nil {
		return engine.Observation{}, err
	}
	return engine.Observation{Address: m.Address, Status: "received", ReceiptID: "original"}, nil
}

func TestB16FinalChannelBoundaries(t *testing.T) {
	for _, mode := range []string{"local", "loopback"} {
		for _, point := range []string{"queued", "authorized", "received"} {
			t.Run(mode+"/"+point, func(t *testing.T) {
				world := b16BoundaryWorld(t, mode)
				s := world.x.app.Ledger()
				ticket, reply := queued(t, s)
				peer := b16FinalPeer(t, point, "")
				channel := &b16BoundaryChannel{ledger: s, peer: peer}
				if point == "queued" {
					channel.before = func() { b16BoundaryStop(t, s, ticket) }
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				type sent struct {
					result store.DeliveryState
					err    error
				}
				done := make(chan sent, 1)
				go func() {
					r, err := (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: channel}).Deliver(ctx, reply.Key, time.Now())
					done <- sent{r, err}
				}()
				if point == "authorized" {
					b14Await(t, peer.root, "authorized")
					cancel()
					must(t, os.WriteFile(filepath.Join(peer.root, "abort"), []byte("disconnect"), 0600))
				}
				r := <-done
				if point == "queued" && !errors.Is(r.err, protocol.ErrDenied) || point != "queued" && r.result.State != "unknown" {
					t.Fatal("最终渠道原因不符", r)
				}
				want := 0
				if point == "received" {
					want = 1
					b16BoundaryFollow(t, s, ticket)
				}
				peer.count(t, "channel", want, reply.Key)
				if point != "queued" {
					_, _ = (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: channel}).Deliver(t.Context(), reply.Key, time.Now().Add(time.Minute))
					if channel.calls != 1 {
						t.Fatal("未知回执引发渠道重发", channel.calls)
					}
					b16BoundaryStop(t, s, ticket)
				}
				s = world.restart(t)
				channel.ledger = s
				for range 3 {
					_, _ = (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: channel}).Deliver(t.Context(), reply.Key, time.Now().Add(2*time.Minute))
				}
				peer.count(t, "channel", want, reply.Key)
				wantCalls := 1
				if point == "queued" {
					wantCalls = 0
				}
				if channel.calls != wantCalls {
					t.Fatal("重启或撤权重新投递原回复")
				}
				t.Logf("%s %s：原回复实收 %d；未知、撤权和重启后新增 0", mode, point, want)
			})
		}
	}
}

func TestB16FinalReceiverCapability(t *testing.T) {
	out := runner.NewSyntheticModelExit(provider.Route{}, func() (store.Preparation, string) { return store.Preparation{}, "" })
	pipe, ok := any(out).(b16ModelPipe)
	if !ok {
		t.Fatal("原模型替身没有固定独立接收端，不能以 Engine 自报计数证明最终收件")
	}
	if err := pipe.ConnectSyntheticPipe(nil, nil); err == nil {
		t.Fatal("缺少显式无账号接收能力仍被放行")
	}
}
