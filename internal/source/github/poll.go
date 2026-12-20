// GitHub REST 接入只接受受信部署固定的仓库和 Issue，不从通知取得身份、正文或 URL。
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"sovra/internal/domain"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

// Config 固定 F01 的单个原对话。Publish 单独允许向该私有仓库的读者披露，不由读权限推导。
type Config struct {
	API                           string
	Policy                        domain.Policy
	Strength                      domain.Strength // 监听目标的显式请求强度，不以准入上限代替请求
	RepositoryID, Number, IssueID int64
	Publish                       bool
}

type Client struct {
	cfg          Config
	http         http.Client
	ledger       *store.Store
	repo, thread string
	wake         chan struct{}
}

var repoName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9_][a-z0-9._-]*$`)
var userID = regexp.MustCompile(`^user:[1-9][0-9]*$`)
var loginName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*$`)
var errResponse = errors.New("无法核实 GitHub 原对象或响应")

// New 不查找凭据、不提供默认站点。调用方显式传入该站点的受信、不会自动重投写请求的传输。
func New(cfg Config, client *http.Client, s *store.Store) (*Client, error) {
	p := cfg.Policy
	u, err := url.Parse(cfg.API)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.ForceQuery || u.String() != cfg.API ||
		client == nil || client.Transport == nil || s == nil || !p.Valid() || !p.Enabled || cfg.Strength < domain.Read || cfg.Strength > p.MaxStrength || !userID.MatchString(p.AgentID) || !userID.MatchString(p.Requester) || !repoName.MatchString(p.Repository) || cfg.RepositoryID <= 0 || cfg.IssueID <= 0 || cfg.Number <= 0 {
		return nil, protocol.ErrDenied
	}
	repo := "/repos/" + p.Repository
	c := &Client{cfg: cfg, ledger: s, repo: repo, thread: fmt.Sprintf("%s/issues/%d", repo, cfg.Number), wake: make(chan struct{}, 1)}
	c.http = http.Client{Transport: client.Transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c, nil
}

func (c *Client) Notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}
func (c *Client) Wake() <-chan struct{} { return c.wake }

// 只发固定路径；错误不透传正文、URL 参数或传输层的认证信息。
func (c *Client) request(ctx context.Context, path string, body []byte, dst any) (http.Header, error) {
	method, want := http.MethodGet, http.StatusOK
	if body != nil {
		method, want = http.MethodPost, http.StatusCreated
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.API+path, bytes.NewReader(body))
	if err != nil {
		return nil, errResponse
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "Sovra-Agent")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return nil, errResponse
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		return nil, fmt.Errorf("GitHub HTTP %d: %w", res.StatusCode, errResponse)
	}
	const limit = 8 << 20
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(b) > limit || !utf8.Valid(b) || json.Unmarshal(b, dst) != nil {
		return nil, errResponse
	}
	return res.Header, nil
}

type actor struct {
	ID          int64
	Type, Login string
}

func (a actor) identity() (Identity, error) {
	var kind domain.AuthorKind
	switch a.Type {
	case "User":
		kind = domain.Human
	case "Bot":
		kind = domain.Bot
	default:
		return Identity{}, errResponse
	}
	if a.ID <= 0 {
		return Identity{}, errResponse
	}
	return Identity{ID: fmt.Sprintf("user:%d", a.ID), Kind: kind, Verified: true}, nil
}

type issueObject struct {
	ID, Number              int64
	URL, Title, Body, State string
	RepositoryURL           string          `json:"repository_url"`
	PullRequest             json.RawMessage `json:"pull_request"`
	User                    actor
	Locked                  *bool
}
type commentObject struct {
	ID       int64
	User     actor
	Body     string
	IssueURL string `json:"issue_url"`
}

