// Package tryrun plans and checks an installation in a fresh Linux home.
// Only the host chooses the steps and their identities.
package tryrun

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/trybox"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	Program    = trybox.Dir + "/devex"
	Input      = trybox.Dir + "/plan.json"
	Output     = trybox.OutDir + "/results.jsonl"
	MaxResults = 4 << 20
	Install    = "install"
	File       = "file"
	Pre        = "pre"
	Post       = "post"
	Script     = "script"
	Services   = "services"
	Shell      = "shell"
	Zsh        = "oh-my-zsh"
	Git        = "git"
	Agents     = "agents"
)

type Spec struct {
	RunID    string
	Image    trybox.Image
	Apps     []Application
	Setup    setup.LocalSetup
	Plugins  map[string]map[string]any
	Security *security.SecurityConfig
	Steps    []Step
}

type Step struct {
	ID        string
	Group     string
	Kind      string
	Index     int
	Skip      string
	Unchecked bool
}

func (s *Spec) add(group, kind string, index int, reason string) {
	s.Steps = append(s.Steps, Step{ID: fmt.Sprintf("%s/%d/%s", kind, index, group), Group: group, Kind: kind, Index: index, Skip: reason})
}

// Application includes only the chosen definition. Other options retain
// just enough information to repeat platform selection in a stand-in.
type Application struct {
	App          types.CrossPlatformApp
	Options      []types.InstallOption
	Dependencies []string
}

func application(a types.CrossPlatformApp, opt types.InstallOption) Application {
	options := make([]types.InstallOption, len(a.Install))
	for i, o := range a.Install {
		options[i] = types.InstallOption{Provider: o.Provider, ID: o.ID, Platforms: o.Platforms}
	}
	a.Install = []types.InstallOption{opt}
	a.Hooks = types.Hooks{}
	a.ConfigFiles = nil
	a.Themes = nil
	a.SetupHint = ""
	a.Description = ""
	a.Verify = opt.Verify
	return Application{App: a, Options: options, Dependencies: a.DependencyApps}
}

func (a Application) difference() string {
	candidate := a.App
	candidate.Install = a.Options
	actual := candidate.SelectedOption()
	expected := a.App.Install[0]
	if actual.OptionID() == expected.OptionID() && actual.Provider == expected.Provider && slices.Equal(actual.Platforms, expected.Platforms) {
		return ""
	}
	describe := func(o types.InstallOption) string {
		if o.Provider == "" {
			return "no matching option"
		}
		name := o.OptionID()
		if actual.OptionID() == expected.OptionID() {
			name += " (" + strings.Join(o.Platforms, ", ") + ")"
		}
		return name
	}
	return "this computer would use " + describe(expected) + ", the container " + describe(actual)
}

// Ready repeats selection before any installer runs. DependencyApps is
// transient and is deliberately omitted by CrossPlatformApp's JSON encoding.
func (s Spec) Ready() ([]types.CrossPlatformApp, map[string]string) {
	apps := make([]types.CrossPlatformApp, 0, len(s.Apps))
	omitted := map[string]string{}
	for _, a := range s.Apps {
		app := a.App
		app.DependencyApps = a.Dependencies
		if reason := a.difference(); reason != "" {
			omitted[app.Name] = reason
		}
		apps = append(apps, app)
	}
	blockDependents(apps, omitted)
	return slices.DeleteFunc(apps, func(a types.CrossPlatformApp) bool { return omitted[a.Name] != "" }), omitted
}

func blockDependents(apps []types.CrossPlatformApp, omitted map[string]string) {
	dependencies := types.InRunDependencies(apps)
	for changed := true; changed; {
		changed = false
		for _, app := range apps {
			if omitted[app.Name] != "" {
				continue
			}
			for _, dep := range dependencies[app.Name] {
				if omitted[dep] != "" {
					omitted[app.Name] = "requires " + dep + ", which can't be tried"
					changed = true
					break
				}
			}
		}
	}
}
