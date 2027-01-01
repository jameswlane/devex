package agentapi

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// HomebrewNeed is what a plan needs of a Homebrew that isn't there.
type HomebrewNeed struct {
	// Apps are the planned applications that come from Homebrew.
	Apps []string
	// Planned is set when the plan installs Homebrew first. Otherwise Problem
	// says why it can't.
	Planned bool
	Problem string
}

// needsHomebrew reports whether app can only be installed once Homebrew is.
func needsHomebrew(ctx context.Context, repo types.Repository, app types.CrossPlatformApp) bool {
	return app.SelectedOption().Provider == "brew" && !homebrew.Present() && homebrew.Problem() == "" &&
		!dependencyPresent(ctx, repo, app, app.Name)
}

// HomebrewNeedOf looks for planned applications that Homebrew installs, when it
// isn't there. present reports which of them this computer already has.
func HomebrewNeedOf(apps []types.CrossPlatformApp, present func(types.CrossPlatformApp) bool) HomebrewNeed {
	var need HomebrewNeed
	if !slices.ContainsFunc(apps, func(app types.CrossPlatformApp) bool { return app.SelectedOption().Provider == "brew" }) || homebrew.Present() {
		return need
	}
	for _, app := range apps {
		if app.Name == homebrew.App {
			need.Planned = true
		} else if app.SelectedOption().Provider == "brew" && !present(app) {
			need.Apps = append(need.Apps, app.Name)
		}
	}
	if len(need.Apps) == 0 {
		return HomebrewNeed{}
	}
	if !need.Planned {
		if need.Problem = homebrew.Problem(); need.Problem == "" {
			need.Problem = "this catalog has no installer for it on this system"
		}
	}
	return need
}

// WithoutHomebrew returns the applications that are left when Homebrew isn't
// installed, and the names of those that go with it: the ones that need it, and
// the ones that need those.
func (n HomebrewNeed) WithoutHomebrew(apps []types.CrossPlatformApp) (kept []types.CrossPlatformApp, dropped []string) {
	drop := append([]string{homebrew.App}, n.Apps...)
	dependencies := types.InRunDependencies(apps)
	for grew := true; grew; {
		grew = false
		for _, app := range apps {
			if !slices.Contains(drop, app.Name) && slices.ContainsFunc(dependencies[app.Name], func(name string) bool { return slices.Contains(drop, name) }) {
				drop = append(drop, app.Name)
				grew = true
			}
		}
	}
	for _, app := range apps {
		if !slices.Contains(drop, app.Name) {
			kept = append(kept, app)
		} else if app.Name != homebrew.App {
			dropped = append(dropped, app.Name)
		}
	}
	return kept, dropped
}

// Warning says for a plan that nobody was asked about that Homebrew is missing,
// or returns "".
func (n HomebrewNeed) Warning() string {
	switch {
	case len(n.Apps) == 0:
		return ""
	case n.Planned:
		return fmt.Sprintf("Homebrew isn't installed, and this plan needs it for %s. In a terminal, DevEx says what Homebrew changes and asks before it installs it.", nameList(n.Apps))
	}
	return n.Refusal().Error()
}

// Refusal is the error of a run that needs Homebrew and can't ask, or returns
// nil.
func (n HomebrewNeed) Refusal() error {
	if len(n.Apps) == 0 {
		return nil
	}
	if n.Planned {
		return fmt.Errorf("Homebrew isn't installed, and this plan needs it for %s, so nothing was changed. Install it with 'devex install homebrew' or as %s describes, or run this command in a terminal, where DevEx asks first", nameList(n.Apps), homebrew.Website) //nolint:staticcheck // Starts with a name.
	}
	return fmt.Errorf("%s needs Homebrew, which isn't installed: %s. Leave it out, or choose another channel with --channel", nameList(n.Apps), n.Problem)
}

func nameList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
