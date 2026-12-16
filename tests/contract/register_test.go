package contract_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/protocol"
	"sovra/internal/protocol/testcert"
	"sovra/internal/store"
)

// 记录由 TLS 绑定的实际服务端连接，便于确定性地交错换代与旧连接的迟到事件。
type observedLedger struct {
	*store.Store
	registered chan net.Conn
}

func (db observedLedger) RegisterControl(ctx context.Context, c net.Conn, wire []byte) ([]byte, error) {
	reply, err := db.Store.RegisterControl(ctx, c, wire)
	if err == nil {
		db.registered <- c
	}
	return reply, err
}

func TestB10Register(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}
	db, err := store.Open(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// 独立连接核对已提交行，也只在此临时库安装失败触发器。
	probe, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	check := func(query string, want int) {
		t.Helper()
		var got int
		if err := probe.QueryRowContext(ctx, query).Scan(&got); err != nil || got != want {
			t.Fatalf("%s got=%d want=%d err=%v", query, got, want, err)
		}
	}
	exec := func(stmt string) {
		t.Helper()
		if _, err := probe.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	a := testcert.New(t)
	service, key := a.Issue(t, "engine.test"), a.Issue(t, "")
	d := protocol.Device{ID: "pc", TrustRev: 1, CertRef: protocol.Digest(key.Leaf.Raw), Roles: []string{"worker"}, Workspaces: []string{"local"}}
	if err = db.Pair(ctx, 0, d); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ledger := observedLedger{db, make(chan net.Conn, 8)}
	srv := protocol.DeviceServer(service, a.Roots, db, protocol.ControlHandler(ledger))
	go srv.ServeTLS(ln, "", "")
	defer srv.Close()
	endpoint, err := protocol.NewEndpoint(ln.Addr().String(), "engine.test", protocol.Digest(service.Leaf.Raw), a.Roots, key)
	if err != nil {
		t.Fatal(err)
	}
	dial := func() *protocol.Control {
		t.Helper()
		c, err := endpoint.DialControl(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	send := func(c *protocol.Control, wire string) {
		t.Helper()
		if err := c.Write([]byte(wire)); err != nil {
			t.Fatal(err)
		}
	}
	receive := func(c *protocol.Control, kind string, gen int64) protocol.Envelope {
		t.Helper()
		e, err := c.Receive()
		if err != nil || e.DeviceID != "pc" || e.Generation != gen || e.Type != kind {
			t.Fatal(e, err)
		}
		return e
	}
	closed := func(c *protocol.Control) {
		t.Helper()
		if e, err := c.Receive(); err == nil || ctx.Err() != nil || errors.Is(err, protocol.ErrEnvelope) {
			t.Fatal("expected disconnect", e, err, ctx.Err())
		}
	}
	const reg = `{"v":1,"id":"reg","device_id":"pc","generation":0,"type":"register","body":{"trust_rev":1,"roles":["router","worker"],"workspace_refs":["other","local"],"slots":2}}`
	register := func(gen int64) (*protocol.Control, net.Conn) {
		t.Helper()
		c := dial()
		send(c, reg)
		e := receive(c, "registered", gen)
		if e.ID != "reg" || string(e.Body) != `{"trust_rev":1,"roles":["worker"],"workspace_refs":["local"],"slots":2}` {
			t.Fatal(e.ID, string(e.Body))
		}
		check("SELECT generation FROM device_connections WHERE state='online' AND trust_rev=1 AND observed_at>0", int(gen))
		return c, <-ledger.registered
	}
	notice := func(id string, gen int64) string {
		return fmt.Sprintf(`{"v":1,"id":"%s","type":"offline_notice","device_id":"pc","generation":%d,"body":{"reason":"sleep"}}`, id, gen)
	}
	ack := func(c *protocol.Control, id string, gen int64) string {
		t.Helper()
		send(c, notice(id, gen))
		e := receive(c, "recorded", gen)
		if string(e.Body) != `{"ref_id":"`+id+`"}` {
			t.Fatal(string(e.Body))
		}
		return e.ID
	}
	old, first := register(1)
	for _, bad := range []string{notice("early", 0), notice("early", 1), strings.Replace(reg, `"v":1`, `"v":2`, 1), strings.Replace(reg, "pc", "other", 1), strings.Replace(reg, `"generation":0`, `"generation":1`, 1), strings.Replace(reg, `"trust_rev":1`, `"trust_rev":2`, 1)} {
		c := dial()
		send(c, bad)
		closed(c)
	}
	exec("CREATE TRIGGER fail_reg BEFORE INSERT ON control_messages WHEN NEW.kind='registered' BEGIN SELECT RAISE(ABORT,'registration failed'); END")
	failed := dial()
	send(failed, reg)
	closed(failed)
	exec("DROP TRIGGER fail_reg")
	check("SELECT generation FROM device_connections WHERE state='online'", 1)
	if ack(old, "same", 1) != ack(old, "same", 1) {
		t.Fatal("replay changed receipt")
	}
	check("SELECT count(*) FROM control_messages WHERE kind='offline_notice' AND reply IS NOT NULL", 1)
	check("SELECT count(*) FROM control_messages WHERE kind='recorded'", 1)
	large := notice("limit", 1)
	send(old, large+strings.Repeat(" ", protocol.MaxMessage-len(large)))
	receive(old, "recorded", 1)
	current, second := register(2)
	closed(old)
	db.CloseControl(first)
	if _, err = db.RecordControl(ctx, first, protocol.FromRunner, []byte(notice("late", 2))); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal("old connection", err)
	}
	ack(current, "same", 2)
	check("SELECT count(*) FROM control_messages WHERE id='same'", 2)
	// 同一 ID 分别用于下行请求和上行回执。没有业务执行器。
	request := []byte(`{"v":1,"id":"both","type":"request_tool","device_id":"pc","generation":2,"body":{"ticket_id":"T1","attempt_id":"a9","epoch":9,"instruction_rev":3,"operation_id":"op","call_id":"c12","workspace_ref":"local","expected_ref":"v3","action":"test_login"}}`)
	for i := 0; i < 2; i++ {
		if reply, err := db.RecordControl(ctx, second, protocol.FromEngine, request); err != nil || len(reply) != 0 {
			t.Fatal(err, reply)
		}
	}
	const receipt = `{"v":1,"id":"both","type":"recorded","device_id":"pc","generation":2,"body":{"ref_id":"both","ticket_id":"T1","operation_id":"op","call_id":"c12"}}`
	if _, err = db.RecordControl(ctx, second, protocol.FromRunner, []byte(strings.Replace(receipt, "c12", "other", 1))); !errors.Is(err, protocol.ErrDenied) {
		t.Fatal("wrong business key", err)
	}
	send(current, receipt)
	send(current, receipt)
	ack(current, "barrier", 2)
	check("SELECT count(*) FROM control_messages WHERE id='both' AND reply IS NULL", 2)
	check("SELECT (SELECT count(*) FROM tool_calls)+(SELECT count(*) FROM assignments)+(SELECT count(*) FROM worker_inputs)", 0)
	caps := strings.Replace(strings.Replace(reg, "register", "capabilities", 1), `"generation":0`, `"generation":2`, 1)
	send(current, caps)
	receive(current, "recorded", 2)
	check("SELECT capability_rev FROM device_connections WHERE capabilities NOT LIKE '%router%' AND capabilities NOT LIKE '%other%'", 3)
	send(current, strings.Replace(notice("same", 2), "sleep", "voluntary", 1))
	closed(current)
	check("SELECT count(*) FROM control_message_conflicts WHERE generation=2 AND id='same' AND direction='runner'", 1)
	third, _ := register(3)
	send(third, reg)
	closed(third)
	check("SELECT generation FROM device_connections", 3)
	fourth, _ := register(4)
	exec("CREATE TRIGGER fail_ack BEFORE INSERT ON control_messages WHEN NEW.kind='recorded' BEGIN SELECT RAISE(ABORT,'receipt failed'); END")
	send(fourth, notice("rollback", 4))
	closed(fourth)
	check("SELECT count(*) FROM control_messages WHERE id='rollback'", 0)
	check("SELECT generation FROM device_connections WHERE state='closed'", 4)
	exec("DROP TRIGGER fail_ack")
	fifth, _ := register(5)
	send(fifth, notice("stale", 4))
	closed(fifth)
	check("SELECT count(*) FROM control_messages WHERE id IN ('early','stale','late')", 0)
	sixth, _ := register(6)
	if err = db.RevokeDevice(ctx, "pc", 1); err != nil {
		t.Fatal(err)
	}
	closed(sixth)
	check("SELECT generation FROM device_connections WHERE state='closed'", 6)
	if err = probe.Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := store.Open(ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reader, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var raw []byte
	if err = reader.QueryRowContext(ctx, "SELECT reply FROM control_messages WHERE generation=2 AND id='same'").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var saved protocol.Envelope
	if json.Unmarshal(raw, &saved) != nil || saved.Type != "recorded" || saved.Generation != 2 {
		t.Fatal(string(raw))
	}
	t.Log("six committed generations, failed registration preserved old stream, duplicate receipts created zero operations")
}
