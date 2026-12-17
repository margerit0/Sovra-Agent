package contract_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/store"
)

type sequence struct {
	ID     string
	Grace  int64 `json:"grace_s"`
	Events [][]any
	Expect struct {
		At     *int `json:"handoff_at"`
		Holder string
	}
}

func TestB11Loss(t *testing.T) {
	raw, err := os.ReadFile("../../specs/004-local-cloud-continuity/contracts/handoff-cases.json")
	var cases []sequence
	if err != nil || json.Unmarshal(raw, &cases) != nil || len(cases) != 12 {
		t.Fatal(err)
	}
	for _, role := range []string{"router", "worker"} {
		for _, seq := range cases {
			if role == "router" && (seq.ID == "pause" || seq.ID == "stop") {
				continue
			}
			t.Run(role+"/"+seq.ID, func(t *testing.T) { replayLoss(t, role, seq) })
		}
	}
}

func replayLoss(t *testing.T, role string, seq sequence) {
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	loc := store.Location{Dir: filepath.Join(t.TempDir(), "ledger")}
	s, err := store.Open(ctx, loc)
	check(err)
	defer s.Close()
	cert := protocol.Digest([]byte("pc"))
	check(s.Pair(ctx, 0, protocol.Device{ID: "pc", TrustRev: 1, CertRef: cert, Roles: []string{"worker", "router"}, Workspaces: []string{"local"}}))
	reg := func() net.Conn {
		a, b := net.Pipe()
		t.Cleanup(func() { a.Close(); b.Close() })
		check(s.BindDevice(ctx, a, cert, time.Now().Add(time.Hour)))
		_, err := s.RegisterControl(ctx, a, []byte(`{"v":1,"id":"reg","device_id":"pc","generation":0,"type":"register","body":{"trust_rev":1,"roles":["worker","router"],"workspace_refs":["local"],"slots":2}}`))
		check(err)
		return a
	}
	pc := reg()
	d := engine.Deployment{Cloud: true, Ledger: s}
	base := time.Now().Add(2 * time.Minute)
	key := store.RoleKey{Ref: role, Epoch: 1}
	var loss store.Loss
	var decision string
	holder := "local"
	at := -1
	for _, event := range seq.Events {
		sec, kind := int(event[0].(float64)), event[1].(string)
		now := base.Add(time.Duration(sec) * time.Second)
		req := store.Deadline{RoleKey: key, At: now}
		switch kind {
		case "old_sleep":
			if _, err := d.Detect(ctx, "pc", 1, now, time.Minute, nil, key); err == nil {
				t.Fatal("接受旧代次")
			}
			continue
		case "sleep", "voluntary", "lost":
			if kind != "lost" {
				wire := fmt.Sprintf(`{"v":1,"id":"bye","device_id":"pc","generation":1,"type":"offline_notice","body":{"reason":"%s"}}`, kind)
				_, err := s.RecordControl(ctx, pc, protocol.FromRunner, []byte(wire))
				check(err)
			}
			var grace *int64
			if seq.Grace != 30 {
				grace = &seq.Grace
			}
			if sec == 15 {
				other := int64(100)
				grace = &other
			}
			loss, err = d.Detect(ctx, "pc", 1, now, time.Minute, grace, key)
			check(err)
			if loss.DetectedAt != base.UnixNano() || loss.GraceSeconds != seq.Grace || loss.Reason != kind {
				t.Fatal(loss)
			}
		case "reconnect":
			reg()
			req.RestoredGeneration = 2
		case "stop", "pause":
			req.Hold = true
		case "deadline":
		default:
			t.Fatal(kind)
		}
		req.LossID = loss.ID
		c, err := s.ResolveLoss(ctx, req)
		check(err)
		if c.Decision == "" || decision != "" && c.Decision != decision {
			t.Fatal(c)
		}
		decision = c.Decision
		// 契约假定资源齐备。到期只产生交接资格，真实角色切换另验。
		switch c.Status {
		case "waiting_capacity":
			if at < 0 {
				at = sec
			}
			holder = "cloud"
		case "held":
			holder = ""
		case "cancelled":
			holder = "local"
		case "pending":
		default:
			t.Fatal(c)
		}
	}
	if holder != seq.Expect.Holder || (seq.Expect.At == nil) != (at < 0) || at >= 0 && at != *seq.Expect.At {
		t.Fatal(holder, at)
	}
	db, err := sql.Open("sqlite", filepath.Join(loc.Dir, "engine.sqlite"))
	check(err)
	defer db.Close()
	var n int
	check(db.QueryRow("SELECT count(*) FROM continuations WHERE loss_id=?", loss.ID).Scan(&n))
	if n != 1 {
		t.Fatal(n)
	}
}
