package status

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// statusPackageNames resolves only the channel selected for this installed app.
func statusPackageNames(app *types.AppConfig) []string {
	if req, err := types.ReadPackageInstall(app.InstallMethod, app.InstallCommand, app.Packages, app.Options); err == nil && len(req.Packages) > 0 {
		return req.Packages
	}
	var names []string
	for _, pkg := range app.Packages {
		if name := strings.TrimSpace(pkg); name != "" {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		return names
	}
	if command := strings.TrimSpace(app.InstallCommand); command != "" {
		return []string{command}
	}
	return []string{app.Name}
}

// CheckRepositoryStatus asks the provider about its package sources.
func CheckRepositoryStatus(ctx context.Context, app *types.AppConfig) []string {
	return distinctStrings(packageDiagnostics(ctx, app, sdk.CommandRepositoryStatus))
}

func packageDiagnostics(ctx context.Context, app *types.AppConfig, command string) []string {
	if app == nil || app.InstallMethod == "" || types.InstallsWithoutPlugin(app.InstallMethod) || app.InstallMethod == types.InstallMethodPlugin {
		return nil
	}
	names := statusPackageNames(app)
	// The first query loads the plugin schema and detects an unresponsive
	// provider before we start any other processes.
	first, err := queryPackage(ctx, app, command, names[0])
	if command != sdk.CommandRepositoryStatus || len(names) == 1 || ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		return first
	}

	names = distinctStrings(names)
	results := make([][]string, len(names))
	results[0] = first
	limit := 8
	if app.InstallMethod == "zypper" {
		limit = 1 // Even read-only queries take Zypper's exclusive lock.
	}
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
dispatch:
	for i := 1; i < len(names); i++ {
		select {
		case <-ctx.Done():
			break dispatch
		case slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-slots }()
			if ctx.Err() == nil {
				results[i], _ = queryPackage(ctx, app, command, names[i])
			}
		})
	}
	wg.Wait()

	return slices.Concat(results...)
}

func distinctStrings(lines []string) []string {
	var unique []string
	seen := make(map[string]bool)
	for _, line := range lines {
		if !seen[line] {
			unique = append(unique, line)
			seen[line] = true
		}
	}
	return unique
}

func queryPackage(ctx context.Context, app *types.AppConfig, command, name string) ([]string, error) {
	messages, err := installers.InstalledPackageQuery(ctx, *app, command, name)
	if err != nil {
		messages = append(messages, fmt.Sprintf("%s failed: %s", command, oneLine(err)))
	}
	return messages, err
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
