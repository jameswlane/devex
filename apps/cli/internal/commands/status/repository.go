package status

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// statusPackageName returns the native package identifier for status checks,
// resolving structured Packages before falling back to InstallCommand or Name.
func statusPackageName(app *types.AppConfig) string {
	if app == nil {
		return ""
	}
	if req, err := types.ReadPackageInstall(app.InstallMethod, app.InstallCommand, app.Packages, app.Options); err == nil && len(req.Packages) > 0 {
		return req.Packages[0]
	}
	if len(app.Packages) > 0 && strings.TrimSpace(app.Packages[0]) != "" {
		return strings.TrimSpace(app.Packages[0])
	}
	if strings.TrimSpace(app.InstallCommand) != "" {
		return strings.TrimSpace(app.InstallCommand)
	}
	return app.Name
}

// CheckRepositoryStatus asks the provider about its package sources.
func CheckRepositoryStatus(ctx context.Context, app *types.AppConfig) []string {
	return packageDiagnostics(ctx, app, sdk.CommandRepositoryStatus)
}

func packageDiagnostics(ctx context.Context, app *types.AppConfig, command string) []string {
	if app == nil || app.InstallMethod == "" || types.InstallsWithoutPlugin(app.InstallMethod) || app.InstallMethod == types.InstallMethodPlugin {
		return nil
	}
	messages, err := installers.InstalledPackageQuery(ctx, *app, command, statusPackageName(app))
	if err != nil {
		return append(messages, fmt.Sprintf("%s failed: %s", command, oneLine(err)))
	}
	return messages
}

// oneLine returns the error's text without line breaks, for a list of issues.
func oneLine(err error) string { return strings.Join(strings.Fields(err.Error()), " ") }

// FailedCheck is the issue for a check that could not run. Without it, that
// looks the same as a check that found nothing.
func FailedCheck(check string, err error) string {
	return fmt.Sprintf("Failed to check %s: %s", check, oneLine(err))
}

// CouldNotCheck reports whether an issue only says that a check could not run.
// The reason in it is another tool's text, not a finding of DevEx.
func CouldNotCheck(issue string) bool {
	return slices.ContainsFunc([]string{"Failed to check ", sdk.CommandRepositoryStatus + " failed: ", sdk.CommandSecurityUpdates + " failed: "}, func(prefix string) bool {
		return strings.HasPrefix(issue, prefix)
	})
}
