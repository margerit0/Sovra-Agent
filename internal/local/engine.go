package local

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// EngineHost 只装配受控回环。真实主机、客户端和最终出口须另行核准。
// 证书、监听器及原工具能力来自 Go 宿主，配置与环境均不能创建它们。
type EngineHost struct {
	Ref         string
	Certificate tls.Certificate
	Roots       *x509.CertPool
	Listener    net.Listener
	Body        func(*store.Store) http.Handler
	Remote      RemoteWorkspace
	Isolated    bool
}

type RemoteWorkspace struct {
	Ref    protocol.Workspace
	Device string
	Open   func(context.Context, *store.Store, protocol.Assignment, net.Conn, int64) (*runner.RemoteTool, error)
}

func (*EngineHost) UnmarshalJSON([]byte) error { return ErrDisabled }
func (EngineHost) Format(s fmt.State, _ rune)  { _, _ = io.WriteString(s, "local.EngineHost") }

type remoteWorkspace struct {
	ref  protocol.Workspace
	open func(context.Context, *store.Store, protocol.Assignment) (*engine.ToolRoute, error)
}

type enginePeer struct {
	conn       net.Conn
	control    *protocol.Control
	generation int64
}

type EngineApp struct {
	*App
	host       EngineHost
	server     *http.Server
	done       chan error
	mu         sync.Mutex
	peers      map[string]enginePeer
	closed     bool
	closeOnce  sync.Once
	closeError error
}

func (*EngineApp) Format(s fmt.State, _ rune) { _, _ = io.WriteString(s, "local.EngineApp") }

func OpenEngine(ctx context.Context, c EngineConfig, h Host) (*EngineApp, error) {
	if c.Config.Validate() != nil || !refPattern.MatchString(c.TransportRef) {
		return nil, ErrConfig
	}
	if h.Engine == nil || h.Runner != nil || !h.Engine.Isolated || h.Engine.Ref != c.TransportRef ||
		h.Engine.Listener == nil || h.Engine.Roots == nil || len(h.Engine.Certificate.Certificate) != 1 || h.Engine.Certificate.PrivateKey == nil ||
		h.Project.Directory != "" || h.Engine.Remote.Open == nil || !protocol.ValidRef(h.Engine.Remote.Device) ||
		h.Engine.Remote.Ref.Repository != c.Repository || h.Engine.Remote.Ref.Scope != c.Scope || h.Engine.Remote.Ref.ID == "" || h.Engine.Remote.Ref.Base == "" {
		return nil, ErrDisabled
	}
	addr, ok := h.Engine.Listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		return nil, ErrDisabled
	}
	e := &EngineApp{host: *h.Engine, done: make(chan error, 1), peers: map[string]enginePeer{}}
	e.host.Roots = h.Engine.Roots.Clone()
	remote := &remoteWorkspace{ref: e.host.Remote.Ref, open: e.tools}
	a, err := open(ctx, c.Config, h, true, remote)
	if err != nil {
		return nil, err
	}
	e.App = a
	mux := http.NewServeMux()
	mux.Handle("/control", protocol.ControlHandlerWithConnect(a.Ledger(), e.connected))
	body := http.NotFoundHandler()
	if e.host.Body != nil {
		body = e.host.Body(a.Ledger())
		if body == nil {
			_ = a.Close()
			return nil, ErrDisabled
		}
	}
	mux.Handle("/", body)
	e.server = protocol.DeviceServer(e.host.Certificate, e.host.Roots, a.Ledger(), mux)
	go func() { e.done <- e.server.ServeTLS(e.host.Listener, "", "") }()
	return e, nil
}

func (e *EngineApp) connected(_ context.Context, conn net.Conn, socket *protocol.Control, registered protocol.Envelope) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || len(e.peers) >= 16 && e.peers[registered.DeviceID].conn == nil {
		return ErrDisabled
	}
	e.peers[registered.DeviceID] = enginePeer{conn, socket, registered.Generation}
	return nil
}

func (e *EngineApp) peer(device string) (enginePeer, error) {
	e.mu.Lock()
	p, ok := e.peers[device]
	closed := e.closed
	e.mu.Unlock()
	if !ok || closed {
		return p, runner.ErrWaitingDevice
	}
	if d, ok := e.Ledger().BoundDevice(p.conn); !ok || d.ID != device {
		return p, runner.ErrWaitingDevice
	}
	return p, nil
}

func (e *EngineApp) live(device string, p enginePeer) bool {
	now, err := e.peer(device)
	return err == nil && now == p
}

