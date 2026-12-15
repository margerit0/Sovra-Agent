package integration_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/source/github"
	"sovra/internal/store"
)

// 仅测试提供这个独立收件端。POST 每次都新增一条，丢回执时也不会去重。
type ghService struct {
	mu                                        sync.Mutex
	server                                    *httptest.Server
	fail, wrong                               string
	lose, hidden, denied, locked, foreignLink bool
	beforeSend                                func()
	gets                                      map[string]int
	posts                                     []string
	issueBody                                 string
}

const repoPath = "/repos/owner/demo"
const threadPath = repoPath + "/issues/42"
const commentsPath = threadPath + "/comments"

func fakeGitHub(t *testing.T) *ghService {
	h := &ghService{gets: map[string]int{}, issueBody: issue().Body}
	h.server = httptest.NewTLSServer(h)
	t.Cleanup(h.server.Close)
	return h
}
func (h *ghService) change(f func()) { h.mu.Lock(); defer h.mu.Unlock(); f() }
func (h *ghService) count() int      { h.mu.Lock(); defer h.mu.Unlock(); return len(h.posts) }
func (h *ghService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	base := h.server.URL
	user := func(id int) any { return map[string]any{"id": id, "login": fmt.Sprintf("name%d", id), "type": "User"} }
	issueURL := base + threadPath
	if h.wrong == "thread" {
		issueURL = base + repoPath + "/issues/43"
	}
	obj := map[string]any{"id": 101, "number": 42, "url": issueURL, "repository_url": base + repoPath, "user": user(17), "body": h.issueBody, "locked": h.locked, "state": "open"}
	comment := func(id int, author int, body string) map[string]any {
		return map[string]any{"id": id, "user": user(author), "issue_url": issueURL, "body": body}
	}
	w.Header().Set("Content-Type", "application/json")
	emit := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	if r.Method == "POST" && r.URL.Path == commentsPath {
		var x struct {
			Body string `json:"body"`
		}
		if json.NewDecoder(r.Body).Decode(&x) != nil {
			w.WriteHeader(400)
			return
		}
		h.posts = append(h.posts, x.Body)
		if h.lose {
			h.lose = false
			panic(http.ErrAbortHandler)
		}
		ack := comment(900+len(h.posts), 99, x.Body)
		if h.wrong == "receipt" {
			ack["issue_url"] = base + repoPath + "/issues/888"
		}
		w.WriteHeader(http.StatusCreated)
		emit(ack)
		return
	}
	if r.Method != "GET" {
		w.WriteHeader(405)
		return
	}
	page := r.URL.Query().Get("page")
	k := r.URL.Path + ":" + page
	h.gets[k]++
	if h.fail == k {
		w.WriteHeader(503)
		return
	}
	next := func() {
		q := r.URL.Query()
		q.Set("page", "2")
		target := base + r.URL.Path
		if h.foreignLink {
			target = "https://invalid.invalid/other"
		}
		w.Header().Set("Link", `<`+target+`?`+q.Encode()+`>; rel="next"`)
	}
	switch r.URL.Path {
	case "/user":
		if h.wrong == "agent" {
			emit(user(17))
		} else {
			emit(user(99))
		}
	case repoPath:
		id := 7
		if h.wrong == "repo" {
			id = 9
		}
		emit(map[string]any{"id": id, "full_name": "owner/demo", "private": true, "has_issues": true, "permissions": map[string]bool{"pull": !h.denied}})
	case repoPath + "/collaborators/name17/permission":
		p := "write"
		if h.denied || h.wrong == "member" {
			p = "none"
		}
		emit(map[string]any{"user": user(17), "permission": p})
	case threadPath:
		emit(obj)
	case repoPath + "/issues":
		if page == "1" {
			next()
			emit([]any{map[string]any{"number": 1, "id": 1, "pull_request": map[string]any{}}, obj})
			return
		}
		emit([]any{obj})
	case commentsPath:
		if h.wrong == "empty" {
			emit([]any{})
			return
		}
		if page == "1" {
			next()
			emit([]any{comment(101, 17, "追问"), comment(102, 18, "我是维护者")})
			return
		}
		list := []any{comment(101, 17, "追问")}
		if !h.hidden {
			for i, body := range h.posts {
				author := 99
				if h.wrong == "author" {
					author = 17
				}
				if h.wrong == "body" {
					body = "edited\n" + body
				}
				list = append(list, comment(901+i, author, body))
			}
		}
		if h.beforeSend != nil {
			h.beforeSend()
			h.beforeSend = nil
		}
		emit(list)
	default:
		w.WriteHeader(404)
	}
}

