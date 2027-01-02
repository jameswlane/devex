package setup

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Confirmation dependency channels (#178)", func() {
	const (
		dep        = "search-tool"
		extra      = "search-runtime"
		defaultApp = "default-utility"
		agent      = "editor-agent"
		filename   = "project.yaml"
	)
	var (
		model        *SetupModel
		home, path   string
		started      []types.CrossPlatformApp
		savedAtStart string
	)
	app := func(name string) types.CrossPlatformApp {
		a := types.CrossPlatformApp{Name: name, Category: "Utilities"}
		for _, provider := range []string{"apt", "snap"} {
			a.Install = append(a.Install, types.InstallOption{Provider: provider, Platforms: []string{"linux"}, Config: types.ProviderConfig([]string{name}, nil)})
		}
		return a
	}
	key := func(code rune) {
		model.Update(tea.KeyPressMsg{Code: code})
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		GinkgoT().Setenv("SUDO_USER", "")
		path = filepath.Join(home, filename)
		viper.SetConfigFile(path)
		plat := platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(plat))
		oldCheck, oldPresent, oldStart := installedAppsCheck, dependencyPresentCheck, runAppInstallation
		DeferCleanup(func() {
			installedAppsCheck, dependencyPresentCheck, runAppInstallation = oldCheck, oldPresent, oldStart
		})
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return nil }
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return false }
		started = nil
		savedAtStart = ""
		runAppInstallation = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, _ io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			started = apps
			if data, err := fs.ReadFile(os.DirFS(home), filename); err == nil {
				savedAtStart = string(data)
			}
			return context.Canceled // stop before shell finalization
		}
		base, selected, dependency := app(defaultApp), app(agent), app(dep)
		base.Default = true
		selected.DependsOn = []string{dep}
		dependency.Install[1].DependsOn = []string{extra}
		model = &SetupModel{
			step: StepConfirmation, repo: mocks.NewMockRepository(),
			system:     SystemInfo{shells: []string{"bash"}, detectedPlatform: plat, aiAgentApps: []types.CrossPlatformApp{selected}},
			selections: UISelections{selectedAIAgents: map[string]bool{agent: true}},
			settings:   config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{base, selected, dependency, app(extra)}},
		}
	})

	It("keeps prerequisites in fresh setup plans even across conflict resolution", func() {
		dependencyPresentCheck = func(types.Repository, types.CrossPlatformApp, string) bool { return true }
		Expect(planApps(model.installPlan())).NotTo(ContainElement(HaveField("Name", dep)))
		model.freshSystem = true
		Expect(planApps(model.planningCopy().installPlan())).To(ContainElement(HaveField("Name", dep)))
	})
	Context("Confirmation conflicts (#179)", func() {
		BeforeEach(func() {
			model.settings.ApplicationOverrides[0].Conflicts = []string{agent}
			key(tea.KeyDown)
			key(tea.KeyDown)
		})
		It("blocks Enter, cycles both ways and saves only on installation", func() {
			Expect(model.View().Content).To(SatisfyAll(ContainSubstring("Conflicts"), ContainSubstring("leave out "+agent), ContainSubstring("Cannot start")))
			key(tea.KeyEnter)
			Expect(model.step).To(Equal(StepConfirmation))
			key(tea.KeySpace)
			Expect(model.buildAppList()).To(ConsistOf(HaveField("Name", defaultApp)))
			key('c')
			Expect(model.buildAppList()).To(ConsistOf(HaveField("Name", agent), HaveField("Name", dep)))
			Expect(path).NotTo(BeAnExistingFile())
			model.installSelectedApps()
			Expect(savedAtStart).To(ContainSubstring("leave_out: " + defaultApp))
		})
		It("saves a stack, dependency channel and resolution together", func() {
			key('c')
			key('c')
			key(tea.KeyUp)
			key('c')
			model.selections.stackChanged = true
			model.selections.stack.Default = []string{"official"}
			model.installSelectedApps()
			Expect(savedAtStart).To(SatisfyAll(ContainSubstring("stack:"), ContainSubstring(dep+": snap"), ContainSubstring("leave_out: "+defaultApp)))
		})
		It("drops a tentative choice on quit without writing", func() {
			key('c')
			key('q')
			Expect(path).NotTo(BeAnExistingFile())
			Expect(started).To(BeEmpty())
		})
		It("does not persist the file default unless changed", func() {
			base := &model.settings.ApplicationOverrides[0]
			base.Conflicts = nil
			base.ConfigFiles = []types.ConfigFile{{Source: "one", Destination: "~/.sharedrc"}}
			model.system.aiAgentApps[0].ConfigFiles = []types.ConfigFile{{Source: "two", Destination: "~/.sharedrc"}}
			Expect(model.saveChoices(model.installPlan())).To(Succeed())
			Expect(path).NotTo(BeAnExistingFile())
			key('c')
			model.installSelectedApps()
			Expect(savedAtStart).To(ContainSubstring("keep: " + defaultApp))
			Expect(started[len(started)-1].SelectedOption().ConfigFiles).To(BeEmpty())
		})
		It("saves the selected theme before the installer applies it, and plans with it", func() {
			for _, name := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
				GinkgoT().Setenv(name, "")
			}
			base := &model.settings.ApplicationOverrides[0]
			base.Conflicts = nil
			base.ConfigFiles = []types.ConfigFile{{Source: "one", Destination: "~/.sharedrc"}}
			model.system.aiAgentApps[0].Themes = []types.Theme{{Name: "Day"}, {Name: "Night", Files: []types.ConfigFile{{Source: "two", Destination: "~/.sharedrc"}}}}
			model.system.themes = []string{"Day", "Night"}
			model.installPlan()
			Expect(model.selections.conflicts.rows).To(BeEmpty())
			model.selections.selectedTheme = 1
			model.installPlan()
			Expect(model.selections.conflicts.rows).To(HaveLen(1))
			theme := ""
			start := runAppInstallation
			runAppInstallation = func(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, out io.Writer, initialize func() error, prepare func([]types.CrossPlatformApp) error) error {
				theme, _ = repo.Get("global_theme")
				return start(ctx, apps, repo, settings, out, initialize, prepare)
			}
			model.installSelectedApps()
			Expect(theme).To(Equal("Night"))
		})
	})

	It("moves past defaults, ignores Space and follows a dependency across replans", func() {
		key(tea.KeyDown)
		Expect(model.cursor).To(Equal(1))
		key(tea.KeySpace)
		Expect(model.selections.excludedDefaults).To(BeEmpty())
		key('c')
		Expect(model.cursor).To(Equal(2))
		view := stripTestANSI(model.View().Content)
		Expect(view).To(SatisfyAll(ContainSubstring(">  • "+dep+" [snap"), ContainSubstring(extra), ContainSubstring("Save "+dep+" = snap to "+path), ContainSubstring("default or dependency")))
		Expect(strings.Count(view, ">  •")).To(Equal(1))
		key('d')
		Expect(model.cursor).To(Equal(1))
		key('c')
		Expect(model.cursor).To(BeZero())
		Expect(model.View().Content).NotTo(ContainSubstring(extra))
	})
	It("follows a default still needed as a dependency when defaults are skipped", func() {
		model.system.aiAgentApps[0].DependsOn = []string{dep, defaultApp}
		key('d')
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + defaultApp))
		key('d')
		Expect(model.cursor).To(BeZero())
	})
	It("keeps the cursor on the same dependency after a late installed check", func() {
		key(tea.KeyDown)
		key('c')
		Expect(model.cursor).To(Equal(2))
		model.Update(ConfirmationPlanMsg{generation: model.selections.planGeneration, alreadyInstalled: map[string]bool{extra: true}})
		Expect(model.cursor).To(Equal(1))
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + dep))
	})
	It("scrolls to the switched dependency and guards an off-screen selection", func() {
		model.width, model.height = 85, 14
		model.View()
		key(tea.KeyDown)
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + dep))
		key(tea.KeyEnd)
		model.View()
		Expect(model.scroll.cursorVisible()).To(BeFalse())
		key('c')
		Expect(model.selections.selectedChannels).To(BeEmpty())
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + dep))
		key('c')
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + dep + " [snap"))
	})
	It("does not offer a dependency channel whose own provider is missing (#1752)", func() {
		apt, _ := providers.Lookup("apt")
		DeferCleanup(providers.PinForTesting(apt))
		model.settings.Catalog = &catalog.Result{Source: "registry", Apps: model.settings.ApplicationOverrides}
		model.settings.ApplicationOverrides = []types.CrossPlatformApp{}
		Expect(planApps(model.confirmationRows(model.installPlan()))).NotTo(ContainElement(HaveField("Name", dep)))
		Expect(model.cycleFrom(app(dep), "apt")).To(BeFalse())
	})

	It("offers the only channel that can be saved when the current provider is missing (#1752)", func() {
		snap, _ := providers.Lookup("snap")
		DeferCleanup(providers.PinForTesting(snap))
		Expect(planApps(model.confirmationRows(model.installPlan()))).To(ContainElement(HaveField("Name", dep)))
		Expect(model.cycleFrom(app(dep), "apt")).To(BeTrue())
		Expect(model.selections.selectedChannels).To(HaveKeyWithValue(dep, "snap"))
		Expect(model.cycleFrom(app(dep), "snap")).To(BeFalse())
	})

	It("saves and reloads a channel without an unrelated catalog provider (#1752)", func(ctx SpecContext) {
		apt, _ := providers.Lookup("apt")
		snap, _ := providers.Lookup("snap")
		DeferCleanup(providers.PinForTesting(apt, snap))
		viper.Set("skip-plugin-download", true)
		missing := app("amp-acp")
		missing.Install[0].Provider = "mise"
		model.settings.Catalog = &catalog.Result{Source: "registry", Apps: []types.CrossPlatformApp{missing}}
		key(tea.KeyDown)
		key('c')
		Expect(model.saveChoices(model.installPlan())).To(Succeed())
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(channels.PreferencesFromViper().AppChannels).To(HaveKeyWithValue(dep, "snap"))
		Expect(config.RequireValidConfig(ctx, model.settings)).To(MatchError(ContainSubstring(`unknown provider "mise"`)))
	})

	It("does not overwrite a user's invalid inline application to save a channel", func() {
		const invalid = "applications: [42]\n"
		Expect(os.WriteFile(path, []byte(invalid), 0o600)).To(Succeed())
		Expect(viper.ReadInConfig()).To(Succeed())
		key(tea.KeyDown)
		key('c')
		Expect(model.saveChoices(model.installPlan())).To(MatchError(ContainSubstring("applications entries")))
		saved, err := fs.ReadFile(os.DirFS(home), filename)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).To(Equal(invalid))
	})

	It("saves only switches of final dependencies before starting installation", func() {
		key('c')
		key(tea.KeyDown)
		key('c')
		key(tea.KeyUp)
		key('c')
		key(tea.KeyDown)
		key('c') // removes the runtime
		Expect(path).NotTo(BeAnExistingFile())
		key(tea.KeyEnter)
		Expect(model.step).To(Equal(StepInstalling))
		model.installSelectedApps()
		Expect(started).To(HaveLen(3))
		Expect(savedAtStart).To(MatchYAML("channels: {search-tool: apt}"))
		Expect(channels.UserConfigPath(home)).NotTo(BeAnExistingFile())
	})
	It("switches without defaults, starting from the dependency's channel", func() {
		viper.Set("channel", "snap")
		model.selections.skipDefaultApps = true
		key('c')
		Expect(model.selections.selectedChannels).To(HaveKeyWithValue(dep, "snap"))
		model.installSelectedApps()
		Expect(savedAtStart).To(ContainSubstring(dep + ": snap"))
		Expect(started).To(HaveLen(3))
		Expect(started[1].SelectedChannel()).To(Equal("snap"))
	})
	It("does not persist a dependency that the user also selected", func() {
		model.system.aiAgentApps = append(model.system.aiAgentApps, model.settings.ApplicationOverrides[2])
		model.selections.selectedAIAgents[dep] = true
		key(tea.KeyDown)
		key('c')
		Expect(model.selections.selectedChannels).To(HaveKeyWithValue(dep, "snap"))
		Expect(model.View().Content).NotTo(ContainSubstring(path))
		model.installSelectedApps()
		Expect(started).NotTo(BeEmpty())
		Expect(path).NotTo(BeAnExistingFile())
	})
	It("skips installed and single-channel rows", func() {
		model.selections.alreadyInstalled = map[string]bool{dep: true}
		key(tea.KeyDown)
		Expect(model.cursor).To(BeZero())
		model.selections.alreadyInstalled = nil
		a := &model.settings.ApplicationOverrides[2]
		a.Install = a.Install[:1]
		key(tea.KeyDown)
		Expect(model.cursor).To(BeZero())
	})
	It("switches a dependency whose channel needs another terminal", func() {
		model.installation.deferredApps = map[string]bool{dep: true}
		key(tea.KeyDown)
		key('c')
		Expect(model.selections.selectedChannels).To(HaveKeyWithValue(dep, "snap"))
	})
	It("can switch back from a channel that is already installed", func() {
		key(tea.KeyDown)
		key('c')
		model.Update(ConfirmationPlanMsg{generation: model.selections.planGeneration, alreadyInstalled: map[string]bool{dep: true}})
		Expect(stripTestANSI(model.View().Content)).To(ContainSubstring(">  • " + dep))
		key('c')
		Expect(model.selections.selectedChannels).To(HaveKeyWithValue(dep, "apt"))
	})
	It("leaves the channel of a skipped default alone", func() {
		key(tea.KeySpace)
		key('c')
		Expect(model.selections.selectedChannels).To(BeEmpty())
	})
	It("saves the stack and a dependency's channel to the config file in use", func() {
		model.selections.stack = channels.Stack{Default: []string{"apt"}}
		model.selections.stackChanged = true
		key(tea.KeyDown)
		key('c')
		model.installSelectedApps()
		Expect(savedAtStart).To(MatchYAML("stack: {default: [apt]}\nchannels: {search-tool: snap}"))
		Expect(channels.UserConfigPath(home)).NotTo(BeAnExistingFile())
	})
	It("says when runs with the config file in use won't read the choice", func() {
		viper.SetConfigFile(filepath.Join(home, "project.json"))
		key(tea.KeyDown)
		key('c')
		Expect(strings.Join(strings.Fields(stripTestANSI(model.renderInstallPlan())), " ")).To(ContainSubstring("don't read it"))
		model.installSelectedApps()
		Expect(channels.UserConfigPath(home)).To(BeAnExistingFile())
		Expect(filepath.Join(home, "project.json")).NotTo(BeAnExistingFile())
	})
	DescribeTable("leaves the file alone when leaving confirmation", func(msg tea.KeyPressMsg) {
		key('d')
		key('c')
		Expect(model.selections.selectedChannels).To(HaveKey(dep))
		model.Update(msg)
		Expect(path).NotTo(BeAnExistingFile())
		Expect(started).To(BeEmpty())
	}, Entry("quit", tea.KeyPressMsg{Code: 'q'}), Entry("back", tea.KeyPressMsg{Code: 'p'}), Entry("interrupt", tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}))
	It("does not save during a dry run", func() {
		viper.Set("dry-run", true)
		key(tea.KeyDown)
		key('c')
		Expect(model.View().Content).NotTo(ContainSubstring(path))
		model.installSelectedApps()
		Expect(path).NotTo(BeAnExistingFile())
	})
	It("stops before starting the installer on a save error", func() {
		Expect(os.Mkdir(path, 0o750)).To(Succeed())
		key(tea.KeyDown)
		key('c')
		model.installSelectedApps()
		Expect(model.installation.getErrors()).To(ContainElement(ContainSubstring("save choices to " + path)))
		Expect(started).To(BeEmpty())
	})
})
