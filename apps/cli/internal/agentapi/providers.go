package agentapi

import (
	"context"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

func (r PlanRequest) dependencyPreferences() channels.Preferences {
	prefs := planChannelPreferences(r).WithoutExplicitChannel()
	if len(r.AppChannels) > 0 && prefs.AppChannels == nil {
		prefs.AppChannels = make(map[string]string, len(r.AppChannels))
	}
	for name, channel := range r.AppChannels {
		if ch := strings.TrimSpace(channel); ch != "" {
			prefs.AppChannels[normalizeInstallLookup(name)] = ch
		}
	}
	return prefs
}

// ProviderChoice describes a missing prerequisite whose channel is still open.
type ProviderChoice struct {
	Name       string
	RequiredBy []string
	Channels   []PlanChannel
	Default    string
}

// OpenProviderChoices follows plan order. The catalog option is the one used
// to look up command aliases, even when the answer selected a different one.
func OpenProviderChoices(ctx context.Context, selection SelectionResult, r PlanRequest) []ProviderChoice {
	prefs := r.dependencyPreferences()
	var choices []ProviderChoice
	for _, app := range selection.Apps {
		if selection.requested[normalizeInstallLookup(app.Name)] {
			continue
		}
		available := availablePlanChannels(app)
		if len(available) < 2 || !r.openProvider(ctx, app, prefs) {
			continue
		}
		choices = append(choices, ProviderChoice{
			Name: app.Name, RequiredBy: requiredBy(selection.Apps, app.Name),
			Channels: available, Default: app.SelectedChannel(),
		})
	}
	return choices
}

func (r PlanRequest) openProvider(ctx context.Context, app types.CrossPlatformApp, prefs channels.Preferences) bool {
	app.SelectedOptionID = ""
	if _, _, ok := channels.ConfiguredChannel(app, prefs); ok {
		return false
	}
	if r.RecordedChannel != nil && strings.TrimSpace(r.RecordedChannel(app)) != "" {
		return false
	}
	// Sandbox prerequisites can be included even when already present.
	return channels.InstalledChannelForApp(r.Repo, app) == "" && !dependencyPresent(ctx, r.Repo, app, app.Name)
}

func requiredBy(apps []types.CrossPlatformApp, name string) []string {
	var names []string
	for _, app := range apps {
		if app.Name == name {
			continue
		}
		if slices.Contains(app.DependencyApps, name) || slices.ContainsFunc(app.SelectedOption().SandboxPrerequisites, func(dep string) bool {
			return normalizeInstallLookup(dep) == normalizeInstallLookup(name)
		}) {
			names = append(names, app.Name)
		}
	}
	return names
}
