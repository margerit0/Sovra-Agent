package protocol

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"
)

func b16QueueWire(id, kind string, body any) []byte {
	b, _ := json.Marshal(body)
	w, _ := json.Marshal(Envelope{Version: 1, ID: id, Type: kind, DeviceID: "pc", Generation: 1, Body: b})
	return w
}
func b16QueueCall(id string) []byte {
	return b16QueueWire(id, "request_tool", map[string]any{"ticket_id": "1", "operation_id": id, "call_id": id,
		"attempt_id": "original", "epoch": 1, "instruction_rev": 1, "workspace_ref": "original", "expected_ref": "v1", "action": "verify"})
}
func b16QueueHeartbeat(id string) []byte {
	return b16QueueWire(id, "heartbeat", Capabilities{TrustRev: 1, Roles: []string{}, Workspaces: []string{}})
}
func b16QueueStop(id string) []byte {
	return b16QueueWire(id, "stop_assignment", map[string]any{"ticket_id": "1", "decision_id": "stop-original", "attempt_id": "old", "epoch": 2})
}
func b16QueueAck(wire []byte) []byte {
	var e Envelope
	_ = json.Unmarshal(wire, &e)
	var original map[string]json.RawMessage
	_ = json.Unmarshal(e.Body, &original)
	refs := map[string]string{"ref_id": e.ID}
	for _, k := range []string{"ticket_id", "operation_id", "call_id", "decision_id"} {
		if raw, ok := original[k]; ok {
			var value string
			_ = json.Unmarshal(raw, &value)
			refs[k] = value
		}
	}
	return b16QueueWire("ack-"+e.ID, "recorded", refs)
}

func b16QueuePair(t *testing.T) (*Control, *Control) {
	t.Helper()
	a, b := net.Pipe()
	server := &Control{conn: a, reader: bufio.NewReader(a), generation: 1, registration: Envelope{DeviceID: "pc"}}
	client := &Control{conn: b, reader: bufio.NewReader(b), client: true, generation: 1, registration: Envelope{DeviceID: "pc", Type: "register"}}
	t.Cleanup(func() { server.Close(); client.Close() })
	return server, client
}

