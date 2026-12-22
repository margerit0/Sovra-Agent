//go:build !linux

package runner

func NewLinuxLauncher(LinuxLaunchConfig) (ProcessLauncher, error) { return nil, ErrSessionDisabled }
func LinuxLauncherChild() error                                   { return ErrSessionDisabled }
