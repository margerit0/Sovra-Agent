package integration_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

type b14Workspace struct {
	x                      *exitCase
	a                      protocol.Assignment
	b                      *runner.Workspace
	dir, clean, other, cwd string
	connection             net.Conn
	generation             int64
	journal                *runner.LocalJournal
	journalDir             string
}

func b14Register(t *testing.T, s *store.Store, workspace string, roles []string) (net.Conn, int64) {
	t.Helper()
	pc, peer := net.Pipe()
	t.Cleanup(func() { s.CloseControl(pc); pc.Close(); peer.Close() })
	must(t, s.BindDevice(t.Context(), pc, protocol.Digest([]byte("runner")), time.Now().Add(time.Hour)))
	roleJSON := `[]`
	if len(roles) != 0 {
		roleJSON = `["worker"]`
	}
	reply, e := s.RegisterControl(t.Context(), pc, []byte(fmt.Sprintf(`{"v":1,"id":"reg","device_id":"runner","generation":0,"type":"register","body":{"trust_rev":1,"roles":%s,"workspace_refs":["%s"],"slots":1}}`, roleJSON, workspace)))
	must(t, e)
	var c protocol.Envelope
	must(t, json.Unmarshal(reply, &c))
	return pc, c.Generation
}

func b14Work(t *testing.T, client string) *b14Workspace {
	t.Helper()
	ctx := t.Context()
	x := exitWork(t, "router", "subscription", domain.Patch, client)
	r := &b14Workspace{x: x, dir: sampleRepo(t), clean: t.TempDir(), other: t.TempDir(), cwd: t.TempDir()}
	rule := filepath.Join(r.dir, "rule.json")
	must(t, os.WriteFile(rule, []byte(`{"login":"not-approved"}`+"\n"), 0600))
	sampleGit(t, r.dir, "add", "rule.json")
	sampleGit(t, r.dir, "-c", "user.name=fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "dependency")
	for _, dir := range []string{r.clean, r.other} {
		sampleGit(t, dir, "clone", "-q", "--no-hardlinks", "--", r.dir, ".")
	}
	must(t, os.WriteFile(filepath.Join(r.cwd, "labels.json"), []byte("cloud-cwd-sentinel"), 0600))
	must(t, os.WriteFile(rule, []byte(`{"login":"Sign in"}`+"\n"), 0600))
	dirty := strings.Replace(original, "}", `,"note":"human"}`, 1)
	must(t, os.WriteFile(filepath.Join(r.dir, "labels.json"), []byte(dirty), 0600))
	b, e := runner.Bind(ctx, r.dir, x.p.Repository, x.p.Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, e)
	r.b, e = b.WithRule("rule.json")
	must(t, e)
	ws := r.b.Ref()
	must(t, x.s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), Roles: []string{"worker"}, Workspaces: []string{ws.ID}, TrustRev: 1}))
	r.connection, r.generation = b14Register(t, x.s, ws.ID, []string{"worker"})
	o, e := x.s.FinishEval(ctx, store.Proposal{Ref: x.in.Eval, Action: store.Accept})
	must(t, e)
	must(t, (engine.Router{Ledger: x.s}).Sync(ctx))
	q, e := engine.NewScheduler(x.s, 1)
	must(t, e)
	must(t, q.Enqueue(o.TicketID, ws, domain.Placement{RunnerID: "runner", SessionRef: "original"}))
	w, e := q.Next(ctx)
	must(t, e)
	x.in = store.Preparation{Ref: store.WorkRef{TicketID: o.TicketID}, Assignment: w.Assignment()}
	x.bind(t, "worker", "subscription", "worker-request", client)
	key, e := x.s.TrackRole(ctx, x.in, r.generation, "original")
	must(t, e)
	_, _, e = r.b.BindWriter(ctx, x.s, x.in.Assignment, "runner", r.generation, store.WorkspaceBinding{})
	must(t, e)
	x.s.CloseControl(r.connection)
	now := time.Now()
	l, e := (engine.Deployment{Cloud: true, Ledger: x.s}).Detect(ctx, "runner", r.generation, now, time.Second, nil, key)
	must(t, e)
	observation := *x.in.Observation
	observation.RunnerID, observation.ObservedAt = "cloud", now.Add(30*time.Second)
	h := handoff(t, x, store.HandoffRequest{Deadline: store.Deadline{LossID: l.ID, RoleKey: key, At: observation.ObservedAt}, ClockTrusted: true, Destination: "cloud", Observation: &observation, Allowed: x.in.Allowed, Quota: "available", Slots: 1})
	if h.Assignment.AttemptID == "" {
		t.Fatal(h)
	}
	r.a = h.Assignment
	r.connection, r.generation = b14Register(t, x.s, ws.ID, nil)
	return r
}

