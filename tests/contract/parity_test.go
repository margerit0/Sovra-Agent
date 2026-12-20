package contract_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/local"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type parityRequest struct{ Call, Operation, Action string }
type parityResponse struct {
	Count int
	Calls []parityRequest
}

// 独立无账号接收端不去重。实际收到原调用才追加文件，父端不能自报接收次数。
func TestB16ParityReceiver(t *testing.T) {
	root := os.Getenv("SOVRA_B16_PARITY_RECEIVER")
	if root == "" {
		return
	}
	var received []parityRequest
	d, e := json.NewDecoder(bufio.NewReader(os.Stdin)), json.NewEncoder(os.Stdout)
	for {
		var request parityRequest
		if err := d.Decode(&request); errors.Is(err, io.EOF) {
			return
		} else if err != nil {
			t.Fatal(err)
		}
		if request.Action == "execute" {
			received = append(received, request)
			raw, _ := json.Marshal(received)
			if err := os.WriteFile(filepath.Join(root, "received.json"), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.Encode(parityResponse{len(received), received}); err != nil {
			t.Fatal(err)
		}
	}
}

func parityReceiver(t *testing.T) func(parityRequest) parityResponse {
	t.Helper()
	exe, err := os.Executable()
	parityMust(t, err)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestB16ParityReceiver$")
	cmd.Env = []string{"SOVRA_B16_PARITY_RECEIVER=" + t.TempDir(), "PATH=" + os.Getenv("PATH"), "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	parityMust(t, err)
	out, err := cmd.StdoutPipe()
	parityMust(t, err)
	parityMust(t, cmd.Start())
	d, e := json.NewDecoder(out), json.NewEncoder(in)
	t.Cleanup(func() {
		_ = in.Close()
		trailer, readErr := io.ReadAll(io.MultiReader(d.Buffered(), out))
		err := cmd.Wait()
		contextErr := ctx.Err()
		cancel()
		exit := -1
		if cmd.ProcessState != nil {
			exit = cmd.ProcessState.ExitCode()
		}
		if err != nil || readErr != nil {
			t.Fatalf("独立接收进程 pid=%d exit=%d wait=%v read=%v context=%v stdout=%q stderr=%q", cmd.Process.Pid, exit, err, readErr, contextErr, trailer, stderr.String())
		}
		t.Logf("独立接收进程 pid=%d exit=%d，原 Wait 成功，stdout=%q", cmd.Process.Pid, exit, trailer)
	})
	return func(request parityRequest) parityResponse {
		t.Helper()
		parityMust(t, e.Encode(request))
		var response parityResponse
		parityMust(t, d.Decode(&response))
		return response
	}
}

func parityMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type parityPeer struct {
	conn       net.Conn
	control    *protocol.Control
	runner     *local.RunnerApp
	generation int64
	reconnect  func() parityPeer
}

func parityConnect(t *testing.T, s *store.Store, ws string) parityPeer {
	t.Helper()
	ca := testcert.New(t)
	service, device := ca.Issue(t, "engine.test"), ca.Issue(t, "")
	parityMust(t, s.Pair(t.Context(), 0, protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(device.Leaf.Raw), Roles: []string{}, Workspaces: []string{ws}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	parityMust(t, err)
	registered := make(chan parityPeer, 1)
	server := protocol.DeviceServer(service, ca.Roots, s, protocol.ControlHandlerWithConnect(s, func(_ context.Context, c net.Conn, control *protocol.Control, e protocol.Envelope) error {
		registered <- parityPeer{conn: c, control: control, generation: e.Generation}
		return nil
	}))
	go server.ServeTLS(ln, "", "")
	endpoint, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, device)
	parityMust(t, err)
	journal, err := runner.OpenLocalJournal(filepath.Join(t.TempDir(), "journal"), "pc")
	parityMust(t, err)
	var peers []parityPeer
	var connect func() parityPeer
	connect = func() parityPeer {
		t.Helper()
		r, err := local.OpenRunner(t.Context(), local.RunnerConfig{Version: 1, ConnectionRef: "paired", DeviceRef: "pc", JournalRef: "journal"},
			&local.RunnerHost{ConnectionRef: "paired", Device: "pc", JournalRef: "journal", Endpoint: endpoint, Journal: journal, Isolated: true,
				Capabilities: protocol.Capabilities{TrustRev: 1, Roles: []string{}, Workspaces: []string{ws}}})
		parityMust(t, err)
		var peer parityPeer
		select {
		case peer = <-registered:
		case <-time.After(3 * time.Second):
			t.Fatal("没有实际注册")
		}
		if peer.generation != r.Generation() {
			t.Fatal("接收窗口代次不一致")
		}
		peer.runner, peer.reconnect = r, connect
		peers = append(peers, peer)
		return peer
	}
	t.Cleanup(func() {
		for _, peer := range peers {
			_ = peer.runner.Close()
			_ = peer.control.Close()
			wait, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = peer.runner.Wait(wait)
			cancel()
		}
		_ = server.Close()
		parityMust(t, journal.Close())
	})
	return connect()
}

func parityRecord(t *testing.T, s *store.Store, p parityPeer, c protocol.Call, id string) {
	t.Helper()
	wire, err := protocol.ToolMessage(c, "pc", p.generation, id)
	parityMust(t, err)
	send, recorded, err := s.BeginToolControl(t.Context(), p.conn, c, wire)
	parityMust(t, err)
	if !send || recorded {
		t.Fatal("新调用没有唯一传输意图", send, recorded)
	}
	parityMust(t, p.control.Enqueue(wire))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	for {
		known, err := s.ToolControlRecorded(ctx, p.conn, c)
		parityMust(t, err)
		if known {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("接收端未持久登记", ctx.Err())
		case <-time.After(time.Millisecond):
		}
	}
}

func TestB16DeploymentParity(t *testing.T) {
	for _, outcome := range []string{"completed", "unknown", "revoked-first"} {
		for _, mode := range []string{"local", "loopback"} {
			t.Run(outcome+"/"+mode, func(t *testing.T) {
				ctx := t.Context()
				s, _, ticket := accepted(t, domain.Patch)
				w, err := engine.Assign(ctx, s, ticket, binding)
				parityMust(t, err)
				version := protocol.Digest([]byte("initial"))
				op := protocol.Operation{ID: "edit-v1", Action: protocol.Edit, Expected: version, Parameter: protocol.Digest([]byte("change"))}
				c, err := w.Plan(ctx, op)
				parityMust(t, err)
				receive := parityReceiver(t)
				var peer parityPeer
				if mode == "loopback" {
					peer = parityConnect(t, s, binding.ID)
					content := protocol.Digest([]byte("file")) + "." + protocol.Digest([]byte("dependency")) + "." + version
					b, err := s.AdvanceWriter(ctx, w.Assignment(), store.WorkspaceBinding{}, "pc", peer.generation, protocol.Digest([]byte("identity")), content)
					parityMust(t, err)
					ctx = store.WithWorkspaceAction(ctx, &store.WorkspaceAction{Binding: b, Next: content})
					parityRecord(t, s, peer, c, "first")
				}
				ack, err := w.Claim(ctx, "first", c)
				parityMust(t, err)
				if outcome == "revoked-first" {
					parityMust(t, s.Revoke(ctx, ticket))
				}
				effect := func() (string, error) {
					out := receive(parityRequest{c.CallID, c.Operation.ID, "execute"})
					if outcome == "unknown" {
						return "", context.DeadlineExceeded
					}
					return fmt.Sprint(out.Count), nil
				}
				err = w.Execute(ctx, ack, effect)
				want, reason := 1, protocol.ErrConsumed
				if outcome == "revoked-first" {
					want, reason = 0, protocol.ErrDenied
					if !errors.Is(err, protocol.ErrDenied) {
						t.Fatal(err)
					}
				} else if outcome == "unknown" {
					reason = protocol.ErrUnknown
					if !errors.Is(err, protocol.ErrUnknown) {
						t.Fatal(err)
					}
				} else {
					parityMust(t, err)
				}
				if err = w.Execute(ctx, ack, effect); !errors.Is(err, reason) {
					t.Fatal("重复或未知没有保持原原因", err)
				}
				if outcome != "revoked-first" {
					parityMust(t, s.Revoke(ctx, ticket))
				}
				if _, err = w.Claim(ctx, "after-stop", c); !errors.Is(err, protocol.ErrDenied) {
					t.Fatal("撤权后旧业务键重新放行", err)
				}
				actual := receive(parityRequest{Action: "query"})
				if actual.Count != want || want == 1 && (actual.Calls[0].Call != c.CallID || actual.Calls[0].Operation != op.ID) {
					t.Fatal("原业务键或实际接收次数不一致", actual)
				}
				t.Logf("%s %s 原调用 %s/%s，实际接收 %d，撤权后新增 0", mode, outcome, c.Operation.ID, c.CallID, actual.Count)
			})
		}
	}
}

func TestB16ToolControlAcrossConnections(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint("recorded-", known), func(t *testing.T) {
			s, _, ticket := accepted(t, domain.Patch)
			w, err := engine.Assign(t.Context(), s, ticket, binding)
			parityMust(t, err)
			c, err := w.Plan(t.Context(), protocol.Operation{ID: "original", Action: protocol.Edit, Expected: protocol.Digest([]byte("old")), Parameter: protocol.Digest([]byte("change"))})
			parityMust(t, err)
			p := parityConnect(t, s, binding.ID)
			if known {
				parityRecord(t, s, p, c, "first")
			} else {
				wire, err := protocol.ToolMessage(c, "pc", p.generation, "first")
				parityMust(t, err)
				send, recorded, err := s.BeginToolControl(t.Context(), p.conn, c, wire)
				parityMust(t, err)
				if !send || recorded {
					t.Fatal("首个未确认意图丢失")
				}
			}
			for i := range 3 {
				_ = p.control.Close()
				wait, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				ended := p.control.WaitQueue(wait)
				cancel()
				if ended == nil || errors.Is(ended, context.DeadlineExceeded) {
					t.Fatal("断开的控制读写队列未退出", ended)
				}
				_ = p.runner.Close()
				next := p.reconnect()
				if next.generation <= p.generation {
					t.Fatal("重连没有增加代次")
				}
				p = next
				wire, err := protocol.ToolMessage(c, "pc", p.generation, fmt.Sprint("reconnect-", i))
				parityMust(t, err)
				send, recorded, err := s.BeginToolControl(t.Context(), p.conn, c, wire)
				parityMust(t, err)
				if send || recorded != known {
					t.Fatal("新连接或消息号改变原传输事实", send, recorded)
				}
			}
			parityMust(t, s.Revoke(t.Context(), ticket))
			wire, err := protocol.ToolMessage(c, "pc", p.generation, "after-stop")
			parityMust(t, err)
			if send, _, err := s.BeginToolControl(t.Context(), p.conn, c, wire); send || !errors.Is(err, protocol.ErrDenied) {
				t.Fatal("撤权后重连意图再次获准", send, err)
			}
		})
	}
}

func TestB16ToolControlSingleIntent(t *testing.T) {
	s, _, ticket := accepted(t, domain.Patch)
	w, err := engine.Assign(t.Context(), s, ticket, binding)
	parityMust(t, err)
	c, err := w.Plan(t.Context(), protocol.Operation{ID: "original", Action: protocol.Edit, Expected: protocol.Digest([]byte("old")), Parameter: protocol.Digest([]byte("change"))})
	parityMust(t, err)
	p := parityConnect(t, s, binding.ID)
	type result struct {
		send, recorded bool
		err            error
	}
	results := make(chan result, 12)
	for i := range 12 {
		wire, err := protocol.ToolMessage(c, "pc", p.generation, fmt.Sprint("concurrent-", i))
		parityMust(t, err)
		go func() {
			send, recorded, err := s.BeginToolControl(t.Context(), p.conn, c, wire)
			results <- result{send, recorded, err}
		}()
	}
	var sends int
	for range 12 {
		r := <-results
		parityMust(t, r.err)
		if r.recorded {
			t.Fatal("未发送意图被当成接收回执")
		}
		if r.send {
			sends++
		}
	}
	if sends != 1 {
		t.Fatal("原调用有多个首发意图", sends)
	}
	changed := c
	changed.Operation.Parameter = protocol.Digest([]byte("different"))
	wire, err := protocol.ToolMessage(changed, "pc", p.generation, "different")
	parityMust(t, err)
	if send, _, err := s.BeginToolControl(t.Context(), p.conn, changed, wire); send || !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("同调用异文没有拒绝", send, err)
	}
}
