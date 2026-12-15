package main

import (
	"context"
	"io"

	"sovra/internal/control"
)

// 同机身份仅由受信宿主装配。独立启动不从参数、项目或环境获取凭据。
func runCTL(ctx context.Context, args []string, out io.Writer, client control.Client) int {
	return control.RunCTL(ctx, args, out, client.Send)
}