func b14Route(t *testing.T, r *b14Workspace) *engine.ToolRoute {
	t.Helper()
	if r.journal == nil {
		r.journalDir = filepath.Join(t.TempDir(), "journal")
		var e error
		r.journal, e = runner.OpenLocalJournal(r.journalDir, "runner")
		must(t, e)
		t.Cleanup(func() { must(t, r.journal.Close()) })
	}
	_, e := (engine.Deployment{Cloud: true, Ledger: r.x.s}).Reconnect(t.Context(), r.connection, r.a.TicketID, r.journal)
	must(t, e)
	device, e := runner.NewRemoteTool(r.x.s, r.b, "runner", r.generation, r.journal)
	must(t, e)
	route, e := engine.NewToolRoute(t.Context(), r.x.s, r.a, device)
	must(t, e)
	return route
}

func b14Untouched(t *testing.T, r *b14Workspace) {
	t.Helper()
	for _, dir := range []string{r.clean, r.other} {
		data, e := os.ReadFile(filepath.Join(dir, "labels.json"))
		must(t, e)
		if string(data) != original || sampleGit(t, dir, "status", "--porcelain") != "" {
			t.Fatal("误写对照目录")
		}
	}
	data, e := os.ReadFile(filepath.Join(r.cwd, "labels.json"))
	must(t, e)
	if string(data) != "cloud-cwd-sentinel" {
		t.Fatal("误写云端 cwd")
	}
}

func TestB14DirtyWorkspace(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			r := b14Work(t, client)
			ctx := t.Context()
			route := b14Route(t, r)
			baseline, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(baseline, ".")[2]
			read, e := route.Tool(ctx, "read-original", protocol.Read, version, "")
			must(t, e)
			if !strings.Contains(string(read.Data), `"note":"human"`) {
				t.Fatal("没有读取原未提交修改")
			}
			report := engine.Report{Assignment: r.a, Status: "ready"}
			report.Before, e = route.Tool(ctx, "before", protocol.Verify, read.Version, "")
			must(t, e)
			if report.Before.Verdict != "failed" {
				t.Fatal("没有复现失败")
			}
			report.Edit, e = route.Tool(ctx, "edit", protocol.Edit, read.Version, "Sign in")
			must(t, e)
			report.Verification, e = route.Tool(ctx, "verify", protocol.Verify, report.Edit.Version, "")
			must(t, e)
			if report.Verification.Verdict != "passed" {
				t.Fatal("未验证通过")
			}
			report.Patch, e = route.Tool(ctx, "patch", protocol.Patch, report.Edit.Version, "")
			must(t, e)
			for range 3 {
				if _, e = route.Tool(ctx, "verify", protocol.Verify, report.Edit.Version, ""); !errors.Is(e, protocol.ErrConsumed) {
					t.Fatal("重跑原验证", e)
				}
			}
			for _, dir := range []string{r.clean, r.other} {
				b, e := runner.Bind(ctx, dir, r.x.p.Repository, r.x.p.Scope, runner.Check{Key: "login", Want: "Sign in"})
				must(t, e)
				b, e = b.WithRule("rule.json")
				must(t, e)
				if _, e = b.Baseline(ctx); !errors.Is(e, protocol.ErrConflict) {
					t.Fatal("干净副本误满足仅本机依赖", e)
				}
			}
			must(t, (engine.Router{Ledger: r.x.s}).SubmitTool(ctx, route, report))
			replies, e := r.x.s.Replies(ctx, r.a.TicketID)
			must(t, e)
			deliveries := 0
			for _, reply := range replies {
				if reply.Kind == "delivery" {
					deliveries++
					patch, e := r.x.s.Patch(ctx, reply.Key, reply.Destination)
					must(t, e)
					if string(patch) != string(report.Patch.Data) || strings.Contains(string(patch), "human") || reply.Destination.Thread != "42" {
						t.Fatal("原对话补丁不匹配")
					}
				}
			}
			if deliveries != 1 {
				t.Fatal(deliveries)
			}
			data, e := os.ReadFile(filepath.Join(r.dir, "labels.json"))
			must(t, e)
			if string(data) != strings.Replace(strings.Replace(original, "}", `,"note":"human"}`, 1), "Sing in", "Sign in", 1) {
				t.Fatal("覆盖人工改动")
			}
			b14Untouched(t, r)
			count(t, r.x.db(t), "tool_calls WHERE state='completed'", 5)
			count(t, r.x.db(t), "assignments WHERE runner_id='runner' AND state='active'", 0)
		})
	}
}

