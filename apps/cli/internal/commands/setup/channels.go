package setup

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// resolvePlanApp is resolvePlanItem for callers that need only the app.
func (m *SetupModel) resolvePlanApp(app types.CrossPlatformApp) (types.CrossPlatformApp, error) {
	item := m.resolvePlanItem(app, planDependency)
	return item.app, item.channelErr
}

// resolvePlanItem resolves app's install channel for setup planning and refuses
// switches away from a different recorded channel. The run-level --channel /
// DEVEX_CHANNEL override applies only to apps the user chose, so auto-expanded
// prerequisites keep their own preferences or recorded channel. The stack note
// is taken from the preferences that decided the channel, so it cannot disagree
// with the install.
func (m *SetupModel) resolvePlanItem(app types.CrossPlatformApp, group planGroup) planItem {
	item := planItem{app: app, group: group}
	var resolved types.CrossPlatformApp
	var err error
	if m.selections.selectedChannels != nil {
		if ch := strings.TrimSpace(m.selections.selectedChannels[app.Name]); ch != "" {
			resolved, err = app.WithChannel(ch)
			if err != nil {
				item.channelErr = err
				return item
			}
		}
	}
	prefs := channels.PreferencesFromViper()
	if m.selections.preferences != nil {
		runChannel := prefs.Channel
		prefs = *m.selections.preferences
		prefs.Channel = runChannel
	}
	if resolved.Name == "" {
		if !m.isChosen(app) {
			prefs = prefs.WithoutExplicitChannel()
		}
		recorded := channels.InstalledChannelForApp(m.repo, app)
		resolved, _, err = channels.ResolveForInstall(app, prefs, recorded)
		if err != nil {
			item.channelErr = err
			return item
		}
		item.stackNote = channels.StackNote(app, prefs)
	}
	if resolved, err = m.withBackendAnswer(resolved, prefs); err != nil {
		item.channelErr = err
		return item
	}
	item.app = resolved
	item.channelErr = channels.CheckRefusedChannelSwitch(m.repo, resolved)
	return item
}

// isChosen reports whether app is in the plan by the user's choice (a selection
// or a default tool they kept) rather than only as a prerequisite.
func (m *SetupModel) isChosen(app types.CrossPlatformApp) bool {
	if app.Default && !m.selections.skipDefaultApps && !m.selections.excludedDefaults[app.Name] {
		return true
	}
	if m.selections.selectedAIAgents[app.Name] || (m.system.hasDesktop && m.selections.selectedDesktopApps[app.Name]) {
		return true
	}
	key := dependencyKey(app.Name)
	for _, language := range m.getSelectedLanguages() {
		if dependencyKey(catalogName(m.system.languageNames, language)) == key {
			return true
		}
	}
	for _, database := range m.getSelectedDatabases() {
		if dependencyKey(catalogName(m.system.databaseNames, database)) == key {
			return true
		}
	}
	return false
}

// plannedOption is the install option setup installs app with: the one its
// resolved channel selects. A channel error still returns a usable app, and
// the plan item for app reports that error, so it is ignored here.
func (m *SetupModel) plannedOption(app types.CrossPlatformApp) types.InstallOption {
	resolved, _ := m.resolvePlanApp(app)
	return m.platformOption(resolved)
}

// appWithSelectedChannel applies any interactive TUI channel choice for app,
// falling back to configured channel preferences or recorded channel for display.
func (m *SetupModel) appWithSelectedChannel(app types.CrossPlatformApp) types.CrossPlatformApp {
	if m.selections.selectedChannels != nil {
		if ch := strings.TrimSpace(m.selections.selectedChannels[app.Name]); ch != "" {
			if switched, err := app.WithChannel(ch); err == nil {
				return switched
			}
		}
	}
	prefs := channels.PreferencesFromViper()
	recorded := channels.InstalledChannelForApp(m.repo, app)
	if chosen, _, err := channels.ResolveForInstall(app, prefs, recorded); err == nil {
		return chosen
	}
	if chosen, _, err := channels.ResolveForInstall(app, prefs.WithoutExplicitChannel(), recorded); err == nil {
		return chosen
	}
	return app
}

func planChannelErrors(plan []planItem) []error {
	var errs []error
	for _, item := range plan {
		if item.channelErr != nil {
			errs = append(errs, item.channelErr)
		}
	}
	return errs
}

func joinPlanChannelErrors(plan []planItem) error {
	errs := planChannelErrors(plan)
	if len(errs) == 0 {
		return nil
	}
	if len(errs) == 1 {
		return errs[0]
	}
	return errors.Join(errs...)
}

func (m *SetupModel) validatePlanChannels() error {
	return errors.Join(joinPlanChannelErrors(m.installPlan()), m.selections.conflicts.err)
}

// cycleAppChannel switches the highlighted application to its next available
// install channel, returning true when the selection changed.
func (m *SetupModel) cycleAppChannel(app types.CrossPlatformApp) bool {
	return m.cycleFrom(app, m.appWithSelectedChannel(app).SelectedChannel())
}

// switchableChannels lists the channels that can be saved, or none when the
// current one is the only choice. The current provider can itself be missing.
func switchableChannels(app types.CrossPlatformApp, current string) []types.ChannelInfo {
	all := app.Channels()
	available := make([]types.ChannelInfo, 0, len(all))
	for _, ch := range all {
		if ch.Available && channels.CanSaveChannel(ch.InstallMethod) {
			available = append(available, ch)
		}
	}
	if len(available) == 1 && strings.EqualFold(available[0].Name, current) {
		return nil
	}
	return available
}

func (m *SetupModel) cycleFrom(app types.CrossPlatformApp, current string) bool {
	available := switchableChannels(app, current)
	if len(available) == 0 {
		return false
	}
	nextIdx := 0
	for i, ch := range available {
		if strings.EqualFold(ch.Name, current) {
			nextIdx = (i + 1) % len(available)
			break
		}
	}
	if m.selections.selectedChannels == nil {
		m.selections.selectedChannels = make(map[string]string)
	}
	delete(m.selections.dependencyChannels, app.Name)
	m.selections.selectedChannels[app.Name] = available[nextIdx].Name
	return true
}

// formatSetupChannelTag renders a compact channel summary beside an app name in
// the setup TUI, marking the official channel and listing alternatives when present.
func formatSetupChannelTag(app types.CrossPlatformApp) string {
	all := app.Channels()
	if len(all) == 0 {
		return ""
	}
	selected := app.SelectedChannel()
	var available []types.ChannelInfo
	selectedOfficial := false
	for _, ch := range all {
		if !ch.Available || (!strings.EqualFold(ch.Name, selected) && !channels.CanSaveChannel(ch.InstallMethod)) {
			continue
		}
		available = append(available, ch)
		if strings.EqualFold(ch.Name, selected) {
			selectedOfficial = ch.Official
		}
	}
	if len(available) == 0 {
		return ""
	}
	formatOne := func(name string, official bool) string {
		if official {
			return name + " (official)"
		}
		return name
	}
	if len(available) == 1 {
		return "[" + formatOne(available[0].Name, available[0].Official) + "]"
	}
	others := make([]string, 0, len(available)-1)
	for _, ch := range available {
		if strings.EqualFold(ch.Name, selected) {
			continue
		}
		others = append(others, formatOne(ch.Name, ch.Official))
	}
	return fmt.Sprintf("[%s | alt: %s]", formatOne(selected, selectedOfficial), strings.Join(others, ", "))
}
