package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"sovra/internal/domain"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

var _ engine.Channel = (*Client)(nil)

func (c *Client) comments(ctx context.Context, n int64) ([]commentObject, bool, error) {
	var list []commentObject
	more, err := c.page(ctx, c.thread+"/comments", n, &list)
	if err != nil {
		return nil, false, err
	}
	if list == nil || len(list) > 100 {
		return nil, false, errResponse
	}
	for _, item := range list {
		if item.ID <= 0 || !c.objectURL(item.IssueURL, c.thread) {
			return nil, false, errResponse
		}
	}
	return list, more, nil
}

// 原对话、私有仓库及受众必须都仍受信。目标来自配置，不使用正文、回执或分页给出的地址发送。
func (c *Client) target(ctx context.Context, a engine.Address) (bool, error) {
	p := c.cfg.Policy
	want := store.Destination{Source: p.Source, Repository: p.Repository, Thread: strconv.FormatInt(c.cfg.Number, 10), Audience: p.Requester}
	if a.Key == "" || a.Destination != want {
		return false, protocol.ErrDenied
	}
	reply, err := c.ledger.VisibleReply(ctx, a.Key, a.Destination)
	if err != nil || reply.EventID != c.issueEventID() || reply.Version != a.Version {
		return false, protocol.ErrDenied
	}
	rev, err := c.verifySource(ctx)
	if err != nil {
		return false, err
	}
	var i issueObject
	if _, err = c.request(ctx, c.thread, nil, &i); err != nil {
		return false, err
	}
	if err = c.checkIssue(i); err != nil {
		return false, err
	}
	owner, err := i.User.identity()
	if err != nil || owner.Kind != domain.Human || owner.ID != p.Requester || !loginName.MatchString(i.User.Login) {
		return false, protocol.ErrDenied
	}
	var permission struct {
		Permission string
		User       actor
	}
	if _, err = c.request(ctx, c.repo+"/collaborators/"+i.User.Login+"/permission", nil, &permission); err != nil {
		return false, err
	}
	member, err := permission.User.identity()
	if err != nil || member != owner {
		return false, protocol.ErrDenied
	}
	switch permission.Permission {
	case "read", "write", "admin":
	default:
		return false, protocol.ErrDenied
	}
	if current, err := c.ledger.SourceRevision(ctx, p); err != nil || current != rev {
		return false, protocol.ErrDenied
	}
	return c.cfg.Publish && i.Locked != nil && !*i.Locked && i.State == "open", nil
}

// CheckWork 复核已接单的原 Issue；订阅或确认投递本身都不能证明仍能派工。
func (c *Client) CheckWork(ctx context.Context, r store.Reply) error {
	if r.Kind != "confirmation" {
		return protocol.ErrDenied
	}
	allowed, err := c.target(ctx, engine.Address{Key: r.Key, Destination: r.Destination})
	if err != nil {
		return err
	}
	if !allowed {
		return protocol.ErrDenied
	}
	return nil
}

// 标识不含凭据、受众原文或内部路径。正文和原地址一起核对，不接受只复制标识的回复。
func render(m engine.Message) (string, string, error) {
	addr, err := json.Marshal(m.Address)
	if err != nil {
		return "", "", err
	}
	marker := "<!-- sovra:v1:" + protocol.Digest(addr) + " -->"
	body := m.Text
	if m.Kind == "delivery" {
		if len(m.Patch) == 0 || protocol.Digest(m.Patch) != m.Address.Version || m.Base == "" {
			return "", "", protocol.ErrDenied
		}
		// 补丁作为数据发布，避免补丁中的 Markdown 或 @ 提及触发附带效果。
		body += "\n\n基准：`" + m.Base + "`。以下为补丁的 Base64 内容，解码后请先核对 SHA-256。\n```base64\n" + base64.StdEncoding.EncodeToString(m.Patch) + "\n```"
	}
	body += "\n\n" + marker
	if len(body) > 64000 {
		return "", "", protocol.ErrDenied
	}
	return body, marker, nil
}

func (c *Client) renderResult(ctx context.Context, m engine.Message) (string, string, error) {
	link, err := c.ledger.PublishedPull(ctx, m.Address.Key, m.Address.Destination)
	if err != nil {
		return "", "", err
	}
	if link != "" {
		m.Text += "\n\nPR：" + link
	}
	return render(m)
}
func (c *Client) matches(x commentObject, body string) bool {
	a, err := x.User.identity()
	return err == nil && a.ID == c.cfg.Policy.AgentID && x.ID > 0 && c.objectURL(x.IssueURL, c.thread) && x.Body == body
}

// Lookup 从头查全部页，不能复用入站补收断点。空集只代表此刻不可见，不授权重发。
func (c *Client) Lookup(ctx context.Context, a engine.Address) (engine.Observation, error) {
	o := engine.Observation{Address: a, Status: "unknown"}
	m, err := (engine.Router{Ledger: c.ledger}).Original(ctx, a)
	if err != nil {
		return o, err
	}
	body, marker, err := c.renderResult(ctx, m)
	if err != nil {
		return o, err
	}
	allowed, err := c.target(ctx, a)
	if err != nil {
		return o, err
	}
	var receipt int64
	for n := int64(1); n <= 100; n++ {
		list, more, err := c.comments(ctx, n)
		if err != nil {
			return o, err
		}
		for _, item := range list {
			if !strings.Contains(item.Body, marker) {
				continue
			}
			if !c.matches(item, body) || receipt != 0 && receipt != item.ID {
				return o, errResponse
			}
			receipt = item.ID
		}
		if more {
			continue
		}
		switch {
		case receipt != 0:
			o.Status = "received"
			o.ReceiptID = strconv.FormatInt(receipt, 10)
		case !allowed:
			o.Status = "closed"
		default:
			o.Status = "not_visible"
			o.Allowed = true
		}
		return o, nil
	}
	return o, errResponse
}

// Send 只能由 Engine 的最终交付回调同步调用。发生超时、错误、错目标或丢回执时
// 一律保留不确定状态，不在 HTTP 层重投，不将一个 201 单独视作原回复证明。
func (c *Client) Send(ctx context.Context, m engine.Message) (engine.Observation, error) {
	o := engine.Observation{Address: m.Address, Status: "unknown"}
	if !engine.TakeSubmission(ctx, c.ledger, m.Address) {
		return o, protocol.ErrDenied
	}
	// 交付回调参与本机撤权仲裁；限制整次复核和写入时间，不累加每条 HTTP 的超时。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	original, err := (engine.Router{Ledger: c.ledger}).Original(ctx, m.Address)
	if err != nil || m.TicketID != original.TicketID || m.Kind != original.Kind || m.Text != original.Text || m.Base != original.Base || !bytes.Equal(m.Patch, original.Patch) {
		return o, protocol.ErrDenied
	}
	body, _, err := c.renderResult(ctx, original)
	if err != nil {
		return o, err
	}
	data, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return o, err
	}
	allowed, err := c.target(ctx, m.Address)
	if err != nil {
		return o, err
	}
	if !allowed {
		o.Status = "closed"
		return o, nil
	}
	var ack commentObject
	if _, err = c.request(ctx, c.thread+"/comments", data, &ack); err != nil {
		return o, err
	}
	if !c.matches(ack, body) {
		return o, errResponse
	}
	o.Status = "received"
	o.ReceiptID = strconv.FormatInt(ack.ID, 10)
	return o, nil
}
