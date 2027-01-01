package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// showConflictPreview completes a dry run that stops at the first application
// conflict: the refusal names that one, so this names the others.
func showConflictPreview(ctx context.Context, out io.Writer, settings config.CrossPlatformSettings, request agentapi.PlanRequest, selection agentapi.SelectionResult) {
	named := false
	for _, c := range agentapi.DetectConflicts(selection.Apps, request.Repo) {
		switch {
		case c.File != "":
			fmt.Fprintln(out, terminalText(c.Warning()))
		case named:
			printConflict(out, request.Options(ctx, settings, selection, c))
		}
		named = named || c.File == ""
	}
}

func printConflict(out io.Writer, c agentapi.Conflict) {
	fmt.Fprintln(out, terminalText(c.Title()))
	for i, a := range c.Options {
		fmt.Fprintf(out, "  %d. %s\n", i+1, terminalText(a.Effect))
	}
}

func askConflict(ctx context.Context, cmd *cobra.Command, c agentapi.Conflict) (agentapi.Resolution, bool, error) {
	out := cmd.OutOrStdout()
	printConflict(out, c)
	prompt := "Choice [q to cancel]: "
	if c.File != "" {
		prompt = fmt.Sprintf("Choice [Enter for %s, q to cancel]: ", terminalText(c.Apps[len(c.Apps)-1]))
	}
	for {
		fmt.Fprint(out, prompt)
		line, err := readLine(ctx, cmd.InOrStdin())
		if errors.Is(err, io.EOF) || strings.EqualFold(line, "q") {
			return agentapi.Resolution{}, false, ctx.Err()
		}
		if err != nil {
			return agentapi.Resolution{}, false, err
		}
		if line == "" && c.File != "" {
			return c.Options[len(c.Options)-1], true, nil
		}
		if i, err := strconv.Atoi(line); err == nil && i > 0 && i <= len(c.Options) {
			return c.Options[i-1], true, nil
		}
		fmt.Fprintf(out, "Enter a number from 1 to %d.\n", len(c.Options))
	}
}

func answerConflict(ctx context.Context, cmd *cobra.Command, settings config.CrossPlatformSettings, r agentapi.PlanRequest, plan agentapi.SelectionResult, c agentapi.Conflict) (agentapi.PlanRequest, bool, error) {
	c = r.Options(ctx, settings, plan, c)
	if err := ctx.Err(); err != nil {
		return r, false, err
	}
	if len(c.Options) == 0 {
		return r, false, c.Refusal(settings.HomeDir)
	}
	a, ok, err := askConflict(ctx, cmd, c)
	if !ok {
		return r, false, err
	}
	return r.WithResolution(a), true, nil
}

func previewChoices(out io.Writer, plan agentapi.SelectionResult, r agentapi.PlanRequest, path string) []types.CrossPlatformApp {
	var save []types.CrossPlatformApp
	for _, app := range plan.Apps {
		if _, ok := r.AppChannels[app.Name]; ok {
			fmt.Fprintf(out, "Save %s = %s to %s\n", terminalText(app.Name), terminalText(app.SelectedChannel()), terminalText(path))
			save = append(save, app)
		}
	}
	for _, app := range chosenBackends(plan.Apps, r) {
		fmt.Fprintf(out, "Save %s to %s\n", terminalText(fmt.Sprintf("%s: {%s: %s}", channels.BackendKey, app.Name, app.Backend)), terminalText(path))
	}
	for _, choice := range r.Choices {
		fmt.Fprintf(out, "Save %s to %s\n", terminalText((agentapi.Resolution{Choice: choice}).YAML()), terminalText(path))
	}
	if path == channels.UserConfigPath(plan.Settings.HomeDir) {
		fmt.Fprintln(out, "Back up the configuration first (restore with devex undo).")
	} else {
		fmt.Fprintf(out, "Back up the existing file beside %s before replacing it.\n", terminalText(path))
	}
	return save
}

func savePlanChoices(ctx context.Context, out io.Writer, plan agentapi.SelectionResult, r agentapi.PlanRequest, path string, save []types.CrossPlatformApp, add func() error) error {
	update := channels.ChoiceUpdate{
		Conflicts:      r.Choices,
		Backends:       chosenBackends(plan.Apps, r),
		AddDefinitions: add,
		Backup:         func(location string) { fmt.Fprintln(out, "Backup:", terminalText(location)) },
		Validate: func(candidate channels.Candidate) error {
			return agentapi.ValidateCandidate(ctx, plan, r, candidate)
		},
	}
	return channels.SaveChoices(plan.Settings.HomeDir, path, nil, save, update)
}
