package commands

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
)

func printUnitSteps(out io.Writer, steps []systemduser.Step, dryRun bool) {
	for _, step := range steps {
		fmt.Fprintln(out, step.Line(dryRun))
	}
}

// stopUserUnits stops and disables the systemd user units that name's install
// set up. Do it before the package goes: systemd can't disable a unit without
// its file. When it fails, what it stopped runs again.
func stopUserUnits(ctx context.Context, name string, skip map[string]bool, out io.Writer) ([]systemduser.Stopped, error) {
	steps, stopped, err := systemduser.Deactivate(ctx, name, systemduser.RetireOptions{Skip: slices.Collect(maps.Keys(skip))}, systemduser.Options{})
	printUnitSteps(out, steps, false)
	if err != nil {
		return nil, fmt.Errorf("stop the systemd user units of %s: %w", name, joinRestart(ctx, name, stopped, err))
	}
	return stopped, nil
}

// joinRestart starts the units in stopped again, because of err.
func joinRestart(ctx context.Context, name string, stopped []systemduser.Stopped, err error) error {
	if again := restartUserUnits(ctx, name, stopped); again != nil {
		return fmt.Errorf("%w; %w", err, again)
	}
	return err
}

// restartUserUnits undoes stopUserUnits, also when ctx was cancelled.
func restartUserUnits(ctx context.Context, name string, stopped []systemduser.Stopped) error {
	if err := systemduser.Reactivate(context.WithoutCancel(ctx), name, stopped); err != nil {
		return fmt.Errorf("start the systemd user units of %s again: %w", name, err)
	}
	return nil
}

// undoUserUnits takes back what name's installs did with systemd user units. It
// keeps the unit files if keepFiles is set.
func undoUserUnits(ctx context.Context, name string, skip map[string]bool, keepFiles, dryRun bool, out io.Writer) error {
	steps, err := systemduser.Retire(ctx, name,
		systemduser.RetireOptions{Skip: slices.Collect(maps.Keys(skip)), KeepFiles: keepFiles}, systemduser.Options{Dry: dryRun})
	printUnitSteps(out, steps, dryRun)
	return err
}

// addUserUnitStatus adds the systemd user units that the application's install
// set up, and what is wrong with them.
func addUserUnitStatus(ctx context.Context, appStatus *status.AppStatus) {
	units, err := systemduser.States(ctx, appStatus.Name)
	if err != nil {
		appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Systemd user units could not be checked: %v", err))
	}
	for _, unit := range units {
		appStatus.Services = append(appStatus.Services, status.ServiceStatus{Name: unit.Unit, Active: unit.Active == "active", Status: unit.Active})
		if unit.Problem != "" {
			appStatus.Issues = append(appStatus.Issues, fmt.Sprintf("Systemd user unit %s: %s", unit.Unit, unit.Problem))
		}
	}
}
