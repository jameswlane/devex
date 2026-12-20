package status

import (
	"context"
	"fmt"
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
	if req, err := types.ResolvePackageInstall(app.InstallMethod, app.InstallCommand, app.Packages, app.Options); err == nil && len(req.Packages) > 0 {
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
	if app == nil || app.InstallMethod == "" || app.InstallMethod == "script" || app.InstallMethod == types.InstallMethodPlugin {
		return nil
	}
	info, err := installers.ProviderPluginInfo(ctx, app.InstallMethod)
	if err != nil {
		return []string{fmt.Sprintf("%s unavailable: %v", command, err)}
	}
	if !info.HasCommand(command) {
		return nil
	}
	messages, err := installers.PackageQuery(ctx, app.InstallMethod, command, statusPackageName(app))
	if err != nil {
		return []string{fmt.Sprintf("%s failed: %v", command, err)}
	}
	return messages
}