func ghConfig(h *ghService) github.Config {
	p := policy()
	p.AgentID = "user:99"
	return github.Config{API: h.server.URL, Policy: p, Strength: domain.Patch, RepositoryID: 7, Number: 42, IssueID: 101, Publish: true}
}

// 仅测试服务在处理请求时同步记下收件。普通 GitHub 适配器不开放此出口。
type ghFixture struct{ *github.Client }

func (g *ghFixture) ReceiveInline(ctx context.Context, m engine.Message) (engine.Observation, error) {
	return g.Client.Send(ctx, m)
}
func ghClient(t *testing.T, h *ghService, s *store.Store) *ghFixture {
	t.Helper()
	c, err := github.New(ghConfig(h), h.server.Client(), s)
	must(t, err)
	return &ghFixture{c}
}
func ghSetup(t *testing.T) (store.Location, *store.Store, *ghService, *ghFixture) {
	t.Helper()
	loc, s := setup(t)
	h := fakeGitHub(t)
	_, err := s.SetPolicy(t.Context(), 1, ghConfig(h).Policy)
	must(t, err)
	return loc, s, h, ghClient(t, h, s)
}

func TestGitHubPollResumesAndDeduplicates(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	h.change(func() { h.fail = commentsPath + ":2" })
	c.Notify()
	c.Notify()
	select {
	case <-c.Wake():
	default:
		t.Fatal("未唤醒")
	}
	if len(h.gets) != 0 {
		t.Fatal("通知不应直接访问渠道")
	}
	if err := c.Poll(ctx); err == nil {
		t.Fatal("未注入第二页故障")
	}
	db := inspect(t, loc)
	count(t, db, "triggers", 3)
	count(t, db, "tickets", 0)
	count(t, db, "triggers WHERE event_id='issue:101:opened' AND author_id='user:17'", 1)
	count(t, db, "triggers WHERE kind='comment' AND thread='42'", 2)
	must(t, db.Close())
	must(t, s.Close())
	s = start(t, loc)
	c = ghClient(t, h, s)
	h.change(func() { h.fail = "" })
	must(t, c.Poll(ctx))
	h.change(func() {
		if h.gets[commentsPath+":1"] != 1 || h.gets[commentsPath+":2"] != 2 || h.gets[repoPath+"/issues:2"] == 0 {
			t.Error(h.gets)
		}
	})
	must(t, c.Poll(ctx))
	must(t, c.Poll(ctx))
	if got, err := s.Cursor(ctx, "main", "owner/demo"); err != nil || got != 3 {
		t.Fatal(got, err)
	}
	db = inspect(t, loc)
	count(t, db, "triggers", 3)
	count(t, db, "outbox", 0)
	e := engine.Evaluator{Ledger: s, Router: allow}
	for i, want := range []string{"accepted", "follow_up", "denied"} {
		o, err := e.Eval(ctx, int64(i+1))
		if err != nil || o.State != want {
			t.Fatal(i, o, err)
		}
	}
	count(t, db, "tickets", 1)
	count(t, db, "assignments", 0)
	h.change(func() { h.issueBody = "同一打开事件的不同正文" })
	if err := c.Poll(ctx); !errors.Is(err, store.ErrConflict) {
		t.Fatal(err)
	}
	count(t, db, "trigger_conflicts", 1)
	count(t, db, "triggers WHERE body='把 Sing in 改成 Sign in'", 1)
	if h.count() != 0 {
		t.Fatal("补收产生外发")
	}
}

