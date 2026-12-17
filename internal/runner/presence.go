package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"time"

	"sovra/internal/protocol"
)

// Presence 只属于一次已注册连接。重连须重新同步后另建，不能复用旧领取门。
type Presence struct {
	mu      sync.Mutex
	stopped bool
}

func (p *Presence) Claim(register func() error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return protocol.ErrDenied
	}
	return register()
}

// 先关闭本地领取门，再尝试通知。是否送达由 Engine 的登记事实决定。
func (p *Presence) Offline(device string, generation int64, id, reason string, send func([]byte) error) error {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	body, _ := json.Marshal(map[string]string{"reason": reason})
	wire, err := json.Marshal(protocol.Envelope{Version: 1, Type: "offline_notice", ID: id, DeviceID: device, Generation: generation, Body: body})
	if err != nil {
		return err
	}
	if _, err = protocol.Decode(bytes.NewReader(wire), protocol.FromRunner); err != nil {
		return err
	}
	return send(wire)
}

// 仅对已识别的网络中断退避，证书、认证、版本及未知错误交由维护者处理。
func ReconnectDelay(attempt uint, err error) (time.Duration, bool) {
	var op *net.OpError
	if errors.Is(err, protocol.ErrDenied) || errors.Is(err, protocol.ErrEnvelope) || !(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || errors.As(err, &op) && (op.Op == "dial" || op.Op == "read" || op.Op == "write")) {
		return 0, false
	}
	ceiling := min(time.Second<<min(attempt, 5), 30*time.Second)
	return ceiling/2 + rand.N(ceiling/2), true
}
