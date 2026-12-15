// Package control 只负责同机身份与单次分发。决定、去重与回执历史由动作所属的 Engine 事务负责。
package control

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"regexp"
	"sync"
	"time"

	"sovra/internal/domain"
)

var (
	ErrDenied  = errors.New("管理请求未获准")
	ErrUnknown = errors.New("管理结果未确认，请按原请求号核对")
	label      = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")
)

// Credentials 仅由受信宿主注入。无法证明与项目、角色进程及子进程隔离时保持零值。
type Credentials struct {
	Certificate tls.Certificate `json:"-"`
	Isolated    bool            `json:"-"`
}

func (*Credentials) UnmarshalJSON([]byte) error { return ErrDenied }
func (c Credentials) valid() bool {
	if !c.Isolated || len(c.Certificate.Certificate) != 1 || c.Certificate.PrivateKey == nil {
		return false
	}
	leaf, err := x509.ParseCertificate(c.Certificate.Certificate[0])
	return err == nil && current(leaf)
}

func current(c *x509.Certificate) bool {
	now := time.Now()
	return !now.Before(c.NotBefore) && now.Before(c.NotAfter)
}

type Pin = [sha256.Size]byte

// 一份登记表可跨连接使用。撤销返回时，已取得授权的分发与披露也已结束。
type Bindings struct {
	mu     sync.RWMutex
	people map[Pin]domain.Principal
}

func NewBindings(people map[Pin]domain.Principal) (*Bindings, error) {
	if len(people) == 0 {
		return nil, ErrDenied
	}
	for k, p := range people {
		if k == (Pin{}) || !p.Human() {
			return nil, ErrDenied
		}
	}
	return &Bindings{people: maps.Clone(people)}, nil
}

// Bound 只核对宿主主体是否有独立的证书登记，不接收配置自报的主体。
func (b *Bindings) Bound(p domain.Principal) bool {
	if b == nil || !p.Human() {
		return false
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for _, known := range b.people {
		if known == p {
			return true
		}
	}
	return false
}

func (b *Bindings) Revoke(pin Pin) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.people, pin)
}

type Request struct {
	ID, Action string
	Expected   int64
	Args       json.RawMessage
}

type Receipt struct {
	ID          string
	Fingerprint Pin
	State       string
	Data        json.RawMessage
}

// Call 的主体和指纹只来自本次认证与解码。处理器必须另核动作权限与修订。
type Call struct {
	Request
	actor       domain.Principal
	fingerprint Pin
}

func (c Call) Principal() domain.Principal { return c.actor }
func (c Call) Fingerprint() Pin            { return c.fingerprint }

type Handler func(context.Context, Call) (json.RawMessage, error)

const maxFrame = 256 << 10
const timeout = 10 * time.Second

// 唯一编码同时拒绝多余字段、大小写别名、重复键及尾随值。
func decode(raw []byte, v any) error {
	if json.Unmarshal(raw, v) != nil {
		return ErrDenied
	}
	canonical, err := json.Marshal(v)
	if err != nil || !bytes.Equal(raw, canonical) {
		return ErrDenied
	}
	return nil
}

func readFrame(r io.Reader, v any) error {
	var size uint32
	if binary.Read(r, binary.BigEndian, &size) != nil || size == 0 || size > maxFrame {
		return ErrDenied
	}
	raw := make([]byte, size)
	if _, err := io.ReadFull(r, raw); err != nil {
		return ErrDenied
	}
	return decode(raw, v)
}
func writeFrame(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > maxFrame {
		return ErrDenied
	}
	if err = binary.Write(w, binary.BigEndian, uint32(len(raw))); err != nil {
		return err
	}
	_, err = w.Write(raw)
	return err
}

type Endpoint struct {
	localListener
	credentials Credentials
	bindings    *Bindings
	routes      map[string]Handler
}

