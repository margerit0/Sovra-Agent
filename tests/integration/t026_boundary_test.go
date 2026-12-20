package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sovra/internal/control"
	"sovra/internal/engine"
	"sovra/internal/protocol"
	"sovra/internal/runner"
)

func t026ApplyStop(t *testing.T, j *controlJourney, entry string, message engine.Intervention) error {
	t.Helper()
	if entry == "conversation" {
		result, err := (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), message)
		if err == nil && result.Decision.State != "stopped" {
			return fmt.Errorf("原对话未提交停止: %s", result.Decision.State)
		}
		return err
	}
	result, err := ctlExchange(t, "owner", j.api.Routes(), control.Request{ID: "t026-stop", Action: "stop", Args: []byte(`{"Ticket":1}`)})
	if err == nil && result.State != "ok" {
		return control.ErrUnknown
	}
	return err
}

func t026ReceiverCounts(t *testing.T, peer *b16BoundaryPeer, j *controlJourney, expected map[string]int) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(peer.root, "received.json"))
	must(t, err)
	var received []b16BoundaryRequest
	must(t, json.Unmarshal(raw, &received))
	actual := map[string]int{"workspace": 0, "model": 0, "channel": 0}
	keys := map[string]string{"workspace": j.edit.Call.CallID, "model": j.dispatch.Target.RequestID, "channel": j.reply.Key}
	for _, request := range received {
		if keys[request.Kind] == "" || request.Key != keys[request.Kind] {
			t.Fatal("独立接收端原键不符", request.Kind, request.Key)
		}
		actual[request.Kind]++
	}
	for kind, count := range actual {
		if count != expected[kind] {
			t.Fatal("不去重接收端新增次数不符", actual, expected)
		}
	}
	want := original
	if expected["workspace"] == 1 {
		want = strings.Replace(want, "Sing in", "Sign in", 1)
	}
	data, err := os.ReadFile(filepath.Join(j.dir, "labels.json"))
	must(t, err)
	if string(data) != want {
		t.Fatal("原工作区字节不符", string(data), want)
	}
	// 原发送方计数另报，不能覆盖独立接收端或文件事实。
	t.Logf("独立接收=%v；原工作区=%q；发送方模型确认=%d", actual, data, j.model.Count())
}

func t026Workspace(j *controlJourney, peer *b16BoundaryPeer) func() (string, error) {
	return func() (string, error) {
		if err := peer.exchange(b16BoundaryRequest{Kind: "workspace", Key: j.edit.Call.CallID, Call: j.edit.Call}); err != nil {
			return "", err
		}
		data, err := os.ReadFile(filepath.Join(j.dir, "labels.json"))
		return runner.Digest(data), err
	}
}

