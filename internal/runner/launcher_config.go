package runner

import (
	"context"
	"fmt"
	"io"
)

// LinuxRuntimeFile 只接受宿主明确登记并固定摘要的公开 ELF 运行库。
type LinuxRuntimeFile struct{ Source, Destination, Digest string }

// LinuxLaunchConfig 是受信 Go 能力，配置和客户端不能反序列化或选择程序。
// RolePrefix 是固定参数模板，之后追加原 SessionLaunch.Arguments。
// VerifyEgress 仅核同一次原运行的身份/出口，不签发业务或费用权限。
type LinuxLaunchConfig struct {
	Spec                           LaunchSpec
	Root                           SessionRoot
	HostImagePath, HostImageDigest string
	RolePrefix, BridgeArguments    []string
	RuntimeFiles                   []LinuxRuntimeFile
	VerifyEgress                   func(context.Context, SessionLaunch, string) (RunEgressEvidence, error)
}

func (LinuxLaunchConfig) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "runner.LinuxLaunchConfig")
}
func (*LinuxLaunchConfig) UnmarshalJSON([]byte) error { return ErrSessionDisabled }
