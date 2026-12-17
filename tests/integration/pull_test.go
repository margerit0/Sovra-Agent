package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/source/github"
	"sovra/internal/store"
)

type b14PullHTTP struct {
	mu                   sync.Mutex
	base                 *ghService
	server               *httptest.Server
	pulls                []map[string]any
	posts                int
	hidden, lose, absent bool
	failBefore           bool
	proofTarget          string
}

const b14Head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const b14Base = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func b14PullService(t *testing.T) *b14PullHTTP {
	t.Helper()
	f := &b14PullHTTP{base: &ghService{gets: map[string]int{}, issueBody: issue().Body}}
	f.server = httptest.NewTLSServer(f)
	f.base.server = f.server
	t.Cleanup(f.server.Close)
	return f
}
func (f *b14PullHTTP) object(body string, n int) map[string]any {
	repo := map[string]any{"id": 7, "full_name": "owner/demo"}
	return map[string]any{"id": 900 + n, "number": n, "state": "open", "url": f.server.URL + repoPath + "/pulls/1", "html_url": f.server.URL + "/owner/demo/pull/1", "body": body, "user": map[string]any{"id": 99, "login": "name99", "type": "User"},
		"head": map[string]any{"repo": repo, "ref": "codex/repair", "sha": b14Head}, "base": map[string]any{"repo": repo, "ref": "main", "sha": b14Base}}
}
func (f *b14PullHTTP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/__fake/receipts/") {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"effect_id": strings.TrimPrefix(r.URL.Path, "/__fake/receipts/"), "target_ref": f.proofTarget, "confirmed": f.absent && len(f.pulls) == 0 && f.posts == 0})
		return
	}
	if !strings.HasPrefix(r.URL.Path, repoPath+"/pulls") && !strings.HasPrefix(r.URL.Path, repoPath+"/branches/") && r.URL.Path != repoPath {
		f.base.ServeHTTP(w, r)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == repoPath {
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "full_name": "owner/demo", "private": true, "has_issues": true, "permissions": map[string]bool{"pull": !f.base.denied, "push": !f.base.denied}})
		return
	}
	if strings.HasPrefix(r.URL.Path, repoPath+"/branches/") {
		name := strings.TrimPrefix(r.URL.Path, repoPath+"/branches/")
		sha := b14Head
		if name == "main" {
			sha = b14Base
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"name": name, "commit": map[string]any{"sha": sha}})
		return
	}
	if r.Method == http.MethodPost {
		var body struct{ Title, Body, Head, Base string }
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			w.WriteHeader(400)
			return
		}
		if f.base.denied {
			w.WriteHeader(403)
			return
		}
		if f.failBefore {
			f.failBefore = false
			w.WriteHeader(503)
			return
		}
		f.posts++
		item := f.object(body.Body, len(f.pulls)+1)
		f.pulls = append(f.pulls, item)
		if f.lose {
			f.lose = false
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(item)
		return
	}
	items := f.pulls
	if f.hidden {
		items = []map[string]any{}
	}
	if items == nil {
		items = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(items)
}
func b14PullResult(t *testing.T) (*store.Store, *b14PullHTTP, store.Reply) {
	t.Helper()
	ctx := t.Context()
	_, s := setup(t)
	f := b14PullService(t)
	_, e := s.SetPolicy(ctx, 1, ghConfig(f.base).Policy)
	must(t, e)
	b, report := repair(t, s, sampleRepo(t), "Sign in")
	must(t, (engine.Router{Ledger: s}).Submit(ctx, b, report))
	replies, e := s.Replies(ctx, report.Assignment.TicketID)
	must(t, e)
	for _, reply := range replies {
		if reply.Kind == "delivery" {
			return s, f, reply
		}
	}
	t.Fatal("没有原交付")
	return nil, nil, store.Reply{}
}

type b14PullEndpoint struct {
	*github.PullClient
	f       *b14PullHTTP
	witness bool
	before  func()
}

