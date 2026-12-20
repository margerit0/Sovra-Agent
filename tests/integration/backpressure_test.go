package integration_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
)

// 原生 TLS 回环中的写屏障模拟对端慢读；期限、关闭和双向读取仍分别生效。
// entered 证明写者已经受阻，不从缓冲大小或经过的时间推断。
type b16SlowConn struct {
	net.Conn
	hold     atomic.Bool
	deadline atomic.Int64
	entered  chan struct{}
	release  chan struct{}
	closed   chan struct{}
	enter    sync.Once
	close    sync.Once
}

func (c *b16SlowConn) Write(b []byte) (int, error) {
	if c.hold.Load() {
		c.enter.Do(func() { close(c.entered) })
		deadline := time.Unix(0, c.deadline.Load())
		timer := time.NewTimer(max(time.Until(deadline), 0))
		defer timer.Stop()
		select {
		case <-c.release:
		case <-c.closed:
			return 0, net.ErrClosed
		case <-timer.C:
			return 0, os.ErrDeadlineExceeded
		}
	}
	return c.Conn.Write(b)
}
func (c *b16SlowConn) SetWriteDeadline(t time.Time) error {
	c.deadline.Store(t.UnixNano())
	return c.Conn.SetWriteDeadline(t)
}
func (c *b16SlowConn) SetDeadline(t time.Time) error {
	c.deadline.Store(t.UnixNano())
	return c.Conn.SetDeadline(t)
}
func (c *b16SlowConn) Close() error {
	c.close.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

type b16SlowListener struct {
	net.Listener
	accepted chan *b16SlowConn
}

func (l b16SlowListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	s := &b16SlowConn{Conn: c, entered: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
	select {
	case l.accepted <- s:
	default:
		// 记录名额不属于网络名额，正文连接不能阻塞监听器。
	}
	return s, nil
}

type b16ObservedControl struct {
	*store.Store
	endpoint *protocol.Endpoint
	notice   chan struct{}
	first    chan struct{}
	block    chan struct{}
	once     sync.Once
	seen     sync.Once
}

func (s *b16ObservedControl) RecordControl(ctx context.Context, c net.Conn, dir protocol.Direction, wire []byte) ([]byte, error) {
	reply, err := s.Store.RecordControl(ctx, c, dir, wire)
	if err != nil {
		return nil, err
	}
	var e protocol.Envelope
	if json.Unmarshal(wire, &e) != nil {
		return nil, protocol.ErrEnvelope
	}
	if e.Type == "offline_notice" {
		s.seen.Do(func() { close(s.notice) })
	}
	if e.Type == "heartbeat" {
		wait := false
		s.once.Do(func() { close(s.first); wait = true })
		if wait && s.block != nil {
			select {
			case <-s.block:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		// 返回合法的完整 64 KiB 消息，独立于账本中的短回执。
		reply = append(reply, []byte(strings.Repeat(" ", protocol.MaxMessage-len(reply)))...)
	}
	return reply, nil
}

func b16ControlPair(t *testing.T, block chan struct{}, bodies ...http.Handler) (*protocol.Control, *b16SlowConn, *b16ObservedControl) {
	t.Helper()
	ctx := t.Context()
	db, err := store.Open(ctx, store.Location{Dir: filepath.Join(t.TempDir(), "ledger")})
	must(t, err)
	t.Cleanup(func() { must(t, db.Close()) })
	ca := testcert.New(t)
	service, key := ca.Issue(t, "engine.test"), ca.Issue(t, "")
	must(t, db.Pair(ctx, 0, protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(key.Leaf.Raw), Roles: []string{}, Workspaces: []string{}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	l := b16SlowListener{ln, make(chan *b16SlowConn, 2)}
	observed := &b16ObservedControl{Store: db, notice: make(chan struct{}), first: make(chan struct{}), block: block}
	control := protocol.ControlHandler(observed)
	if len(bodies) > 0 {
		mux := http.NewServeMux()
		mux.Handle("/control", control)
		mux.Handle("/body", bodies[0])
		control = mux
	}
	server := protocol.DeviceServer(service, ca.Roots, db, control)
	go server.ServeTLS(l, "", "")
	t.Cleanup(func() { server.Close() })
	endpoint, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, key)
	must(t, err)
	observed.endpoint = endpoint
	c, err := endpoint.DialControl(ctx)
	must(t, err)
	t.Cleanup(func() { c.Close() })
	must(t, c.Write([]byte(`{"v":1,"id":"register","type":"register","device_id":"pc","generation":0,"body":{"trust_rev":1,"roles":[],"workspace_refs":[],"slots":0}}`)))
	e, err := c.Receive()
	must(t, err)
	if e.Type != "registered" || e.Generation != 1 {
		t.Fatal(e)
	}
	return c, <-l.accepted, observed
}

func b16Heartbeat(id string) []byte {
	return []byte(`{"v":1,"id":"` + id + `","type":"heartbeat","device_id":"pc","generation":1,"body":{"trust_rev":1,"roles":[],"workspace_refs":[],"slots":0}}`)
}

func TestB16BackpressureReadWhileWriterSlow(t *testing.T) {
	c, slow, db := b16ControlPair(t, nil)
	slow.hold.Store(true)
	must(t, c.Write(b16Heartbeat("first")))
	select {
	case <-slow.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("没有复现写者受阻")
	}
	must(t, c.Write([]byte(`{"v":1,"id":"urgent","type":"offline_notice","device_id":"pc","generation":1,"body":{"reason":"sleep"}}`)))
	select {
	case <-db.notice:
		// 控制已从相反方向实收并持久登记，原写者仍未返回。
	case <-time.After(time.Second):
		t.Error("慢读阻断了独立读循环：控制未登记")
	}
	close(slow.release)
	for range 2 {
		_, err := c.Receive()
		must(t, err)
	}
	t.Log("释放后两份原回执送达；释放前控制登记另按断言判定")
}

func TestB16BackpressureOrdinaryQueueFull(t *testing.T) {
	block := make(chan struct{})
	c, _, db := b16ControlPair(t, block)
	must(t, c.Write(b16Heartbeat("first")))
	<-db.first
	for i := range 64 {
		must(t, c.Write(b16Heartbeat("normal-"+strconv.Itoa(i))))
	}
	must(t, c.Write([]byte(`{"v":1,"id":"urgent","type":"offline_notice","device_id":"pc","generation":1,"body":{"reason":"voluntary"}}`)))
	select {
	case <-db.notice:
	case <-time.After(time.Second):
		t.Error("普通处理与队列满挡住了控制读取和登记")
	}
	close(block)
	c.Close()
}

func TestB16BackpressureTimeoutAndDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		t.Run(map[bool]string{false: "timeout", true: "disconnect"}[disconnect], func(t *testing.T) {
			c, slow, db := b16ControlPair(t, nil)
			slow.hold.Store(true)
			must(t, c.Write(b16Heartbeat("one-original")))
			<-slow.entered
			began := time.Now()
			if disconnect {
				c.Close()
			}
			_, err := c.Receive()
			if !disconnect && time.Since(began) > 6*time.Second {
				t.Error("5 秒写期限后 TLS 仍等待自己的写告警或关闭锁", time.Since(began))
			}
			if err == nil || !errors.Is(err, io.EOF) && !disconnect && t.Context().Err() != nil {
				t.Fatal(err)
			}
			select {
			case <-slow.closed:
			case <-time.After(6 * time.Second):
				t.Fatal("失效写者没有关闭原连接")
			}
			x, ok := db.Store.BoundDevice(slow)
			if ok || x.ID != "" {
				t.Fatal("失效连接仍受信", x)
			}
			t.Log("原消息只登记一次；失效连接关闭，未重建或重发原操作")
		})
	}
}

func TestB16ListenerRecordingDoesNotBlock(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	l := b16SlowListener{ln, make(chan *b16SlowConn, 1)}
	for range 4 {
		peer, err := net.Dial("tcp", ln.Addr().String())
		must(t, err)
		accepted := make(chan net.Conn, 1)
		go func() { c, _ := l.Accept(); accepted <- c }()
		select {
		case c := <-accepted:
			c.Close()
		case <-time.After(time.Second):
			peer.Close()
			t.Fatal("观察通道满时接入阻塞")
		}
		peer.Close()
	}
}

type b16QueueConnection struct {
	conn  net.Conn
	queue *protocol.Control
}
type b16StopLedger struct {
	*store.Store
	recorded chan struct{}
}

func (s b16StopLedger) RecordControl(ctx context.Context, c net.Conn, dir protocol.Direction, b []byte) ([]byte, error) {
	r, err := s.Store.RecordControl(ctx, c, dir, b)
	var e protocol.Envelope
	if err == nil && json.Unmarshal(b, &e) == nil && e.Type == "recorded" {
		s.recorded <- struct{}{}
	}
	return r, err
}

func TestB16ExitReceiverFixture(t *testing.T) {
	path := os.Getenv("SOVRA_B16_EXIT_RECEIVER")
	if path == "" {
		return
	}
	input := bufio.NewScanner(os.Stdin)
	if !input.Scan() {
		os.Exit(81)
	}
	e, err := protocol.Decode(strings.NewReader(input.Text()), protocol.FromEngine)
	if err != nil || e.Type != "stop_assignment" {
		os.Exit(82)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		os.Exit(83)
	}
	_, err = f.Write([]byte(input.Text()))
	if err == nil {
		err = f.Sync()
	}
	if err != nil || f.Close() != nil {
		os.Exit(84)
	}
	_, _ = io.WriteString(os.Stdout, "receiver-recorded\n")
	if !input.Scan() || input.Text() != "exit" {
		os.Exit(85)
	}
	os.Exit(0)
}

func TestB16BackpressureStopFourPoints(t *testing.T) {
	j := newControlJourney(t)
	ctx := t.Context()
	ca := testcert.New(t)
	service, key := ca.Issue(t, "engine.test"), ca.Issue(t, "")
	must(t, j.x.s.Pair(ctx, 0, protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(key.Leaf.Raw), Roles: []string{}, Workspaces: []string{}}))
	connected := make(chan b16QueueConnection, 1)
	ledger := b16StopLedger{j.x.s, make(chan struct{}, 2)}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	srv := protocol.DeviceServer(service, ca.Roots, j.x.s, protocol.ControlHandlerWithConnect(ledger, func(_ context.Context, c net.Conn, q *protocol.Control, _ protocol.Envelope) error {
		connected <- b16QueueConnection{c, q}
		return nil
	}))
	go srv.ServeTLS(ln, "", "")
	defer srv.Close()
	ep, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, key)
	must(t, err)
	c, err := ep.DialControl(ctx)
	must(t, err)
	defer c.Close()
	must(t, c.Write([]byte(`{"v":1,"id":"register","type":"register","device_id":"pc","generation":0,"body":{"trust_rev":1,"roles":[],"workspace_refs":[],"slots":0}}`)))
	_, err = c.Receive()
	must(t, err)
	server := <-connected
	path := filepath.Join(t.TempDir(), "original-stop.json")
	cmd := exec.Command(os.Args[0], "-test.run=^TestB16ExitReceiverFixture$", "-test.v")
	cmd.Env = []string{"SOVRA_B16_EXIT_RECEIVER=" + path, "SYSTEMROOT=" + os.Getenv("SYSTEMROOT")}
	stdin, err := cmd.StdinPipe()
	must(t, err)
	stdout, err := cmd.StdoutPipe()
	must(t, err)
	cmd.Stderr = os.Stderr
	must(t, cmd.Start())
	completed, exited, receiver := make(chan error, 1), make(chan struct{}), make(chan struct{}, 1)
	go func() {
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			if scan.Text() == "receiver-recorded" {
				receiver <- struct{}{}
			}
		}
	}()
	go func() { completed <- cmd.Wait(); close(exited) }()
	defer func() {
		stdin.Close()
		select {
		case <-exited:
		default:
			cmd.Process.Kill()
			<-exited
		}
	}()
	begin := time.Now()
	points := make(chan b16StopPoint, 8)
	var pointLock sync.Mutex
	var sequence int64
	mark := func(name string) {
		pointLock.Lock()
		defer pointLock.Unlock()
		now := time.Now()
		sequence++
		points <- b16StopPoint{name, now.UnixNano(), now.Sub(begin).Nanoseconds(), sequence}
	}
	must(t, c.StartQueue(ctx, protocol.FromRunner, func(ctx context.Context, b []byte) ([]byte, error) {
		e, err := protocol.Decode(strings.NewReader(string(b)), protocol.FromEngine)
		if err != nil {
			return nil, err
		}
		if e.Type != "stop_assignment" {
			return nil, nil
		}
		mark("control_delivered")
		if _, err = stdin.Write(append(b, '\n')); err != nil {
			return nil, err
		}
		select {
		case <-receiver:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		mark("receiver_recorded")
		body, _ := json.Marshal(map[string]string{"ref_id": e.ID, "ticket_id": "1", "decision_id": "stop-original"})
		return json.Marshal(protocol.Envelope{Version: 1, ID: "ack-stop", Type: "recorded", DeviceID: "pc", Generation: 1, Body: body})
	}))
	// 两组原调用只有传输消息号不同，接收端不执行；普通未确认及普通队列均满。
	call := j.edit.Call
	for i := 0; i < protocol.OrdinaryUnconfirmedLimit+protocol.OrdinaryQueueLimit; i++ {
		if i == protocol.OrdinaryUnconfirmedLimit {
			until := time.Now().Add(3 * time.Second)
			for server.queue.QueueStats().OrdinaryUnconfirmed != protocol.OrdinaryUnconfirmedLimit {
				if time.Now().After(until) {
					t.Fatal(server.queue.QueueStats())
				}
				time.Sleep(time.Millisecond)
			}
		}
		body, _ := json.Marshal(map[string]any{"ticket_id": "1", "operation_id": call.Operation.ID, "call_id": call.CallID, "attempt_id": call.AttemptID, "epoch": call.Epoch, "instruction_rev": call.Instruction, "workspace_ref": call.Workspace.ID, "expected_ref": call.Operation.Expected, "action": call.Operation.Action})
		wire, _ := json.Marshal(protocol.Envelope{Version: 1, ID: "old-" + strconv.Itoa(i), Type: "request_tool", DeviceID: "pc", Generation: 1, Body: body})
		_, err = j.x.s.RecordControl(ctx, server.conn, protocol.FromEngine, wire)
		must(t, err)
		must(t, server.queue.Enqueue(wire))
	}
	d, err := engine.Stop(ctx, j.x.s, stopRequest(1))
	must(t, err)
	if d.State != "stopped" {
		t.Fatal(d)
	}
	count(t, inspect(t, j.x.loc), "tickets WHERE phase='stopped'", 1)
	mark("revocation_committed")
	body, _ := json.Marshal(map[string]any{"ticket_id": "1", "decision_id": "stop-original", "attempt_id": call.AttemptID, "epoch": call.Epoch + 1})
	wire, _ := json.Marshal(protocol.Envelope{Version: 1, ID: "stop", Type: "stop_assignment", DeviceID: "pc", Generation: 1, Body: body})
	_, err = j.x.s.RecordControl(ctx, server.conn, protocol.FromEngine, wire)
	must(t, err)
	must(t, server.queue.Enqueue(wire))
	select {
	case <-ledger.recorded:
	case <-time.After(3 * time.Second):
		t.Fatal("控制未得到持久登记回执")
	}
	select {
	case <-exited:
		t.Fatal("登记回执被当成了实际退出")
	default:
	}
	saved, err := os.ReadFile(path)
	must(t, err)
	if string(saved) != string(wire) {
		t.Fatal("独立接收端没有登记原撤权")
	}
	_, err = io.WriteString(stdin, "exit\n")
	must(t, err)
	select {
	case err = <-completed:
		must(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("原接收进程未退出")
	}
	mark("process_exited")
	close(points)
	var evidence []b16StopPoint
	for p := range points {
		evidence = append(evidence, p)
	}
	if len(evidence) != 4 {
		t.Fatal(evidence)
	}
	if !b16StopPointsOrdered(evidence) {
		t.Fatal(evidence)
	}
	data, _ := json.Marshal(evidence)
	t.Logf("原工单 1，独立无账号 PID %d，真实退出码 0，四点=%s", cmd.Process.Pid, data)
	j.start(ctx)
	j.check(t, 0)
}

type b16BodyPool struct {
	mu        sync.Mutex
	transfers map[string]protocol.Transfer
	states    map[string]string
	completed map[string]int
	body      []byte
	started   chan string
	release   chan struct{}
}

func (g *b16BodyPool) Inspect(_ context.Context, d protocol.Device, id string) (protocol.Transfer, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	x, ok := g.transfers[id]
	if !ok || x.DeviceID != d.ID {
		return x, "", protocol.ErrDenied
	}
	return x, g.states[id], nil
}
func (g *b16BodyPool) Claim(_ context.Context, _ protocol.Device, x protocol.Transfer) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.states[x.ID] != "ready" {
		return protocol.ErrConsumed
	}
	g.states[x.ID] = "moving"
	return nil
}
func (g *b16BodyPool) Abort(_ context.Context, x protocol.Transfer, _ int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.states[x.ID] = "unknown"
	return nil
}
func (g *b16BodyPool) Progress(ctx context.Context, _ protocol.Device, x protocol.Transfer, pos int) error {
	if pos == 0 {
		g.started <- x.Direction
		select {
		case <-g.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (g *b16BodyPool) Complete(_ context.Context, _ protocol.Device, x protocol.Transfer, b []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.states[x.ID] == "published" {
		return nil
	}
	if x.Direction == "upload" && !x.Matches(b) {
		return protocol.ErrDenied
	}
	g.states[x.ID] = "published"
	g.completed[x.ID]++
	return nil
}
func (g *b16BodyPool) Download(context.Context, protocol.Transfer) ([]byte, error) {
	return append([]byte(nil), g.body...), nil
}

func TestB16BackpressureIndependentBodyPool(t *testing.T) {
	body := []byte(strings.Repeat("synthetic-body-", 4096))
	g := &b16BodyPool{transfers: map[string]protocol.Transfer{}, states: map[string]string{}, completed: map[string]int{}, body: body, started: make(chan string, 2), release: make(chan struct{})}
	for _, id := range []string{"upload", "download", "third"} {
		dir := id
		if id == "third" {
			dir = "upload"
		}
		g.transfers[id] = protocol.Transfer{ID: id, DeviceID: "pc", Generation: 1, TicketID: 1, Direction: dir, Purpose: "log", ContentRef: "synthetic", VersionRef: "v1", ScopeRef: "scope", Size: len(body), Digest: protocol.Digest(body), ExpiresAt: time.Now().Add(time.Minute).UnixNano()}
		g.states[id] = "ready"
	}
	// 两路正文走真实 TLS；此夹具只核资源隔离，授权另由 T010 回归证明。
	c, _, db := b16ControlPair(t, nil, protocol.TransferHandler(g))
	finished := make(chan error, 2)
	var release sync.Once
	defer release.Do(func() { close(g.release) })
	for _, id := range []string{"upload", "download"} {
		go func() {
			x := g.transfers[id]
			var input []byte
			if x.Direction == "upload" {
				input = body
			}
			got, err := db.endpoint.TransferBody(t.Context(), x, input)
			if err == nil && x.Direction == "download" && string(got) != string(body) {
				err = errors.New("下载未取回原正文")
			}
			finished <- err
		}()
	}
	seen := map[string]bool{}
	for range 2 {
		select {
		case dir := <-g.started:
			seen[dir] = true
		case <-time.After(3 * time.Second):
			t.Fatal("没有同时占满双向正文池")
		}
	}
	if !seen["upload"] || !seen["download"] {
		t.Fatal(seen)
	}
	if _, err := db.endpoint.TransferBody(t.Context(), g.transfers["third"], body); err == nil {
		t.Fatal("正文池满仍接受第三路")
	}
	must(t, c.Write([]byte(`{"v":1,"id":"body-stop","type":"offline_notice","device_id":"pc","generation":1,"body":{"reason":"sleep"}}`)))
	e, err := c.Receive()
	must(t, err)
	if e.Type != "recorded" {
		t.Fatal(e)
	}
	select {
	case <-db.notice:
	default:
		t.Fatal("正文占满期间控制没有持久登记")
	}
	g.mu.Lock()
	moving := g.states["upload"] == "moving" && g.states["download"] == "moving"
	g.mu.Unlock()
	if !moving {
		t.Fatal("控制往返前正文已结束")
	}
	release.Do(func() { close(g.release) })
	for range 2 {
		select {
		case err := <-finished:
			must(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("释放后正文未结束")
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.completed["upload"] != 1 || g.completed["download"] != 1 || g.completed["third"] != 0 {
		t.Fatal(g.completed)
	}
	t.Log("TLS 上传与下载同时占满两个正文名额，第三路拒绝；正文尚未结束时控制实收和登记回执往返，原正文各发布一次")
}

// 序号在互斥区与原记录一同发布，证明四个实际观察点的顺序。
// 相邻 Go 单调采样可相等；倒退、错点、缺点和重复序号仍拒绝。
type b16StopPoint struct {
	Name            string
	Wall, Monotonic int64
	Sequence        int64
}

func b16StopPointsOrdered(points []b16StopPoint) bool {
	names := []string{"revocation_committed", "control_delivered", "receiver_recorded", "process_exited"}
	if len(points) != len(names) {
		return false
	}
	for index, name := range names {
		if points[index].Name != name || points[index].Sequence != int64(index+1) ||
			points[index].Monotonic < 0 || index > 0 && points[index].Monotonic < points[index-1].Monotonic {
			return false
		}
	}
	return true
}

func TestB16StopPointOrder(t *testing.T) {
	base := []b16StopPoint{{"revocation_committed", 1, 10, 1}, {"control_delivered", 1, 10, 2},
		{"receiver_recorded", 1, 10, 3}, {"process_exited", 1, 10, 4}}
	for _, test := range []struct {
		name   string
		change func([]b16StopPoint) []b16StopPoint
		allow  bool
	}{
		{"equal-samples", func(p []b16StopPoint) []b16StopPoint { return p }, true},
		{"increasing-samples", func(p []b16StopPoint) []b16StopPoint {
			for i := range p {
				p[i].Monotonic = int64(10 * (i + 1))
			}
			return p
		}, true},
		{"clock-backward", func(p []b16StopPoint) []b16StopPoint { p[2].Monotonic = 9; return p }, false},
		{"wrong-event-order", func(p []b16StopPoint) []b16StopPoint { p[0].Name, p[1].Name = p[1].Name, p[0].Name; return p }, false},
		{"duplicate-event", func(p []b16StopPoint) []b16StopPoint { p[1].Name = p[0].Name; return p }, false},
		{"duplicate-sequence", func(p []b16StopPoint) []b16StopPoint { p[2].Sequence = 2; return p }, false},
		{"sequence-gap", func(p []b16StopPoint) []b16StopPoint { p[1].Sequence = 3; return p }, false},
		{"missing-point", func(p []b16StopPoint) []b16StopPoint { return p[:3] }, false},
		{"extra-point", func(p []b16StopPoint) []b16StopPoint { return append(p, p[3]) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			points := test.change(append([]b16StopPoint(nil), base...))
			if got := b16StopPointsOrdered(points); got != test.allow {
				t.Fatalf("ordered=%v, want=%v: %+v", got, test.allow, points)
			}
		})
	}
}
