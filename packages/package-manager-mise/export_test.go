package main

import (
	"context"
	"debug/elf"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// InstallMiseFrom exposes the verified installer flow to tests.
func InstallMiseFrom(m *MisePlugin, ctx context.Context, scriptURL string, verification sdk.ArtifactVerification) error {
	return m.installMiseFrom(ctx, scriptURL, verification)
}

// ConfigureBashIntegration exposes the .bashrc setup to tests.
func ConfigureBashIntegration(m *MisePlugin, homeDir string) error {
	return m.configureBashIntegration(sdk.NewChanges(false), homeDir)
}

// ConfigureZshIntegration exposes the .zshrc setup to tests.
func ConfigureZshIntegration(m *MisePlugin, homeDir string) error {
	return m.configureZshIntegration(sdk.NewChanges(false), homeDir)
}

// ConfigureFishIntegration exposes the config.fish setup to tests.
func ConfigureFishIntegration(m *MisePlugin, homeDir string) error {
	return m.configureFishIntegration(sdk.NewChanges(false), homeDir)
}

// SetTargetOS overrides the platform for OS-specific behavior and returns a restore func.
func SetTargetOS(goos string) func() {
	previous := targetOS
	targetOS = goos
	return func() { targetOS = previous }
}

// SetLibrarySearchDirs overrides where runtime_deps shared libraries are searched for.
func SetLibrarySearchDirs(dirs []string) func() {
	previous := librarySearchDirs
	librarySearchDirs = dirs
	return func() { librarySearchDirs = previous }
}

// SetLdconfigPaths overrides the loader-cache tools that are queried.
func SetLdconfigPaths(paths []string) func() {
	previous := ldconfigPaths
	ldconfigPaths = paths
	return func() { ldconfigPaths = previous }
}

// SetNativeELFMachine overrides the architecture runtime libraries must be built for.
func SetNativeELFMachine(machine elf.Machine) func() {
	previous := nativeELFMachine
	nativeELFMachine = machine
	return func() { nativeELFMachine = previous }
}

// AddUserBinToPath exposes the PATH repair for installers' directories to tests.
func AddUserBinToPath() { addUserBinToPath() }

// OutsideProjectDir exposes the directory global-scope mise queries run from.
func OutsideProjectDir() string { return outsideProjectDir() }

// ProjectRoot exposes the project directory a project config file maps to.
func ProjectRoot(path string) string { return projectRoot(path) }
