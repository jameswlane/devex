package tui

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// appUnits returns the systemd user units that app declares.
func appUnits(app types.CrossPlatformApp) []string {
	opt := app.SelectedOption()
	return append(systemduser.Units(opt.Hooks.PreInstall), systemduser.Units(opt.Hooks.PostInstall)...)
}

// retireOldUnits takes back what app's earlier installs did with units that it
// no longer declares. A dry run keeps those that another app of the run declares:
// a real run has handed them over by then.
func retireOldUnits(ctx context.Context, app types.CrossPlatformApp, preview *HookPreview, dry bool) ([]HookStep, error) {
	keep := appUnits(app)
	if dry {
		for _, others := range [][]types.CrossPlatformApp{preview.installing, preview.updated} {
			for _, other := range others {
				keep = append(keep, appUnits(other)...)
			}
		}
	}
	done, err := systemduser.Retire(ctx, app.Name, systemduser.RetireOptions{Keep: keep}, preview.unitOptions(app.Name, dry))
	return unitHookSteps(unitRemoveAction, done), err
}
