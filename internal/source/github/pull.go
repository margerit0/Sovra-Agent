package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type PullObservation struct {
	EffectID, TargetRef, Status, ReceiptID, URL string
	Allowed                                     bool
}
type PullService interface {
	LookupPull(context.Context, store.PullDelivery) (PullObservation, error)
}
type inlinePullReceiver interface {
	ReceivePullInline(context.Context, store.PullDelivery) (PullObservation, error)
}
type PullDelivery struct {
	Ledger  *store.Store
	Service PullService
}
type PullClient struct {
	client *Client
	web    string
}

// 默认只查询。独立的同步接收能力须由受信宿主另行提供，普通客户端不实现它。
func NewPullClient(c *Client, web string) (*PullClient, error) {
	u, err := url.Parse(web)
	if c == nil || err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.String() != web {
		return nil, protocol.ErrDenied
	}
	return &PullClient{client: c, web: web}, nil
}
func PullMarker(p store.PullDelivery) string {
	return "<!-- sovra:pull:v1:" + p.EffectID + ":" + p.Target.Ref() + " -->"
}
func (c *PullClient) body(ctx context.Context, p store.PullDelivery) (string, error) {
	r := p.Reply
	m, err := (engine.Router{Ledger: c.client.ledger}).Original(ctx, engine.Address{Key: r.Key, Destination: r.Destination, Version: r.Version})
	if err != nil || r.Kind != "delivery" || r.Version != p.Target.ResultRevision {
		return "", protocol.ErrDenied
	}
	body, _, err := render(m)
	if err != nil {
		return "", err
	}
	body += "\n\n" + PullMarker(p)
	if len(body) > 64000 {
		return "", protocol.ErrDenied
	}
	return body, nil
}
func (c *PullClient) target(ctx context.Context, p store.PullDelivery) (bool, error) {
	t := p.Target
	cfg := c.client.cfg
	if !t.Valid() || t.Repository != cfg.Policy.Repository || t.RepositoryID != cfg.RepositoryID || t.ResultRevision != p.Reply.Version {
		return false, protocol.ErrDenied
	}
	allowed, err := c.client.target(ctx, engine.Address{Key: p.ReplyKey, Destination: p.Reply.Destination, Version: p.Reply.Version})
	if err != nil {
		return false, err
	}
	var repo struct {
		ID          int64
		Name        string `json:"full_name"`
		Private     bool
		Permissions struct{ Pull, Push bool }
	}
	if _, err = c.client.request(ctx, "/repos/"+t.HeadRepository, nil, &repo); err != nil {
		return false, err
	}
	if repo.ID != t.HeadRepositoryID || repo.Name != t.HeadRepository || !repo.Private || !repo.Permissions.Pull {
		return false, protocol.ErrDenied
	}
	for _, branch := range []struct{ repo, name, sha string }{{t.HeadRepository, t.HeadBranch, t.HeadSHA}, {t.Repository, t.BaseBranch, t.BaseSHA}} {
		var b struct {
			Name   string
			Commit struct{ SHA string }
		}
		if _, err = c.client.request(ctx, "/repos/"+branch.repo+"/branches/"+url.PathEscape(branch.name), nil, &b); err != nil {
			return false, err
		}
		if b.Name != branch.name || b.Commit.SHA != branch.sha {
			return false, protocol.ErrDenied
		}
	}
	return allowed && repo.Permissions.Push, nil
}

type pullObject struct {
	ID, Number       int64
	State, URL, Body string
	HTML             string `json:"html_url"`
	User             actor
	Head, Base       struct {
		Ref, SHA string
		Repo     struct {
			ID   int64
			Name string `json:"full_name"`
		}
	}
}

func (c *PullClient) matches(p store.PullDelivery, x pullObject, body string) bool {
	t := p.Target
	id, err := x.User.identity()
	number := strconv.FormatInt(x.Number, 10)
	return err == nil && id.ID == c.client.cfg.Policy.AgentID && x.ID > 0 && x.Number > 0 && (x.State == "open" || x.State == "closed") && x.Body == body &&
		x.URL == c.client.cfg.API+"/repos/"+t.Repository+"/pulls/"+number && x.HTML == c.web+"/"+t.Repository+"/pull/"+number &&
		x.Head.Repo.ID == t.HeadRepositoryID && x.Head.Repo.Name == t.HeadRepository && x.Head.Ref == t.HeadBranch && x.Head.SHA == t.HeadSHA &&
		x.Base.Repo.ID == t.RepositoryID && x.Base.Repo.Name == t.Repository && x.Base.Ref == t.BaseBranch && x.Base.SHA == t.BaseSHA
}

