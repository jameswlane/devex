package tui

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/spf13/viper"
)

// exclusive names the providers that need the terminal for themselves, so no
// other lane runs beside them.
//
// Preparation (including APT batching and privilege prompts) completes before
// concurrent workers start. All app-level hooks retain their serial barriers.
func runInstallLanes(ctx context.Context, apps []types.CrossPlatformApp, prepare func(context.Context, []types.CrossPlatformApp) error, exclusive func(provider string) bool, install func(context.Context, int, types.CrossPlatformApp) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	limit := 1
	if viper.IsSet("install-concurrency") {
		limit = viper.GetInt("install-concurrency")
	}
	if limit < 1 {
		return scheduler.Run(ctx, nil, limit)
	}
	if prepare != nil {
		if err := prepare(ctx, apps); err != nil {
			return err
		}
	}
	tasks := scheduler.Applications(apps, install)
	for i, app := range apps {
		tasks[i].Exclusive = tasks[i].Exclusive || exclusive(app.SelectedOption().Provider)
	}
	return scheduler.Run(ctx, tasks, limit)
}
