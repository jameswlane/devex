package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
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
