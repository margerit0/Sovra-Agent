package integration_test

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
	"sovra/internal/store"
)

// 同一账本串起两个位置决定和原设备本地执行，不模拟跨机命令投递。
func TestB12CloudAndOriginalWriter(t *testing.T) {
	ctx := t.Context()
	x := exitWork(t, "router", "subscription", domain.Patch, "codex")
	d := engine.Deployment{Cloud: true, Ledger: x.s}
	dir := sampleRepo(t)
	file := filepath.Join(dir, x.p.Scope)
	dirty := strings.Replace(original, "}", `,"note":"human"}`, 1)
	must(t, os.WriteFile(file, []byte(dirty), 0600))
	b, e := runner.Bind(ctx, dir, x.p.Repository, x.p.Scope, runner.Check{Key: "login", Want: "Sign in"})
	must(t, e)
	ws := b.Ref().ID
	pc, other := net.Pipe()
	defer pc.Close()
	defer other.Close()
	cert := protocol.Digest([]byte("runner"))
	must(t, x.s.Pair(ctx, 0, protocol.Device{ID: "runner", CertRef: cert, Roles: []string{}, Workspaces: []string{ws}, TrustRev: 1}))
	must(t, x.s.BindDevice(ctx, pc, cert, time.Now().Add(time.Hour)))
	_, e = x.s.RegisterControl(ctx, pc, []byte(fmt.Sprintf(`{"v":1,"id":"reg","device_id":"runner","generation":0,"type":"register","body":{"trust_rev":1,"roles":[],"workspace_refs":["%s"],"slots":0}}`, ws)))
	must(t, e)
	place := func(client string) {
		sites := b12Sites(x)
		sites.Local.Observation = nil
		r, e := d.Place(ctx, x.in, sites)
		must(t, e)
		if r.Device != "cloud" || r.Client != client || r.Reused {
			t.Fatal(r)
		}
	}
	place("codex")
	o, e := x.s.FinishEval(ctx, store.Proposal{Ref: x.in.Eval, Action: store.Accept})
	must(t, e)
	must(t, (engine.Router{Ledger: x.s}).Sync(ctx))
	q, e := engine.NewScheduler(x.s, 1)
	must(t, e)
	must(t, q.Enqueue(o.TicketID, b.Ref(), domain.Placement{RunnerID: "cloud", SessionRef: "cloud-worker"}))
	w, e := q.Next(ctx)
	must(t, e)
	x.in = store.Preparation{Ref: store.WorkRef{TicketID: o.TicketID}, Assignment: w.Assignment()}
	x.bind(t, "worker", "subscription", "worker-request", "claude")
	place("claude")
	writer, proof, e := b.BindWriter(ctx, x.s, w.Assignment(), "runner", 1, store.WorkspaceBinding{})
	must(t, e)
	if proof.DeviceID != "runner" || proof.WorkspaceRef != ws || proof.WriterEpoch != 1 {
		t.Fatal(proof)
	}
	_, e = w.Tool(ctx, writer, "edit", protocol.Edit, runner.Digest([]byte(dirty)), "Sign in")
	must(t, e)
	got, e := os.ReadFile(file)
	must(t, e)
	if string(got) != strings.Replace(dirty, "Sing in", "Sign in", 1) {
		t.Fatal("原工作区内容不符")
	}
	db := x.db(t)
	count(t, db, "role_sessions WHERE device_id='cloud'", 2)
	count(t, db, "workspace_writers WHERE device_id='runner' AND writer_epoch=2", 1)
	count(t, db, "tool_calls WHERE state='completed'", 1)
	count(t, db, "provider_sends", 0)
}
