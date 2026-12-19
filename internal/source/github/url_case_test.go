package github

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"sovra/internal/domain"
)

const caseAPI = "https://api.example.test"

func caseClient() *Client {
	return &Client{cfg: Config{API: caseAPI, RepositoryID: 701, Number: 42, IssueID: 101,
		Policy: domain.Policy{AgentID: "user:99"}}, repo: "/repos/owner/demo", thread: "/repos/owner/demo/issues/42"}
}

// 直接调用既有 checkIssue，旧代码按行为失败；不以缺少新 helper 导致的编译失败充当反例。
func TestGitHubCanonicalIssueURLCase(t *testing.T) {
	base := issueObject{ID: 101, Number: 42, RepositoryURL: caseAPI + "/repos/owner/demo", URL: caseAPI + "/repos/owner/demo/issues/42"}
	tests := []struct {
		name, repo, url string
		allow           bool
	}{
		{"original", base.RepositoryURL, base.URL, true},
		{"canonical-name", caseAPI + "/repos/Owner/Demo", caseAPI + "/repos/Owner/Demo/issues/42", true},
		{"mixed-name", caseAPI + "/repos/OWNER/dEmO", caseAPI + "/repos/owner/DEMO/issues/42", true},
		{"different-repository", caseAPI + "/repos/owner/other", caseAPI + "/repos/owner/other/issues/42", false},
		{"different-owner", caseAPI + "/repos/other/demo", caseAPI + "/repos/other/demo/issues/42", false},
		{"different-origin", "https://evil.example.test/repos/owner/demo", "https://evil.example.test/repos/owner/demo/issues/42", false},
		{"different-host-case", "https://API.example.test/repos/owner/demo", "https://API.example.test/repos/owner/demo/issues/42", false},
		{"different-port", caseAPI + ":443/repos/owner/demo", caseAPI + ":443/repos/owner/demo/issues/42", false},
		{"http", "http://api.example.test/repos/owner/demo", "http://api.example.test/repos/owner/demo/issues/42", false},
		{"userinfo", "https://name@api.example.test/repos/owner/demo", "https://name@api.example.test/repos/owner/demo/issues/42", false},
		{"encoded-name", caseAPI + "/repos/owner/%64emo", caseAPI + "/repos/owner/%64emo/issues/42", false},
		{"encoded-slash", caseAPI + "/repos/owner%2Fdemo", caseAPI + "/repos/owner%2Fdemo/issues/42", false},
		{"different-endpoint", base.RepositoryURL, caseAPI + "/repos/owner/demo/ISSUES/42", false},
		{"different-number", base.RepositoryURL, caseAPI + "/repos/owner/demo/issues/43", false},
		{"extra-path", base.RepositoryURL, base.URL + "/extra", false},
		{"trailing-slash", base.RepositoryURL, base.URL + "/", false},
		{"query", base.RepositoryURL, base.URL + "?x=1", false},
		{"empty-query", base.RepositoryURL, base.URL + "?", false},
		{"fragment", base.RepositoryURL, base.URL + "#fragment", false},
		{"empty-fragment", base.RepositoryURL, base.URL + "#", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			value := base
			value.RepositoryURL, value.URL = test.repo, test.url
			if allowed := caseClient().checkIssue(value) == nil; allowed != test.allow {
				t.Fatalf("allow=%v, want=%v", allowed, test.allow)
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*issueObject)
	}{
		{"different-id", func(i *issueObject) { i.ID++ }},
		{"different-number-field", func(i *issueObject) { i.Number++ }},
		{"pull-request", func(i *issueObject) { i.PullRequest = json.RawMessage("{}") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			value := base
			test.change(&value)
			if caseClient().checkIssue(value) == nil {
				t.Fatal("原对象绑定失效")
			}
		})
	}
	for _, test := range []struct{ name, repository string }{
		{"unicode-owner", "Key/sample"},
		{"unicode-repository", "key/ſample"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := caseClient()
			client.repo, client.thread = "/repos/key/sample", "/repos/key/sample/issues/42"
			value := base
			value.RepositoryURL, value.URL = caseAPI+"/repos/"+test.repository, caseAPI+"/repos/"+test.repository+"/issues/42"
			if client.checkIssue(value) == nil {
				t.Fatal("非 ASCII 仓库名称被当作固定来源")
			}
		})
	}
}

type urlCaseTransport func(*http.Request) (*http.Response, error)

