package processfixture

import (
	"errors"
	"testing"
	"time"
)

func TestProcessClock(t *testing.T) {
	t.Run("native", func(t *testing.T) {
		clock, err := NewProcessClock()
		if err != nil {
			t.Fatal(err)
		}
		before, ok := clock.Now()
		if !ok {
			t.Fatal(clock.Samples())
		}
		time.Sleep(20 * time.Millisecond)
		after, ok := clock.Now()
		if !ok || after.Sub(before) < 10*time.Millisecond {
			t.Fatal("独立计数器未证明真实流逝", clock.Samples())
		}
		t.Logf("本例原生/Go 单调计数与墙钟分开留证: %+v", clock.Samples())
	})
	for _, mode := range []string{"error", "backward"} {
		t.Run(mode, func(t *testing.T) {
			clock, err := NewProcessClock()
			if err != nil {
				t.Fatal(err)
			}
			clock.counter = func() (int64, error) {
				if mode == "error" {
					return 0, errors.New("原生计数失败")
				}
				return clock.base - 1, nil
			}
			if _, ok := clock.Now(); ok {
				t.Fatal("未明或倒序计数授予期限信任", clock.Samples())
			}
		})
	}
}
