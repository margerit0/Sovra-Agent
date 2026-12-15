package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 渠道的收件箱只存在于父进程。管道仅用于测试，不把收件、回执或去重委托给 SQLite。
type exchange struct {
	Action  string
	Address engine.Address
	Message engine.Message
}
type pipeChannel struct {
	in    *json.Decoder
	out   *json.Encoder
	crash bool
}

func (p *pipeChannel) roundtrip(x exchange) (engine.Observation, error) {
	if err := p.out.Encode(x); err != nil {
		return engine.Observation{}, err
	}
	var o engine.Observation
	err := p.in.Decode(&o)
	if err == nil && o.Status == "unavailable" {
		err = errors.New("查询失败")
	}
	return o, err
}
func (p *pipeChannel) Lookup(_ context.Context, a engine.Address) (engine.Observation, error) {
	return p.roundtrip(exchange{Action: "lookup", Address: a})
}
func (p *pipeChannel) ReceiveInline(_ context.Context, m engine.Message) (engine.Observation, error) {
	o, err := p.roundtrip(exchange{Action: "send", Message: m})
	if p.crash && m.Kind == "delivery" && err == nil && o.Status == "received" {
		os.Exit(72)
	}
	return o, err
}

func service(t *testing.T, step string) {
	ctx := t.Context()
	s := start(t, store.Location{Dir: os.Getenv("SOVRA_ISSUE_DB")})
	input, err := issue().Event()
	if err != nil {
		t.Fatal(err)
	}
	ch := &pipeChannel{in: json.NewDecoder(os.Stdin), out: json.NewEncoder(os.Stdout), crash: step == "received"}
	now := time.Unix(1000, 0)
	if step == "recover" {
		now = now.Add(time.Minute)
	}
	flow := engine.IssueFlow{Evaluator: engine.Evaluator{Ledger: s}, Channel: ch,
		Project: engine.Project{Directory: os.Getenv("SOVRA_ISSUE_WORK"), Repository: "owner/demo", Scope: "labels.json", Check: runner.Check{Key: "login", Want: "Sign in"}}}
	// 显式注入模型的字段值建议；恢复进程没有可用模型或工作目录。
	if step == "before" || step == "received" {
		flow.Evaluator.Router = allow
		flow.Suggest = func(_ context.Context, e domain.Event) (string, error) {
			if e != input {
				t.Fatal("错误模型输入")
			}
			return "Sign in", nil
		}
	}
	o, err := flow.Prepare(ctx, input, 1, now)
	if err != nil || o.State != "accepted" {
		t.Fatal(o, err)
	}
	if step == "before" {
		os.Exit(71)
	}
	if err = flow.Flush(ctx, o.TicketID, now); err != nil {
		t.Fatal(err)
	}
	if step == "received" {
		t.Fatal("未在远端已收处中断")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	os.Exit(73)
}

type mailbox struct {
	messages []engine.Message
	queries  []engine.Address
}

func (m *mailbox) answer(t *testing.T, x exchange, offline bool) engine.Observation {
	t.Helper()
	switch x.Action {
	case "send":
		// 每次实际发送都追加，即使回复键和内容完全相同。
		m.messages = append(m.messages, x.Message)
		return engine.Observation{Address: x.Message.Address, Status: "received", ReceiptID: fmt.Sprintf("receipt-%d", len(m.messages))}
	case "lookup":
		m.queries = append(m.queries, x.Address)
		if offline {
			return engine.Observation{Status: "unavailable"}
		}
		for i, v := range m.messages {
			if v.Address == x.Address {
				return engine.Observation{Address: x.Address, Status: "received", ReceiptID: fmt.Sprintf("receipt-%d", i+1)}
			}
		}
		return engine.Observation{Address: x.Address, Status: "absent", Allowed: true}
	default:
		t.Fatal("未知收件操作")
		return engine.Observation{}
	}
}
func (m *mailbox) run(t *testing.T, loc store.Location, dir, step string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestIssueRestart$")
	cmd.Env = []string{"SOVRA_ISSUE_STEP=" + step, "SOVRA_ISSUE_DB=" + loc.Dir, "SOVRA_ISSUE_WORK=" + dir, "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot"), "TMP=" + os.TempDir(), "TEMP=" + os.TempDir(), "TMPDIR=" + os.TempDir()}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr, stdout bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(io.TeeReader(out, &stdout))
	encoder := json.NewEncoder(in)
	var pipeErr error
	for {
		var req exchange
		pipeErr = decoder.Decode(&req)
		if pipeErr != nil {
			break
		}
		if pipeErr = encoder.Encode(m.answer(t, req, step == "offline")); pipeErr != nil {
			break
		}
	}
	in.Close()
	err = cmd.Wait()
	if !errors.Is(pipeErr, io.EOF) || err == nil || cmd.ProcessState.ExitCode() != want {
		t.Fatalf("%s: %v %v %s %s", step, err, pipeErr, stderr.String(), stdout.String())
	}
}

