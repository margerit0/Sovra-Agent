package integration_test

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
	"testing"
	"time"
)

type cloudCase struct {
	loc    store.Location
	s      *store.Store
	c      *engine.HandoffCatalog
	cloud  store.CloudEvidence
	r      store.EvidenceRef
	access engine.HandoffAccess
	gate   store.Transfers
	ep     *protocol.Endpoint
	inbox  chan []byte
}

func cloudFixture(t *testing.T) *cloudCase {
	ctx := paidManagement(t)
	loc, s := setup(t)
	ticket, _ := queued(t, s)
	ref := store.WorkRef{TicketID: ticket}
	in, obs := bindingFixture("profile-a")
	b, err := s.Bind(ctx, ref, in, &obs)
	must(t, err)
	target := store.HandoffTargetFor(b.Binding)
	c := engine.NewHandoffCatalog()
	w, err := s.Work(ctx, ref)
	must(t, err)
	r := store.EvidenceRef{TicketID: ticket, Target: target, Origin: fmt.Sprint("trigger:", w.TriggerID), Audience: "owner", Scope: "review", Version: "v1", Kind: "log", ID: "log"}
	a := engine.HandoffAccess{Target: target, Routes: b.Binding.Profile.Routes, Evidence: engine.EvidencePermit{Audience: r.Audience, Scope: r.Scope, Retain: true}}
	x := &cloudCase{loc: loc, s: s, c: c, cloud: store.CloudEvidence{Ledger: s, Filter: c}, r: r, access: a, inbox: make(chan []byte, 10)}
	ca := testcert.New(t)
	service, key := ca.Issue(t, "engine.test"), ca.Issue(t, "")
	d := protocol.Device{ID: target.RunnerID, TrustRev: 1, CertRef: protocol.Digest(key.Leaf.Raw), Roles: []string{"worker"}, Workspaces: []string{"local"}}
	must(t, s.Pair(ctx, 0, d))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	x.ep, err = protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), ca.Roots, key)
	must(t, err)
	control, other := net.Pipe()
	must(t, s.BindDevice(ctx, control, d.CertRef, time.Now().Add(time.Hour)))
	_, err = s.RegisterControl(ctx, control, []byte(fmt.Sprintf(`{"v":1,"id":"reg","device_id":"%s","generation":0,"type":"register","body":{"trust_rev":1,"roles":["worker"],"workspace_refs":["local"],"slots":2}}`, d.ID)))
	must(t, err)
	x.gate = store.Transfers{Ledger: s, Allowed: func(p protocol.Transfer) bool { return p.ScopeRef == "review" && p.DeviceID == d.ID }, Receive: func(_ protocol.Transfer, b []byte) { x.inbox <- b }, Evidence: &store.EvidenceDownload{Ref: r, Filter: c}}
	srv := protocol.DeviceServer(service, ca.Roots, s, protocol.TransferHandler(x.gate))
	go srv.ServeTLS(ln, "", "")
	t.Cleanup(func() { srv.Close(); control.Close(); other.Close() })
	x.source(t, "root", nil, a)
	x.source(t, "middle", []string{"root"}, a)
	return x
}
func (x *cloudCase) source(t *testing.T, id string, sources []string, a engine.HandoffAccess) {
	ctx := paidManagement(t)
	kind := "history"
	if a.Evidence.Digest != "" {
		kind = "evidence"
	}
	must(t, x.c.Put(ctx, engine.HandoffMaterial{Ref: id, WorkID: a.Target.WorkID, Kind: kind, Origin: x.r.Origin, Sources: sources}))
	must(t, x.c.SetAccess(ctx, id, []engine.HandoffAccess{a}))
}
func (x *cloudCase) transfer(t *testing.T, r store.EvidenceRef, data []byte) protocol.Transfer {
	return protocol.Transfer{ID: "up-" + r.ID, DeviceID: r.Target.RunnerID, Generation: 1, TicketID: r.TicketID, Direction: "upload", Purpose: r.Kind, ContentRef: r.ID, VersionRef: r.Version, ScopeRef: r.Scope, Size: len(data), Digest: protocol.Digest(data), ExpiresAt: time.Now().Add(time.Minute).UnixNano()}
}
func (x *cloudCase) save(t *testing.T, r store.EvidenceRef, data []byte, retain bool) error {
	t.Helper()
	ctx := t.Context()
	p := x.transfer(t, r, data)
	a := x.access
	a.Evidence.Digest = p.Digest
	a.Evidence.Version = r.Version
	a.Evidence.Kind = r.Kind
	a.Evidence.Retain = retain
	x.source(t, r.ID, []string{"middle"}, a)
	must(t, x.gate.Issue(ctx, p))
	_, err := x.ep.TransferBody(ctx, p, data)
	must(t, err)
	return x.cloud.Save(ctx, r, p.ID, <-x.inbox)
}
func TestB13Evidence(t *testing.T) {
	x := cloudFixture(t)
	ctx := paidManagement(t)
	r := x.r
	selected, err := engine.EvidenceBody([]engine.EvidencePart{
		{HandoffPart: engine.HandoffPart{Text: "required-log"}, Approved: true, Necessary: true},
		{HandoffPart: engine.HandoffPart{Text: "sk-synthetic", Sensitive: true}, Approved: true, Necessary: true},
		{HandoffPart: engine.HandoffPart{Text: "unrelated-log"}, Approved: true},
		{HandoffPart: engine.HandoffPart{Text: "forbidden-log"}, Necessary: true},
	})
	if err != nil || string(selected) != "required-log" {
		t.Fatal("classification", err)
	}
	for _, kind := range []string{"log", "snippet", "diff", "output"} {
		y := r
		y.ID = kind
		y.Kind = kind
		must(t, x.save(t, y, selected, true))
		b, err := x.cloud.Read(ctx, y)
		if err != nil || !bytes.Equal(b, selected) {
			t.Fatal(kind, err)
		}
	}
	for _, bad := range []string{"sk-synthetic", "forbidden-log"} {
		y := r
		y.ID = "bad-" + protocol.Digest([]byte(bad))
		if x.save(t, y, []byte(bad), bad == "sk-synthetic") == nil {
			t.Fatal("unsafe retained")
		}
	}
	denied := func(y store.EvidenceRef) {
		t.Helper()
		if b, err := x.cloud.Read(ctx, y); b != nil || err == nil {
			t.Fatal("disclosure")
		}
	}
	for _, change := range []func(*store.EvidenceRef){
		func(y *store.EvidenceRef) { y.TicketID++ }, func(y *store.EvidenceRef) { y.Audience = "group" }, func(y *store.EvidenceRef) { y.Origin = "trigger:0" }, func(y *store.EvidenceRef) { y.Version = "v2" }, func(y *store.EvidenceRef) { y.Target.Role = "worker" }, func(y *store.EvidenceRef) { y.Target.ProfileRevision++ }, func(y *store.EvidenceRef) { y.Scope = "other" },
	} {
		y := r
		change(&y)
		denied(y)
	}
	a := x.access
	a.Routes = slices.Clone(a.Routes)
	a.Routes[0].Service = "other"
	must(t, x.c.SetAccess(ctx, "root", []engine.HandoffAccess{a}))
	denied(r)
	must(t, x.c.SetAccess(ctx, "root", []engine.HandoffAccess{x.access}))
	p := x.transfer(t, r, selected)
	p.Direction = "download"
	p.Purpose = "evidence"
	p.ID = "download"
	must(t, x.gate.Issue(ctx, p))
	b, err := x.ep.TransferBody(ctx, p, nil)
	if err != nil || !bytes.Equal(b, selected) {
		t.Fatal(err)
	}
	p.ID = "old"
	must(t, x.gate.Issue(ctx, p))
	must(t, x.c.SetAccess(ctx, "root", nil))
	denied(r)
	if b, err = x.ep.TransferBody(ctx, p, nil); err == nil || b != nil {
		t.Fatal("stale download")
	}
	if _, err = x.s.Work(ctx, store.WorkRef{TicketID: r.TicketID}); err != nil {
		t.Fatal(err)
	}
	files := 0
	must(t, filepath.Walk(x.loc.Dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Name() == "engine.lock" {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, selected) {
			if filepath.Ext(path) != ".body" {
				t.Error("body outside file")
			}
			files++
		}
		for _, bad := range []string{"sk-synthetic", "unrelated-log", "forbidden-log"} {
			if bytes.Contains(data, []byte(bad)) {
				t.Error("unsafe data on disk")
			}
		}
		return nil
	}))
	if files != 4 {
		t.Fatal(files)
	}
}

// 普通交接不能从云端引用派生可绕过受众许可或清理期限的副本。
func TestB13EvidenceDerived(t *testing.T) {
	x := cloudFixture(t)
	ctx := paidManagement(t)
	must(t, x.save(t, x.r, []byte("only for owner"), true))
	m := engine.HandoffMaterial{Ref: "derived", Kind: "history", WorkID: x.r.Target.WorkID, Origin: x.r.Origin, Sources: []string{x.r.ID}, Summary: []engine.HandoffPart{{Text: "restricted"}}}
	must(t, x.c.Put(ctx, m))
	must(t, x.c.SetAccess(ctx, m.Ref, []engine.HandoffAccess{x.access}))
	dst := engine.NewSyntheticHandoffReceiver(x.r.Target, x.access.Routes[0])
	for range 2 {
		must(t, engine.RecallHandoff(ctx, x.s, x.c, engine.HandoffReference{Ref: store.WorkRef{TicketID: x.r.TicketID}, Target: x.r.Target, Reference: m.Ref}, dst))
		if r := dst.Last().Recall; r.Summary != "" || r.Content != "" || r.State != "unavailable" {
			t.Fatal("derived leak")
		}
		must(t, x.c.SetAccess(ctx, "root", nil))
	}
}
