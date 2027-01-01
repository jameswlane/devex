package agentapi

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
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
func needsHomebrew(repo types.Repository, app types.CrossPlatformApp) bool {
	return app.SelectedOption().Provider == "brew" && !homebrew.Present() && homebrew.Problem() == "" && !KeptWithoutHomebrew(repo, app)
}

// KeptWithoutHomebrew reports whether an install leaves app, which comes from
// Homebrew, as it is: its program is there. It decides as the install does, so
// a copy from another channel doesn't count: that is removed first. With
// --rollback-on-failure, an install leaves nothing out.
func KeptWithoutHomebrew(repo types.Repository, app types.CrossPlatformApp) bool {
	if viper.GetBool("rollback-on-failure") || !tui.BinaryPresent(app.SelectedOption()) {
		return false
	}
	return repo == nil || !tui.InstallUnfinished(repo, app) && channels.CheckRefusedChannelSwitch(repo, app) == nil
}

// HomebrewNeedOf looks for planned applications that Homebrew installs, when it
// isn't there.
func HomebrewNeedOf(apps []types.CrossPlatformApp, repo types.Repository) HomebrewNeed {
	var need HomebrewNeed
	if !slices.ContainsFunc(apps, func(app types.CrossPlatformApp) bool { return app.SelectedOption().Provider == "brew" }) || homebrew.Present() {
		return need
	}
	for _, app := range apps {
		if homebrew.IsApp(app.Name) {
			need.Planned = true
		} else if app.SelectedOption().Provider == "brew" && !KeptWithoutHomebrew(repo, app) {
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
// the ones that need those. What only they needed isn't installed either.
// requested reports which applications were asked for themselves.
func (n HomebrewNeed) WithoutHomebrew(apps []types.CrossPlatformApp, requested func(name string) bool) (kept []types.CrossPlatformApp, dropped []string) {
	drop := slices.Clone(n.Apps)
	dependencies := types.InRunDependencies(apps)
	for _, app := range apps {
		if homebrew.IsApp(app.Name) {
			drop = append(drop, app.Name)
		}
	}
	// An application from Homebrew that isn't in n.Apps is there already.
	for _, app := range apps {
		if app.SelectedOption().Provider == "brew" {
			dependencies[app.Name] = slices.DeleteFunc(slices.Clone(dependencies[app.Name]), homebrew.IsApp)
		}
	}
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
		} else if !homebrew.IsApp(app.Name) {
			dropped = append(dropped, app.Name)
		}
	}
	return withoutUnused(apps, kept, drop, dependencies, requested), dropped
}

// withoutUnused leaves out of apps what only the gone applications of the plan
// needed.
func withoutUnused(planned, apps []types.CrossPlatformApp, gone []string, dependencies map[string][]string, requested func(string) bool) []types.CrossPlatformApp {
	needs := func(app types.CrossPlatformApp, name string) bool {
		return slices.Contains(dependencies[app.Name], name) ||
			slices.ContainsFunc(app.SelectedOption().SandboxPrerequisites, func(other string) bool { return normalizeInstallLookup(other) == normalizeInstallLookup(name) })
	}
	for {
		unused := slices.IndexFunc(apps, func(app types.CrossPlatformApp) bool {
			return !requested(app.Name) &&
				slices.ContainsFunc(planned, func(other types.CrossPlatformApp) bool {
					return slices.Contains(gone, other.Name) && needs(other, app.Name)
				}) &&
				!slices.ContainsFunc(apps, func(other types.CrossPlatformApp) bool { return needs(other, app.Name) })
		})
		if unused < 0 {
			return apps
		}
		gone = append(gone, apps[unused].Name)
		apps = slices.Delete(apps, unused, unused+1)
	}
}

// Warning says for a dry run that the plan installs Homebrew too.
func (n HomebrewNeed) Warning() string {
	return fmt.Sprintf("Homebrew isn't installed, and this plan needs it for %s. In a terminal, DevEx says what Homebrew changes and asks before it installs it.", nameList(n.Apps))
}

// Refusal is the error of a run that needs Homebrew and can't ask, or nil.
func (n HomebrewNeed) Refusal() error {
	switch {
	case len(n.Apps) == 0:
		return nil
	case n.Planned:
		return fmt.Errorf("Homebrew isn't installed, and this plan needs it for %s, so nothing was changed. Install it first with 'devex install homebrew', or as %s describes", nameList(n.Apps), homebrew.Website) //nolint:staticcheck // Starts with a name.
	}
	return fmt.Errorf("%s needs Homebrew, which isn't installed: %s. Leave it out, or choose another channel with --channel", nameList(n.Apps), n.Problem)
}

func nameList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
