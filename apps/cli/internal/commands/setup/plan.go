package setup

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// planGroup says why an app is in the install plan.
type planGroup int

const (
	planDefault    planGroup = iota // installed by default (default: true)
	planDependency                  // a prerequisite a selection declares in its YAML dependencies
	planSelected                    // chosen by the user
)

// planItem is one app in the install plan.
type planItem struct {
	app        types.CrossPlatformApp
	group      planGroup
	reason     string // for dependencies: what needs it
	channelErr error  // invalid channel selection or refused channel switch
	// pluginStep, when set, installs the app by running a plugin command; the
	// Confirmation screen shows the plugin's own description of it.
	pluginStep *pluginStep
}

// installPlan returns every app setup will install, in install order. Both
// the Confirmation screen and the installer use it, so what the user confirms
// is exactly what runs.
func (m *SetupModel) installPlan() []planItem {
	var plan []planItem

	if !m.selections.skipDefaultApps {
		for _, app := range m.getDefaultApps() {
			if m.selections.excludedDefaults[app.Name] {
				continue
			}
			resolved, chErr := m.resolvePlanApp(app, false)
			plan = append(plan, planItem{app: resolved, group: planDefault, channelErr: chErr})
		}
	}

	existing := make(map[string]bool, len(plan))
	for _, item := range plan {
		existing[dependencyKey(item.app.Name)] = true
	}

	if languages := m.getSelectedLanguages(); len(languages) > 0 {
		dependencies := m.newPlanDependencies()
		for _, language := range languages {
			name := catalogName(m.system.languageNames, language)
			dependencies.add(name, m.languageDependencies(name))
		}
		plan = append(plan, dependencies.items("languages: ", existing)...)
		for _, app := range m.getLanguageApps() {
			plan = m.appendSelection(plan, existing, app, dependencies.prerequisitesOf(app.Name))
		}
	}

	if databases := m.getDatabaseApps(); len(databases) > 0 {
		dependencies := m.newPlanDependencies()
		for _, app := range databases {
			dependencies.add(app.Name, m.platformConfig(app).Dependencies)
		}
		plan = append(plan, dependencies.items("databases: ", existing)...)
		for _, app := range databases {
			plan = m.appendSelection(plan, existing, app, dependencies.prerequisitesOf(app.Name))
		}
	}

	if m.system.hasDesktop {
		for _, name := range m.getSelectedDesktopApps() {
			if app := m.getDesktopAppByName(name); app != nil {
				resolved, chErr := m.resolvePlanApp(*app, false)
				plan = append(plan, planItem{app: resolved, group: planSelected, channelErr: chErr})
			}
		}
	}

	for _, item := range plan {
		existing[dependencyKey(item.app.Name)] = true
	}
	agentDeps, agentItems := m.expandAIAgentPlanItems(existing)
	plan = append(plan, agentDeps...)
	plan = append(plan, agentItems...)

	for i := range plan {
		plan[i] = m.withPluginStep(plan[i])
	}
	return plan
}

// appendSelection adds a selected app after the prerequisites it waits for.
// An app the plan already holds, such as a default tool, is kept once: it
// moves after those prerequisites and waits for them too.
func (m *SetupModel) appendSelection(plan []planItem, existing map[string]bool, app types.CrossPlatformApp, prerequisites []string) []planItem {
	key := dependencyKey(app.Name)
	if existing[key] {
		if len(prerequisites) == 0 {
			return plan
		}
		for i := range plan {
			if dependencyKey(plan[i].app.Name) == key {
				item := plan[i]
				item.app = withDependsOn(item.app, prerequisites)
				return append(append(plan[:i:i], plan[i+1:]...), item)
			}
		}
		return plan
	}
	existing[key] = true
	resolved, chErr := m.resolvePlanApp(withDependsOn(app, prerequisites), false)
	return append(plan, planItem{app: resolved, group: planSelected, channelErr: chErr})
}

// planApps returns the apps of a plan in install order.
func planApps(plan []planItem) []types.CrossPlatformApp {
	apps := make([]types.CrossPlatformApp, 0, len(plan))
	for _, item := range plan {
		apps = append(apps, item.app)
	}
	return apps
}

// installedAppsCheck is replaced in tests.
var installedAppsCheck = tui.InstalledApps

// preparePackageBatch shares the TUI's batched package transactions; tests replace it.
var preparePackageBatch = tui.PreparePackageBatch

// prepareAptSources writes the APT sources of an app the batch did not install; tests replace it.
var prepareAptSources = tui.PrepareAptSources

// refreshInstalledApps records which planned apps are already installed so the
// Confirmation screen can show them as skipped, matching what the installer does.
func (m *SetupModel) refreshInstalledApps() {
	if m.step == StepConfirmation {
		maxCursor := len(m.getDefaultApps()) - 1
		switch {
		case m.selections.skipDefaultApps || maxCursor < 0:
			m.cursor = 0
		case m.cursor > maxCursor:
			m.cursor = maxCursor
		case m.cursor < 0:
			m.cursor = 0
		}
	}

	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	m.refreshDesktopPreview(ctx)
	plan := m.installPlan()
	checkable := make([]types.CrossPlatformApp, 0, len(plan))
	for _, item := range plan {
		if item.channelErr == nil {
			checkable = append(checkable, item.app)
		}
	}
	m.selections.alreadyInstalled = tui.SkippableInstalledApps(m.repo, installedAppsCheck(ctx, checkable))
	m.refreshPluginPreviews(ctx, plan)
}
