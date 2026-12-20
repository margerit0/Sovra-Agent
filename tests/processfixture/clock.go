package processfixture

import (
	"errors"
	"sync"
	"time"
)

// ProcessClock 只给本进程内的无账号夹具计宽限。一次墙钟锚点之后使用
// 原生单调计数器，并与 Go 单调增量独立比对；不证明生产墙钟可信。
type ProcessClock struct {
	mu                          sync.Mutex
	anchor                      time.Time
	base, last                  int64
	counter                     func() (int64, error)
	counterTrusted, wallTrusted bool
	samples                     []ClockSample
}

type ClockSample struct {
	WallNS, GoMonoNS, NativeMonoNS, PointNS int64
	WallDriftNS, CounterDriftNS             int64
	CounterTrusted, WallTrusted             bool
}

func NewProcessClock() (*ProcessClock, error) {
	anchor := time.Now()
	base, err := counterNS()
	if err != nil || base <= 0 {
		return nil, errors.New("本例原生单调时钟不可用")
	}
	return &ProcessClock{anchor: anchor, base: base, last: base, counter: counterNS, counterTrusted: true, wallTrusted: true}, nil
}

func (c *ProcessClock) Now() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := time.Now()
	native, err := c.counter()
	goElapsed := int64(wall.Sub(c.anchor))
	elapsed := native - c.base
	wallDrift := wall.UnixNano() - c.anchor.UnixNano() - goElapsed
	counterDrift := elapsed - goElapsed
	const limit = int64(250 * time.Millisecond)
	if wallDrift < -limit || wallDrift > limit {
		c.wallTrusted = false
	}
	if err != nil || native < c.last || elapsed < 0 || counterDrift < -limit || counterDrift > limit {
		c.counterTrusted = false
	}
	c.last = native
	point := c.anchor.Add(time.Duration(elapsed))
	if len(c.samples) < 512 {
		c.samples = append(c.samples, ClockSample{WallNS: wall.UnixNano(), GoMonoNS: goElapsed, NativeMonoNS: elapsed,
			PointNS: point.UnixNano(), WallDriftNS: wallDrift, CounterDriftNS: counterDrift,
			CounterTrusted: c.counterTrusted, WallTrusted: c.wallTrusted})
	}
	return point, c.counterTrusted
}

func (c *ProcessClock) Samples() []ClockSample {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ClockSample(nil), c.samples...)
}
