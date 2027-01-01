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
	_, dropped := selection.Homebrew.WithoutHomebrew(selection.Apps)
	fmt.Fprintf(out, "Not installed without Homebrew: %s.\n", terminalText(strings.Join(dropped, ", ")))
	if selection.Homebrew.Planned {
		fmt.Fprintln(out, "To install them later, run the same command again.")
	}
}

// requireTemplateHomebrew stops a template that needs a Homebrew that isn't
// there, unless the template itself has a step for it. A dry run only says so.
func requireTemplateHomebrew(out io.Writer, declared []templates.TemplateStepSpec, planned []templates.PlannedStep, dryRun bool) error {
	if homebrew.Present() {
		return nil
	}
	need := agentapi.HomebrewNeed{Problem: homebrew.Problem()}
	need.Planned = need.Problem == ""
	for _, step := range planned {
		if step.Type != templates.StepTypeApp || step.App == nil {
			continue
		}
		if step.App.Name == homebrew.App && slices.ContainsFunc(declared, func(spec templates.TemplateStepSpec) bool { return spec.ID == step.ID }) {
			return nil
		}
		if step.App.InstallMethod == "brew" {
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
