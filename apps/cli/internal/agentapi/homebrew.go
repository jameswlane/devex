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

// Prerequisite is an extra installation that needs a separate decision.
type Prerequisite struct {
	Name        string
	Apps        []string
	Planned     bool
	Problem     string
	Explanation string
}

// Prerequisites lists implicit additions that need consent.
func Prerequisites(apps []types.CrossPlatformApp, repo types.Repository, requested func(string) bool) []Prerequisite {
	var needs []Prerequisite
	if !requested(homebrew.App) {
		if brew := HomebrewNeedOf(apps, repo); len(brew.Apps) > 0 {
			needs = append(needs, brew)
		}
	}
	var dependencies map[string][]string
	for _, app := range apps {
		repository := app.ThirdPartyRepository
		if repository == nil || requested(app.Name) || app.SelectedOption().Provider == types.InstallMethodConfig {
			continue
		}
		if dependencies == nil {
			dependencies = types.InRunDependencies(apps)
		}
		need := Prerequisite{Name: app.Name, Planned: true, Explanation: repository.Explanation}
		for _, other := range apps {
			if slices.Contains(dependencies[other.Name], app.Name) {
				need.Apps = append(need.Apps, other.Name)
			}
		}
		if len(need.Apps) > 0 {
			needs = append(needs, need)
		}
	}
	return needs
}

func (n Prerequisite) Facts() []homebrew.Fact {
	if homebrew.IsApp(n.Name) {
		return homebrew.Facts()
	}
	return []homebrew.Fact{{Title: "What it is", Text: n.Explanation}}
}

// needsHomebrew reports whether app, which depends on Homebrew, can only be
// installed once Homebrew is, and Homebrew can be. What this computer has
// doesn't count for a fresh system.
func needsHomebrew(request PlanRequest, app types.CrossPlatformApp) bool {
	if homebrew.Problem() != "" {
		return false
	}
	return request.FreshSystem || !homebrew.Present() && !KeptWithoutHomebrew(request.Repo, app)
}

// KeptWithoutHomebrew reports whether an install leaves app, which needs
// Homebrew, as it is: its program is there. It decides as the install does, so
// a copy from another channel doesn't count: that is removed first. With
// --rollback-on-failure, an install leaves nothing out.
func KeptWithoutHomebrew(repo types.Repository, app types.CrossPlatformApp) bool {
	if viper.GetBool("rollback-on-failure") || !tui.BinaryPresent(app.SelectedOption()) {
		return false
	}
	return repo == nil || !tui.InstallUnfinished(repo, app) && channels.CheckRefusedChannelSwitch(repo, app) == nil
}

// HomebrewNeedOf looks for planned applications that need Homebrew, when it
// isn't there: those it installs, and those that name it as a dependency. Where
// DevEx can't install Homebrew, such a dependency is left out of the plan, as
// any other is that has no installer for the system.
func HomebrewNeedOf(apps []types.CrossPlatformApp, repo types.Repository) Prerequisite {
	need := Prerequisite{Name: homebrew.App}
	dependencies := types.InRunDependencies(apps)
	needs := func(app types.CrossPlatformApp) bool {
		return app.SelectedOption().Provider == "brew" || slices.ContainsFunc(dependencies[app.Name], homebrew.IsApp)
	}
	if !slices.ContainsFunc(apps, needs) || homebrew.Present() {
		return need
	}
	for _, app := range apps {
		if homebrew.IsApp(app.Name) {
			need.Planned = true
		} else if needs(app) && !KeptWithoutHomebrew(repo, app) {
			need.Apps = append(need.Apps, app.Name)
		}
	}
	if len(need.Apps) == 0 {
		return Prerequisite{}
	}
	if !need.Planned {
		if need.Problem = homebrew.Problem(); need.Problem == "" {
			need.Problem = "this catalog has no installer for it on this system"
		}
	}
	return need
}

// Without returns the applications that are left when this prerequisite isn't
// installed, and the names of those that go with it: the ones that need it, and
// the ones that need those. What only they needed isn't installed either.
// requested reports which applications were asked for themselves.
func (n Prerequisite) Without(apps []types.CrossPlatformApp, requested func(name string) bool) (kept []types.CrossPlatformApp, dropped []string) {
	drop := slices.Clone(n.Apps)
	dependencies := types.InRunDependencies(apps)
	names := map[string]string{}
	for _, app := range apps {
		names[normalizeInstallLookup(app.Name)] = app.Name
		if strings.EqualFold(app.Name, n.Name) {
			drop = append(drop, app.Name)
		}
	}
	for _, app := range apps {
		for _, name := range app.SelectedOption().SandboxPrerequisites {
			if planned := names[normalizeInstallLookup(name)]; planned != "" && planned != app.Name {
				dependencies[app.Name] = append(slices.Clone(dependencies[app.Name]), planned)
			}
		}
	}
	// An application that needs this prerequisite and isn't in n.Apps is there already.
	for _, app := range apps {
		dependencies[app.Name] = slices.DeleteFunc(slices.Clone(dependencies[app.Name]), func(name string) bool { return strings.EqualFold(name, n.Name) })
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
		} else if !strings.EqualFold(app.Name, n.Name) {
			dropped = append(dropped, app.Name)
		}
	}
	return withoutUnused(kept, drop, dependencies, requested), dropped
}

// withoutUnused leaves out of apps what only the gone applications needed.
func withoutUnused(apps []types.CrossPlatformApp, gone []string, dependencies map[string][]string, requested func(string) bool) []types.CrossPlatformApp {
	for {
		unused := slices.IndexFunc(apps, func(app types.CrossPlatformApp) bool {
			return !requested(app.Name) &&
				slices.ContainsFunc(gone, func(name string) bool { return slices.Contains(dependencies[name], app.Name) }) &&
				!slices.ContainsFunc(apps, func(other types.CrossPlatformApp) bool { return slices.Contains(dependencies[other.Name], app.Name) })
		})
		if unused < 0 {
			return apps
		}
		gone = append(gone, apps[unused].Name)
		apps = slices.Delete(apps, unused, unused+1)
	}
}

// Warning describes the extra installation in a dry run.
func (n Prerequisite) Warning() string {
	return strings.TrimSpace(fmt.Sprintf("%s isn't installed, and this plan needs it for %s. In a terminal, DevEx says what %s changes and asks before it installs it. %s", n.Name, nameList(n.Apps), n.Name, n.Explanation))
}

// Refusal stops an unattended run before it makes any changes.
func (n Prerequisite) Refusal() error {
	switch {
	case len(n.Apps) == 0:
		return nil
	case n.Planned:
		advice := ". " + n.Explanation
		if homebrew.IsApp(n.Name) {
			advice = ", or as " + homebrew.Website + " describes"
		}
		return fmt.Errorf("%s isn't installed, and this plan needs it for %s, so nothing was changed. Install it first with 'devex install %s'%s", n.Name, nameList(n.Apps), strings.ToLower(n.Name), advice)
	}
	needs, them, have := "needs", "it", "it has"
	if len(n.Apps) > 1 {
		needs, them, have = "need", "them", "they have"
	}
	return fmt.Errorf("%s %s Homebrew, which isn't installed: %s. Leave %s out, or choose another channel with --channel if %s one", nameList(n.Apps), needs, n.Problem, them, have)
}

func nameList(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}
