package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBridgeMCPEnvelopeRejectsAmbiguity(t *testing.T) {
	for _, frame := range []string{
		`{"id":1,"method":"ping"}`, `{"jsonrpc":"1.0","id":1,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":null,"method":"ping"}`, `{"jsonrpc":"2.0","id":1.5,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"\u0069d":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"Method":"ping"}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sovra_operation","arguments":{"role":"worker","Role":"router"}}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","result":{}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping"} {}`, `[]`, `null`,
		strings.Repeat(" ", MaxSessionFrameBytes+1), string([]byte{0xff}),
	} {
		if _, err := decodeMCP([]byte(frame)); !errors.Is(err, ErrBridgeProtocol) {
			t.Fatalf("模糊帧未拒绝：%v", err)
		}
	}
}

func TestBridgeMCPIDTypesAndCanonicalStrings(t *testing.T) {
	ids := []string{`1`, `"1"`, `"a\u0062"`, `"ab"`, `-1`}
	got := make([]string, len(ids))
	for i, id := range ids {
		frame, err := decodeMCP([]byte(`{"jsonrpc":"2.0","id":` + id + `,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		got[i] = frame.id
		if !json.Valid([]byte(frame.id)) {
			t.Fatal("丢失 ID 的 JSON 类型")
		}
	}
	if got[0] == got[1] || got[2] != got[3] || got[4] != "-1" {
		t.Fatal(got)
	}
}

func TestSessionJSONLFrameLimitsAndCompleteDelimiter(t *testing.T) {
	for _, data := range []string{`{"a":1}`, strings.Repeat("x", MaxSessionFrameBytes+1) + "\n", string([]byte{0xff, '\n'})} {
		if _, err := readJSONL(bufio.NewReader(strings.NewReader(data))); err == nil {
			t.Fatal("缺分隔、超限或非法 UTF-8 被接收")
		}
	}
	reader := bufio.NewReader(strings.NewReader("{\"a\":\"中文 空格\"}\n{\"b\":2}\n"))
	for _, expected := range []string{`{"a":"中文 空格"}`, `{"b":2}`} {
		frame, err := readJSONL(reader)
		if err != nil || string(frame) != expected {
			t.Fatal(string(frame), err)
		}
	}
}

// 客户端已经读完响应时，服务端 Write 仍可能尚未返回。以真实管道和屏障
// 固定这个顺序，不能把合法 initialized 误判为初始化前的通知。
type bridgeReplyBarrier struct {
	io.WriteCloser
	delivered, release chan struct{}
	once               sync.Once
}

func (w *bridgeReplyBarrier) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	w.once.Do(func() { close(w.delivered); <-w.release })
	return n, err
}

func protocolTestBridge(t *testing.T, input io.ReadCloser, output io.WriteCloser) *Bridge {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	b := &Bridge{ctx: ctx, cancel: cancel, input: input, output: output,
		jobs: make(chan mcpJob, MaxBridgeQueue), writes: make(chan mcpWrite, MaxBridgeQueue),
		done: make(chan struct{}), phase: "new", pending: map[string]*mcpPending{}, calls: map[string]bridgeCall{}}
	b.role.Request.Target.Role = "router"
	t.Cleanup(func() { b.fail(ErrBridgeClosed) })
	go b.serve()
	return b
}

func mcpTestFrame(id any, method string, params any) []byte {
	m := map[string]any{"jsonrpc": "2.0", "method": method}
	if id != nil {
		m["id"] = id
	}
	if params != nil {
		m["params"] = params
	}
	data, _ := json.Marshal(m)
	return append(data, '\n')
}

func mcpTestInitialize() []byte {
	return mcpTestFrame("init", "initialize", map[string]any{"protocolVersion": MCPProtocolVersion,
		"capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "fixture", "version": "1"}})
}

func TestBridgeMCPInitializeReplyRace(t *testing.T) {
	input, client := io.Pipe()
	reply, output := io.Pipe()
	barrier := &bridgeReplyBarrier{WriteCloser: output, delivered: make(chan struct{}), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(barrier.release) }) }
	t.Cleanup(unblock)
	t.Cleanup(func() { _ = client.Close(); _ = reply.Close() })
	b := protocolTestBridge(t, input, barrier)
	if _, err := client.Write(mcpTestInitialize()); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(reply)
	frame, err := readJSONL(reader)
	if err != nil || !strings.Contains(string(frame), MCPProtocolVersion) {
		t.Fatal(string(frame), err)
	}
	<-barrier.delivered
	if _, err := client.Write(mcpTestFrame(nil, "notifications/initialized", nil)); err != nil {
		t.Fatal("响应已被客户端完整读到，合法 initialized 仍被拒绝", err)
	}
	sent := make(chan error, 1)
	go func() { _, err := client.Write(mcpTestFrame("ping", "ping", nil)); sent <- err }()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal("初始化阶段竞争关闭了合法连接", err, b.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("等待输出返回阻塞了独立接收")
	}
	unblock()
	if frame, err = readJSONL(reader); err != nil || !strings.Contains(string(frame), "\"ping\"") {
		t.Fatal("初始化后没有原 ping 响应", string(frame), err, b.Err())
	}
}
