package setup

import (
	"context"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// planGroup says why an app is in the install plan.
type planGroup int

const (
	planDefault    planGroup = iota // installed by default (default: true)
	planDependency                  // a prerequisite a selection declares in its YAML dependencies
	planSelected                    // chosen by the user
	planConflict
	planBackend
	planPrerequisite
)

// planItem is one app in the install plan.
type planItem struct {
	conflictIndex int
	app           types.CrossPlatformApp
	group         planGroup
	reason        string // for dependencies: what needs it
	channelErr    error  // invalid channel selection or refused channel switch
	stackNote     string // why stack.default placed the app, when its role's provider has no option for it
	// pluginStep, when set, installs the app by running a plugin command; the
	// Confirmation screen shows the plugin's own description of it.
	pluginStep *pluginStep
}

// unfilteredPlan expands setup selections before conflict resolution.
func (m *SetupModel) unfilteredPlan() []planItem {
	plan, existing := m.defaultPlan()
	if languages := m.getSelectedLanguages(); len(languages) > 0 {
		dependencies := m.newPlanDependencies()
		for _, language := range languages {
			name := catalogName(m.system.languageNames, language)
			dependencies.add(name, m.languageOption(name))
		}
		plan = append(plan, dependencies.items("languages: ", existing)...)
		for _, app := range m.getLanguageApps() {
			plan = m.appendSelection(plan, existing, app, dependencies.prerequisitesOf(app.Name))
		}
	}

	plan = m.addGroup(plan, existing, m.getDatabaseApps(), "databases: ")
	if m.system.hasDesktop {
		var desktopApps []types.CrossPlatformApp
		for _, name := range m.getSelectedDesktopApps() {
			if app := m.getDesktopAppByName(name); app != nil {
				desktopApps = append(desktopApps, *app)
			}
		}
		plan = m.addGroup(plan, existing, desktopApps, "desktop apps: ")
	}
	plan = append(plan, m.hostRequirements(existing)...)
	agentDeps, agentItems := m.expandAIAgentPlanItems(existing)
	plan = append(plan, agentDeps...)
	plan = append(plan, agentItems...)

	for i := range plan {
		plan[i] = m.withPluginStep(plan[i])
	}
	plan = m.resolvePlanDependencies(plan)
	return m.orderByDependencies(plan)
}

func (m *SetupModel) defaultPlan() ([]planItem, map[string]bool) {
	var plan []planItem

	if !m.selections.skipDefaultApps {
		for _, app := range m.getDefaultApps() {
			if m.selections.excludedDefaults[app.Name] || m.selections.omitted[dependencyKey(app.Name)] {
				continue
			}
			plan = append(plan, m.resolvePlanItem(app, planDefault))
		}
	}

	existing := make(map[string]bool, len(plan))
	for _, item := range plan {
		existing[dependencyKey(item.app.Name)] = true
	}

	if len(plan) > 0 {
		dependencies := m.newPlanDependencies()
		for _, item := range plan {
			dependencies.add(item.app.Name, m.platformOption(item.app))
		}
		for i := range plan {
			plan[i].app = withDependsOn(plan[i].app, dependencies.prerequisitesOf(plan[i].app.Name))
		}
		plan = append(plan, dependencies.items("default tools: ", existing)...)
	}

	return plan, existing
}

func (m *SetupModel) addGroup(plan []planItem, existing map[string]bool, apps []types.CrossPlatformApp, label string) []planItem {
	if len(apps) == 0 {
		return plan
	}
	dependencies := m.newPlanDependencies()
	for _, app := range apps {
		dependencies.add(app.Name, m.plannedOption(app))
	}
	plan = append(plan, dependencies.items(label, existing)...)
	for _, app := range apps {
		plan = m.appendSelection(plan, existing, app, dependencies.prerequisitesOf(app.Name))
	}
	return plan
}

// orderByDependencies places each item after the planned items its
// dependencies name: it visits items in plan order and each item's
// dependencies in the order they are declared. Dependencies resolve against
// the full catalog by app name or package/tool identifier, as batching and
// automated setup's failure check resolve them. Automated setup installs in
// this order.
func (m *SetupModel) orderByDependencies(plan []planItem) []planItem {
	inRunDeps := tui.InRunDependencies(planApps(plan))
	index := make(map[string]int, len(plan))
	for i, item := range plan {
		if _, seen := index[dependencyKey(item.app.Name)]; !seen {
			index[dependencyKey(item.app.Name)] = i
		}
	}
	ordered := make([]planItem, 0, len(plan))
	state := make([]int, len(plan)) // 0 unvisited, 1 visiting, 2 placed
	var visit func(int)
	visit = func(i int) {
		if state[i] != 0 {
			return
		}
		state[i] = 1
		for _, dependency := range append(append([]string{}, m.platformOption(plan[i].app).DependsOn...), inRunDeps[plan[i].app.Name]...) {
			if j, ok := index[dependencyKey(dependency)]; ok && j != i {
				visit(j)
			}
		}
		state[i] = 2
		ordered = append(ordered, plan[i])
	}
	for i := range plan {
		visit(i)
	}
	return ordered
}

// appendSelection adds a selected app that waits for prerequisites. An app
// the plan already holds, such as a default tool, is kept once and waits for
// them too; installPlan then orders it after them.
func (m *SetupModel) appendSelection(plan []planItem, existing map[string]bool, app types.CrossPlatformApp, prerequisites []string) []planItem {
	key := dependencyKey(app.Name)
	if existing[key] {
		if len(prerequisites) == 0 {
			return plan
		}
		for i := range plan {
			if dependencyKey(plan[i].app.Name) == key {
				plan[i].app = withDependsOn(plan[i].app, prerequisites)
			}
		}
		return plan
	}
	existing[key] = true
	return append(plan, m.resolvePlanItem(withDependsOn(app, prerequisites), planSelected))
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

// splitsByTerminal reports whether this setup session splits installations
// between elevated and regular terminals (Windows only).
func (m *SetupModel) splitsByTerminal() bool {
	if !splitsByTerminal {
		return false
	}
	if m.system.detectedPlatform.OS != "" {
		return m.system.detectedPlatform.OS == "windows"
	}
	return types.CatalogOS() == "windows"
}

func deferredReasons(plan tui.TerminalPlan) map[string]string {
	if len(plan.Other) == 0 && len(plan.Blocked) == 0 && len(plan.Waiting) == 0 {
		return nil
	}
	reasons := make(map[string]string, len(plan.Other)+len(plan.Blocked)+len(plan.Waiting))
	for _, name := range plan.Other {
		reasons[name] = "needs another terminal"
	}
	for _, name := range plan.Blocked {
		reasons[name] = "dependency needs another terminal"
	}
	for _, name := range plan.Waiting {
		reasons[name] = "waiting for Docker. " + plan.WaitReason
	}
	return reasons
}

var checkDesktop = dockerdesktop.CheckPrerequisites

// desktopWarnings returns the applications that can't be installed here. skip
// names a check that the screen shows as a question instead.
func desktopWarnings(ctx context.Context, apps []types.CrossPlatformApp, installed map[string]bool, warnings map[string]string, skip ...string) map[string]bool {
	failed := make(map[string]bool)
	for _, app := range apps {
		if installed[app.Name] || !app.SelectedOption().SystemRequirements.DockerDesktop {
			continue
		}
		var messages []string
		if warning := warnings[app.Name]; warning != "" {
			messages = append(messages, warning)
		}
		for _, result := range checkDesktop(ctx, app.SelectedOption().Provider, app.Backend) {
			if slices.Contains(skip, result.Name) {
				continue
			}
			switch result.Outcome {
			case dockerdesktop.Failed:
				failed[app.Name] = true
				messages = append(messages, "Cannot install: "+result.Message)
			case dockerdesktop.Warning:
				messages = append(messages, "Warning: "+result.Message)
			}
		}
		warnings[app.Name] = strings.Join(messages, " ")
	}
	return failed
}

// cancelConfirmationRefresh invalidates any in-flight Confirmation plan check
// and clears preview-only terminal split state.
func (m *SetupModel) cancelConfirmationRefresh() {
	if m.selections.planCancel != nil {
		m.selections.planCancel()
		m.selections.planCancel = nil
	}
	m.selections.planGeneration++
	m.selections.planChecking = false
	m.installation.refused = nil
	m.installation.deferredApps = nil
	m.installation.deferredReasons = nil
	m.installation.waitingForDocker = false
	m.installation.failedRequirements = nil
}

const confirmationCheckTimeout = 5 * time.Minute

func macDockerPlan(plan []planItem) bool {
	if types.CatalogOS() != "darwin" {
		return false
	}
	for _, item := range plan {
		opt := item.app.SelectedOption()
		if opt.SystemRequirements.DockerDesktop || opt.Provider == "docker" {
			return true
		}
	}
	return false
}

// Keep slower Windows and Docker checks off the UI thread.
func (m *SetupModel) refreshConfirmation() tea.Cmd {
	// An edit can also move the plan from the slower check to the direct one.
	m.cancelConfirmationRefresh()
	if !m.splitsByTerminal() && (types.CatalogOS() != "darwin" || !macDockerPlan(m.installPlan())) {
		m.refreshInstalledApps()
		return nil
	}
	gen := m.selections.planGeneration
	m.selections.planChecking = true
	m.selections.alreadyInstalled = nil
	m.selections.checkWarnings = nil
	m.selections.pluginPreviews = nil
	m.selections.installedChanges = nil

	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	// A check that never answers must not keep Enter disabled. When the time is
	// up, the screen shows the applications that could not be checked.
	ctx, cancel := context.WithTimeout(ctx, confirmationCheckTimeout)
	m.selections.planCancel = cancel
	plan := m.installPlan()
	m.restoreConfirmationCursor(plan, planItem{})
	repo := m.repo
	plugins := m.pluginBootstrap
	settings := m.settings
	shell := m.getSelectedShell()
	shellStep := m.shellPreviewStep()
	backend := m.selections.backend
	var skipChecks []string
	if m.backendUnanswered() {
		skipChecks = []string{dockerdesktop.BackendCheck}
	}

	return func() tea.Msg {
		defer cancel()
		checkable := make([]types.CrossPlatformApp, 0, len(plan))
		for _, item := range plan {
			if item.channelErr == nil {
				checkable = append(checkable, item.app)
			}
		}
		warnings := make(map[string]string)
		checkCtx := tui.WithCheckWarnings(ctx, warnings)
		alreadyInstalled := tui.SkippableInstalledApps(repo, checkable, installedAppsCheck(checkCtx, checkable))

		var terminal tui.TerminalPlan
		if pending := pendingApps(checkable, alreadyInstalled); len(pending) > 0 {
			var manager *sdk.ExecutableManager
			if plugins != nil {
				manager = plugins.GetManager()
			}
			terminal = planTerminalInstalls(checkCtx, pending, repo, manager, true)
		}
		if len(terminal.Present) > 0 {
			if alreadyInstalled == nil {
				alreadyInstalled = make(map[string]bool, len(terminal.Present))
			}
			for _, name := range terminal.Present {
				alreadyInstalled[name] = true
			}
		}

		failed := desktopWarnings(checkCtx, checkable, alreadyInstalled, warnings, skipChecks...)
		if len(failed) > 0 {
			terminal.RefuseDesktop()
		}
		skip := skippedApps(alreadyInstalled, terminal.DeferredApps(), terminal.Refused)
		previews := computePluginPreviews(checkCtx, plugins, settings.HomeDir, plan, skip, shellStep)
		changes := computeInstalledChanges(shellrc.WithShell(checkCtx, shell), repo, settings, plan, alreadyInstalled, skip)

		backends, noBackend := backend.loadBackends(ctx)
		return ConfirmationPlanMsg{
			generation:         gen,
			alreadyInstalled:   alreadyInstalled,
			checkWarnings:      warnings,
			failedRequirements: failed,
			pluginPreviews:     previews,
			installedChanges:   changes,
			terminalPlan:       terminal,
			backends:           backends,
			noBackend:          noBackend,
		}
	}
}

// refreshInstalledApps records which planned apps are already installed so the
// Confirmation screen can show them as skipped, matching what the installer does.
func (m *SetupModel) refreshInstalledApps() {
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
	m.selections.checkWarnings = make(map[string]string)
	ctx = tui.WithCheckWarnings(ctx, m.selections.checkWarnings)
	m.selections.alreadyInstalled = tui.SkippableInstalledApps(m.repo, checkable, installedAppsCheck(ctx, checkable))
	m.refreshPluginPreviews(ctx, plan)
	m.restoreConfirmationCursor(plan, planItem{})
}
