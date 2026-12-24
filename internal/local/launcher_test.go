package local

import (
	"context"
	"encoding/json"
	"errors"
	"sovra/internal/runner"
	"testing"
)

func TestB18LauncherPurposeAndCapability(t *testing.T) {
	var c runner.LinuxLaunchConfig
	if json.Unmarshal([]byte(`{}`), &c) == nil {
		t.Fatal("普通配置构造了 Linux 启动能力")
	}
	c.Spec.Purpose = runner.LaunchBusiness
	if _, err := LinuxInspectionLauncher(c); !errors.Is(err, ErrDisabled) {
		t.Fatal("检查入口接受业务用途", err)
	}
	if _, err := LinuxRoleLauncher(c); !errors.Is(err, ErrDisabled) {
		t.Fatal("无准入能力的生产入口开放", err)
	}
	for _, purpose := range []runner.LaunchPurpose{runner.LaunchNoAccount, runner.LaunchIdentity} {
		c.Spec.Purpose = purpose
		c.VerifyEgress = func(context.Context, runner.SessionLaunch, string) (runner.RunEgressEvidence, error) {
			t.Fatal("错误用途读取身份")
			return runner.RunEgressEvidence{}, nil
		}
		if _, err := LinuxRoleLauncher(c); !errors.Is(err, ErrDisabled) {
			t.Fatal("检查用途装配成生产角色", err)
		}
	}
}

func TestB19LauncherPurposeAndCapability(t *testing.T) {
	var c runner.WindowsLaunchConfig
	if json.Unmarshal([]byte(`{}`), &c) == nil {
		t.Fatal("普通配置构造了 Windows 启动能力")
	}
	c.Spec.Purpose = runner.LaunchBusiness
	if _, err := WindowsInspectionLauncher(c); !errors.Is(err, ErrDisabled) {
		t.Fatal("检查入口接受业务用途", err)
	}
	if _, err := WindowsRoleLauncher(c); !errors.Is(err, ErrDisabled) {
		t.Fatal("无准入能力的生产入口开放", err)
	}
	for _, purpose := range []runner.LaunchPurpose{runner.LaunchNoAccount, runner.LaunchIdentity} {
		c.Spec.Purpose = purpose
		c.VerifyEgress = func(context.Context, runner.SessionLaunch, string) (runner.RunEgressEvidence, error) {
			t.Fatal("错误用途读取身份")
			return runner.RunEgressEvidence{}, nil
		}
		if _, err := WindowsRoleLauncher(c); !errors.Is(err, ErrDisabled) {
			t.Fatal("检查用途装配成生产角色", err)
		}
	}
}
