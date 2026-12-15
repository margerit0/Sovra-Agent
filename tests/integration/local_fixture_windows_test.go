package integration_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestB09MarkerSharingWindow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "published")
	must(t, os.WriteFile(path, []byte("original-call"), 0600))
	wide, err := windows.UTF16PtrFromString(path)
	must(t, err)
	h, err := windows.CreateFile(wide, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	must(t, err)
	defer func() { _ = windows.CloseHandle(h) }()
	if _, err := os.ReadFile(path); err == nil {
		t.Fatal("未实测标记的共享冲突")
	}
	type result struct {
		value string
		err   error
	}
	done := make(chan result, 1)
	go func() { v, err := b09Await(t.Context(), dir, "published"); done <- result{v, err} }()
	select {
	case r := <-done:
		t.Fatal("标记仍不可读取时结束等待", r)
	case <-time.After(50 * time.Millisecond):
	}
	must(t, windows.CloseHandle(h))
	h = windows.InvalidHandle
	select {
	case r := <-done:
		must(t, r.err)
		if r.value != "original-call" {
			t.Fatal("未读取完整原标记", r.value)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("共享窗口结束后未读取原标记")
	}
}