func (c *Client) verifySource(ctx context.Context) (int64, error) {
	p := c.cfg.Policy
	rev, err := c.ledger.SourceRevision(ctx, p)
	if err != nil {
		return 0, err
	}
	var self actor
	if _, err = c.request(ctx, "/user", nil, &self); err != nil {
		return 0, err
	}
	agent, err := self.identity()
	if err != nil || agent.ID != p.AgentID {
		return 0, protocol.ErrDenied
	}
	var repo struct {
		ID          int64
		Name        string `json:"full_name"`
		Private     bool
		Issues      bool `json:"has_issues"`
		Permissions struct{ Pull bool }
	}
	if _, err = c.request(ctx, c.repo, nil, &repo); err != nil {
		return 0, err
	}
	if repo.ID != c.cfg.RepositoryID || strings.ToLower(repo.Name) != p.Repository || !repo.Private || !repo.Issues || !repo.Permissions.Pull {
		return 0, protocol.ErrDenied
	}
	return rev, nil
}

func (c *Client) issueEventID() string { return fmt.Sprintf("issue:%d:opened", c.cfg.IssueID) }

// repositoryPathEqual 只容许固定 owner/repository 两段的 ASCII 大小写差异。
// 端点、数字对象和其余路径必须仍完全相等；不跟随返回 URL。
func repositoryPathEqual(actual, expected string) bool {
	if actual == expected {
		return true
	}
	a, b := strings.Split(actual, "/"), strings.Split(expected, "/")
	if len(a) != len(b) || len(b) < 4 || b[0] != "" || b[1] != "repos" {
		return false
	}
	for index := range a {
		if index == 2 || index == 3 {
			for _, value := range []string{a[index], b[index]} {
				for _, char := range value {
					if char > 127 {
						return false
					}
				}
			}
			if !strings.EqualFold(a[index], b[index]) {
				return false
			}
		} else if a[index] != b[index] {
			return false
		}
	}
	return true
}

// objectURL 保留原站点、无查询/片段/用户信息和非编码路径约束。
func (c *Client) objectURL(raw, path string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme+"://"+u.Host != c.cfg.API || u.User != nil ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		u.RawPath != "" || u.EscapedPath() != u.Path || u.String() != raw {
		return false
	}
	return repositoryPathEqual(u.Path, path)
}

func (c *Client) checkIssue(i issueObject) error {
	if i.ID != c.cfg.IssueID || i.Number != c.cfg.Number || !c.objectURL(i.RepositoryURL, c.repo) || !c.objectURL(i.URL, c.thread) || len(i.PullRequest) != 0 {
		return errResponse
	}
	return nil
}
func (c *Client) event(id string, kind domain.EventKind, author actor, body string) (domain.Event, error) {
	a, err := author.identity()
	if err != nil {
		return domain.Event{}, err
	}
	p := c.cfg.Policy
	// 自发回声仍交给 Gate 留拒绝依据，但绝不能把补丁正文重新塞进触发事件和备份。
	if a.ID == p.AgentID {
		body = "[自动化回复]"
	}
	return (Issue{Source: p.Source, Repository: p.Repository, Number: c.cfg.Number, EventID: id, Kind: kind, Author: a, Scope: p.Scope, Strength: c.cfg.Strength, Body: body}).Event()
}

