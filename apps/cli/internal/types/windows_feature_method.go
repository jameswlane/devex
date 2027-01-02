package types

// InstallMethodWindowsFeature turns on features of Windows itself, or installs
// WSL. Each is an application of its own, so a plan names it and it can be undone.
const InstallMethodWindowsFeature = "windows-feature"

// WindowsFeatures returns the optional features that opt turns on.
func (opt InstallOption) WindowsFeatures() []string { return stringSliceValue(opt.Config["features"]) }

// InstallsWSL reports whether opt installs Windows Subsystem for Linux.
func (opt InstallOption) InstallsWSL() bool {
	wsl, _ := opt.Config["wsl"].(bool)
	return wsl
}
