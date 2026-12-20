package runner

import "os/exec"

// 未启动的固定 Cmd 没有原 Wait 事实；不创建进程或扫描 PID。
func failedNativeWait() *nativeTree { return &nativeTree{command: &exec.Cmd{}} }