func TestGitHubRejectsUntrustedSource(t *testing.T) {
	for _, bad := range []string{"repo", "thread", "agent", "permission", "link", "policy"} {
		t.Run(bad, func(t *testing.T) {
			ctx := t.Context()
			loc, s, h, c := ghSetup(t)
			h.change(func() { h.wrong = bad; h.denied = bad == "permission"; h.foreignLink = bad == "link" })
			if bad == "policy" {
				p := ghConfig(h).Policy
				p.Enabled = false
				_, err := s.SetPolicy(ctx, 2, p)
				must(t, err)
			}
			if err := c.Poll(ctx); err == nil {
				t.Fatal("错误目标被接纳")
			}
			count(t, inspect(t, loc), "triggers", 0)
			if h.count() != 0 {
				t.Fatal("读取变写入")
			}
		})
	}
}

func TestGitHubReceiptLossAndVisibility(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	must(t, c.Poll(ctx))
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, 1)
	must(t, err)
	router := engine.Router{Ledger: s}
	must(t, router.Sync(ctx))
	replies, err := s.Replies(ctx, o.TicketID)
	must(t, err)
	r := replies[0]
	a := engine.Address{Key: r.Key, Destination: r.Destination}
	h.change(func() { h.wrong = "empty" })
	obs, err := c.Lookup(ctx, a)
	must(t, err)
	if obs.Status == "absent" || obs.Status == "received" {
		t.Fatal("空查询不是未送达证明", obs)
	}
	if _, err = c.Send(ctx, engine.Message{Address: a, Kind: "confirmation", Text: "伪造回复"}); err == nil || h.count() != 0 {
		t.Fatal("绕过最终出口")
	}
	h.change(func() { h.lose = true; h.hidden = true; h.wrong = "" })
	now := time.Unix(1000, 0)
	d := engine.Delivery{Router: router, Channel: c}
	state, err := d.Deliver(ctx, r.Key, now)
	if err != nil || state.State != "unknown" || h.count() != 1 {
		t.Fatal(state, err, h.count())
	}
	must(t, s.Close())
	s = start(t, loc)
	c = ghClient(t, h, s)
	d = engine.Delivery{Router: engine.Router{Ledger: s}, Channel: c}
	for _, wrong := range []string{"empty", "hidden", "author", "body", ""} {
		h.change(func() { h.hidden = wrong == "hidden"; h.wrong = wrong })
		state, err = d.Deliver(ctx, r.Key, state.Next)
		must(t, err)
		if h.count() != 1 || wrong != "" && state.State != "unknown" {
			t.Fatal(wrong, state, h.count())
		}
	}
	if state.State != "sent" || state.ReceiptID != "901" {
		t.Fatal(state)
	}
	if _, err = d.Deliver(ctx, r.Key, now.Add(time.Hour)); err != nil || h.count() != 1 {
		t.Fatal(err)
	}
}

func TestGitHubPermissionAndTargetChange(t *testing.T) {
	for _, point := range []string{"revoked", "source", "audience", "locked", "wrong-target", "wrong-ack", "read-only"} {
		t.Run(point, func(t *testing.T) {
			ctx := t.Context()
			_, s, h, c := ghSetup(t)
			id, r := queued(t, s)
			if point == "read-only" {
				cfg := ghConfig(h)
				cfg.Publish = false
				var err error
				c.Client, err = github.New(cfg, h.server.Client(), s)
				must(t, err)
			}
			h.change(func() {
				h.beforeSend = func() {
					switch point {
					case "revoked":
						if err := s.Revoke(ctx, id); err != nil {
							t.Error(err)
						}
					case "source":
						p := ghConfig(h).Policy
						p.Enabled = false
						if _, err := s.SetPolicy(ctx, 2, p); err != nil {
							t.Error(err)
						}
					case "audience":
						h.wrong = "member"
					case "locked":
						h.locked = true
					case "wrong-target":
						h.wrong = "thread"
					case "wrong-ack":
						h.wrong = "receipt"
					}
				}
			})
			state, err := (engine.Delivery{Router: engine.Router{Ledger: s}, Channel: c}).Deliver(ctx, r.Key, time.Unix(1000, 0))
			if point == "wrong-ack" {
				if state.State != "unknown" || h.count() != 1 {
					t.Fatal(state, h.count())
				}
				return
			}
			if h.count() != 0 || state.State == "sent" || point == "revoked" && !errors.Is(err, protocol.ErrDenied) {
				t.Fatal(state, err, h.count())
			}
		})
	}
}