func (f urlCaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGitHubCanonicalCommentURLCase(t *testing.T) {
	for _, test := range []struct {
		name, url string
		allow     bool
	}{
		{"original", caseAPI + "/repos/owner/demo/issues/42", true},
		{"canonical", caseAPI + "/repos/Owner/Demo/issues/42", true},
		{"mixed-name", caseAPI + "/repos/OWNER/dEmO/issues/42", true},
		{"different-number", caseAPI + "/repos/Owner/Demo/issues/43", false},
		{"different-origin", "https://evil.example.test/repos/Owner/Demo/issues/42", false},
		{"encoded-name", caseAPI + "/repos/Owner/%44emo/issues/42", false},
		{"different-repository", caseAPI + "/repos/Owner/other/issues/42", false},
		{"different-endpoint", caseAPI + "/repos/Owner/Demo/ISSUES/42", false},
		{"empty-query", caseAPI + "/repos/Owner/Demo/issues/42?", false},
		{"query", caseAPI + "/repos/Owner/Demo/issues/42?x=1", false},
		{"empty-fragment", caseAPI + "/repos/Owner/Demo/issues/42#", false},
		{"fragment", caseAPI + "/repos/Owner/Demo/issues/42#other", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := caseClient()
			obj := commentObject{ID: 901, User: actor{ID: 99, Type: "User"}, Body: "synthetic", IssueURL: test.url}
			body, _ := json.Marshal([]commentObject{obj})
			client.http = http.Client{Transport: urlCaseTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body)))}, nil
			})}
			_, _, err := client.comments(context.Background(), 1)
			if allowed := err == nil; allowed != test.allow {
				t.Fatalf("comments allow=%v, want=%v", allowed, test.allow)
			}
			if allowed := client.matches(obj, "synthetic"); allowed != test.allow {
				t.Fatalf("receipt match=%v, want=%v", allowed, test.allow)
			}
		})
	}
	for _, test := range []struct {
		name   string
		change func(*commentObject)
	}{
		{"missing-id", func(x *commentObject) { x.ID = 0 }},
		{"different-author", func(x *commentObject) { x.User.ID = 98 }},
		{"unknown-author-kind", func(x *commentObject) { x.User.Type = "Organization" }},
		{"different-body", func(x *commentObject) { x.Body = "other" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			x := commentObject{ID: 901, User: actor{ID: 99, Type: "User"}, Body: "synthetic", IssueURL: caseAPI + "/repos/Owner/Demo/issues/42"}
			test.change(&x)
			if caseClient().matches(x, "synthetic") {
				t.Fatal("原回执身份或完整正文约束失效")
			}
		})
	}
}

func TestGitHubCanonicalPaginationURLCase(t *testing.T) {
	for _, test := range []struct {
		name, path string
		allow      bool
	}{
		{"canonical", "/repos/Owner/Demo/issues", true},
		{"numeric", "/repositories/701/issues", true},
		{"different-owner", "/repos/other/Demo/issues", false},
		{"different-repository", "/repos/Owner/other/issues", false},
		{"different-endpoint", "/repos/Owner/Demo/ISSUES", false},
		{"encoded-name", "/repos/Owner/%44emo/issues", false},
		{"different-id", "/repositories/702/issues", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := caseClient()
			link := "<" + caseAPI + test.path + "?direction=asc&page=2&per_page=100&sort=created&state=all>; rel=\"next\""
			client.http = http.Client{Transport: urlCaseTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Link": {link}}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
			})}
			var list []issueObject
			more, err := client.page(context.Background(), client.repo+"/issues", 1, &list)
			if allowed := err == nil && more; allowed != test.allow {
				t.Fatalf("next page allow=%v, want=%v", allowed, test.allow)
			}
		})
	}
	const query = "?direction=asc&page=2&per_page=100&sort=created&state=all"
	for _, test := range []struct{ name, url string }{
		{"different-origin", "https://evil.example.test/repos/Owner/Demo/issues" + query},
		{"different-host-case", "https://API.example.test/repos/Owner/Demo/issues" + query},
		{"different-port", caseAPI + ":443/repos/Owner/Demo/issues" + query},
		{"userinfo", "https://name@api.example.test/repos/Owner/Demo/issues" + query},
		{"empty-fragment", caseAPI + "/repos/Owner/Demo/issues" + query + "#"},
		{"fragment", caseAPI + "/repos/Owner/Demo/issues" + query + "#other"},
		{"different-page", caseAPI + "/repos/Owner/Demo/issues?direction=asc&page=3&per_page=100&sort=created&state=all"},
		{"extra-query", caseAPI + "/repos/Owner/Demo/issues" + query + "&extra=1"},
		{"malformed-query", caseAPI + "/repos/Owner/Demo/issues" + query + "&extra;bad"},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := caseClient()
			client.http = http.Client{Transport: urlCaseTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Header: http.Header{"Link": {"<" + test.url + ">; rel=\"next\""}}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
			})}
			var list []issueObject
			if _, err := client.page(context.Background(), client.repo+"/issues", 1, &list); err == nil {
				t.Fatal("无效分页来源或参数被接受")
			}
		})
	}
	t.Run("canonical-comments", func(t *testing.T) {
		client := caseClient()
		client.http = http.Client{Transport: urlCaseTransport(func(req *http.Request) (*http.Response, error) {
			if req.URL.Path != "/repos/owner/demo/issues/42/comments" || req.URL.RawQuery != "page=1&per_page=100" {
				t.Fatal("请求未使用固定地址")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Link": {"<" + caseAPI + "/repos/Owner/Demo/issues/42/comments?page=2&per_page=100>; rel=\"next\""}}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})}
		var list []commentObject
		if more, err := client.page(context.Background(), client.thread+"/comments", 1, &list); err != nil || !more {
			t.Fatal("同一评论流的大小写分页被误拒", err)
		}
	})
}
