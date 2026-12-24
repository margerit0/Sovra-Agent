//go:build !windows

package runner

func NewWindowsLauncher(WindowsLaunchConfig) (ProcessLauncher, error) {
	return nil, ErrSessionDisabled
}
