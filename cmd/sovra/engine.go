package main

import (
	"context"
	"io"
	"os"

	"sovra/internal/local"
)

func runEngine(ctx context.Context, args []string, out io.Writer, host local.Host) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(out, "用法：sovra engine --config <非敏感配置文件>。受信宿主装配唯一 Engine、回环双路和原设备工具；真实双机能力尚未放行。\n")
		return 0
	}
	if len(args) != 2 || args[0] != "--config" || args[1] == "" {
		_, _ = io.WriteString(out, "Engine 配置参数无效。\n")
		return 2
	}
	f, err := os.Open(args[1])
	if err != nil {
		_, _ = io.WriteString(out, "Engine 配置不可读。\n")
		return 2
	}
	c, err := local.ParseEngine(f)
	closed := f.Close()
	if err != nil || closed != nil {
		_, _ = io.WriteString(out, local.ErrConfig.Error()+"。\n")
		return 2
	}
	a, err := local.OpenEngine(ctx, c, host)
	if err != nil {
		_, _ = io.WriteString(out, "Engine 装配未启用；请核对受信宿主身份、配对与最终出口。\n")
		return 1
	}
	err = a.Run(ctx)
	if closeErr := a.Close(); err != nil || closeErr != nil {
		_, _ = io.WriteString(out, "Engine 旅程未完成；按原请求核对，不重发未知操作。\n")
		return 1
	}
	return 0
}
