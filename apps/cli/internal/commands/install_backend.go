package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var dockerBackends = dockerdesktop.Backends

// askBackend explains how Docker Desktop can run containers on this PC and
// returns the chosen backend, types.BackendNone for "don't install it", or ""
// when the user cancels everything.
func askBackend(ctx context.Context, cmd *cobra.Command, app types.CrossPlatformApp) (string, error) {
	out := cmd.OutOrStdout()
	backends := dockerBackends(ctx, app.SelectedOption().Provider)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(backends) == 0 {
		fmt.Fprintln(out, dockerdesktop.NoBackend)
		return types.BackendNone, nil
	}
	fmt.Fprintf(out, "%s\n\n", dockerdesktop.BackendQuestion)
	var numbers []string
	for i, backend := range backends {
		effect := backend.Effect
		if i == 0 {
			effect = "Recommended. " + effect
		}
		numbers = append(numbers, strconv.Itoa(i+1))
		for line, text := range wrapWords(effect, 62) {
			if line == 0 {
				fmt.Fprintf(out, "  %d. %-11s %s\n", i+1, backend.Title, text)
			} else {
				fmt.Fprintf(out, "  %14s %s\n", "", text)
			}
		}
	}
	fmt.Fprint(out, "\n  n. Don't install Docker\n\n")
	prompt := fmt.Sprintf("Which one? [%s/n, q to cancel] ", strings.Join(numbers, "/"))
	for {
		fmt.Fprint(out, prompt)
		answer, err := readLine(ctx, cmd.InOrStdin())
		answer = strings.ToLower(strings.TrimSpace(answer))
		switch {
		case errors.Is(err, io.EOF), answer == "q":
			return "", ctx.Err()
		case err != nil:
			return "", err
		case answer == "n" || answer == "no":
			return types.BackendNone, nil
		}
		if i := slices.Index(numbers, answer); i >= 0 {
			return backends[i].Name, nil
		}
		fmt.Fprintf(out, "Enter %s or n.\n", strings.Join(numbers, ", "))
	}
}

// wrapWords breaks text into lines of at most width characters.
func wrapWords(text string, width int) []string {
	var lines []string
	line := ""
	for _, word := range strings.Fields(text) {
		if line != "" && len(line)+1+len(word) > width {
			lines = append(lines, line)
			line = ""
		}
		line = strings.TrimSpace(line + " " + word)
	}
	return append(lines, line)
}

// chosenBackends returns the applications whose backend this run asked for and
// saves. "Don't install" is not a setting.
func chosenBackends(apps []types.CrossPlatformApp, request agentapi.PlanRequest) []types.CrossPlatformApp {
	var chosen []types.CrossPlatformApp
	for _, app := range apps {
		if backend := request.Backends[app.Name]; backend != "" && backend != types.BackendNone {
			chosen = append(chosen, app)
		}
	}
	return chosen
}

// withoutDeclined leaves out the Docker Desktop that the user chose not to
// install. Its containers stay in the plan, which reports that they wait.
func withoutDeclined(selection agentapi.SelectionResult) agentapi.SelectionResult {
	selection.Apps = slices.DeleteFunc(slices.Clone(selection.Apps), func(app types.CrossPlatformApp) bool {
		return app.Backend == types.BackendNone
	})
	return selection
}
