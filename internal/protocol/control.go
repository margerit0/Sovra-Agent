package protocol

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// ControlLedger 必须以握手时的底层连接核权，提交后才返回待写的响应。
type ControlLedger interface {
	Trust
	RegisterControl(context.Context, net.Conn, []byte) ([]byte, error)
	RecordControl(context.Context, net.Conn, Direction, []byte) ([]byte, error)
	CloseControl(net.Conn)
}

// ControlHandler 仅挂在 DeviceServer 后。HTTP 失败不能退回其他控制通道。
func ControlHandler(db ControlLedger) http.Handler {
	return ControlHandlerWithConnect(db, nil)
}

// connected 仅由受信 Go 宿主提供，注册和队列建立后取得当前控制通道。
// 回调及传输均不提供工单执行权。
func ControlHandlerWithConnect(db ControlLedger, connected func(context.Context, net.Conn, *Control, Envelope) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := r.Context().Value(socketKey{}).(net.Conn)
		key := r.Header.Get("Sec-WebSocket-Key")
		nonce, err := base64.StdEncoding.DecodeString(key)
		if raw == nil || r.Method != "GET" || r.RequestURI != "/control" || r.Proto != "HTTP/1.1" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 ||
			!upgrade(r.Header) || len(r.Header.Values("Sec-WebSocket-Key")) != 1 || len(r.Header.Values("Sec-WebSocket-Version")) != 1 || r.Header.Get("Sec-WebSocket-Version") != "13" || err != nil || len(nonce) != 16 || len(r.Header.Values("Origin")) != 0 {
			http.Error(w, "invalid upgrade", 400)
			return
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer c.Close()
		defer db.UnbindDevice(raw)
		defer db.CloseControl(raw)
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: " + acceptKey(key) + "\r\n\r\n"); err != nil || rw.Flush() != nil {
			return
		}
		socket := &Control{conn: c, reader: rw.Reader}
		first, err := socket.read()
		if err != nil {
			return
		}
		reply, err := db.RegisterControl(r.Context(), raw, first)
		if err != nil || socket.Write(reply) != nil {
			return
		}
		c.SetReadDeadline(time.Time{})
		registered, err := Decode(bytes.NewReader(reply), FromEngine)
		if err != nil {
			return
		}
		socket.registration, socket.generation = registered, registered.Generation
		socket.queueClosed = func() { db.CloseControl(raw); db.UnbindDevice(raw) }
		if err = socket.StartQueue(r.Context(), FromEngine, func(ctx context.Context, msg []byte) ([]byte, error) {
			return db.RecordControl(ctx, raw, FromRunner, msg)
		}); err != nil {
			return
		}
		defer socket.Close()
		if connected != nil && connected(r.Context(), raw, socket, registered) != nil {
			return
		}
		_ = socket.WaitQueue(r.Context())
	})
}

func upgrade(h http.Header) bool {
	if len(h.Values("Upgrade")) != 1 || !strings.EqualFold(h.Get("Upgrade"), "websocket") {
		return false
	}
	for _, line := range h.Values("Connection") {
		for _, v := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(v), "upgrade") {
				return true
			}
		}
	}
	return false
}

func acceptKey(key string) string {
	// RFC 6455 握手校验值，身份只取自 mTLS。
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// DialControl 由 Runner 主动连出。ctx 同时限定连接寿命。
func (e *Endpoint) DialControl(ctx context.Context) (*Control, error) {
	ctxHandshake, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d := tls.Dialer{Config: e.config}
	c, err := d.DialContext(ctxHandshake, "tcp", e.address)
	if err != nil {
		return nil, err
	}
	socket := &Control{conn: c, client: true}
	socket.stop = context.AfterFunc(ctx, func() { socket.Close() })
	ok := false
	defer func() {
		if !ok {
			socket.Close()
		}
	}()
	deadline, _ := ctxHandshake.Deadline()
	c.SetDeadline(deadline)
	var nonce [16]byte
	rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])
	req, err := http.NewRequestWithContext(ctx, "GET", "https://"+e.address+"/control", nil)
	if err != nil || req.Host != e.address || req.URL.User != nil {
		return nil, ErrDenied
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", key)
	if err = req.Write(c); err != nil {
		return nil, err
	}
	limited := &io.LimitedReader{R: c, N: 16384}
	socket.reader = bufio.NewReader(limited)
	resp, err := http.ReadResponse(socket.reader, req)
	if err != nil || resp.StatusCode != 101 || !upgrade(resp.Header) || len(resp.Header.Values("Sec-WebSocket-Accept")) != 1 ||
		resp.Header.Get("Sec-WebSocket-Accept") != acceptKey(key) || len(resp.Header.Values("Sec-WebSocket-Extensions")) != 0 || len(resp.Header.Values("Sec-WebSocket-Protocol")) != 0 {
		return nil, ErrDenied
	}
	limited.N = 1<<63 - 1
	c.SetDeadline(time.Time{})
	ok = true
	return socket, nil
}

