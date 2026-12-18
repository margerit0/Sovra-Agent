package store

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"time"

	"sovra/internal/provider"
)

// SyntheticModelMessage/Receipt 只供显式 Go 宿主连接无账号测试进程。
// 固定管道协议没有地址、启动程序、后台队列或重发选项。
type SyntheticModelMessage struct {
	Target provider.UsageTarget
	Text   string
}

type SyntheticModelReceipt struct {
	Target     provider.UsageTarget
	ReceivedNS int64
}

type syntheticPipe struct {
	input, output *os.File
	reader        *bufio.Reader
}

// ConnectSyntheticPipe 不读取环境或账号。只接受宿主已创建的管道，
// 首次交接后不能改接收端。调用栈内完成接收核对，缺回执不证明未收。
func (r *SyntheticReceiver) ConnectSyntheticPipe(input, output *os.File) error {
	if r == nil || input == nil || output == nil || input == output {
		return ErrUsageDenied
	}
	for _, file := range []*os.File{input, output} {
		info, err := file.Stat()
		if err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			return ErrUsageDenied
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.used || r.pipe != nil {
		return ErrUsageDenied
	}
	r.pipe = &syntheticPipe{input, output, bufio.NewReaderSize(output, 64<<10)}
	return nil
}

func (p *syntheticPipe) receive(ctx context.Context, target provider.UsageTarget, text string, w Window, period string) (time.Time, string) {
	wire, err := json.Marshal(SyntheticModelMessage{target, text})
	if err != nil || len(wire)+1 > 64<<10 {
		return time.Time{}, "not_sent"
	}
	deadline := time.Now().Add(3 * time.Second)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if ctx.Err() != nil {
		return time.Time{}, "not_sent"
	}
	// Windows 的 os.Pipe 不提供期限；关闭原管道必须打断阻读/阻写。
	// 一旦取消或超时就永久结束这次交接，不换管道或重发原请求。
	closeIO := func() { _ = p.input.Close(); _ = p.output.Close() }
	timeout := time.AfterFunc(time.Until(deadline), closeIO)
	defer timeout.Stop()
	stop := context.AfterFunc(ctx, closeIO)
	defer stop()
	wire = append(wire, '\n')
	if n, err := p.input.Write(wire); err != nil || n != len(wire) {
		return time.Time{}, "unknown"
	}
	line, err := p.reader.ReadSlice('\n')
	var receipt SyntheticModelReceipt
	if err != nil || json.Unmarshal(line, &receipt) != nil || receipt.Target != target || receipt.ReceivedNS <= 0 {
		return time.Time{}, "unknown"
	}
	at := time.Unix(0, receipt.ReceivedNS).UTC()
	if w.ID() != period || !w.End.IsZero() && (at.Before(w.Start) || !at.Before(w.End)) || at.After(time.Now().UTC()) {
		return time.Time{}, "unknown"
	}
	return at, "sent"
}
