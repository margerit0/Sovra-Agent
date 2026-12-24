//go:build !windows

package runner

import (
	"errors"
	"testing"
)

func TestB19WindowsUnavailable(t *testing.T) {
	if launch, err := NewWindowsLauncher(WindowsLaunchConfig{}); launch != nil || !errors.Is(err, ErrSessionDisabled) {
		t.Fatal("其他平台装配了 Windows 角色", err)
	}
}
