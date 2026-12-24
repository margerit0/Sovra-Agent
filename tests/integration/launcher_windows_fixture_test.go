//go:build windows

package integration_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"testing"
	"time"
)

// race 覆盖父端的启动、原桥、撤权和最终接收；合成目标保留完整生产策略。
// Windows TSAN 目标触发 STATUS_DYNAMIC_CODE_BLOCKED，使用同源码的普通夹具。
func b19FixtureImage(t *testing.T) (string, error) {
	t.Helper()
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", fmt.Errorf("无法核实合成夹具构建模式")
	}
	for _, setting := range info.Settings {
		if setting.Key == "-race" && setting.Value == "true" {
			return b19PlainFixture()
		}
	}
	return os.Executable()
}

var b19PlainFixture = sync.OnceValues(func() (string, error) {
	_, source, _, ok := runtime.Caller(0)
	if !ok || !filepath.IsAbs(source) {
		return "", fmt.Errorf("无法核实合成夹具源码目录")
	}
	directory, err := os.MkdirTemp("", "sovra-b19-plain-")
	if err != nil {
		return "", err
	}
	image := filepath.Join(directory, "fixture.exe")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "go", "test", "-c", "-race=false", "-o", image, ".")
	command.Dir = filepath.Dir(source)
	command.Env = append(os.Environ(), "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOAUTH=off", "GOSUMDB=off", "GOPROXY=off", "GOVCS=*:off", "GOFLAGS=-buildvcs=false -mod=readonly", "CGO_ENABLED=0")
	output, err := command.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("同源码普通夹具构建失败：%w：%s", err, output)
	}
	return image, nil
})
