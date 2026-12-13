// Package runner 仅保存本机操作事实，不发放执行权。
package runner

import (
	"context"
	"unicode/utf8"

	"sovra/internal/protocol"
)

// 本地同进程时仅向登记端传递这项能力，不提供账本连接或更新授权的接口。
type Recorder interface {
	RecordLocal(context.Context, protocol.Receipt) error
}

func Record(ctx context.Context, device Recorder, message string, c protocol.Call) (protocol.Receipt, error) {
	if message == "" || len(message) > 128 || !utf8.ValidString(message) || c.CallID == "" || !c.Allows(c.Operation) {
		return protocol.Receipt{}, protocol.ErrDenied
	}
	ack := protocol.Receipt{MessageID: message, Call: c}
	if err := device.RecordLocal(ctx, ack); err != nil {
		return protocol.Receipt{}, err
	}
	return ack, nil
}
