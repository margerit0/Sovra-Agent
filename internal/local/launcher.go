package local

import "sovra/internal/runner"

// 验收检查与生产角色分别装配，不从 Config 授予身份、程序或出口。
func LinuxInspectionLauncher(c runner.LinuxLaunchConfig) (runner.ProcessLauncher, error) {
	if c.Spec.Purpose != runner.LaunchNoAccount && c.Spec.Purpose != runner.LaunchIdentity {
		return nil, ErrDisabled
	}
	return runner.NewLinuxLauncher(c)
}
func LinuxRoleLauncher(c runner.LinuxLaunchConfig) (runner.ProcessLauncher, error) {
	if c.Spec.Purpose != runner.LaunchBusiness || c.VerifyEgress == nil {
		return nil, ErrDisabled
	}
	return runner.NewLinuxLauncher(c)
}

func WindowsInspectionLauncher(c runner.WindowsLaunchConfig) (runner.ProcessLauncher, error) {
	if c.Spec.Purpose != runner.LaunchNoAccount && c.Spec.Purpose != runner.LaunchIdentity {
		return nil, ErrDisabled
	}
	return runner.NewWindowsLauncher(c)
}
func WindowsRoleLauncher(c runner.WindowsLaunchConfig) (runner.ProcessLauncher, error) {
	if c.Spec.Purpose != runner.LaunchBusiness || c.VerifyEgress == nil {
		return nil, ErrDisabled
	}
	return runner.NewWindowsLauncher(c)
}