func (e *EngineApp) tools(ctx context.Context, s *store.Store, a protocol.Assignment) (*engine.ToolRoute, error) {
	if s != e.Ledger() || a.Workspace != e.host.Remote.Ref {
		return nil, protocol.ErrDenied
	}
	p, err := e.peer(e.host.Remote.Device)
	if err != nil {
		return nil, err
	}
	device, err := e.host.Remote.Open(ctx, s, a, p.conn, p.generation)
	if err != nil || device == nil || !device.Matches(s, e.host.Remote.Device) || device.WorkspaceRef() != a.Workspace || !e.live(e.host.Remote.Device, p) {
		return nil, errors.Join(err, protocol.ErrDenied)
	}
	return engine.NewToolRoute(ctx, s, a, &wireTool{engine: e, peer: p, device: device})
}

func (e *EngineApp) Disconnect(device string) error {
	p, err := e.peer(device)
	if err != nil {
		return err
	}
	return p.control.Close()
}

// ConnectionGeneration 只供受信宿主核对当前接收窗口，不是派工许可。
func (e *EngineApp) ConnectionGeneration(device string) (int64, error) {
	p, err := e.peer(device)
	return p.generation, err
}

func (e *EngineApp) Close() error {
	e.closeOnce.Do(func() {
		e.mu.Lock()
		e.closed = true
		peers := make([]enginePeer, 0, len(e.peers))
		for _, p := range e.peers {
			peers = append(peers, p)
		}
		e.mu.Unlock()
		for _, p := range peers {
			_ = p.control.Close()
		}
		_ = e.server.Close()
		served := <-e.done
		if errors.Is(served, http.ErrServerClosed) {
			served = nil
		}
		e.closeError = errors.Join(served, e.App.Close())
	})
	return e.closeError
}

// wireTool 只在原消息持久登记后进入已有工具端；最后执行仍由原 Engine 核权。
// 回环之外没有本组件默认认可的最终接收能力。
type wireTool struct {
	engine *EngineApp
	peer   enginePeer
	device *runner.RemoteTool
}

func (w *wireTool) WorkspaceRef() protocol.Workspace { return w.device.WorkspaceRef() }
func (w *wireTool) Matches(s *store.Store, device string) bool {
	return w.engine != nil && s == w.engine.Ledger() && device == w.engine.host.Remote.Device && w.device.Matches(s, device)
}

func (w *wireTool) Record(ctx context.Context, message string, c protocol.Call) (protocol.Receipt, error) {
	device := w.engine.host.Remote.Device
	if !w.engine.live(device, w.peer) {
		return protocol.Receipt{}, runner.ErrWaitingDevice
	}
	wire, err := protocol.ToolMessage(c, device, w.peer.generation, "tool-"+rand.Text())
	if err != nil {
		return protocol.Receipt{}, err
	}
	send, recorded, err := w.engine.Ledger().BeginToolControl(ctx, w.peer.conn, c, wire)
	if err != nil {
		return protocol.Receipt{}, err
	}
	if !send && !recorded {
		return protocol.Receipt{}, protocol.ErrUnknown
	}
	if send {
		if err = w.peer.control.Enqueue(wire); err != nil {
			return protocol.Receipt{}, errors.Join(protocol.ErrUnknown, err)
		}
		wait, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for !recorded {
			recorded, err = w.engine.Ledger().ToolControlRecorded(wait, w.peer.conn, c)
			if err != nil {
				return protocol.Receipt{}, errors.Join(protocol.ErrUnknown, err)
			}
			if recorded {
				break
			}
			select {
			case <-wait.Done():
				return protocol.Receipt{}, errors.Join(protocol.ErrUnknown, wait.Err())
			case <-tick.C:
			}
		}
	}
	if !w.engine.live(device, w.peer) {
		return protocol.Receipt{}, protocol.ErrUnknown
	}
	return w.device.Record(ctx, message, c)
}

func (w *wireTool) Run(ctx context.Context, r protocol.Receipt, value string) (runner.Result, error) {
	if !w.engine.live(w.engine.host.Remote.Device, w.peer) {
		return runner.Result{}, runner.ErrWaitingDevice
	}
	return w.device.Run(ctx, r, value)
}
func (w *wireTool) CheckVersion(ctx context.Context, a protocol.Assignment, version string) error {
	if !w.engine.live(w.engine.host.Remote.Device, w.peer) {
		return runner.ErrWaitingDevice
	}
	return w.device.CheckVersion(ctx, a, version)
}