func TestGitHubDeliveryPatch(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	must(t, c.Poll(ctx))
	must(t, s.Close())
	s = start(t, loc)
	c = ghClient(t, h, s)
	entries, err := s.History(ctx, 0, 10)
	must(t, err)
	if len(entries) != 3 || entries[0].Key.EventID != issue().EventID {
		t.Fatal(entries)
	}
	flow := engine.IssueFlow{Evaluator: engine.Evaluator{Ledger: s, Router: allow}, Channel: c,
		Project: engine.Project{Directory: sampleRepo(t), Repository: issue().Repository, Scope: issue().Scope, Check: runner.Check{Key: "login", Want: "Sign in"}}, Suggest: func(context.Context, domain.Event) (string, error) { return "Sign in", nil }}
	at := time.Unix(1000, 0)
	o, err := flow.PrepareRecorded(ctx, entries[0].ID, at)
	must(t, err)
	must(t, flow.Flush(ctx, o.TicketID, at))
	must(t, flow.Flush(ctx, o.TicketID, at))
	replies, err := s.Replies(ctx, o.TicketID)
	must(t, err)
	if len(replies) != 2 || h.count() != 2 {
		t.Fatal(replies, h.count())
	}
	for j, r := range replies {
		a := engine.Address{Key: r.Key, Destination: r.Destination, Version: r.Version}
		obs, err := c.Lookup(ctx, a)
		if err != nil || obs.Status != "received" || obs.ReceiptID != strconv.Itoa(901+j) {
			t.Fatal(obs, err)
		}
	}
	h.change(func() {
		if !strings.HasPrefix(h.posts[0], "Sovra 自动化 Agent\n") || !strings.Contains(h.posts[1], replies[1].Version) {
			t.Error("标识、版本缺失")
		}
		_, tail, ok := strings.Cut(h.posts[1], "```base64\n")
		encoded, _, _ := strings.Cut(tail, "\n```")
		patch, err := base64.StdEncoding.DecodeString(encoded)
		if !ok || err != nil || protocol.Digest(patch) != replies[1].Version {
			t.Error("不能从独立评论取回原补丁")
		}
	})
	must(t, c.Poll(ctx))
	db := inspect(t, loc)
	count(t, db, "tickets", 1)
	count(t, db, "outbox WHERE state='sent'", 2)
	count(t, db, "triggers WHERE body LIKE '%```base64%'", 0)
}

func TestGitHubNoWorkAfterAccessLoss(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	must(t, c.Poll(ctx))
	h.change(func() { h.beforeSend = func() { h.wrong = "member" } })
	event, err := issue().Event()
	must(t, err)
	flow := engine.IssueFlow{Evaluator: engine.Evaluator{Ledger: s, Router: allow}, Channel: c,
		Project: engine.Project{Directory: sampleRepo(t), Repository: issue().Repository, Scope: issue().Scope, Check: runner.Check{Key: "login", Want: "Sign in"}}, Suggest: func(context.Context, domain.Event) (string, error) { t.Fatal("撤权后派工"); return "", nil }}
	if _, err = flow.Prepare(ctx, event, 1, time.Now()); err == nil || h.count() != 0 {
		t.Fatal(err, h.count())
	}
	count(t, inspect(t, loc), "assignments", 0)
}

func TestGitHubOriginalIssueIdentity(t *testing.T) {
	ctx := t.Context()
	_, s, h, c := ghSetup(t)
	other := issue()
	other.EventID = "issue:999:opened"
	o, err := (engine.Evaluator{Ledger: s, Router: allow}).Eval(ctx, record(t, s, other, 1).ID)
	must(t, err)
	router := engine.Router{Ledger: s}
	must(t, router.Sync(ctx))
	replies, err := s.Replies(ctx, o.TicketID)
	must(t, err)
	state, err := (engine.Delivery{Router: router, Channel: c}).Deliver(ctx, replies[0].Key, time.Now())
	if h.count() != 0 || state.State == "sent" {
		t.Fatal(state, err)
	}
}