func TestB14ToolOfflineAndAuthority(t *testing.T) {
	for _, mode := range []string{"offline", "generation", "device", "stop", "conflict"} {
		t.Run(mode, func(t *testing.T) {
			r := b14Work(t, "codex")
			ctx := t.Context()
			route := b14Route(t, r)
			base, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(base, ".")[2]
			c, e := route.Plan(ctx, protocol.Operation{ID: "read", Action: protocol.Read, Expected: version})
			must(t, e)
			switch mode {
			case "offline":
				r.x.s.CloseControl(r.connection)
			case "generation":
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
			case "device":
				e = r.x.s.Pair(ctx, 1, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("changed")), Roles: []string{}, Workspaces: []string{r.b.Ref().ID}, TrustRev: 2})
				must(t, e)
			case "stop":
				must(t, r.x.s.Revoke(ctx, r.a.TicketID))
			case "conflict":
				c.Operation.Expected = protocol.Digest([]byte("different"))
			}
			if _, e = route.Claim(ctx, "late", c); e == nil {
				t.Fatal("无权领取")
			}
			b14Untouched(t, r)
			count(t, r.x.db(t), "local_receipts", 0)
			if mode == "offline" {
				state, e := r.x.s.CallState(ctx, c.CallID)
				must(t, e)
				if state != "planned" {
					t.Fatal(state)
				}
				r.connection, r.generation = b14Register(t, r.x.s, r.b.Ref().ID, nil)
				route = b14Route(t, r)
				_, e = route.Tool(ctx, "read", protocol.Read, version, "")
				must(t, e)
			}
		})
	}
}

