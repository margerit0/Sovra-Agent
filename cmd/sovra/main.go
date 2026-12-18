package main

import (
	"context"
	"io"
	"os"
	"os/signal"

	"sovra/internal/control"
	"sovra/internal/local"
	"sovra/internal/runner"
)

func run(ctx context.Context, args []string, out io.Writer, client control.Client) int {
	return runHost(ctx, args, out, client, local.Host{})
}

// 能力只来自 Go 宿主；命令行、配置和进程环境没有身份或替身选择入口。
func runHost(ctx context.Context, args []string, out io.Writer, client control.Client, host local.Host) int {
	if len(args) == 0 {
		return 2
	}
	switch args[0] {
	case "ctl":
		return runCTL(ctx, args[1:], out, client)
	case "local":
		return runLocal(ctx, args[1:], out, host)
	case "engine":
		return runEngine(ctx, args[1:], out, host)
	case "runner":
		return runRunner(ctx, args[1:], out, host.Runner)
	case "--help", "-h":
		_, _ = io.WriteString(out, "用法：sovra local|engine|runner --config <非敏感配置文件>；sovra ctl <命令>。身份与出口须由受信宿主装配。\n")
		return 0
	}
	return 2
}

func main() {
	if child, err := runner.ProcessChild(os.Args[1:]); child {
		if err != nil {
			_, _ = io.WriteString(os.Stderr, err.Error()+"\n")
			os.Exit(125)
		}
		os.Exit(0)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, control.Client{}))
}
