package setup

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// dependencyPresentCheck is replaced in tests.
var dependencyPresentCheck = agentapi.DependencyPresent

// planDependencies collects the prerequisite tools that selected items need:
// the tools their provider requires (mise for mise tools, Docker for
// containers), installed however the catalog installs them on this platform,
// declared dependencies whose catalog app installs through a plugin step
// (provider: plugin), the dependencies those plugin steps declare (such as
// curl for mise on Linux), and any missing non-language application declared
// in depends_on (such as zstd for Ollama on Linux, Codex CLI for Codex ACP,
// or a mise tool), skipping graphical dependencies on headless Linux hosts.
// Programming languages a catalog entry depends on are not added: each is the
// user's own choice on its screen. A language is still walked through so an AI
// agent that depends on it pulls in that language's prerequisites, and a
// language the selected provider itself requires (npm and pnpm run on Node.js)
// is added, since the install cannot work without it.
type planDependencies struct {
	m          *SetupModel
	catalog    map[string]types.CrossPlatformApp
	aliases    map[string]string
	languages  map[string]bool
	order      []string
	requesters map[string][]string
	// needs maps each item that reaches a prerequisite, including languages
	// walked through on the way, to the prerequisites it must wait for.
	needs map[string][]string
}

func (m *SetupModel) newPlanDependencies() *planDependencies {
	d := &planDependencies{
		m:          m,
		catalog:    make(map[string]types.CrossPlatformApp),
		aliases:    m.dependencyAliases(),
		languages:  make(map[string]bool),
		requesters: make(map[string][]string),
		needs:      make(map[string][]string),
	}
	for _, app := range m.settings.GetAllApps() {
		key := dependencyKey(app.Name)
		if _, seen := d.catalog[key]; !seen {
			d.catalog[key] = app
		}
	}
	for _, language := range m.languageEntries() {
		key := dependencyKey(language.Name)
		d.languages[key] = true
		d.catalog[key] = language
	}
	return d
}

// languageEntries returns the programming languages setup can install.
func (m *SetupModel) languageEntries() []types.CrossPlatformApp {
	return languageEntriesFor(m.settings)
}

func dependencyKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

// languageOption returns the install option setup installs a configured language with.
func (m *SetupModel) languageOption(name string) types.InstallOption {
	for _, language := range m.languageEntries() {
		if strings.EqualFold(language.Name, name) {
			return m.plannedOption(language)
		}
	}
	return types.InstallOption{}
}

// platformOption is app's install option for the platform setup runs on.
func (m *SetupModel) platformOption(app types.CrossPlatformApp) types.InstallOption {
	if m.system.detectedPlatform.OS == "" {
		return app.SelectedOption()
	}
	detected := m.system.detectedPlatform
	if detected.Architecture == "" {
		detected.Architecture = types.CatalogArch()
	}
	opt, _ := app.SelectedOptionForPlatform(detected.OS, detected)
	return opt
}

// dependencyAliases maps every name or package identifier a dependency may use
// on the platform setup runs on to the catalog application's canonical name.
func (m *SetupModel) dependencyAliases() map[string]string {
	allApps := m.settings.GetAllApps()
	languages := m.languageEntries()
	catalog := make([]types.CrossPlatformApp, 0, len(allApps)+len(languages))
	catalog = append(catalog, allApps...)
	catalog = append(catalog, languages...)
	if m.system.detectedPlatform.OS == "" {
		return types.DependencyAliases(catalog)
	}
	detected := m.system.detectedPlatform
	if detected.Architecture == "" {
		detected.Architecture = types.CatalogArch()
	}
	return types.DependencyAliasesForHost(catalog, detected.OS, detected)
}

// add records the prerequisites that requester's install option reaches.
func (d *planDependencies) add(requester string, opt types.InstallOption) {
	visiting := map[string]bool{}
	if key := dependencyKey(requester); key != "" {
		visiting[key] = true
	}
	d.walk(requester, []string{requester}, opt, visiting)
}

// walk records the prerequisites opt's dependencies reach. requester is named
// in the plan's reason; every item in chain must wait for what is found.
func (d *planDependencies) walk(requester string, chain []string, from types.InstallOption, visiting map[string]bool) {
	providerTools := types.ProviderRequirements(from.Provider)
	for _, name := range from.DependsOn {
		key := dependencyKey(d.aliases[dependencyKey(name)])
		if key == "" || visiting[key] {
			continue
		}
		app, ok := d.catalog[key]
		if !ok {
			continue
		}
		if homebrew.IsApp(app.Name) && !d.needsHomebrew(requester) {
			continue
		}
		// Which kinds of entry setup adds depends on the catalog's default
		// option, so choosing another channel never drops a prerequisite.
		provider := d.m.platformOption(app).Provider
		// Walk the option setup installs app with; items reports a channel error.
		app, _ = d.m.resolvePlanApp(app)
		opt := d.m.platformOption(app)
		if d.languages[key] && !containsFold(providerTools, name) {
			visiting[key] = true
			d.walk(requester, append(chain[:len(chain):len(chain)], app.Name), opt, visiting)
			continue
		}
		if d.m.system.detectedPlatform.OS != "" && !isAIAgentCompatibleWithPlatform(app, d.m.system.detectedPlatform) {
			continue
		}
		if provider != types.InstallMethodPlugin && !containsFold(providerTools, name) && from.Provider != types.InstallMethodPlugin && d.m.isDependencyPresent(app, name) {
			continue
		}
		// Marked only now: another of from's names for the same app may not be
		// satisfied when this one is.
		visiting[key] = true
		// A prerequisite's own prerequisites install before it.
		d.walk(app.Name, []string{app.Name}, opt, visiting)
		if _, planned := d.requesters[key]; !planned {
			d.order = append(d.order, key)
		}
		if !containsFold(d.requesters[key], requester) {
			d.requesters[key] = append(d.requesters[key], requester)
		}
		for _, item := range chain {
			itemKey := dependencyKey(item)
			if !containsFold(d.needs[itemKey], app.Name) {
				d.needs[itemKey] = append(d.needs[itemKey], app.Name)
			}
		}
	}
}