func b16AwaitQueue(t *testing.T, label string, condition func() bool) {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(until) {
			t.Fatal(label)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestB16QueueBothDirectionsAndAcknowledgementSlots(t *testing.T) {
	server, client := b16QueuePair(t)
	release := make(chan struct{})
	urgent := make(chan string, 2)
	handle := func(ctx context.Context, wire []byte) ([]byte, error) {
		var e Envelope
		if err := json.Unmarshal(wire, &e); err != nil {
			return nil, err
		}
		if e.Type == "recorded" {
			return nil, nil
		}
		if controlPriority(e) {
			urgent <- e.Type
		} else {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return b16QueueAck(wire), nil
	}
	if err := server.StartQueue(t.Context(), FromEngine, handle); err != nil {
		t.Fatal(err)
	}
	if err := client.StartQueue(t.Context(), FromRunner, handle); err != nil {
		t.Fatal(err)
	}
	for i := range OrdinaryUnconfirmedLimit + 1 {
		if err := server.Enqueue(b16QueueCall(fmt.Sprint("down-", i))); err != nil {
			t.Fatal(err)
		}
		if err := client.Enqueue(b16QueueHeartbeat(fmt.Sprint("up-", i))); err != nil {
			t.Fatal(err)
		}
	}
	b16AwaitQueue(t, "两方向没有实际用满未确认名额", func() bool {
		return server.QueueStats().OrdinaryUnconfirmed == OrdinaryUnconfirmedLimit && client.QueueStats().OrdinaryUnconfirmed == OrdinaryUnconfirmedLimit
	})
	if err := server.Enqueue(b16QueueStop("stop")); err != nil {
		t.Fatal(err)
	}
	if err := client.Enqueue(b16QueueWire("notice", "offline_notice", map[string]string{"reason": "sleep"})); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		select {
		case <-urgent:
		case <-time.After(3 * time.Second):
			t.Fatal("控制被普通未确认名额阻断")
		}
	}
	b16AwaitQueue(t, "控制回执未释放控制名额", func() bool {
		x, y := server.QueueStats(), client.QueueStats()
		return x.Recorded == 1 && y.Recorded == 1 && x.OrdinaryUnconfirmed == 8 && y.OrdinaryUnconfirmed == 8
	})
	close(release)
	b16AwaitQueue(t, "普通回执排在等待名额的消息后，两个方向互相锁死", func() bool {
		return server.QueueStats().Recorded == OrdinaryUnconfirmedLimit+2 && client.QueueStats().Recorded == OrdinaryUnconfirmedLimit+2
	})
	if x, y := server.QueueStats(), client.QueueStats(); x.OrdinaryUnconfirmed != 0 || y.OrdinaryUnconfirmed != 0 {
		t.Fatal(x, y)
	}
	t.Log("两方向各 8 个普通名额已满，控制与原回执往返不依赖普通名额，全部原消息仅一次")
}

func TestB16QueuePriorityAndFullLane(t *testing.T) {
	server, peer := b16QueuePair(t)
	if err := server.StartQueue(t.Context(), FromEngine, func(context.Context, []byte) ([]byte, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if err := server.Enqueue(b16QueueCall("first")); err != nil {
		t.Fatal(err)
	}
	b16AwaitQueue(t, "没有开始首条慢写", func() bool { return server.QueueStats().OrdinaryUnconfirmed == 1 })
	for i := range OrdinaryQueueLimit {
		if err := server.Enqueue(b16QueueCall(fmt.Sprint("queued-", i))); err != nil {
			t.Fatal(err)
		}
	}
	if err := server.Enqueue(b16QueueCall("overflow")); !errors.Is(err, ErrQueueFull) {
		t.Fatal(err)
	}
	if err := server.Enqueue(b16QueueStop("stop")); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "stop"} {
		e, err := peer.Receive()
		if err != nil || e.ID != id {
			t.Fatal(e, err)
		}
	}
	// 同号同文不再次入队；异文不能替换原已发送操作。
	if err := server.Enqueue(b16QueueCall("first")); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Replace(b16QueueCall("first"), []byte(`"v1"`), []byte(`"v2"`), 1)
	if err := server.Enqueue(bad); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	server.Close()
	if err := server.Enqueue(b16QueueCall("first")); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	t.Log("普通队列 32 项满载仍能入队控制；当前消息结束后先发控制，断线后不重发原操作")
}

func TestB16QueueWrongReceiptCannotRelease(t *testing.T) {
	server, peer := b16QueuePair(t)
	barrier := make(chan struct{})
	if err := server.StartQueue(t.Context(), FromEngine, func(_ context.Context, wire []byte) ([]byte, error) {
		var e Envelope
		_ = json.Unmarshal(wire, &e)
		if e.ID == "barrier" {
			close(barrier)
		}
		return nil, nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.Enqueue(b16QueueCall("original")); err != nil {
		t.Fatal(err)
	}
	_, err := peer.Receive()
	if err != nil {
		t.Fatal(err)
	}
	wrong := bytes.Replace(b16QueueAck(b16QueueCall("original")), []byte(`"call_id":"original"`), []byte(`"call_id":"other"`), 1)
	if err = peer.Write(wrong); err != nil {
		t.Fatal(err)
	}
	// 紧随的有界控制消息是处理屏障，不能用睡眠猜回执已经核对。
	if err = peer.Write(b16QueueWire("barrier", "offline_notice", map[string]string{"reason": "sleep"})); err != nil {
		t.Fatal(err)
	}
	select {
	case <-barrier:
	case <-time.After(3 * time.Second):
		t.Fatal("原回执后的处理屏障未到")
	}
	if server.QueueStats().Recorded != 0 || server.QueueStats().OrdinaryUnconfirmed != 1 {
		t.Fatal(server.QueueStats())
	}
	if err = peer.Write(b16QueueAck(b16QueueCall("original"))); err != nil {
		t.Fatal(err)
	}
	b16AwaitQueue(t, "原回执未释放名额", func() bool { return server.QueueStats().Recorded == 1 })
}

func TestB16QueueControlEnvelope(t *testing.T) {
	stop := b16QueueStop("stop")
	pause := b16QueueWire("pause", "interrupt_assignment", map[string]any{"ticket_id": "1", "decision_id": "pause-original", "attempt_id": "old", "epoch": 2, "pause_id": "p1"})
	cancel := b16QueueWire("cancel", "cancel_tool", map[string]string{"ticket_id": "1", "operation_id": "original", "call_id": "original"})
	for i, wire := range [][]byte{stop, pause, cancel, b16QueueWire("reconcile", "reconcile", map[string]string{"ticket_id": "1", "operation_id": "original", "call_id": "original"})} {
		t.Run(fmt.Sprint("valid-", i), func(t *testing.T) {
			if _, err := Decode(bytes.NewReader(wire), FromEngine); err != nil {
				t.Fatal(err)
			}
		})
	}
	for i, wire := range [][]byte{
		bytes.Replace(stop, []byte(`"epoch":2`), []byte(`"epoch":0`), 1),
		bytes.Replace(stop, []byte(`"decision_id":"stop-original"`), []byte(`"decision_id":""`), 1),
		bytes.Replace(stop, []byte(`"decision_id":"stop-original"`), []byte(`"decision_id":"stop-original","decision_id":"other"`), 1),
		bytes.Replace(pause, []byte(`"pause_id":"p1"`), []byte(`"Pause_ID":"p1"`), 1),
		bytes.Replace(cancel, []byte(`"call_id":"original"`), []byte(`"call_id":null`), 1),
	} {
		t.Run(fmt.Sprint("invalid-", i), func(t *testing.T) {
			if _, err := Decode(bytes.NewReader(wire), FromEngine); err != ErrEnvelope {
				t.Fatal(err)
			}
		})
	}
	if _, err := Decode(bytes.NewReader(stop), FromRunner); err != ErrEnvelope {
		t.Fatal("设备自报撤权被接受", err)
	}
}
