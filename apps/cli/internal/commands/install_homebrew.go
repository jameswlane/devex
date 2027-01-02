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

// askPrerequisite explains the extra installation, and returns "yes", "no", or ""
// when the user cancels everything.
func askPrerequisite(ctx context.Context, in io.Reader, out io.Writer, need agentapi.Prerequisite) (string, error) {
	names := make([]string, len(need.Apps))
	for i, name := range need.Apps {
		names[i] = terminalText(name)
	}
	name := terminalText(need.Name)
	apps := strings.Join(names, ", ")
	if !need.Planned {
		fmt.Fprintf(out, "These need %s: %s. DevEx can't install it here: %s.\n", name, apps, terminalText(need.Problem))
		return "no", nil
	}
	fmt.Fprintf(out, "%s isn't installed. These need it: %s.\n\n", name, apps)
	for _, fact := range need.Facts() {
		for line, text := range wrapWords(terminalText(fact.Text), 62) {
			title := ""
			if line == 0 {
				title = fact.Title
			}
			fmt.Fprintf(out, "  %-11s %s\n", title, text)
		}
	}
	fmt.Fprintf(out, "\nWithout %s, DevEx leaves these out and installs the rest.\n", name)
	for {
		fmt.Fprintf(out, "Install %s? [y/n, q to cancel] ", name)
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

func reportDeclined(out io.Writer, selection agentapi.SelectionResult, need agentapi.Prerequisite) {
	_, dropped := need.Without(selection.Apps, selection.Requested)
	fmt.Fprintf(out, "Not installed without %s: %s.\n", terminalText(need.Name), terminalText(strings.Join(dropped, ", ")))
	if need.Planned {
		fmt.Fprintln(out, "To install them later, run the same command again.")
	}
}

// requireSetupPrerequisites includes the Git host's requirements in the
// automated setup check and dry-run explanation.
func requireSetupPrerequisites(selection *agentapi.SelectionResult, hostApps []types.CrossPlatformApp, repo types.Repository, dryRun bool) error {
	for _, need := range agentapi.Prerequisites(slices.Concat(selection.Apps, hostApps), repo, selection.Requested) {
		if err := need.Refusal(); err != nil && (!dryRun || !need.Planned) {
			return err
		}
		selection.Warnings = slices.DeleteFunc(selection.Warnings, func(warning string) bool {
			return slices.ContainsFunc(selection.Prerequisites, func(old agentapi.Prerequisite) bool { return old.Name == need.Name && old.Warning() == warning })
		})
		selection.Warnings = append(selection.Warnings, need.Warning())
	}
	return nil
}

// Templates cannot ask about implicit prerequisites. A dry run only explains
// what would stop the template.
func requireTemplatePrerequisites(out io.Writer, planned []templates.PlannedStep, dryRun bool) error {
	needs := []agentapi.Prerequisite{templateHomebrew(planned)}
	for _, step := range planned {
		if !step.Implicit || step.App == nil || step.App.ThirdPartyRepository == nil || step.App.InstallMethod == types.InstallMethodConfig || !templateInstalls(step) {
			continue
		}
		need := agentapi.Prerequisite{Name: step.App.Name, Explanation: step.App.ThirdPartyRepository.Explanation, Planned: true}
		for _, user := range planned {
			if slices.Contains(user.DependsOn, step.ID) {
				need.Apps = append(need.Apps, templateUser(user))
			}
		}
		needs = append(needs, need)
	}
	for _, need := range needs {
		if err := need.Refusal(); err != nil {
			if !dryRun {
				return err
			}
			fmt.Fprintln(out, "This template would stop here: "+terminalText(err.Error()))
		}
	}
	return nil
}

func templateUser(step templates.PlannedStep) string {
	if step.App != nil {
		return step.App.Name
	}
	return "step " + step.ID
}

func templateInstalls(step templates.PlannedStep) bool {
	return slices.Contains([]string{"", sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade}, step.Request.Command)
}

func templateHomebrew(planned []templates.PlannedStep) agentapi.Prerequisite {
	if homebrew.Present() {
		return agentapi.Prerequisite{}
	}
	need := agentapi.Prerequisite{Name: homebrew.App, Problem: homebrew.Problem()}
	need.Planned = need.Problem == ""
	own, added := "", ""
	for _, step := range planned {
		switch {
		case step.App == nil || !homebrew.IsApp(step.App.Name) || !templateInstalls(step) || step.Request.Command == sdk.CommandUpgrade:
		case step.Implicit:
			added = step.ID
		default:
			own = step.ID
		}
	}
	if own != "" && need.Problem != "" {
		need.Apps = []string{"step " + own}
	}
	for _, step := range planned {
		if !templateInstalls(step) || own != "" && templates.WaitsFor(planned, step.ID, own) {
			continue
		}
		// What declares Homebrew as its dependency needs it from any provider.
		if templates.StepProvider(step) != "brew" && (added == "" || !slices.Contains(step.DependsOn, added)) {
			continue
		}
		need.Apps = append(need.Apps, templateUser(step))
	}
	if added != "" && len(need.Apps) == 0 {
		need.Apps = []string{"step " + added}
	}
	return need
}
