package integration_test

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/domain"
	"sovra/internal/engine"
	"sovra/internal/runner"
	"sovra/internal/store"
)

func TestF03T026Identity(t *testing.T) {
	t.Run("automated-process", func(t *testing.T) {
		j := newControlJourney(t)
		client, server := ctlCert(t), ctlCert(t)
		bindings, err := control.NewBindings(map[control.Pin]domain.Principal{sha256.Sum256(client.Certificate.Certificate[0]): stopRequest(1).Actor})
		must(t, err)
		private, err := x509.MarshalPKCS8PrivateKey(client.Certificate.PrivateKey)
		must(t, err)
		secretRoot, err := os.MkdirTemp("", "ti")
		must(t, err)
		secret := filepath.Join(secretRoot, "synthetic-key")
		must(t, runner.ProtectDirectory(secretRoot))
		must(t, os.WriteFile(secret, private, 0600))
		// 合成钥匙不进入日志/快照/提交，测试后删除这一个精确文件。
		t.Cleanup(func() { must(t, os.Remove(secret)); must(t, os.Remove(secretRoot)) })
		name := "t026-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if runtime.GOOS == "linux" {
			name = filepath.Join(secretRoot, name)
		}
		ep, err := control.Listen(name, server, bindings, j.api.Routes())
		must(t, err)
		defer ep.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		served := make(chan error, 1)
		go func() { served <- ep.Serve(ctx) }()
		h := t026Trees(t)
		target := store.TreeTarget{Ticket: 2, Attempt: "automated", Call: "attempted-control"}
		p := t026Process(t, h, target, "identity", "SOVRA_T026_SECRET="+secret, "SOVRA_T026_PARENT="+strconv.Itoa(os.Getpid()),
			"SOVRA_T026_ENDPOINT="+name, "SOVRA_T026_PERSON="+base64.StdEncoding.EncodeToString(client.Certificate.Certificate[0]),
			"SOVRA_T026_ENGINE="+base64.StdEncoding.EncodeToString(server.Certificate.Certificate[0]))
		event, err := p.Event(ctx, "isolation")
		must(t, err)
		var denied map[string]bool
		must(t, json.Unmarshal([]byte(event.Detail), &denied))
		if !denied["secret_denied"] || !denied["parent_denied"] || !denied["transport_denied"] || !p.Stats().Isolated {
			t.Fatal("实际系统隔离不足", denied, p.Stats())
		}
		state, err := j.x.s.TicketRead(ctx, stopRequest(1).Actor, j.api.View, 1, "")
		must(t, err)
		if len(state.Current) != 1 || state.Current[0].Phase == "stopped" {
			t.Fatal("自动进程改变了控制状态")
		}
		if !h.Request(h.Inspect(target), false) {
			t.Fatal("自动进程清理未确认正常退出")
		}
		t026Empty(t, h, target)
		// 独立受信入口仍可完成一次当前核权的停止，而非把拒绝当成撤权。
		reply, err := control.Send(ctx, name, client, server.Certificate.Leaf, control.Request{ID: "human-stop", Action: "stop", Args: []byte(`{"Ticket":1}`)})
		must(t, err)
		must(t, <-served)
		if reply.State != "ok" {
			t.Fatal(reply)
		}
		j.check(t, 0)
		t.Logf("独立受限进程 PID=%d: %+v；原 Wait=%d；人工停止仅一次", p.Stats().PID, denied, p.Stats().ExitCode)
	})
	for _, entry := range []string{"ctl", "conversation"} {
		t.Run(entry+"/revoked-grant", func(t *testing.T) {
			j := newControlJourney(t)
			actor := domain.Principal{ID: "reviewer", Kind: domain.Human, Verified: true}
			grant := domain.ControlGrant{Actor: actor.ID, Ticket: 1, Action: "stop"}
			must(t, j.x.s.SetControls(t.Context(), stopRequest(1).Actor, 1, []domain.ControlGrant{grant}))
			request := stopRequest(1)
			request.Actor = actor
			must(t, j.x.s.ControlVersions(t.Context(), &request))
			must(t, j.x.s.SetControls(t.Context(), stopRequest(1).Actor, 2, nil))
			if entry == "ctl" {
				runTicket(t, j.api, actor.ID, "stop 1", false, false)
			} else {
				message := j.message(t, "永久停止这张工单")
				message.Control = request
				message.Control.Direct = false
				result, err := (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), message)
				if err == nil && result.Decision.State == "stopped" {
					t.Fatal("旧单项许可被继续接受")
				}
			}
		})
	}
}