func TestB14RemoteBridge(t *testing.T) {
	for _, client := range []string{"codex", "claude"} {
		t.Run(client, func(t *testing.T) {
			ctx := t.Context()
			h := bridgeSetup(t, client, "worker", "accepted")
			a, e := h.s.ReplaceAttempt(ctx, h.w.Assignment(), domain.Placement{RunnerID: "cloud", SessionRef: "cloud", Slot: "ordinary"})
			must(t, e)
			h.role.Assignment = a
			ws := h.workspace.Ref()
			must(t, h.s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: protocol.Digest([]byte("runner")), Roles: []string{}, Workspaces: []string{ws.ID}, TrustRev: 1}))
			_, gen := b14Register(t, h.s, ws.ID, nil)
			_, _, e = h.workspace.BindWriter(ctx, h.s, a, "runner", gen, store.WorkspaceBinding{})
			must(t, e)
			journal, e := runner.OpenLocalJournal(filepath.Join(t.TempDir(), "journal"), "runner")
			must(t, e)
			t.Cleanup(func() { must(t, journal.Close()) })
			pc, gen := b14Register(t, h.s, ws.ID, nil)
			_, e = (engine.Deployment{Cloud: true, Ledger: h.s}).Reconnect(ctx, pc, a.TicketID, journal)
			must(t, e)
			device, e := runner.NewRemoteTool(h.s, h.workspace, "runner", gen, journal)
			must(t, e)
			route, e := engine.NewToolRoute(ctx, h.s, a, device)
			must(t, e)
			steps := append(bridgeInit(), bridgeOperation("read", "remote-read", protocol.Read, protocol.Digest([]byte(original)), ""))
			var launches atomic.Int32
			supervisor, e := runner.NewSessionSupervisor(h.s, h.root, bridgeLauncher(t, steps, false, &launches))
			must(t, e)
			session, e := supervisor.Start(ctx, runner.SessionOptions{Role: h.role, Worker: route})
			must(t, e)
			bridgeCleanup(t, session)
			call := bridgeAwait(t, session.Directory(), "step-2")
			if call == "" {
				t.Fatal("桥未返回原调用")
			}
			got, e := session.Bridge().Execute(ctx, call)
			must(t, e)
			if string(got.Data) != original || session.Directory() == h.dir || launches.Load() != 1 {
				t.Fatal("远程桥误用会话目录")
			}
			if _, e = os.Stat(filepath.Join(session.Directory(), "labels.json")); !os.IsNotExist(e) {
				t.Fatal("复制工作区", e)
			}
		})
	}
}

func TestB14ToolRaceAndLastCheck(t *testing.T) {
	for _, mode := range []string{"duplicate", "stop-after-record", "changed-after-plan"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			r := b14Work(t, "claude")
			route := b14Route(t, r)
			base, e := r.b.Baseline(ctx)
			must(t, e)
			version := strings.Split(base, ".")[2]
			c, e := route.Plan(ctx, protocol.Operation{ID: "write", Action: protocol.Edit, Expected: version, Parameter: protocol.Digest([]byte("Sign in"))})
			must(t, e)
			if mode == "changed-after-plan" {
				file := filepath.Join(r.dir, "labels.json")
				data, e := os.ReadFile(file)
				must(t, e)
				must(t, os.WriteFile(file, []byte(strings.Replace(string(data), "human", "new-human", 1)), 0600))
				if _, e = route.Claim(ctx, "old", c); !errors.Is(e, runner.ErrChanged) {
					t.Fatal("领取过期内容", e)
				}
				count(t, r.x.db(t), "local_receipts", 0)
				return
			}
			var wg sync.WaitGroup
			acks := make(chan protocol.Receipt, 3)
			for i := range 3 {
				wg.Go(func() {
					ack, e := route.Claim(ctx, fmt.Sprint(i), c)
					if e != nil {
						t.Error(e)
						return
					}
					acks <- ack
				})
			}
			wg.Wait()
			close(acks)
			if mode == "stop-after-record" {
				must(t, r.x.s.Revoke(ctx, r.a.TicketID))
			}
			var completed atomic.Int32
			for ack := range acks {
				wg.Go(func() {
					_, e := route.RunTool(ctx, ack, "Sign in")
					if e == nil {
						completed.Add(1)
					} else if mode == "duplicate" && !errors.Is(e, protocol.ErrConsumed) {
						t.Error(e)
					}
				})
			}
			wg.Wait()
			want := int32(1)
			if mode == "stop-after-record" {
				want = 0
			}
			if completed.Load() != want {
				t.Fatal(completed.Load(), want)
			}
			count(t, r.x.db(t), "tool_calls WHERE state='completed'", int(want))
			b14Untouched(t, r)
		})
	}
}