func (e *b14PullEndpoint) LookupPull(ctx context.Context, p store.PullDelivery) (github.PullObservation, error) {
	o, err := e.PullClient.LookupPull(ctx, p)
	if err == nil && o.Status == "not_visible" && e.witness {
		req, err := http.NewRequestWithContext(ctx, "GET", e.f.server.URL+"/__fake/receipts/"+p.EffectID, nil)
		if err != nil {
			return o, err
		}
		res, err := e.f.server.Client().Do(req)
		if err != nil {
			return o, err
		}
		defer res.Body.Close()
		var proof struct {
			Effect    string `json:"effect_id"`
			Target    string `json:"target_ref"`
			Confirmed bool
		}
		if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&proof) != nil || proof.Effect != p.EffectID || proof.Target != p.Target.Ref() {
			return o, protocol.ErrUnknown
		}
		if proof.Confirmed {
			o.Status = "absent"
		}
	}
	if e.before != nil {
		e.before()
	}
	return o, err
}
func (e *b14PullEndpoint) ReceivePullInline(ctx context.Context, p store.PullDelivery) (github.PullObservation, error) {
	return e.PullClient.SendPull(ctx, p)
}
func b14PullPlan(t *testing.T) (*store.Store, *b14PullEndpoint, store.PullDelivery) {
	t.Helper()
	s, f, reply := b14PullResult(t)
	target := store.PullTarget{Repository: "owner/demo", HeadRepository: "owner/demo", RepositoryID: 7, HeadRepositoryID: 7, HeadBranch: "codex/repair", BaseBranch: "main", HeadSHA: b14Head, BaseSHA: b14Base, ResultRevision: reply.Version}
	p, err := s.PreparePull(t.Context(), reply.Key, target)
	must(t, err)
	_, err = s.SetPullGrant(exitManager(t), "allow", p.EffectID, 0, true)
	must(t, err)
	client, err := github.NewPullClient(ghClient(t, f.base, s).Client, f.server.URL)
	must(t, err)
	f.proofTarget = target.Ref()
	return s, &b14PullEndpoint{PullClient: client, f: f}, p
}
func b14SeedPull(t *testing.T, s *store.Store, e *b14PullEndpoint, p store.PullDelivery) {
	t.Helper()
	e.witness, e.f.absent = true, true
	e.f.lose = true
	out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(t.Context(), p.EffectID)
	must(t, err)
	if out.State != "unknown" || e.f.posts != 1 {
		t.Fatal(out, e.f.posts)
	}
}

func TestB14PullKnown(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint(closed), func(t *testing.T) {
			ctx := t.Context()
			s, e, p := b14PullPlan(t)
			b14SeedPull(t, s, e, p)
			if closed {
				e.f.pulls[0]["state"] = "closed"
			}
			for range 3 {
				out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
				must(t, err)
				if out.State != "sent" || out.URL != e.f.server.URL+"/owner/demo/pull/1" || e.f.posts != 1 {
					t.Fatal(out, e.f.posts)
				}
			}
			// 同一原回复携带已核实链接，重复交付不再发送。
			replies, err := s.Replies(ctx, p.Reply.TicketID)
			must(t, err)
			channel := ghClient(t, e.f.base, s)
			delivery := engine.Delivery{Router: engine.Router{Ledger: s}, Channel: channel}
			for _, reply := range replies {
				_, err = delivery.Deliver(ctx, reply.Key, time.Now())
				must(t, err)
			}
			for range 3 {
				_, err = delivery.Deliver(ctx, p.ReplyKey, time.Now())
				must(t, err)
			}
			if e.f.base.count() != 2 || !strings.Contains(e.f.base.posts[1], e.f.server.URL+"/owner/demo/pull/1") {
				t.Fatal("原对话未按一次结果交付", e.f.base.posts)
			}
		})
	}
}

func TestB14PullReceiptLossAndAbsence(t *testing.T) {
	for _, mode := range []string{"hidden", "visible", "confirmed-absent", "revoked-late"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, e, p := b14PullPlan(t)
			e.witness, e.f.absent = true, true
			e.f.lose = mode != "confirmed-absent"
			e.f.failBefore = mode == "confirmed-absent"
			d := github.PullDelivery{Ledger: s, Service: e}
			out, err := d.Deliver(ctx, p.EffectID)
			must(t, err)
			if out.State != "unknown" {
				t.Fatal(out)
			}
			if mode == "hidden" {
				e.f.hidden = true
			}
			if mode == "revoked-late" {
				_, err = s.SetPullGrant(exitManager(t), "revoke", p.EffectID, 1, false)
				must(t, err)
			}
			for range 3 {
				out, err = d.Deliver(ctx, p.EffectID)
				must(t, err)
				want := "sent"
				if mode == "hidden" {
					want = "unknown"
				}
				if out.State != want {
					t.Fatal(out)
				}
			}
			if e.f.posts != 1 || len(e.f.pulls) != 1 {
				t.Fatal("重复 PR", e.f.posts)
			}
		})
	}
}

