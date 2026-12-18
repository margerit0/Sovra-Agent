package protocol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"
)

var ErrQueueFull = errors.New("控制连接的对应队列或未确认历史已满")

const (
	OrdinaryQueueLimit       = 32
	ControlQueueLimit        = 16
	OrdinaryUnconfirmedLimit = 8
	ControlUnconfirmedLimit  = 8
	controlHistoryLimit      = 4096
)

// QueueStats 只描述传输，Sent、Recorded 均不证明业务执行或命令退出。
type QueueStats struct {
	OrdinaryQueued, ControlQueued, OrdinaryUnconfirmed, ControlUnconfirmed int
	Sent, Recorded, OrdinaryRejected                                       int
}

type queuedMessage struct {
	wire     []byte
	envelope Envelope
	urgent   bool
	counted  bool
}

type controlFrame struct {
	op   byte
	data []byte
}

type controlQueue struct {
	socket                         *Control
	direction                      Direction
	device                         string
	generation                     int64
	ctx                            context.Context
	cancel                         context.CancelFunc
	handle                         func(context.Context, []byte) ([]byte, error)
	ordinary                       chan queuedMessage
	urgent                         chan queuedMessage
	frames                         chan controlFrame
	wake                           chan struct{}
	done                           chan struct{}
	closeOnce                      sync.Once
	stop                           func() bool
	mu                             sync.Mutex
	low, high, replies, lowReplies []*queuedMessage
	pending                        map[string]*queuedMessage
	seen                           map[string]string
	stats                          QueueStats
	err                            error
}

func controlPriority(e Envelope) bool {
	switch e.Type {
	case "recorded", "offline_notice", "stop_assignment", "interrupt_assignment", "cancel_tool", "reconcile", "tool_result":
		return true
	}
	return false
}

// StartQueue 在注册完成后建立一个读者、一个写者和各自有界的控制/普通
// 登记者。handle 可并发调用，必须在持久登记后才返回回执，不能在其中
// 等业务完成。满载不阻塞读者；普通消息未确认时由原账本保留待核对。
func (c *Control) StartQueue(ctx context.Context, direction Direction, handle func(context.Context, []byte) ([]byte, error)) error {
	if handle == nil || ctx.Err() != nil || direction != FromRunner && direction != FromEngine || (direction == FromRunner) != c.client {
		return ErrDenied
	}
	c.queueMu.Lock()
	defer c.queueMu.Unlock()
	if c.queue != nil || c.generation <= 0 || c.registration.DeviceID == "" {
		return ErrDenied
	}
	live, cancel := context.WithCancel(ctx)
	q := &controlQueue{socket: c, direction: direction, device: c.registration.DeviceID, generation: c.generation,
		ctx: live, cancel: cancel, handle: handle, ordinary: make(chan queuedMessage, OrdinaryQueueLimit),
		urgent: make(chan queuedMessage, ControlQueueLimit), frames: make(chan controlFrame, ControlQueueLimit),
		wake: make(chan struct{}, 1), done: make(chan struct{}), pending: make(map[string]*queuedMessage), seen: make(map[string]string)}
	c.queue = q
	q.stop = context.AfterFunc(ctx, func() { q.fail(ctx.Err()) })
	var workers sync.WaitGroup
	for _, run := range []func(){q.read, q.write, func() { q.process(q.ordinary) }, func() { q.process(q.urgent) }} {
		workers.Go(run)
	}
	go func() { workers.Wait(); q.stop(); close(q.done) }()
	return nil
}

func (c *Control) queued() *controlQueue {
	c.queueMu.RLock()
	defer c.queueMu.RUnlock()
	return c.queue
}

// Enqueue 是非阻塞的交付意图。调用方须先登记原业务键；成功只说明
// 入队，超时或关连接后不重发。即使普通未确认名额用尽，控制仍有独立名额。
func (c *Control) Enqueue(wire []byte) error {
	q := c.queued()
	if q == nil {
		return ErrDenied
	}
	e, err := Decode(bytes.NewReader(wire), q.direction)
	if err != nil {
		return err
	}
	return q.enqueue(wire, e, controlPriority(e))
}