// 查全部状态和所有页，逐项复核提交及完整交付正文。空集从不产生 absent。
func (c *PullClient) LookupPull(ctx context.Context, p store.PullDelivery) (PullObservation, error) {
	o := PullObservation{EffectID: p.EffectID, TargetRef: p.Target.Ref(), Status: "unknown"}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, err := c.body(ctx, p)
	if err != nil {
		return o, err
	}
	o.Allowed, err = c.target(ctx, p)
	if err != nil {
		return o, err
	}
	t := p.Target
	path := "/repos/" + t.Repository + "/pulls"
	var found *pullObject
	for page := int64(1); page <= 100; page++ {
		q := url.Values{"state": {"all"}, "head": {strings.Split(t.HeadRepository, "/")[0] + ":" + t.HeadBranch}, "base": {t.BaseBranch}, "per_page": {"100"}, "page": {strconv.FormatInt(page, 10)}}
		var list []pullObject
		h, err := c.client.request(ctx, path+"?"+q.Encode(), nil, &list)
		if err != nil {
			return o, err
		}
		if list == nil || len(list) > 100 {
			return o, errResponse
		}
		for _, x := range list {
			if !c.matches(p, x, body) || found != nil && found.ID != x.ID {
				return o, errResponse
			}
			copy := x
			found = &copy
		}
		link := h.Get("Link")
		if link != "" {
			// 仅接受同一查询的下一页，不使用远端提供的地址派工或跳转。
			q.Set("page", strconv.FormatInt(page+1, 10))
			if link != "<"+c.client.cfg.API+path+"?"+q.Encode()+">; rel=\"next\"" {
				return o, errResponse
			}
			continue
		}
		if found != nil {
			o.Status, o.ReceiptID, o.URL = "received", strconv.FormatInt(found.ID, 10), found.HTML
		} else {
			o.Status = "not_visible"
		}
		return o, nil
	}
	return o, errResponse
}

type pullPermitKey struct{}
type pullPermit struct {
	ledger         *store.Store
	effect, target string
	used           atomic.Bool
}

func takePull(ctx context.Context, s *store.Store, p store.PullDelivery) bool {
	permit, ok := ctx.Value(pullPermitKey{}).(*pullPermit)
	return ok && permit.ledger == s && permit.effect == p.EffectID && permit.target == p.Target.Ref() && permit.used.CompareAndSwap(false, true)
}

// SendPull 不能直接调用。仅消费本次最终提交回调的许可，无重试、推送或后台发送。
func (c *PullClient) SendPull(ctx context.Context, p store.PullDelivery) (PullObservation, error) {
	o := PullObservation{EffectID: p.EffectID, TargetRef: p.Target.Ref(), Status: "unknown"}
	if !takePull(ctx, c.client.ledger, p) {
		return o, protocol.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, err := c.body(ctx, p)
	if err != nil {
		return o, err
	}
	allowed, err := c.target(ctx, p)
	if err != nil {
		return o, err
	}
	if !allowed {
		return o, protocol.ErrDenied
	}
	data, _ := json.Marshal(map[string]any{"title": fmt.Sprintf("Sovra 工单 %d 的修复", p.Reply.TicketID), "body": body, "head": strings.Split(p.Target.HeadRepository, "/")[0] + ":" + p.Target.HeadBranch, "base": p.Target.BaseBranch})
	var ack pullObject
	if _, err = c.client.request(ctx, "/repos/"+p.Target.Repository+"/pulls", data, &ack); err != nil {
		return o, err
	}
	if !c.matches(p, ack, body) {
		return o, errResponse
	}
	o.Status, o.ReceiptID, o.URL = "received", strconv.FormatInt(ack.ID, 10), ack.HTML
	return o, nil
}
func pullResolution(p store.PullDelivery, o PullObservation, err error) store.PullResolution {
	if err != nil || o.EffectID != p.EffectID || o.TargetRef != p.Target.Ref() {
		return store.PullResolution{State: "unknown"}
	}
	if o.Status == "received" && o.ReceiptID != "" && o.URL != "" {
		return store.PullResolution{State: "sent", ReceiptID: o.ReceiptID, URL: o.URL}
	}
	if o.Status == "absent" && o.ReceiptID == "" && o.URL == "" && o.Allowed {
		return store.PullResolution{State: "sending"}
	}
	return store.PullResolution{State: "unknown"}
}
func (d PullDelivery) Deliver(ctx context.Context, effect string) (store.PullDelivery, error) {
	if d.Ledger == nil || d.Service == nil {
		return store.PullDelivery{}, protocol.ErrDenied
	}
	p, err := d.Ledger.CheckPull(ctx, effect)
	if err != nil || p.State == "sent" {
		return p, err
	}
	o, err := d.Service.LookupPull(ctx, p)
	result := pullResolution(p, o, err)
	var send func() store.PullResolution
	if result.State == "sending" && p.Allowed {
		receiver, ok := d.Service.(inlinePullReceiver)
		if !ok {
			return p, protocol.ErrDenied
		}
		send = func() store.PullResolution {
			permit := &pullPermit{ledger: d.Ledger, effect: p.EffectID, target: p.Target.Ref()}
			defer permit.used.Store(true)
			o, err := receiver.ReceivePullInline(context.WithValue(ctx, pullPermitKey{}, permit), p)
			resolved := pullResolution(p, o, err)
			if resolved.State == "sending" {
				resolved = store.PullResolution{State: "unknown"}
			}
			return resolved
		}
	}
	return d.Ledger.ResolvePull(ctx, p, result, send)
}
