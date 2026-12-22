package main

import (
	"fmt"
	"os"
	"sovra/internal/runner"
)

func main() {
	if err := runner.LinuxLauncherChild(); err != nil {
		// 协调入口不输出原参数、环境、路径或 stderr。
		fmt.Fprintln(os.Stderr, "受限协调入口失败")
		os.Exit(125)
	}
}