func independentCheck(t *testing.T, dir string) bool {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "labels.json"))
	if err != nil {
		t.Fatal(err)
	}
	var labels map[string]string
	if err = json.Unmarshal(b, &labels); err != nil {
		t.Fatal(err)
	}
	return labels["login"] == "Sign in"
}
func TestIssueRestart(t *testing.T) {
	if step := os.Getenv("SOVRA_ISSUE_STEP"); step != "" {
		service(t, step)
		return
	}
	for _, point := range []string{"before", "received"} {
		t.Run(point, func(t *testing.T) {
			loc, s := setup(t)
			s.Close()
			dir := sampleRepo(t)
			control := t.TempDir()
			sampleGit(t, control, "clone", "--template=", "--no-local", "-q", dir, ".")
			base := sampleGit(t, control, "rev-parse", "HEAD")
			box := mailbox{}
			want, received, state := 71, 1, "pending"
			if point == "received" {
				want, received, state = 72, 2, "sending"
			}
			box.run(t, loc, dir, point, want)
			if len(box.messages) != received || box.messages[0].Kind != "confirmation" {
				t.Fatal("第一次收件数", len(box.messages))
			}
			db := inspect(t, loc)
			var key, digest string
			if err := db.QueryRow(`SELECT key,version FROM outbox WHERE kind='delivery' AND state=? AND receipt_id=''`, state).Scan(&key, &digest); err != nil {
				t.Fatal(err)
			}
			db.Close()
			// 排除隐式依赖：恢复时原路径不存在，独立副本在修复之前就已建好。
			if err := os.Rename(dir, dir+"-detached"); err != nil {
				t.Fatal(err)
			}
			box.run(t, loc, dir, "offline", 73)
			if len(box.messages) != received || len(box.queries) == 0 || box.queries[len(box.queries)-1].Key != key {
				t.Fatal("查询失败仍然发送")
			}
			db = inspect(t, loc)
			count(t, db, "outbox WHERE kind='delivery' AND state='unknown' AND failures=1", 1)
			db.Close()
			box.run(t, loc, dir, "recover", 73)
			if len(box.messages) != 2 {
				t.Fatal("重复或缺少交付", len(box.messages))
			}
			result := box.messages[1]
			got := fmt.Sprintf("%x", sha256.Sum256(result.Patch))
			target := store.Destination{Source: "main", Repository: "owner/demo", Thread: "42", Audience: "user:17"}
			for _, msg := range box.messages {
				if msg.Address.Destination != target || msg.TicketID != result.TicketID || !strings.HasPrefix(msg.Text, "Sovra 自动化 Agent\n") || !strings.Contains(msg.Text, "labels.json") {
					t.Fatal("未投给原对话", msg.Text)
				}
			}
			if len(box.messages[0].Patch) != 0 || result.Kind != "delivery" || got != digest || result.Address.Key != key || result.Address.Version != digest || result.Base != base || !strings.Contains(result.Text, "通过") || !strings.Contains(result.Text, got) {
				t.Fatal("取回的结果、基准或摘要不匹配")
			}
			if independentCheck(t, control) {
				t.Fatal("独立基准未失败")
			}
			if err := os.WriteFile(filepath.Join(control, "received.patch"), result.Patch, 0600); err != nil {
				t.Fatal(err)
			}
			sampleGit(t, control, "apply", "--check", "received.patch")
			sampleGit(t, control, "apply", "received.patch")
			if !independentCheck(t, control) {
				t.Fatal("交付补丁未通过")
			}
			db = inspect(t, loc)
			for _, table := range []string{"triggers", "evals", "decisions", "tickets", "mandates", "confirmation_intents", "assignments", "workspace_bindings", "reports WHERE verdict='passed'"} {
				count(t, db, table, 1)
			}
			for _, op := range []string{"proposal", "read", "baseline", "edit", "verify", "patch"} {
				count(t, db, `tool_calls c JOIN local_receipts r ON r.call_id=c.call_id WHERE c.state='completed' AND r.state='completed' AND c.operation_id='`+op+`' AND c.result_ref=r.result_ref`, 1)
			}
			count(t, db, "tool_calls", 6)
			count(t, db, "local_receipts", 6)
			count(t, db, "local_messages", 6)
			count(t, db, "outbox", 2)
			count(t, db, "outbox WHERE state='sent'", 2)
			count(t, db, "outbox WHERE kind='delivery' AND receipt_id='receipt-2'", 1)
			t.Logf("exit=%d；三投一单，确认/修复/目标验证/交付各一次，查询失败新增发送=0，取回 SHA-256=%s，独立同基准失败→通过", want, got)
		})
	}
}

func TestIssueFlowRejectsBeforeWork(t *testing.T) {
	ctx := t.Context()
	loc, s := setup(t)
	dir := sampleRepo(t)
	// 不提供渠道，若错误地进入发送路径将被视为测试失败。
	flow := engine.IssueFlow{Evaluator: engine.Evaluator{Ledger: s, Router: allow}, Project: engine.Project{Directory: dir, Repository: issue().Repository, Scope: issue().Scope, Check: runner.Check{Key: "login", Want: "Sign in"}}, Suggest: func(context.Context, domain.Event) (string, error) { t.Fatal("越权执行"); return "", nil }}
	for i, actor := range []string{"other", "agent"} {
		request := issue()
		request.EventID = actor
		request.Author.ID = actor
		event, err := request.Event()
		if err != nil {
			t.Fatal(err)
		}
		o, err := flow.Prepare(ctx, event, int64(i+1), time.Unix(1000, 0))
		if err != nil || o.State != "denied" {
			t.Fatal(o, err)
		}
	}
	db := inspect(t, loc)
	for _, table := range []string{"tickets", "mandates", "assignments", "workspace_bindings", "tool_calls", "local_receipts", "reports", "outbox"} {
		count(t, db, table, 0)
	}
	if independentCheck(t, dir) || sampleGit(t, dir, "status", "--porcelain") != "" {
		t.Fatal("越权修改")
	}
}
