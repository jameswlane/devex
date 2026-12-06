package scheduler

import (
	"context"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Applications orders selected dependencies; install selection adds the
// missing catalog dependencies first. Hooks/conflicts form serial barriers.
func Applications(apps []types.CrossPlatformApp, install func(context.Context, int, types.CrossPlatformApp) error) []Task {
	names := map[string]string{}
	for _, app := range apps {
		names[strings.ToLower(app.Name)] = app.Name
	}
	// A dependency may also name an app by its install command (gh).
	for _, app := range apps {
		command := strings.ToLower(strings.TrimSpace(app.SelectedOption().InstallCommand()))
		if _, taken := names[command]; command != "" && !taken {
			names[command] = app.Name
		}
	}
	tasks := make([]Task, len(apps))
	for i, app := range apps {
		opt := app.SelectedOption()
		t := Task{ID: app.Name, Resource: ManagerResource(opt.Provider), Exclusive: len(opt.Hooks.PreInstall)+len(opt.Hooks.PostInstall)+len(opt.Themes)+len(opt.ConfigFiles)+len(app.Conflicts) > 0}
		for _, dep := range opt.DependsOn {
			if name, ok := names[strings.ToLower(strings.TrimSpace(dep))]; ok && name != app.Name {
				t.DependsOn = append(t.DependsOn, name)
			}
		}
		t.Run = func(ctx context.Context) error { return install(ctx, i, app) }
		tasks[i] = t
	}
	return tasks
}
