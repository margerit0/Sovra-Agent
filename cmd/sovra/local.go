package main

import (
	"context"
	"io"
	"os"

	"sovra/internal/local"
)

func runLocal(ctx context.Context, args []string, out io.Writer, host local.Host) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(out, "用法：sovra local --config <非敏感配置文件>。配置仅选择受信宿主已登记的来源、仓库、角色与控制引用；独立程序尚无已放行的身份或出口。\n")
		return 0
	}
	if len(args) != 2 || args[0] != "--config" || args[1] == "" {
		_, _ = io.WriteString(out, "本机配置参数无效。\n")
		return 2
	}
	f, err := os.Open(args[1])
	if err != nil {
		_, _ = io.WriteString(out, "本机配置不可读。\n")
		return 2
	}
	c, err := local.Parse(f)
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		_, _ = io.WriteString(out, local.ErrConfig.Error()+"。\n")
		return 2
	}
	a, err := local.Open(ctx, c, host)
	if err != nil {
		_, _ = io.WriteString(out, "本机装配未启用；请核对受信宿主身份、配置引用和出口。\n")
		return 1
	}
	err = a.Run(ctx)
	closed := a.Close()
	if err != nil || closed != nil {
		_, _ = io.WriteString(out, "本机旅程未完成；按原请求核对记录。\n")
		return 1
	}
	return 0
}