// 只承认同一查询的下一页。GitHub 的 Link 也可能使用数字仓库路径；永不直接跟随外部链接。
func (c *Client) page(ctx context.Context, path string, n int64, dst any) (bool, error) {
	q := url.Values{"page": {strconv.FormatInt(n, 10)}, "per_page": {"100"}}
	if path == c.repo+"/issues" {
		q.Set("state", "all")
		q.Set("sort", "created")
		q.Set("direction", "asc")
	}
	h, err := c.request(ctx, path+"?"+q.Encode(), nil, dst)
	if err != nil {
		return false, err
	}
	q.Set("page", strconv.FormatInt(n+1, 10))
	more := false
	for _, line := range h.Values("Link") {
		for _, link := range strings.Split(line, ",") {
			raw, rel, ok := strings.Cut(strings.TrimSpace(link), ";")
			if !ok {
				return false, errResponse
			}
			switch strings.TrimSpace(rel) {
			case `rel="prev"`, `rel="first"`, `rel="last"`:
				continue
			case `rel="next"`:
			default:
				return false, errResponse
			}
			if more || !strings.HasPrefix(raw, "<") || !strings.HasSuffix(raw, ">") {
				return false, errResponse
			}
			u, err := url.Parse(raw[1 : len(raw)-1])
			if err != nil {
				return false, errResponse
			}
			numeric := fmt.Sprintf("/repositories/%d", c.cfg.RepositoryID) + strings.TrimPrefix(path, c.repo)
			query, queryErr := url.ParseQuery(u.RawQuery)
			if u.Scheme+"://"+u.Host != c.cfg.API || u.User != nil || u.Opaque != "" || u.Fragment != "" ||
				u.RawPath != "" || u.EscapedPath() != u.Path || u.String() != raw[1:len(raw)-1] ||
				!repositoryPathEqual(u.Path, path) && u.Path != numeric || queryErr != nil || query.Encode() != q.Encode() {
				return false, errResponse
			}
			more = true
		}
	}
	return more, nil
}

func (c *Client) readPage(ctx context.Context, path string, n int64) ([]domain.Event, bool, error) {
	var events []domain.Event
	if path == c.repo+"/issues" {
		var list []issueObject
		more, err := c.page(ctx, path, n, &list)
		if err != nil {
			return nil, false, err
		}
		if list == nil || len(list) > 100 {
			return nil, false, errResponse
		}
		for _, i := range list {
			if i.Number != c.cfg.Number && i.ID != c.cfg.IssueID {
				continue
			}
			if err = c.checkIssue(i); err != nil {
				return nil, false, err
			}
			body := i.Body
			if strings.TrimSpace(body) == "" {
				body = i.Title
			}
			e, err := c.event(c.issueEventID(), domain.Request, i.User, body)
			if err != nil {
				return nil, false, err
			}
			events = append(events, e)
		}
		return events, more, nil
	}
	list, more, err := c.comments(ctx, n)
	if err != nil {
		return nil, false, err
	}
	for _, item := range list {
		e, err := c.event(fmt.Sprintf("comment:%d:created", item.ID), domain.Comment, item.User, item.Body)
		if err != nil {
			return nil, false, err
		}
		events = append(events, e)
	}
	return events, more, nil
}

// Poll 只读补收。两条流分别记未完成的页；同一轮扫完后重扫重叠区，不以可变页号或
// 更新时间代替对象身份。每次有界，即使上游不断追加也保留下一页断点。
func (c *Client) Poll(ctx context.Context) error {
	rev, err := c.verifySource(ctx)
	if err != nil {
		return err
	}
	// 即使从中间页恢复，也先核实当前监听的稳定对象；不能把同号 PR 当作原 Issue。
	var current issueObject
	if _, err = c.request(ctx, c.thread, nil, &current); err != nil {
		return err
	}
	if err = c.checkIssue(current); err != nil {
		return err
	}
	p := c.cfg.Policy
	var conflict bool
	for _, path := range []string{c.repo + "/issues", c.thread + "/comments"} {
		feed := fmt.Sprintf("github:%d:%d:%s", c.cfg.RepositoryID, c.cfg.IssueID, path)
		for pages := 0; pages < 100; pages++ {
			pos, err := c.ledger.SourcePage(ctx, p, feed)
			if err != nil {
				return err
			}
			events, more, err := c.readPage(ctx, path, pos.Page)
			if err != nil {
				return err
			}
			err = c.ledger.CommitPage(ctx, p, rev, feed, pos, more, events)
			if errors.Is(err, store.ErrConflict) {
				conflict = true
			} else if err != nil {
				return err
			}
			if !more {
				break
			}
			if pages == 99 {
				return errResponse
			}
		}
	}
	if conflict {
		return store.ErrConflict
	}
	return nil
}
