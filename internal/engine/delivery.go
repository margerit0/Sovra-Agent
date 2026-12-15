package engine

import (
	"context"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"sovra/internal/protocol"
	"sovra/internal/store"
)

type Address struct {
	Key         string
	Destination store.Destination
	Version     string
}

type Message struct {
	Address          Address
	TicketID         int64
	Kind, Text, Base string
	Patch            []byte
}

// Observation 来自可信渠道适配器。空查询、超时或仅 HTTP 成功都不是收件证明。
type Observation struct {
	Address           Address
	Status, ReceiptID string
	Allowed           bool
}

type Channel interface {
	Lookup(context.Context, Address) (Observation, error)
}

// 只有经验证、在调用栈内完成接收的受信实现才提供此能力。
// 普通网络适配器即使支持 Send 也只能查询。返回后不得排队、重试或另行提交。
type inlineReceiver interface {
	ReceiveInline(context.Context, Message) (Observation, error)
}

type Delivery struct {
	Router  Router
	Channel Channel
}

func resolve(a Address, o Observation, err error, lookup bool) store.Resolution {
	unknown := store.Resolution{State: "unknown", Reason: "outcome_unknown"}
	if err != nil || o.Address != a {
		return unknown
	}
	switch o.Status {
	case "received":
		if o.ReceiptID != "" && utf8.ValidString(o.ReceiptID) && len(o.ReceiptID) <= 256 {
			return store.Resolution{State: "sent", Reason: "received", ReceiptID: o.ReceiptID}
		}
	case "absent":
		if !lookup || o.ReceiptID != "" {
			return unknown
		}
		if !o.Allowed {
			return store.Resolution{State: "held", Reason: "audience_denied"}
		}
		return store.Resolution{State: "sending", Reason: "confirmed_absent"}
	case "closed":
		return store.Resolution{State: "held", Reason: "source_closed"}
	case "unwatched", "permanent":
		return store.Resolution{State: "permanent", Reason: o.Status}
	}
	return unknown
}

// 受信适配器只在 ResolveDelivery 的回调内消费一次许可；不能拿预览、旧消息或
// 另一账本的相同键直接调用真实渠道。许可本身不替代渠道侧的目标与权限核对。
type submissionKey struct{}
type submission struct {
	ledger  *store.Store
	address Address
	used    atomic.Bool
}

func TakeSubmission(ctx context.Context, s *store.Store, a Address) bool {
	permit, ok := ctx.Value(submissionKey{}).(*submission)
	return ok && permit.ledger == s && permit.address == a && permit.used.CompareAndSwap(false, true)
}

// Original 仅从原受众可见的事实恢复回复，不接受模型传入的正文或补丁。
func (r Router) Original(ctx context.Context, a Address) (Message, error) {
	reply, err := r.Ledger.VisibleReply(ctx, a.Key, a.Destination)
	if err != nil {
		return Message{}, err
	}
	if reply.Version != a.Version {
		return Message{}, protocol.ErrDenied
	}
	text, err := r.Preview(ctx, a.Key, a.Destination)
	if err != nil {
		return Message{}, err
	}
	m := Message{Address: a, TicketID: reply.TicketID, Kind: reply.Kind, Text: text, Base: reply.Base}
	if reply.Kind == "delivery" {
		m.Patch, err = r.Ledger.Patch(ctx, a.Key, a.Destination)
	}
	return m, err
}

// Deliver 每次至多投递原回复一次。失败后只调度对账，不调用 Worker。
func (d Delivery) Deliver(ctx context.Context, key string, now time.Time) (store.DeliveryState, error) {
	s := d.Router.Ledger
	if d.Channel == nil || s == nil || now.IsZero() {
		return store.DeliveryState{}, protocol.ErrDenied
	}
	prior, query, err := s.CheckDelivery(ctx, key, now)
	if err != nil || !query {
		return prior, err
	}
	a := Address{Key: prior.Key, Destination: prior.Destination, Version: prior.Version}
	observed, err := d.Channel.Lookup(ctx, a)
	result := resolve(a, observed, err, true)
	// 未看见原评论不等于未送达。仅当前账本能证明从未进入过发送窗口时，才可首发。
	if err == nil && observed.Address == a && observed.Status == "not_visible" && observed.ReceiptID == "" && observed.Allowed && !prior.Attempted {
		result = store.Resolution{State: "sending", Reason: "first_submission"}
	}
	var send func() store.Resolution
	if result.State == "sending" && !prior.ReconcileOnly {
		receiver, ok := d.Channel.(inlineReceiver)
		if !ok {
			return prior, protocol.ErrDenied
		}
		m, err := d.Router.Original(ctx, a)
		if err != nil {
			return prior, err
		}
		send = func() store.Resolution {
			permit := &submission{ledger: s, address: a}
			defer permit.used.Store(true)
			ack, err := receiver.ReceiveInline(context.WithValue(ctx, submissionKey{}, permit), m)
			return resolve(a, ack, err, false)
		}
	}
	return s.ResolveDelivery(ctx, prior, now, result, send)
}
