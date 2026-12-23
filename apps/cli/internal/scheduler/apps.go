package scheduler

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Applications orders selected dependencies; install selection adds the
// missing catalog dependencies first. Hooks/conflicts form serial barriers.
func Applications(apps []types.CrossPlatformApp, install func(context.Context, int, types.CrossPlatformApp) error) []Task {
	dependencies := types.InRunDependencies(apps)
	tasks := make([]Task, len(apps))
	for i, app := range apps {
		opt := app.SelectedOption()
		t := Task{ID: app.Name, DependsOn: dependencies[app.Name], Resource: ManagerResource(opt.Provider), Exclusive: len(opt.Hooks.PreInstall)+len(opt.Hooks.PostInstall)+len(opt.Themes)+len(opt.ConfigFiles)+len(app.Conflicts) > 0}
		t.Run = func(ctx context.Context) error { return install(ctx, i, app) }
		tasks[i] = t
	}
	return tasks
}
