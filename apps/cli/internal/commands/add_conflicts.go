package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var errAdditionCancelled = errors.New("addition cancelled; configuration unchanged")

type addition struct {
	settings    config.CrossPlatformSettings
	definitions []types.CrossPlatformApp
	replace     bool
	selection   agentapi.SelectionResult
	request     agentapi.PlanRequest
}

func (a *addition) proposedSettings() (config.CrossPlatformSettings, error) {
	configured, err := config.LoadApplicationConfigs(a.settings.GetConfigDir())
	if err != nil {
		return a.settings, err
	}
	settings := a.settings
	known := settings.GetAllApps()
	// Include only configured definitions and the additions as roots. The
	// rest of the catalog can supply dependencies but cannot veto an add.
	var names []string
	for _, app := range slices.Concat(configured, a.definitions) {
		i := slices.IndexFunc(known, func(other types.CrossPlatformApp) bool { return strings.EqualFold(app.Name, other.Name) })
		if i < 0 {
			known = append(known, app)
		} else {
			known[i] = app
		}
		if !slices.Contains(names, app.Name) {
			names = append(names, app.Name)
		}
	}
	settings.ApplicationOverrides = known
	a.request.Names = names
	return settings, nil
}

// conflicts plans the configured applications with the additions, and returns
// the conflicts that an added application takes part in. Others were there
// before, and definitions that conflict may coexist until both are chosen.
func (a *addition) conflicts(ctx context.Context, settings config.CrossPlatformSettings) ([]agentapi.Conflict, error) {
	plan, conflicts, err := agentapi.PendingSelection(ctx, settings, a.request)
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, agentapi.ErrConflict) {
			// Such as a configured application with an unknown channel. An install
			// reports it, and it is no reason to refuse another application.
			return nil, a.declaredConflict(settings, err)
		}
		return nil, err
	}
	a.selection = plan
	return slices.DeleteFunc(conflicts, func(c agentapi.Conflict) bool { return !a.adds(c) }), nil
}

func (a *addition) adds(c agentapi.Conflict) bool {
	return slices.ContainsFunc(a.definitions, func(app types.CrossPlatformApp) bool { return slices.Contains(c.Apps, app.Name) })
}

// declaredConflict checks the definitions themselves when planErr prevents a
// plan. Without a plan there are no choices to offer, so a conflict with an
// added application refuses it and names the error to fix first.
func (a *addition) declaredConflict(settings config.CrossPlatformSettings, planErr error) error {
	selected := slices.DeleteFunc(settings.GetAllApps(), func(app types.CrossPlatformApp) bool {
		return !slices.Contains(a.request.Names, app.Name) || !app.IsSupported()
	})
	for _, c := range agentapi.DetectConflicts(selected, a.request.Repo) {
		if c.File == "" && a.adds(c) {
			return fmt.Errorf("%s. DevEx can't show the choices until you fix another problem: %w", c.Title(), planErr)
		}
	}
	return nil
}

func (a *addition) resolve(cmd *cobra.Command, opts customAddOptions) (bool, error) {
	settings, err := a.proposedSettings()
	if err != nil {
		return false, err
	}
	path, _ := channels.ChoicesPath(settings.HomeDir)
	ask := !opts.DryRun && !opts.Yes && opts.Format != "json" && asksForProviders(settings) && installHasTerminal(cmd)
	for {
		conflicts, err := a.conflicts(cmd.Context(), settings)
		if err != nil {
			return false, err
		}
		if len(conflicts) == 0 {
			break
		}
		c := conflicts[0]
		if !ask {
			return a.unattended(cmd, settings, conflicts)
		}
		var ok bool
		a.request, ok, err = answerConflict(cmd.Context(), cmd, settings, a.request, a.selection, c)
		if err == nil && !ok {
			err = errAdditionCancelled
		}
		if err != nil {
			return false, err
		}
	}
	if a.hasAnswers() {
		previewChoices(cmd.OutOrStdout(), a.selection, a.request, path)
	}
	return true, nil
}

func (a addition) hasAnswers() bool { return len(a.request.Choices)+len(a.request.AppChannels) > 0 }

func (a addition) save(cmd *cobra.Command) error {
	if !a.hasAnswers() {
		return saveApplications(a.settings, a.definitions, a.replace)
	}
	var save []types.CrossPlatformApp
	for _, app := range a.selection.Apps {
		if _, ok := a.request.AppChannels[app.Name]; ok {
			save = append(save, app)
		}
	}
	path, _ := channels.ChoicesPath(a.settings.HomeDir)
	return savePlanChoices(cmd.Context(), cmd.OutOrStdout(), a.selection, a.request, path, save, func() error {
		return writeApplications(a.settings.GetConfigDir(), a.definitions, a.replace)
	})
}

func conflictSource(settings config.CrossPlatformSettings, c agentapi.Conflict) string {
	for _, name := range c.Apps {
		if paths, err := applicationConfigFiles(settings.GetConfigDir(), name); err == nil && len(paths) > 0 {
			return paths[0]
		}
	}
	return settings.GetConfigDir()
}

func (a addition) unattended(cmd *cobra.Command, settings config.CrossPlatformSettings, conflicts []agentapi.Conflict) (bool, error) {
	c := conflicts[0]
	if c.File == "" {
		return false, fmt.Errorf("%s: %w", conflictSource(settings, c), a.request.Options(cmd.Context(), settings, a.selection, c).Refusal(settings.HomeDir))
	}
	for _, file := range conflicts {
		fmt.Fprintln(cmd.ErrOrStderr(), terminalText(file.Warning()))
	}
	return true, nil
}
