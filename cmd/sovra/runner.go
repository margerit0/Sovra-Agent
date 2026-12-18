package main

import (
	"context"
	"io"
	"os"

	"sovra/internal/local"
)

func runRunner(ctx context.Context, args []string, out io.Writer, host *local.RunnerHost) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = io.WriteString(out, "用法：sovra runner --config <非敏感配置文件>。受信宿主提供独立配对与原设备记录；断线不重发、不创建 Engine、不用缓存授权开工。\n")
		return 0
	}
	if len(args) != 2 || args[0] != "--config" || args[1] == "" {
		_, _ = io.WriteString(out, "Runner 配置参数无效。\n")
		return 2
	}
	f, err := os.Open(args[1])
	if err != nil {
		_, _ = io.WriteString(out, "Runner 配置不可读。\n")
		return 2
	}
	c, err := local.ParseRunner(f)
	closed := f.Close()
	if err != nil || closed != nil {
		_, _ = io.WriteString(out, local.ErrConfig.Error()+"。\n")
		return 2
	}
	r, err := local.OpenRunner(ctx, c, host)
	if err != nil {
		_, _ = io.WriteString(out, "Runner 装配未启用；请核对受信宿主配对、身份与原记录。\n")
		return 1
	}
	err = r.Wait(ctx)
	_ = r.Close()
	if err != nil {
		_, _ = io.WriteString(out, "Runner 已失联；原调用须核对，未取得新的执行许可。\n")
		return 1
	}
	return 0
}
