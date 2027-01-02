package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.opentelemetry.io/otel/trace"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var installHasTerminal = hasInteractiveTerminal
var startInteractiveInstall = tui.StartInstallationWithPreparation
var checkRollbackTerminals = tui.CheckRollbackTerminals

// confirmPreviewKey marks a preview that the user confirms before the install.
type confirmPreviewKey struct{}

func printProviderChoices(out io.Writer, choices []agentapi.ProviderChoice) {
	for _, choice := range choices {
		names := make([]string, 0, len(choice.Channels))
		for _, ch := range choice.Channels {
			names = append(names, ch.Name)
		}
		fmt.Fprintf(out, "In a terminal, install asks which channel to use for %s (%s). This plan uses %s.\n", terminalText(choice.Name), terminalText(strings.Join(names, ", ")), terminalText(choice.Default))
	}
}

// asksForProviders leaves out runs whose config file DevEx can't save an answer
// in: the next run would ask the same again.
func asksForProviders(settings config.CrossPlatformSettings) bool {
	_, readNext := channels.ChoicesPath(settings.HomeDir)
	return readNext && interaction.IsInteractiveMode()
}

// Rebuild from the original request after each answer. A different option
// can introduce new dependencies or drop ones we have already asked about.
func selectInstallProviders(ctx context.Context, cmd *cobra.Command, settings config.CrossPlatformSettings, dryRun bool, provider pluginBootstrapProvider, request agentapi.PlanRequest) (agentapi.SelectionResult, bool, error) {
	ask := !dryRun && cmd != nil && asksForProviders(settings) && installHasTerminal(cmd)
	if !ask {
		selection, err := agentapi.SelectApplicationsWithWarnings(ctx, settings, request)
		if err == nil && !dryRun {
			err = selection.Homebrew.Refusal()
		}
		return selection, err == nil, err
	}
	checkedSave := false
	homebrewAgreed := false
	for {
		selection, conflicts, err := agentapi.PendingSelection(ctx, settings, request)
		if err != nil {
			return selection, false, err
		}
		var choices []agentapi.ProviderChoice
		if len(conflicts) == 0 {
			choices = agentapi.OpenProviderChoices(ctx, withoutDeclined(selection), request)
		}
		app, open := agentapi.OpenBackend(selection.Apps)
		if !checkedSave && (len(conflicts) > 0 || len(choices) > 0 || open) {
			if err := agentapi.CheckChoiceSave(ctx, settings); err != nil {
				return selection, false, err
			}
			checkedSave = true
		}
		if len(conflicts) > 0 {
			var ok bool
			request, ok, err = answerConflict(ctx, cmd, settings, request, selection, conflicts[0])
			if !ok {
				return selection, false, providerCancellation(cmd, err)
			}
			continue
		}
		// The channel comes first, because it decides what a backend changes.
		if err := ctx.Err(); err != nil {
			return selection, false, err
		}
		if len(choices) > 0 {
			answer, err := askProvider(ctx, cmd, choices[0])
			if err != nil || answer == "" {
				return selection, false, providerCancellation(cmd, err)
			}
			if request.AppChannels == nil {
				request.AppChannels = make(map[string]string)
			}
			request.AppChannels[choices[0].Name] = answer
			continue
		}
		if open {
			backend, err := askBackend(ctx, cmd, app)
			if err != nil || backend == "" {
				return selection, false, providerCancellation(cmd, err)
			}
			if backend == types.BackendNone {
				fmt.Fprintf(cmd.OutOrStdout(), "%s won't be installed. To install it later, run 'devex install docker'.\n", terminalText(app.Name))
				delete(request.AppChannels, app.Name) // Nothing to save for it.
			}
			request.Backends = map[string]string{app.Name: backend}
			continue
		}
		if need := selection.Homebrew; len(need.Apps) > 0 && !homebrewAgreed {
			answer, err := askHomebrew(ctx, cmd.InOrStdin(), cmd.OutOrStdout(), need)
			if err != nil || answer == "" {
				return selection, false, providerCancellation(cmd, err)
			}
			if homebrewAgreed = answer == "yes"; !homebrewAgreed {
				reportWithoutHomebrew(cmd.OutOrStdout(), selection)
				request.WithoutHomebrew = true
			}
			continue
		}
		if len(request.AppChannels)+len(request.Choices)+len(chosenBackends(selection.Apps, request)) == 0 {
			selection = withoutDeclined(selection)
			return selection, len(selection.Apps) > 0, nil
		}
		return confirmProviderPlan(ctx, cmd, selection, request, provider)
	}
}