func (q *controlQueue) enqueue(wire []byte, e Envelope, urgent bool) error {
	if e.DeviceID != q.device || e.Generation != q.generation || e.Type == "register" || e.Type == "registered" {
		return ErrEnvelope
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ctx.Err() != nil {
		return ErrDenied
	}
	ack := e.Type == "recorded"
	if !ack {
		fp := Digest(wire)
		if prior, ok := q.seen[e.ID]; ok {
			if prior != fp {
				return ErrConflict
			}
			return nil
		}
		if len(q.seen) >= controlHistoryLimit {
			return ErrQueueFull
		}
	}
	lane, limit := &q.low, OrdinaryQueueLimit
	if ack && !urgent {
		lane = &q.lowReplies
	}
	if urgent {
		lane, limit = &q.high, ControlQueueLimit
		if ack {
			lane = &q.replies
		}
	}
	if len(*lane) >= limit || !urgent && len(q.low)+len(q.lowReplies) >= limit {
		if !urgent {
			q.stats.OrdinaryRejected++
		}
		return ErrQueueFull
	}
	m := &queuedMessage{wire: bytes.Clone(wire), envelope: e, urgent: urgent}
	*lane = append(*lane, m)
	if !ack {
		q.pending[e.ID], q.seen[e.ID] = m, Digest(wire)
	}
	q.signal()
	return nil
}

func (q *controlQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *controlQueue) fail(err error) {
	q.closeOnce.Do(func() {
		q.mu.Lock()
		q.err = err
		q.mu.Unlock()
		q.cancel()
		if q.socket.queueClosed != nil {
			q.socket.queueClosed()
		}
		_ = q.socket.closeTransport()
		if q.socket.stop != nil {
			q.socket.stop()
		}
	})
}

func (c *Control) WaitQueue(ctx context.Context) error {
	q := c.queued()
	if q == nil {
		return ErrDenied
	}
	select {
	case <-q.done:
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Control) QueueStats() QueueStats {
	q := c.queued()
	if q == nil {
		return QueueStats{}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	x := q.stats
	x.OrdinaryQueued, x.ControlQueued = len(q.low)+len(q.lowReplies), len(q.high)+len(q.replies)
	return x
}

func (q *controlQueue) read() {
	direction := FromRunner
	if q.direction == FromRunner {
		direction = FromEngine
	}
	for q.ctx.Err() == nil {
		wire, err := q.socket.read()
		if err != nil {
			q.fail(err)
			return
		}
		e, err := Decode(bytes.NewReader(wire), direction)
		if err != nil || e.DeviceID != q.device || e.Generation != q.generation || e.Type == "registered" || e.Type == "register" {
			q.fail(ErrEnvelope)
			return
		}
		m := queuedMessage{wire: wire, envelope: e, urgent: controlPriority(e)}
		lane := q.ordinary
		if m.urgent {
			lane = q.urgent
		}
		select {
		case lane <- m:
		default:
			if m.urgent {
				q.fail(ErrQueueFull)
				return
			}
			q.mu.Lock()
			q.stats.OrdinaryRejected++
			q.mu.Unlock()
			// 不确认丢弃的普通消息，不占控制名额；发送方保留原意图。
		}
	}
}

func (q *controlQueue) process(lane <-chan queuedMessage) {
	for {
		select {
		case <-q.ctx.Done():
			return
		case m := <-lane:
			if q.ctx.Err() != nil {
				return
			}
			reply, err := q.handle(q.ctx, m.wire)
			if err != nil {
				q.fail(err)
				return
			}
			if m.envelope.Type == "recorded" {
				q.confirm(m.envelope)
			}
			if len(reply) == 0 {
				continue
			}
			e, err := Decode(bytes.NewReader(reply), q.direction)
			if err == nil {
				// 普通请求的回执也使用普通队列，不蚕食控制回执的保留空间。
				err = q.enqueue(reply, e, m.urgent)
			}
			if errors.Is(err, ErrQueueFull) && !m.urgent {
				continue
			}
			if err != nil {
				q.fail(err)
				return
			}
		}
	}
}

func (q *controlQueue) confirm(e Envelope) {
	var ack map[string]string
	if json.Unmarshal(e.Body, &ack) != nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	m := q.pending[ack["ref_id"]]
	if m == nil || !m.counted {
		return
	}
	var body map[string]json.RawMessage
	if json.Unmarshal(m.envelope.Body, &body) != nil {
		return
	}
	for _, key := range []string{"ticket_id", "operation_id", "call_id", "decision_id"} {
		if raw, ok := body[key]; ok {
			var want string
			if json.Unmarshal(raw, &want) != nil || ack[key] != want {
				return
			}
		}
	}
	if m.urgent {
		q.stats.ControlUnconfirmed--
	} else {
		q.stats.OrdinaryUnconfirmed--
	}
	q.stats.Recorded++
	delete(q.pending, ack["ref_id"])
	q.signal()
}

func (q *controlQueue) next() *queuedMessage {
	q.mu.Lock()
	defer q.mu.Unlock()
	pop := func(lane *[]*queuedMessage) *queuedMessage {
		m := (*lane)[0]
		(*lane)[0] = nil
		*lane = (*lane)[1:]
		return m
	}
	if len(q.replies) > 0 {
		return pop(&q.replies)
	}
	// 已持久登记的回执不消耗未确认名额，也不能排在等待该回执的普通
	// 请求之后。它仍只占普通空间，不能耗用控制回执的保留队列。
	if len(q.lowReplies) > 0 && len(q.high) == 0 {
		return pop(&q.lowReplies)
	}
	for _, lane := range []*[]*queuedMessage{&q.high, &q.low} {
		if len(*lane) == 0 {
			continue
		}
		m := (*lane)[0]
		if m.envelope.Type == "recorded" {
			return pop(lane)
		}
		if m.urgent && q.stats.ControlUnconfirmed < ControlUnconfirmedLimit || !m.urgent && q.stats.OrdinaryUnconfirmed < OrdinaryUnconfirmedLimit {
			m = pop(lane)
			m.counted = true
			if m.urgent {
				q.stats.ControlUnconfirmed++
			} else {
				q.stats.OrdinaryUnconfirmed++
			}
			return m
		}
	}
	if len(q.lowReplies) > 0 {
		return pop(&q.lowReplies)
	}
	return nil
}

func (q *controlQueue) write() {
	for q.ctx.Err() == nil {
		select {
		case frame := <-q.frames:
			if err := q.socket.writeFrame(frame.op, frame.data); err != nil {
				q.fail(err)
				return
			}
			continue
		default:
		}
		if m := q.next(); m != nil {
			if err := q.socket.writeFrame(1, m.wire); err != nil {
				q.fail(err)
				return
			}
			q.mu.Lock()
			q.stats.Sent++
			q.mu.Unlock()
			continue
		}
		select {
		case <-q.ctx.Done():
			return
		case <-q.wake:
		}
	}
}

func (c *Control) replyFrame(op byte, data []byte) error {
	if q := c.queued(); q != nil {
		select {
		case q.frames <- controlFrame{op, bytes.Clone(data)}:
			q.signal()
			return nil
		case <-q.ctx.Done():
			return io.EOF
		default:
			return ErrQueueFull
		}
	}
	return c.writeFrame(op, data)
}