func TestB14PullTargets(t *testing.T) {
	for _, mode := range []string{"repository", "head-repository", "head", "base", "head-sha", "base-sha", "marker", "agent", "url", "duplicate", "empty"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, e, p := b14PullPlan(t)
			e.witness, e.f.absent = true, true
			e.f.lose = true
			out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
			must(t, err)
			if out.State != "unknown" {
				t.Fatal(out)
			}
			x := e.f.pulls[0]
			switch mode {
			case "repository":
				x["base"].(map[string]any)["repo"].(map[string]any)["full_name"] = "wrong/repo"
			case "head-repository":
				x["head"].(map[string]any)["repo"].(map[string]any)["id"] = 8
			case "head":
				x["head"].(map[string]any)["ref"] = "other"
			case "base":
				x["base"].(map[string]any)["ref"] = "other"
			case "head-sha":
				x["head"].(map[string]any)["sha"] = b14Base
			case "base-sha":
				x["base"].(map[string]any)["sha"] = b14Head
			case "marker":
				x["body"] = "wrong delivery"
			case "agent":
				x["user"].(map[string]any)["id"] = 17
			case "url":
				x["html_url"] = "https://wrong.invalid/pull/1"
			case "duplicate":
				second := e.f.object(x["body"].(string), 2)
				second["url"] = e.f.server.URL + repoPath + "/pulls/2"
				second["html_url"] = e.f.server.URL + "/owner/demo/pull/2"
				e.f.pulls = append(e.f.pulls, second)
			case "empty":
				e.f.hidden = true
			}
			for range 3 {
				out, err = (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
				must(t, err)
				if out.State != "unknown" || e.f.posts != 1 {
					t.Fatal("不确定后重发", out, e.f.posts)
				}
			}
		})
	}
}

func TestB14PullAuthorityAndDefaults(t *testing.T) {
	for _, mode := range []string{"grant", "permission", "last-grant", "default", "direct", "target"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s, e, p := b14PullPlan(t)
			e.witness, e.f.absent = true, true
			switch mode {
			case "grant":
				_, err := s.SetPullGrant(exitManager(t), "revoke", p.EffectID, 1, false)
				must(t, err)
			case "permission":
				e.f.base.denied = true
			case "last-grant":
				var once sync.Once
				e.before = func() {
					once.Do(func() { _, err := s.SetPullGrant(exitManager(t), "last-revoke", p.EffectID, 1, false); must(t, err) })
				}
			case "default":
				_, err := (github.PullDelivery{Ledger: s, Service: e.PullClient}).Deliver(ctx, p.EffectID)
				must(t, err)
				if e.f.posts != 0 {
					t.Fatal("普通客户端自动开 PR")
				}
				return
			case "direct":
				_, err := e.SendPull(ctx, p)
				if !errors.Is(err, protocol.ErrDenied) || e.f.posts != 0 {
					t.Fatal(err)
				}
				return
			case "target":
				changed := p.Target
				changed.ResultRevision = protocol.Digest([]byte("different"))
				if _, err := s.PreparePull(ctx, p.ReplyKey, changed); !errors.Is(err, protocol.ErrDenied) {
					t.Fatal(err)
				}
				return
			}
			out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
			must(t, err)
			if out.State == "sent" || e.f.posts != 0 {
				t.Fatal(out, e.f.posts)
			}
		})
	}
}

func TestB14PullConcurrent(t *testing.T) {
	ctx := t.Context()
	s, e, p := b14PullPlan(t)
	e.witness, e.f.absent = true, true
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
			if err != nil || out.State != "sent" {
				t.Error(out, err)
			}
		})
	}
	wg.Wait()
	if e.f.posts != 1 || len(e.f.pulls) != 1 {
		t.Fatal("重复发布", e.f.posts)
	}
}

func TestB14PullGrantReplayAndScope(t *testing.T) {
	ctx := t.Context()
	s, e, p := b14PullPlan(t)
	e.witness, e.f.absent = true, true
	if _, err := s.SetPullGrant(ctx, "model-allow", p.EffectID, 1, true); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal("工单权限扩大成 PR 许可", err)
	}
	_, err := s.SetPullGrant(exitManager(t), "revoke", p.EffectID, 1, false)
	must(t, err)
	revision, err := s.SetPullGrant(exitManager(t), "allow", p.EffectID, 0, true)
	must(t, err)
	if revision != 2 {
		t.Fatal("旧许可复活", revision)
	}
	if _, err = s.SetPullGrant(exitManager(t), "allow", p.EffectID, 2, true); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("同键异文未隔离", err)
	}
	changed := p.Target
	changed.HeadBranch = "codex/other"
	if _, err = s.PreparePull(ctx, p.ReplyKey, changed); !errors.Is(err, protocol.ErrConflict) {
		t.Fatal("原交付改投", err)
	}
	out, err := (github.PullDelivery{Ledger: s, Service: e}).Deliver(ctx, p.EffectID)
	must(t, err)
	if out.State == "sent" || e.f.posts != 0 {
		t.Fatal("旧授权重投后创建", out, e.f.posts)
	}
}