func providerLabel(ch agentapi.PlanChannel, defaultChannel string) string {
	var tags []string
	if ch.Official {
		tags = append(tags, "official")
	}
	if ch.Name == defaultChannel {
		tags = append(tags, "default")
	}
	label := terminalText(ch.Name)
	if len(tags) > 0 {
		label += " (" + strings.Join(tags, ", ") + ")"
	}
	return label
}

func askProvider(ctx context.Context, cmd *cobra.Command, choice agentapi.ProviderChoice) (string, error) {
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "Choose a channel for %s (required by %s):\n", terminalText(choice.Name), terminalText(strings.Join(choice.RequiredBy, ", ")))
	for i, ch := range choice.Channels {
		label := providerLabel(ch, choice.Default)
		fmt.Fprintf(out, "  %d. %s\n", i+1, label)
	}
	for {
		fmt.Fprintf(out, "Channel [Enter for %s, q to cancel]: ", terminalText(choice.Default))
		answer, err := readLine(ctx, cmd.InOrStdin())
		if errors.Is(err, io.EOF) || strings.EqualFold(answer, "q") {
			return "", ctx.Err()
		}
		if err != nil {
			return "", err
		}
		if answer == "" {
			return choice.Default, nil
		}
		if index, err := strconv.Atoi(answer); err == nil && index > 0 && index <= len(choice.Channels) {
			return choice.Channels[index-1].Name, nil
		}
		fmt.Fprintf(out, "Enter a number from 1 to %d.\n", len(choice.Channels))
	}
}

func providerCancellation(cmd *cobra.Command, err error) error {
	if err == nil {
		fmt.Fprintln(cmd.OutOrStdout(), "Installation cancelled. Nothing was changed.")
	}
	return err
}

func confirmProviderPlan(ctx context.Context, cmd *cobra.Command, selection agentapi.SelectionResult, request agentapi.PlanRequest, provider pluginBootstrapProvider) (agentapi.SelectionResult, bool, error) {
	out := cmd.OutOrStdout()
	preview := context.WithValue(ctx, confirmPreviewKey{}, true)
	if request.RefuseChannelSwitch {
		preview = context.WithValue(preview, rollbackPreviewKey{}, true)
	}
	// Apps left for another terminal or for Docker are part of the plan: the
	// install itself does the rest and reports them again.
	if err := executeSelection(preview, trace.SpanFromContext(ctx), withoutDeclined(selection), request.RefuseChannelSwitch, true, request.Repo, out, provider, nil); err != nil && !errors.Is(err, tui.ErrPendingInstalls) {
		return selection, false, err
	}
	selection.Warnings = nil // already printed by the preview
	path, _ := channels.ChoicesPath(selection.Settings.HomeDir)
	save := previewChoices(out, selection, request, path)
	yes, err := Confirm(ctx, cmd.InOrStdin(), out, "Install this plan? [y/N] ")
	if ctx.Err() != nil {
		return selection, false, ctx.Err()
	}
	if err != nil || !yes {
		return selection, false, providerCancellation(cmd, err)
	}
	if err := savePlanChoices(ctx, out, selection, request, path, save, nil); err != nil {
		return selection, false, fmt.Errorf("save dependency channels and conflict choices to %s: %w", path, err)
	}
	return withoutDeclined(selection), true, nil
}
