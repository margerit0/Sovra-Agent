package runner

import (
	"testing"
	"time"
)

// 原生观察本身失败，不能将返回的占位码作为退出事实。
func TestProcessWaitFailure(t *testing.T) {
	p := &Process{native: failedNativeWait(), changed: make(chan struct{}), waitDone: make(chan struct{}), born: time.Now()}
	p.wait()
	stats := p.Stats()
	if stats.Waited || stats.WaitError == "" {
		t.Fatal("原生 Wait 失败被记录为已退出", stats)
	}
	found := false
	for _, event := range stats.Events {
		if event.Kind == "exit" {
			t.Fatal("失败的原生观察产生了退出凭据", event)
		}
		if event.Kind == "wait-failed" && event.Detail != "" {
			found = true
		}
	}
	if !found {
		t.Fatal("原生观察失败没有诊断记录", stats)
	}
}