// Listen 为一次请求打开本机入口，使用完须关闭。没有默认监听器或自动重试。
func Listen(name string, c Credentials, b *Bindings, routes map[string]Handler) (*Endpoint, error) {
	if !c.valid() || b == nil || len(routes) == 0 {
		return nil, ErrDenied
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	if len(b.people) == 0 || b.people[sha256.Sum256(c.Certificate.Certificate[0])].Human() {
		return nil, ErrDenied
	}
	l, err := listenLocal(name)
	if err != nil {
		return nil, err
	}
	return &Endpoint{l, c, b, maps.Clone(routes)}, nil
}

func (e *Endpoint) Serve(ctx context.Context) error {
	raw, err := e.accept()
	if err != nil {
		return err
	}
	defer raw.Close()
	stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
	defer stop()
	if raw.SetDeadline(time.Now().Add(timeout)) != nil {
		return ErrDenied
	}
	b := e.bindings
	var pin Pin
	conn := tls.Server(raw, &tls.Config{
		Certificates: []tls.Certificate{e.credentials.Certificate}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAnyClientCert, SessionTicketsDisabled: true,
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) != 1 || !current(s.PeerCertificates[0]) {
				return ErrDenied
			}
			pin = sha256.Sum256(s.PeerCertificates[0].Raw)
			b.mu.RLock()
			defer b.mu.RUnlock()
			if !b.people[pin].Human() {
				return ErrDenied
			}
			return nil
		},
	})
	if conn.HandshakeContext(ctx) != nil {
		return ErrDenied
	}
	var req Request
	if readFrame(conn, &req) != nil || !label.MatchString(req.ID) || !label.MatchString(req.Action) || req.Expected < 0 || len(req.Args) == 0 || req.Args[0] != '{' {
		return ErrDenied
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	actor := b.people[pin]
	if !actor.Human() || ctx.Err() != nil || !current(conn.ConnectionState().PeerCertificates[0]) {
		return ErrDenied
	}
	body, _ := json.Marshal(struct {
		Actor string
		Request
	}{actor.ID, req})
	reply := Receipt{ID: req.ID, Fingerprint: sha256.Sum256(body), State: "denied"}
	if handler := e.routes[req.Action]; handler != nil {
		data, err := handler(ctx, Call{req, actor, reply.Fingerprint})
		if err == nil {
			reply.State = "ok"
			reply.Data = data
		} else if !errors.Is(err, ErrDenied) {
			reply.State = "unknown"
		}
	}
	if writeFrame(conn, reply) != nil {
		return ErrUnknown
	}
	// Windows 管道关闭时可丢弃未读响应。只等传输确认，不据此判断业务提交。
	var ack [1]byte
	if _, err = io.ReadFull(conn, ack[:]); err != nil || ack[0] != 1 {
		return ErrUnknown
	}
	return nil
}

// Send 在发送请求之前验证固定的 Engine 叶证书和服务名。私钥不经请求传递。
func Send(ctx context.Context, name string, c Credentials, engine *x509.Certificate, req Request) (Receipt, error) {
	if !c.valid() || engine == nil || !current(engine) || bytes.Equal(engine.Raw, c.Certificate.Certificate[0]) {
		return Receipt{}, ErrDenied
	}
	raw, err := dialLocal(name)
	if err != nil {
		return Receipt{}, ErrDenied
	}
	defer raw.Close()
	conn, err := client(ctx, raw, c, engine)
	if err != nil {
		return Receipt{}, ErrDenied
	}
	var reply Receipt
	if writeFrame(conn, req) != nil || readFrame(conn, &reply) != nil || reply.ID != req.ID {
		return Receipt{}, ErrUnknown
	}
	_, _ = conn.Write([]byte{1})
	switch reply.State {
	case "ok":
		return reply, nil
	case "denied":
		return reply, ErrDenied
	default:
		return reply, ErrUnknown
	}
}

func client(ctx context.Context, raw net.Conn, c Credentials, engine *x509.Certificate) (*tls.Conn, error) {
	if raw.SetDeadline(time.Now().Add(timeout)) != nil {
		return nil, ErrDenied
	}
	roots := x509.NewCertPool()
	roots.AddCert(engine)
	conn := tls.Client(raw, &tls.Config{
		Certificates: []tls.Certificate{c.Certificate}, MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: "sovra.local",
		VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.PeerCertificates) != 1 || !s.PeerCertificates[0].Equal(engine) {
				return ErrDenied
			}
			return nil
		},
	})
	return conn, conn.HandshakeContext(ctx)
}
