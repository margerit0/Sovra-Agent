package main

import (
	"context"
	"io"
	"os"

	"sovra/internal/control"
)

// 同机身份仅由受信宿主装配。独立启动不从参数、项目或环境获取凭据。
func run(ctx context.Context, args []string, out io.Writer, client control.Client) int {
	if len(args) == 0 || args[0] != "ctl" {
		return 2
	}
	return control.RunCTL(ctx, args[1:], out, client.Send)
}

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, control.Client{}))
}
