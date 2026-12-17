package protocol

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"net"
	"net/http"
	"time"
)

type Device struct {
	ID, CertRef       string
	TrustRev          int64
	Roles, Workspaces []string
}

func (d Device) Valid() bool {
	raw, err := hex.DecodeString(d.CertRef)
	if err != nil || len(raw) != 32 || hex.EncodeToString(raw) != d.CertRef || !ValidRef(d.ID) || d.TrustRev < 1 || !ValidRefs(d.Roles) || !ValidRefs(d.Workspaces) {
		return false
	}
	for _, r := range d.Roles {
		if r != "router" && r != "worker" {
			return false
		}
	}
	return true
}

type Trust interface {
	BindDevice(context.Context, net.Conn, string, time.Time) error
	BoundDevice(net.Conn) (Device, bool)
	UnbindDevice(net.Conn)
}

type peerKey struct{}

// Peer 只读取 TLS 握手建立的绑定，忽略转发头。
func Peer(r *http.Request) (Device, bool) {
	d, ok := r.Context().Value(peerKey{}).(Device)
	return d, ok
}

type socketKey struct{}

// DeviceServer 交给 ServeTLS 使用。两路都在完整握手和恢复时登记底层连接。
// 劫持后的控制连接由接收方在退出时解除登记。
func DeviceServer(cert tls.Certificate, roots *x509.CertPool, trust Trust, next http.Handler) *http.Server {
	cfg := &tls.Config{Certificates: []tls.Certificate{cert}, ClientCAs: roots, ClientAuth: tls.RequireAndVerifyClientCert, MinVersion: tls.VersionTLS13, NextProtos: []string{"http/1.1"}}
	var ticket [32]byte
	rand.Read(ticket[:])
	cfg.SetSessionTicketKeys([][32]byte{ticket})
	cfg.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if roots == nil || trust == nil {
			return nil, ErrDenied
		}
		c := cfg.Clone()
		c.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.VerifiedChains) == 0 || len(cs.PeerCertificates) == 0 {
				return ErrDenied
			}
			expires := cs.PeerCertificates[0].NotAfter
			for _, cert := range cs.VerifiedChains[0] {
				if cert.NotAfter.Before(expires) {
					expires = cert.NotAfter
				}
			}
			return trust.BindDevice(hello.Context(), hello.Conn, Digest(cs.PeerCertificates[0].Raw), expires)
		}
		return c, nil
	}
	s := &http.Server{TLSConfig: cfg, ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	s.Protocols = new(http.Protocols)
	s.Protocols.SetHTTP1(true)
	s.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if tc, ok := c.(*tls.Conn); ok {
			return context.WithValue(ctx, socketKey{}, tc.NetConn())
		}
		return ctx
	}
	s.ConnState = func(c net.Conn, state http.ConnState) {
		if tc, ok := c.(*tls.Conn); ok && state == http.StateClosed && trust != nil {
			trust.UnbindDevice(tc.NetConn())
		}
	}
	s.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := r.Context().Value(socketKey{}).(net.Conn)
		if raw == nil || r.TLS == nil || trust == nil {
			http.Error(w, "denied", 403)
			return
		}
		d, ok := trust.BoundDevice(raw)
		if !ok {
			http.Error(w, "denied", 403)
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), peerKey{}, d)))
	})
	return s
}

// Endpoint 的服务地址、证书指纹和独立密钥来自设备宿主。消息不能选择目标。
type Endpoint struct {
	address string
	config  *tls.Config
}

func NewEndpoint(address, serverName, certRef string, roots *x509.CertPool, key tls.Certificate) (*Endpoint, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil || host == "" || port == "" || roots == nil || serverName == "" || len(certRef) != 64 || key.PrivateKey == nil {
		return nil, ErrDenied
	}
	cfg := &tls.Config{ServerName: serverName, RootCAs: roots.Clone(), Certificates: []tls.Certificate{key}, MinVersion: tls.VersionTLS13, ClientSessionCache: tls.NewLRUClientSessionCache(2),
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.VerifiedChains) == 0 || len(cs.PeerCertificates) == 0 || Digest(cs.PeerCertificates[0].Raw) != certRef {
				return ErrDenied
			}
			return nil
		}}
	return &Endpoint{address, cfg}, nil
}

// 每次显式建立独立的 HTTPS 通道，不共享控制连接，不读代理环境或跟随重定向。
func (e *Endpoint) Open(ctx context.Context, control bool) (*http.Response, error) {
	path := "/body"
	if control {
		path = "/control"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+e.address+path, nil)
	if err != nil || req.Host != e.address || req.URL.User != nil {
		return nil, ErrDenied
	}
	return e.roundTrip(req)
}

func (e *Endpoint) roundTrip(req *http.Request) (*http.Response, error) {
	tr := &http.Transport{TLSClientConfig: e.config, DisableCompression: true, ExpectContinueTimeout: 15 * time.Second, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 5 * time.Second}
	resp, err := tr.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, ErrDenied
	}
	return resp, nil
}