func (m *SetupModel) isDependencyPresent(app types.CrossPlatformApp, declared string) bool {
	if m.freshSystem {
		return false
	}
	key := dependencyKey(app.Name) + "@" + app.SelectedChannel() + ":" + strings.TrimSpace(declared)
	if present, ok := m.dependencyPresent[key]; ok {
		return present
	}
	present := dependencyPresentCheck(m.repo, app, declared)
	if m.dependencyPresent == nil {
		m.dependencyPresent = make(map[string]bool)
	}
	m.dependencyPresent[key] = present
	return present
}

// items returns a plan item for every collected prerequisite that existing
// does not already hold, and records each in existing.
func (d *planDependencies) items(reasonPrefix string, existing map[string]bool) []planItem {
	items := make([]planItem, 0, len(d.order))
	for _, key := range d.order {
		if existing[key] {
			continue
		}
		existing[key] = true
		item := d.m.resolvePlanItem(d.catalog[key], planDependency)
		item.app = withDependsOn(item.app, d.undeclaredPrerequisites(item.app))
		item.reason = reasonPrefix + strings.Join(d.requesters[key], ", ")
		items = append(items, item)
	}
	return items
}

// prerequisitesOf returns the prerequisites the named item must wait for.
func (d *planDependencies) prerequisitesOf(name string) []string {
	return d.needs[dependencyKey(name)]
}

// undeclaredPrerequisites returns the prerequisites app reaches only through a
// language it depends on. The ones it declares itself already order it, and
// repeating them would make its definition differ from the catalog's.
func (d *planDependencies) undeclaredPrerequisites(app types.CrossPlatformApp) []string {
	declared := map[string]bool{}
	for _, name := range d.m.platformOption(app).DependsOn {
		declared[dependencyKey(d.aliases[dependencyKey(name)])] = true
	}
	return slices.DeleteFunc(slices.Clone(d.prerequisitesOf(app.Name)), func(name string) bool {
		return declared[dependencyKey(name)]
	})
}

// withDependsOn returns app with names added to its app-level depends_on list,
// so every resolved install option starts only after them.
func withDependsOn(app types.CrossPlatformApp, names []string) types.CrossPlatformApp {
	if len(names) == 0 {
		return app
	}
	deps := append([]string(nil), app.DependsOn...)
	for _, name := range names {
		if !containsFold(deps, name) {
			deps = append(deps, name)
		}
	}
	app.DependsOn = deps
	return app
}

func containsFold(values []string, value string) bool {
	for _, existing := range values {
		if strings.EqualFold(existing, value) {
			return true
		}
	}
	return false
}

// withPluginStep marks a plan item whose app installs through a plugin step,
// so the Confirmation screen previews that step. When a Linux host already has
// dockerd (and Docker's DevEx lifecycle is not unfinished), setup repairs that
// daemon through package-manager-docker instead of replacing it via apt.
func (m *SetupModel) withPluginStep(item planItem) planItem {
	if item.channelErr != nil {
		return item
	}
	opt := m.platformOption(item.app)
	var cmd string
	switch {
	case opt.Provider == types.InstallMethodPlugin:
		cmd = opt.InstallCommand()
	case m.willRepairDocker(item.app, opt):
		cmd = installers.DockerEnsureInstalledCommand
	default:
		return item
	}
	plugin, args, err := types.ParsePluginCommand(cmd)
	if err != nil {
		item.channelErr = fmt.Errorf("%s: %w", item.app.Name, err)
		return item
	}
	item.pluginStep = &pluginStep{plugin: plugin, command: args[0], args: args[1:], minVersion: types.PluginCommandMinVersion(cmd)}
	return item
}

func (m *SetupModel) willRepairDocker(app types.CrossPlatformApp, opt types.InstallOption) bool {
	if m.freshSystem || opt.InstalledBinary() != "docker" {
		return false
	}
	osName := m.system.detectedPlatform.OS
	if osName == "" {
		osName = types.CatalogOS()
	}
	if osName != "linux" {
		return false
	}
	if m.repo != nil && tui.InstallUnfinished(m.repo, app) {
		return false
	}
	return installers.DockerDaemonPresent()
}

// resolvePlanDependencies resolves each planned item's declared dependencies
// against the full catalog (applications plus programming languages) so
// InRunDependencies matches only the catalog app that owns each name or
// package identifier.
func (m *SetupModel) resolvePlanDependencies(plan []planItem) []planItem {
	if len(plan) == 0 {
		return plan
	}
	aliases := m.dependencyAliases()
	for i := range plan {
		plan[i].app.DependencyApps = types.DependencyTargets(plan[i].app, aliases)
	}
	return plan
}
