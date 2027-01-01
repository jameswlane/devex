package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// askHomebrew says what Homebrew is and changes, and returns "yes", "no", or ""
// when the user cancels everything.
func askHomebrew(ctx context.Context, in io.Reader, out io.Writer, need agentapi.HomebrewNeed) (string, error) {
	names := make([]string, len(need.Apps))
	for i, name := range need.Apps {
		names[i] = terminalText(name)
	}
	apps := strings.Join(names, ", ")
	if !need.Planned {
		fmt.Fprintf(out, "These need Homebrew: %s. DevEx can't install it here: %s.\n", apps, terminalText(need.Problem))
		return "no", nil
	}
	fmt.Fprintf(out, "Homebrew isn't installed. These need it: %s.\n\n", apps)
	for _, fact := range homebrew.Facts() {
		for line, text := range wrapWords(fact.Text, 62) {
			title := ""
			if line == 0 {
				title = fact.Title
			}
			fmt.Fprintf(out, "  %-11s %s\n", title, text)
		}
	}
	fmt.Fprintln(out, "\nWithout Homebrew, DevEx leaves these out and installs the rest.")
	for {
		fmt.Fprint(out, "Install Homebrew? [y/n, q to cancel] ")
		answer, err := readLine(ctx, in)
		switch answer = strings.ToLower(strings.TrimSpace(answer)); {
		case errors.Is(err, io.EOF), answer == "q":
			return "", ctx.Err()
		case err != nil:
			return "", err
		case answer == "y" || answer == "yes":
			return "yes", nil
		case answer == "n" || answer == "no":
			return "no", nil
		}
		fmt.Fprintln(out, "Enter y or n.")
	}
}

// reportWithoutHomebrew names what a run leaves out without Homebrew.
func reportWithoutHomebrew(out io.Writer, selection agentapi.SelectionResult) {
	_, dropped := selection.WithoutHomebrew()
	fmt.Fprintf(out, "Not installed without Homebrew: %s.\n", terminalText(strings.Join(dropped, ", ")))
	if selection.Homebrew.Planned {
		fmt.Fprintln(out, "To install them later, run the same command again.")
	}
}

// requireSetupHomebrew stops an automated setup whose applications or Git host
// need a Homebrew that isn't there and that the list doesn't name. A dry run
// only says so.
func requireSetupHomebrew(selection *agentapi.SelectionResult, hostApps []types.CrossPlatformApp, repo types.Repository, dryRun bool) error {
	named := len(selection.Homebrew.Apps) == 0 && slices.ContainsFunc(selection.Apps, func(app types.CrossPlatformApp) bool { return homebrew.IsApp(app.Name) })
	if named {
		return nil
	}
	need := agentapi.HomebrewNeedOf(slices.Concat(selection.Apps, hostApps), repo)
	if err := need.Refusal(); err != nil && (!dryRun || !need.Planned) {
		return err
	}
	if len(need.Apps) > len(selection.Homebrew.Apps) {
		selection.Warnings = append(slices.DeleteFunc(slices.Clone(selection.Warnings), func(warning string) bool {
			return len(selection.Homebrew.Apps) > 0 && warning == selection.Homebrew.Warning()
		}), need.Warning())
	}
	return nil
}

// requireTemplateHomebrew stops a template that needs a Homebrew that isn't
// there, unless the template itself installs it first. A dry run only says so.
func requireTemplateHomebrew(out io.Writer, declared []templates.TemplateStepSpec, planned []templates.PlannedStep, dryRun bool) error {
	if homebrew.Present() {
		return nil
	}
	need := agentapi.HomebrewNeed{Problem: homebrew.Problem()}
	need.Planned = need.Problem == ""
	installs := func(step templates.PlannedStep) bool {
		// A step that only asks or removes needs no Homebrew and adds none.
		return slices.Contains([]string{"", sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade}, step.Request.Command) ||
			step.App != nil && step.App.InstallMethod == types.InstallMethodPlugin
	}
	own := ""
	for _, step := range planned {
		if step.Type == templates.StepTypeApp && step.App != nil && homebrew.IsApp(step.App.Name) && installs(step) && step.Request.Command != sdk.CommandUpgrade &&
			slices.ContainsFunc(declared, func(spec templates.TemplateStepSpec) bool { return spec.ID == step.ID }) {
			own = step.ID
		}
	}
	if own != "" && need.Problem != "" {
		need.Apps = []string{"step " + own}
	}
	for _, step := range planned {
		if !installs(step) || own != "" && templates.WaitsFor(planned, step.ID, own) {
			continue
		}
		switch {
		case step.App == nil && templates.StepProvider(step) == "brew":
			need.Apps = append(need.Apps, "step "+step.ID)
		case step.Type == templates.StepTypeApp && step.App != nil && step.App.InstallMethod == "brew":
			need.Apps = append(need.Apps, step.App.Name)
		}
	}
	if err := need.Refusal(); err != nil && !dryRun {
		return err
	} else if err != nil {
		fmt.Fprintln(out, "This template would stop here: "+terminalText(err.Error()))
	}
	return nil
}