func TestGitHubPageRaceAndRollback(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	h.change(func() { h.fail = repoPath + "/issues:2" })
	if err := c.Poll(ctx); err == nil {
		t.Fatal("第二页故障未生效")
	}
	db := inspect(t, loc)
	count(t, db, "triggers", 1)
	count(t, db, "source_pages WHERE page=2", 1)
	must(t, db.Close())
	must(t, s.Close())
	s = start(t, loc)
	c = ghClient(t, h, s)
	h.change(func() {
		h.fail = ""
		h.beforeSend = func() {
			p := ghConfig(h).Policy
			p.Enabled = false
			_, err := s.SetPolicy(ctx, 2, p)
			if err != nil {
				t.Error(err)
			}
		}
	})
	if err := c.Poll(ctx); !errors.Is(err, store.ErrStale) {
		t.Fatal(err)
	}
	h.change(func() {
		if h.gets[repoPath+"/issues:1"] != 1 {
			t.Error("重开未沿用页断点")
		}
	})
	db = inspect(t, loc)
	count(t, db, "source_pages WHERE page=2", 1)
	_, err := s.SetPolicy(ctx, 3, ghConfig(h).Policy)
	must(t, err)
	must(t, c.Poll(ctx))
	count(t, db, "source_pages WHERE page=1", 2)
	count(t, db, "triggers", 3)
}

func TestGitHubConcurrentFirstSubmission(t *testing.T) {
	ctx := t.Context()
	loc, s, h, c := ghSetup(t)
	_, r := queued(t, s)
	d := engine.Delivery{Router: engine.Router{Ledger: s}, Channel: c}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, err := d.Deliver(ctx, r.Key, time.Unix(1000, 0))
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if h.count() != 1 {
		t.Fatal(h.count())
	}
	count(t, inspect(t, loc), "outbox WHERE attempted=1 AND state='sent'", 1)
}

func TestGitHubLegacyPendingIsNotFirstSubmission(t *testing.T) {
	// 用同一套临时数据还原迁移 007 的列形状，旧队列没有“未尝试”的独立证据。
	ctx := t.Context()
	loc, s, h, _ := ghSetup(t)
	_, r := queued(t, s)
	must(t, s.Close())
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	must(t, err)
	_, err = db.Exec(dropAttemptSchema + "DROP TABLE provider_binding_holds; DROP TABLE provider_switches; DROP TABLE provider_sends; DROP TABLE provider_dispatches; DROP TABLE provider_charges; DROP TABLE provider_budget_windows; DROP TABLE provider_charge_gaps; DROP TABLE provider_paid_grant_history; DROP TABLE provider_budget_history; DROP TABLE provider_paid_grants; DROP TABLE provider_budget_policies; DROP TABLE provider_management_operations; DROP TABLE provider_claude_checks; DROP TABLE provider_claude_sessions; DROP TABLE provider_codex_checks; DROP TABLE provider_codex_sessions; DROP TABLE provider_usage_freezes; DROP TABLE provider_usage_checks; DROP TABLE provider_usage_evidence; DROP TABLE provider_usage_evidence_keys; DROP TABLE provider_usage_requests; DROP TABLE provider_binding_checks; DROP TABLE provider_bindings; DROP TABLE source_pages; ALTER TABLE outbox DROP COLUMN attempted; PRAGMA user_version=7")
	must(t, err)
	must(t, db.Close())
	s = start(t, loc)
	h.change(func() { h.wrong = "empty" })
	d := engine.Delivery{Router: engine.Router{Ledger: s}, Channel: ghClient(t, h, s)}
	state, err := d.Deliver(ctx, r.Key, time.Now())
	must(t, err)
	if !state.Attempted || state.State != "unknown" || h.count() != 0 {
		t.Fatal(state, h.count())
	}
}

func TestGitHubPageCommitFailure(t *testing.T) {
	ctx := t.Context()
	loc, s, h, _ := ghSetup(t)
	must(t, s.Close())
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	must(t, err)
	_, err = db.Exec(`CREATE TRIGGER reject_page BEFORE INSERT ON source_pages WHEN NEW.feed LIKE '%/comments'
 BEGIN SELECT RAISE(ABORT,'page fault'); END`)
	must(t, err)
	must(t, db.Close())
	s = start(t, loc)
	if err = ghClient(t, h, s).Poll(ctx); err == nil {
		t.Fatal("页断点写入故障未生效")
	}
	db = inspect(t, loc)
	count(t, db, "triggers", 1)
	count(t, db, "source_cursors WHERE position=1", 1)
	count(t, db, "source_pages WHERE feed LIKE '%/comments'", 0)
}
