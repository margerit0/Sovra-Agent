package engine

import (
	"context"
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
	Send(context.Context, Message) (Observation, error)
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
	var send func() store.Resolution
	if result.State == "sending" {
		text, err := d.Router.Preview(ctx, key, a.Destination)
		if err != nil {
			return prior, err
		}
		m := Message{Address: a, TicketID: prior.TicketID, Kind: prior.Kind, Text: text, Base: prior.Base}
		if prior.Kind == "delivery" {
			m.Patch, err = s.Patch(ctx, key, a.Destination)
			if err != nil {
				return prior, err
			}
		}
		send = func() store.Resolution {
			ack, err := d.Channel.Send(ctx, m)
			return resolve(a, ack, err, false)
		}
	}
	return s.ResolveDelivery(ctx, prior, now, result, send)
}
