package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

func isConfigApply(cmd *cobra.Command) bool {
	return cmd.Name() == "apply" && cmd.Parent() != nil && cmd.Parent().Name() == "config"
}

func newConfigApplyCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	if repo != nil {
		undo.RegisterConfigRepository(devexpaths.ForHome(settings.HomeDir).Config, repo)
	}
	return &cobra.Command{
		Use:   "apply [app...]",
		Short: "Update configuration for applications installed by DevEx",
		Long: `Apply changes to configuration files, startup lines, PATH entries, aliases
and systemd user units on the installed channel. DevEx keeps copies you
edited or deleted. It skips package installation and shell and copy hooks.

With no names, check every tracked application still in your configuration.
Use --dry-run to preview changes and devex undo to reverse the last apply.`,
		Example:      "  devex config apply --dry-run\n  devex config apply neovim",
		Args:         cobra.ArbitraryArgs,
		SilenceUsage: true,
		Annotations:  map[string]string{catalogAnnotation: catalogRequired},
		RunE: func(cmd *cobra.Command, args []string) error {
			return applyConfiguration(cmd.Context(), cmd.OutOrStdout(), repo, settings, args, dryRunRequested())
		},
	}
}

func applyConfiguration(ctx context.Context, out io.Writer, repo types.Repository, settings config.CrossPlatformSettings, args []string, dry bool) error {
	_, settings, _, err := agentapi.ConfiguredApplications(ctx, settings)
	if err != nil {
		return err
	}
	selection, err := agentapi.SelectConfig(repo, settings, args)
	if err != nil {
		return err
	}
	var refused []error
	for _, name := range slices.Sorted(maps.Keys(selection.Skipped)) {
		if len(args) > 0 {
			refused = append(refused, fmt.Errorf("%s: %w", name, selection.Skipped[name]))
			continue
		}
		fmt.Fprintf(out, "Skipped %s: %v\n", name, selection.Skipped[name])
	}
	if len(refused) > 0 {
		return errors.Join(refused...)
	}
	printLines(out, selection.Notes)
	results := tui.UpdateInstalled(ctx, repo, settings, selection.Apps, &tui.HookPreview{})
	if err := ctx.Err(); err != nil {
		return err
	}
	var finishErr error
	if !dry {
		results, finishErr = applyPending(ctx, repo, settings, selection.Apps, results)
		if results == nil {
			return finishErr
		}
	}
	return errors.Join(ctx.Err(), reportConfigApply(out, results, len(selection.Skipped)+selection.LeftOut, dry), finishErr)
}

func reportConfigApply(out io.Writer, results []tui.InstalledUpdate, skipped int, dry bool) error {
	updated, failed := 0, 0
	for _, r := range results {
		printLines(out, r.Lines)
		switch err := applyError(r); {
		case r.Err != nil:
			failed++
			fmt.Fprintln(out, r.Status())
		case err != nil:
			failed++
			fmt.Fprintf(out, "failed %s: %v\n", r.Name, err)
		case r.Pending():
			updated++
			verb := "updated"
			if dry {
				verb = "would update"
			}
			fmt.Fprintf(out, "%s %s\n", verb, r.Name)
		}
	}
	fmt.Fprintf(out, "%d updated, %d failed, %d skipped\n", updated, failed, skipped+len(results)-updated-failed)
	if failed > 0 {
		return fmt.Errorf("configuration failed for %d application(s)", failed)
	}
	return nil
}

// applyError also fails an application with a file that couldn't be copied. An
// install only warns then, because the application itself is there.
func applyError(r tui.InstalledUpdate) error {
	if r.Err == nil && len(r.Files.Problems) > 0 {
		return fmt.Errorf("%d configuration file(s) could not be copied", len(r.Files.Problems))
	}
	return r.Err
}

func pendingUpdates(results []tui.InstalledUpdate) []int {
	var indices []int
	for i, r := range results {
		if r.Err == nil && r.Pending() {
			indices = append(indices, i)
		}
	}
	return indices
}

// applyPending returns no results when it fails before the first change.
func applyPending(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, results []tui.InstalledUpdate) ([]tui.InstalledUpdate, error) {
	if len(pendingUpdates(results)) == 0 {
		return results, nil
	}
	manager := undo.NewUndoManager(devexpaths.ForHome(settings.HomeDir).Config)
	release, err := manager.LockConfiguration()
	if err != nil {
		return nil, err
	}
	defer release()
	// Another command may have changed something while this one waited.
	results = tui.UpdateInstalled(ctx, repo, settings, apps, &tui.HookPreview{})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	indices := pendingUpdates(results)
	if len(indices) == 0 {
		return results, nil
	}
	var pending []types.CrossPlatformApp
	var targets []undo.ApplyTarget
	for _, i := range indices {
		pending = append(pending, apps[i])
		targets = append(targets, applyTarget(results[i]))
	}
	finished, err := undo.FinishInterruptedCopies(targets)
	var finish func() error
	if err == nil {
		finish, err = manager.BeginConfigApply(ctx, repo, targets)
	}
	if err != nil {
		if len(finished) > 0 {
			return nil, fmt.Errorf("record config apply, so DevEx only finished the interrupted copy of %s: %w", strings.Join(finished, ", "), err)
		}
		return nil, fmt.Errorf("record config apply, so nothing was changed: %w", err)
	}
	ctx = state.WithInstallationAudit(ctx, "plain", struct {
		Apps     []types.CrossPlatformApp
		Settings config.CrossPlatformSettings
	}{pending, settings})
	contexts := map[string]context.Context{}
	ends := map[string]func(error){}
	for _, app := range pending {
		contexts[app.Name], ends[app.Name] = state.BeginApplication(ctx, app.Name, "plain", app)
	}
	updates := tui.UpdateInstalled(state.WithAuditApplications(ctx, contexts), repo, settings, pending, nil)
	for i, r := range updates {
		r.Updated = r.Updated || (r.Err == nil && slices.Contains(finished, r.Name))
		results[indices[i]] = r
		ends[r.Name](applyError(r))
	}
	return results, finish()
}

func applyTarget(r tui.InstalledUpdate) undo.ApplyTarget {
	target := undo.ApplyTarget{Name: r.Name}
	for _, file := range r.Files.Copies {
		target.Paths = append(target.Paths, file.Destination)
	}
	// Their sources can still change before the real pass.
	target.Paths = append(target.Paths, r.Files.Matches...)
	for _, step := range r.Steps {
		if step.Unchanged {
			continue
		}
		if strings.HasPrefix(step.Action, "systemd_user") {
			if step.Unit != "" && !slices.Contains(target.Units, step.Unit) {
				target.Units = append(target.Units, step.Unit)
			}
			if step.File != "" {
				target.Paths = append(target.Paths, step.File)
			}
		} else {
			target.Shell = true
		}
	}
	return target
}
