package commands

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Exported for the external commands_test package.
var (
	ValidateCleanupPath     = validateCleanupPath
	RemoveFileIfExists      = removeFileIfExists
	ValidateEnvironmentName = validateEnvironmentName
	RemovalTargets          = removalTargets
	NewRemovalTarget        = newRemovalTarget
	ResolveUninstallApp     = resolveUninstallApp
	StatusErrorSummary      = statusErrorSummary
)

func SetUninstallInstallerForTest(getter func(context.Context, string) types.BaseInstaller) func() {
	previous := getUninstallInstaller
	getUninstallInstaller = getter
	return func() { getUninstallInstaller = previous }
}

func SetOrphanRemovalForTest(remover func(context.Context)) func() {
	previous := removeOrphanedPackages
	removeOrphanedPackages = remover
	return func() { removeOrphanedPackages = previous }
}

func SetDockerDataRemovalForTest(remover func(context.Context, []string) error) func() {
	previous := removeDockerDataFiles
	removeDockerDataFiles = remover
	return func() { removeDockerDataFiles = previous }
}

func SetProcNetUnixPathForTest(path string) func() {
	previous := procNetUnixPath
	procNetUnixPath = path
	return func() { procNetUnixPath = previous }
}

func SetSetupHasTerminalForTest(check func(*cobra.Command) bool) func() {
	previous := setupHasTerminal
	setupHasTerminal = check
	return func() { setupHasTerminal = previous }
}

// Preview exposes what a dry run names for the target.
func (target removalTarget) Preview() string { return target.preview() }

func (target removalTarget) Packages() []string { return target.packages }