// Control 只协商文本，无扩展。单读者，控制帧和数据帧共用串行写者。
type Control struct {
	conn        net.Conn
	reader      *bufio.Reader
	client      bool
	stop        func() bool
	writer      sync.Mutex
	queueMu     sync.RWMutex
	queue       *controlQueue
	queueClosed func()
	// 首条上行消息由写者记录，后续代次仅由单读者维护。
	registration Envelope
	generation   int64
}

func (c *Control) Close() error {
	if q := c.queued(); q != nil {
		q.fail(io.EOF)
	}
	if c.stop != nil {
		c.stop()
	}
	return c.closeTransport()
}

func (c *Control) closeTransport() error {
	// tls.Conn.Close 会等待正在写入的 TLS 锁。先关闭同一条底层连接，
	// 让慢写、告警和读者都退出，不能再等一个写期限。
	if tlsConn, ok := c.conn.(*tls.Conn); ok {
		_ = tlsConn.NetConn().Close()
	}
	return c.conn.Close()
}
func (c *Control) Receive() (Envelope, error) {
	if c.queued() != nil {
		return Envelope{}, ErrDenied
	}
	msg, err := c.read()
	if err != nil {
		c.Close()
		return Envelope{}, err
	}
	e, err := Decode(bytes.NewReader(msg), FromEngine)
	if err != nil {
		c.Close()
		return Envelope{}, err
	}
	if c.generation == 0 {
		c.writer.Lock()
		reg := c.registration
		c.writer.Unlock()
		if reg.Type != "register" || e.Type != "registered" || e.DeviceID != reg.DeviceID || e.ID != reg.ID {
			c.Close()
			return Envelope{}, ErrEnvelope
		}
		c.generation = e.Generation
	} else if e.Type == "registered" || e.DeviceID != c.registration.DeviceID || e.Generation != c.generation {
		c.Close()
		return Envelope{}, ErrEnvelope
	}
	return e, nil
}

func (c *Control) Write(msg []byte) error {
	if c.queued() != nil {
		return ErrDenied
	}
	if len(msg) > MaxMessage {
		return ErrEnvelope
	}
	return c.writeFrame(1, msg)
}

func (c *Control) writeFrame(op byte, msg []byte) error {
	c.writer.Lock()
	defer c.writer.Unlock()
	if c.client && op == 1 && c.registration.Type == "" {
		c.registration, _ = Decode(bytes.NewReader(msg), FromRunner)
	}
	frame := []byte{128 | op}
	switch n := len(msg); {
	case n < 126:
		frame = append(frame, byte(n))
	case n < 65536:
		frame = binary.BigEndian.AppendUint16(append(frame, 126), uint16(n))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 127), uint64(n))
	}
	if c.client {
		frame[1] |= 128
		var mask [4]byte
		rand.Read(mask[:])
		frame = append(frame, mask[:]...)
		for i, b := range msg {
			frame = append(frame, b^mask[i%4])
		}
	} else {
		frame = append(frame, msg...)
	}
	c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	// TLS 的失败告警也可能写入同一慢连接；期限独立关连接，不能额外等待。
	timeout := time.AfterFunc(5*time.Second, func() { c.Close() })
	defer timeout.Stop()
	_, err := c.conn.Write(frame)
	if err != nil {
		c.Close()
	}
	return err
}

func (c *Control) read() ([]byte, error) {
	var msg []byte
	started := false
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.reader, h[:]); err != nil {
			return nil, err
		}
		fin, op := h[0]&128 != 0, h[0]&15
		masked := h[1]&128 != 0
		n := uint64(h[1] & 127)
		if h[0]&112 != 0 || masked == c.client || op >= 8 && (!fin || n > 125) {
			return nil, ErrEnvelope
		}
		switch n {
		case 126:
			var short uint16
			if binary.Read(c.reader, binary.BigEndian, &short) != nil || short < 126 {
				return nil, ErrEnvelope
			}
			n = uint64(short)
		case 127:
			if binary.Read(c.reader, binary.BigEndian, &n) != nil || n < 65536 {
				return nil, ErrEnvelope
			}
		}
		if op < 8 && n > uint64(MaxMessage-len(msg)) {
			return nil, ErrEnvelope
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(c.reader, mask[:]); err != nil {
				return nil, err
			}
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(c.reader, data); err != nil {
			return nil, err
		}
		if masked {
			for i := range data {
				data[i] ^= mask[i%4]
			}
		}
		switch op {
		case 8:
			if c.queued() == nil {
				c.writeFrame(8, nil)
			}
			return nil, io.EOF
		case 9:
			if err := c.replyFrame(10, data); err != nil {
				return nil, err
			}
			continue
		case 10:
			continue
		case 0, 1:
			if (op == 0) != started {
				return nil, ErrEnvelope
			}
			started = true
			msg = append(msg, data...)
			if fin {
				return msg, nil
			}
		default:
			return nil, ErrEnvelope
		}
	}
}