func TestF03T026Boundaries(t *testing.T) {
	for _, entry := range []string{"ctl", "conversation"} {
		for _, kind := range []string{"workspace", "model", "channel"} {
			for _, point := range []string{"queued", "authorized-abort", "authorized-receive", "received"} {
				t.Run(entry+"/"+kind+"/"+point, func(t *testing.T) {
					billing := "subscription"
					if kind == "model" {
						billing = "metered" // 只操作合成预算，不调用 API。
					}
					j := newControlJourneyBilling(t, billing)
					message := j.messageID(t, "永久停止这张工单", "t026-stop")
					mode := point
					if point == "authorized-abort" {
						mode = "authorized"
					} else if point == "authorized-receive" {
						mode = "ordered"
					}
					peer := b16FinalPeer(t, mode, j.dir)
					channel := &b16BoundaryChannel{ledger: j.x.s, peer: peer}
					if kind == "model" {
						must(t, j.model.ConnectSyntheticPipe(peer.input, peer.output))
					}
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					var state string
					perform := func() error {
						switch kind {
						case "workspace":
							return j.x.s.DispatchLocal(ctx, j.edit, t026Workspace(j, peer))
						case "model":
							result, err := engine.Send(ctx, j.x.s, j.dispatch, j.model)
							state = result.State
							return err
						default:
							result, err := (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: channel}).Deliver(ctx, j.reply.Key, time.Now())
							state = result.State
							return err
						}
					}
					if point == "queued" {
						must(t, t026ApplyStop(t, j, entry, message))
					}
					done := make(chan error, 1)
					go func() { done <- perform() }()
					var stopDone chan error
					if strings.HasPrefix(point, "authorized-") {
						b14Await(t, peer.root, "authorized")
						attempted := make(chan struct{})
						stopDone = make(chan error, 1)
						go func() { close(attempted); stopDone <- t026ApplyStop(t, j, entry, message) }()
						<-attempted
						// 只读连接核尚无持久决定；排队请求不冒充已撤权。
						count(t, inspect(t, j.x.loc), "control_events WHERE decision='stopped'", 0)
						select {
						case err := <-stopDone:
							t.Fatal("撤权插入最终核权与同步接收之间", err)
						default:
						}
						if point == "authorized-abort" {
							cancel()
							must(t, os.WriteFile(filepath.Join(peer.root, "abort"), []byte("disconnect"), 0600))
						} else {
							must(t, os.WriteFile(filepath.Join(peer.root, "release"), []byte("receive"), 0600))
						}
					}
					operationErr := <-done
					if stopDone != nil {
						must(t, <-stopDone)
					} else if point == "received" {
						must(t, t026ApplyStop(t, j, entry, message))
					}
					want := 0
					if point == "received" || point == "authorized-receive" {
						want = 1
					}
					if point == "authorized-receive" {
						must(t, operationErr)
					} else if point != "queued" && !errors.Is(operationErr, protocol.ErrUnknown) && state != "unknown" {
						t.Fatal("缺回执未保持未知", operationErr, state)
					}
					counts := map[string]int{kind: want}
					t026ReceiverCounts(t, peer, j, counts)
					must(t, j.x.s.Close())
					j.x.s = start(t, j.x.loc)
					channel.ledger = j.x.s
					ctx = t.Context() // 重投使用新上下文，不能靠旧取消阻断。
					for range 3 {
						_ = perform()
					}
					t026ReceiverCounts(t, peer, j, counts)
					count(t, inspect(t, j.x.loc), "tickets WHERE phase='stopped'", 1)
					if kind == "model" && point != "queued" {
						usage, err := j.x.s.Usage(t.Context(), j.dispatch.Target.RequestID)
						must(t, err)
						if usage.Business != "unknown" {
							t.Fatal("收件冒充业务完成", usage)
						}
						exitCount(t, j.x.db(t), "SELECT hold FROM provider_charges WHERE request_id='req'", 200)
					}
				})
			}
		}
	}
}

func TestF03T026Replay(t *testing.T) {
	for _, entry := range []string{"ctl", "conversation"} {
		t.Run(entry, func(t *testing.T) {
			var visit func(string, string)
			visit = func(prefix, remaining string) {
				if remaining != "" {
					for i := range remaining {
						visit(prefix+remaining[i:i+1], remaining[:i]+remaining[i+1:])
					}
					return
				}
				t.Run(prefix, func(t *testing.T) {
					j := newControlJourney(t)
					pause := j.message(t, "停一下")
					stop := j.messageAt(t, "永久停止这张工单", "t026-stop", 3)
					peer := b16FinalPeer(t, "normal", j.dir)
					must(t, j.model.ConnectSyntheticPipe(peer.input, peer.output))
					channel := &b16BoundaryChannel{ledger: j.x.s, peer: peer}
					perform := func() {
						_ = j.x.s.DispatchLocal(t.Context(), j.edit, t026Workspace(j, peer))
						_, _ = engine.Send(t.Context(), j.x.s, j.dispatch, j.model)
						_, _ = (engine.Delivery{Router: engine.Router{Ledger: j.x.s}, Channel: channel}).Deliver(t.Context(), j.reply.Key, time.Now())
					}
					for _, step := range prefix {
						switch step {
						case 'A', 'B':
							_, err := (engine.Intent{Ledger: j.x.s}).Apply(t.Context(), pause)
							must(t, err)
						case 'S':
							must(t, t026ApplyStop(t, j, entry, stop))
						case 'X':
							perform()
						}
					}
					want := 0
					if prefix[0] == 'X' {
						want = 1
					}
					counts := map[string]int{"workspace": want, "model": want, "channel": want}
					t026ReceiverCounts(t, peer, j, counts)
					must(t, j.x.s.Close())
					j.x.s = start(t, j.x.loc)
					channel.ledger = j.x.s
					for range 3 {
						perform()
					}
					t026ReceiverCounts(t, peer, j, counts)
					db := inspect(t, j.x.loc)
					count(t, db, "tickets WHERE phase='stopped'", 1)
					count(t, db, "control_events WHERE decision='stopped'", 1)
				})
			}
			visit("", "ABXS")
		})
	}
}
