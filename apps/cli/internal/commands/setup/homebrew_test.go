package setup

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Homebrew in the setup wizard (#1731)", func() {
	const homebrewQuestion = "Install Homebrew?"
	const chooseHomebrew = "choose whether to install Homebrew"
	var model *SetupModel
	app := func(name, provider string, section map[string]any) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: name, Default: !homebrew.IsApp(name), Install: []types.InstallOption{{
			Provider: provider, Official: true, Platforms: []string{"macos"}, Config: section}}}
	}
	names := func() []string {
		plan := model.installPlan()
		found := make([]string, 0, len(plan))
		for _, item := range plan {
			found = append(found, item.app.Name)
		}
		return found
	}
	press := func() {
		rows := model.confirmationRows(model.installPlan())
		model.cursor = len(rows) - 1
		Expect(rows[model.cursor].group).To(Equal(planPrerequisite))
		model.cycleConfirmationChannel()
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))
		DeferCleanup(homebrew.SetForTesting("", ""))
		old := installedAppsCheck
		DeferCleanup(func() { installedAppsCheck = old })
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
		finder := app("Finder", "mas", map[string]any{"packages": []any{"2"}})
		finder.Install[0].DependsOn = []string{"Fd"}
		model = &SetupModel{
			step:       StepConfirmation,
			system:     SystemInfo{shells: []string{"zsh"}, detectedPlatform: platform.DetectionResult{OS: "darwin", Distribution: "macos", Architecture: "arm64"}},
			git:        GitConfiguration{gitFullName: "Ada Lovelace", gitEmail: "ada@example.com"},
			selections: UISelections{selectedChannels: map[string]string{}},
			repo:       mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
				app(homebrew.App, "vendor", map[string]any{"url": "https://example.test/Homebrew.pkg", "publisher": "927JGANW46", "pkg_id": "sh.brew.homebrew"}),
				app("Fd", "brew", map[string]any{"packages": []any{"fd"}}),
				finder,
				app("Store", "mas", map[string]any{"packages": []any{"1"}}),
			}},
		}
	})

	It("lets Space accept and decline EPEL on Confirmation (#1793)", func() {
		model.settings.ApplicationOverrides = testhelper.EPELApps(GinkgoT())
		model.system.detectedPlatform = platform.DetectionResult{OS: "linux", Distribution: "centos", Version: "9", Architecture: "amd64"}
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("Install EPEL? These need it: bat, fzf"), ContainSubstring("third-party repository")))
		Expect(model.validatePlanChannels()).To(HaveOccurred())
		model.handleEnter()
		model.handleSpace()
		Expect(names()).To(Equal([]string{"EPEL", "bat", "fzf", "Other"}))
		Expect(model.validatePlanChannels()).To(Succeed())
		model.handleSpace()
		Expect(model.renderInstallPlan()).To(ContainSubstring("[x] No. Leave out bat, fzf."))
		Expect(names()).To(Equal([]string{"Other"}))
		Expect(model.validatePlanChannels()).To(Succeed())
	})

	It("asks before setup can start", func() {
		Expect(names()).To(Equal([]string{"Homebrew", "Fd", "Finder", "Store"}))
		view := model.renderInstallPlan()
		Expect(view).To(And(ContainSubstring(homebrewQuestion+" These need it: Fd"), ContainSubstring("Adds /opt/homebrew"),
			ContainSubstring("[ ] Yes."), ContainSubstring("[ ] No."), ContainSubstring("Cannot start: "+chooseHomebrew)))
		Expect(model.validatePlanChannels()).To(MatchError(chooseHomebrew))

		press()
		Expect(model.renderInstallPlan()).To(ContainSubstring("[x] Yes."))
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(Equal([]string{"Homebrew", "Fd", "Finder", "Store"}))

		press()
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("[x] No."), ContainSubstring(homebrewQuestion)))
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(Equal([]string{"Store"}))
	})
	It("plans Homebrew for a fresh system although this computer has it", func() {
		DeferCleanup(homebrew.SetForTesting("/opt/homebrew/bin", ""))
		model.git.automated = true
		Expect(names()).NotTo(ContainElement(homebrew.App))
		model.freshSystem = true
		Expect(names()).To(Equal([]string{"Homebrew", "Fd", "Finder", "Store"}))
	})
	It("shows the whole question on Enter, and after a choice", func() {
		model.width, model.height = 100, 30
		_ = model.View()
		Expect(model.cursor).To(BeZero())
		model.handleEnter()
		Expect(model.step).To(Equal(StepConfirmation))
		Expect(model.confirmationRow(model.installPlan()).group).To(Equal(planPrerequisite))
		Expect(model.View().Content).To(And(ContainSubstring("> "+homebrewQuestion), ContainSubstring("[ ] Yes."), ContainSubstring("[ ] No.")))
		model.handleSpace()
		Expect(model.View().Content).To(And(ContainSubstring("[x] Yes."), ContainSubstring("[ ] No."), Not(ContainSubstring(cursorEnd))))
	})
	It("names everything that a no leaves out, and asks again for other applications", func() {
		Expect(model.renderInstallPlan()).To(ContainSubstring("No. Leave out Fd, Finder."))
		press()
		model.settings.ApplicationOverrides = append(model.settings.ApplicationOverrides, app("Rg", "brew", map[string]any{"packages": []any{"rg"}}))
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("These need it: Fd, Rg"), Not(ContainSubstring("[x] Yes."))))
		Expect(model.validatePlanChannels()).To(MatchError(chooseHomebrew))
		press()
		model.selections.excludedDefaults = map[string]bool{"Fd": true, "Finder": true, "Rg": true}
		Expect(names()).To(Equal([]string{"Store"}))
		model.selections.excludedDefaults = nil
		names()
		Expect(model.validatePlanChannels()).To(MatchError(chooseHomebrew))
	})
	It("asks for an application from elsewhere that names Homebrew as its dependency", func() {
		model.settings.ApplicationOverrides[3].Install[0].DependsOn = []string{"homebrew"}
		model.selections.excludedDefaults = map[string]bool{"Fd": true, "Finder": true}
		Expect(names()).To(Equal([]string{"Homebrew", "Store"}))
		Expect(model.renderInstallPlan()).To(ContainSubstring(homebrewQuestion + " These need it: Store"))
		Expect(model.validatePlanChannels()).To(MatchError(chooseHomebrew))
		press()
		Expect(names()).To(Equal([]string{"Homebrew", "Store"}))
		press()
		Expect(names()).To(BeEmpty())
	})
	It("has no conflict with an application that a no leaves out", func() {
		other := app("Other", "mas", map[string]any{"packages": []any{"3"}})
		other.Conflicts = []string{"Finder"}
		model.settings.ApplicationOverrides = append(model.settings.ApplicationOverrides, other)
		names()
		Expect(model.validatePlanChannels()).To(MatchError(ContainSubstring("Other")))
		press()
		Expect(model.validatePlanChannels()).To(MatchError(ContainSubstring("Other")))
		press()
		Expect(names()).To(Equal([]string{"Store", "Other"}))
		Expect(model.validatePlanChannels()).To(Succeed())
	})
	It("leaves the Git host alone when its program was left out, and else finds it", func() {
		model.settings.ApplicationOverrides = append(model.settings.ApplicationOverrides, app("GitHub CLI", "brew", map[string]any{"packages": []any{"gh"}}))
		model.settings.ApplicationOverrides[4].Default = false
		model.selections.stack.Roles = map[string]string{"vcs-host": "github"}
		Expect(names()).To(ContainElement("GitHub CLI"))
		_, missing := model.missingHostPrerequisite()
		Expect(missing).To(BeEmpty())
		press()
		press()
		Expect(names()).To(Equal([]string{"Store"}))
		Expect(model.hostPreview()).To(ContainSubstring("github: not set up, because Homebrew is needed for GitHub CLI"))
		Expect(model.configureVCSHost(context.Background(), nil)).To(Succeed())
		Expect(model.git.hostHints).To(ConsistOf(ContainSubstring("github isn't set up, because Homebrew is needed for GitHub CLI.")))

		before := os.Getenv("PATH")
		DeferCleanup(homebrew.SetForTesting("/homebrew-of-the-specs/bin", ""))
		restore := homebrewOnPath()
		Expect(filepath.SplitList(os.Getenv("PATH"))).To(Equal([]string{before, "/homebrew-of-the-specs/bin"}))
		restore()
		Expect(os.Getenv("PATH")).To(Equal(before))
	})
	It("stops a custom flow's step before it changes anything", func() {
		var ran []string
		ae := &ActionExecutor{repo: model.repo, settings: model.settings, installApps: func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) error {
			for _, app := range apps {
				ran = append(ran, app.Name)
			}
			return nil
		}}
		install := func(name string) error {
			return ae.installDesktopApps(context.Background(), []any{name}, &types.SetupState{Answers: map[string]any{}})
		}
		Expect(install("Fd")).To(MatchError(And(ContainSubstring("needs it for Fd"), ContainSubstring("devex install homebrew"))))
		Expect(ae.installPlanned(context.Background(), model, nil)).To(MatchError(ContainSubstring("needs it for Fd")))
		Expect(ran).To(BeEmpty())
		Expect(install("Store")).To(Succeed())
		Expect(ran).To(Equal([]string{"Store"}))
	})
	It("plans no Homebrew when it is there, or nothing that needs it is left", func() {
		model.selections.excludedDefaults = map[string]bool{"Fd": true, "Finder": true}
		Expect(names()).To(Equal([]string{"Store"}))
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring("Homebrew"))
		model.selections.excludedDefaults = nil
		DeferCleanup(homebrew.SetForTesting("/homebrew-of-the-specs/bin", ""))
		Expect(names()).To(Equal([]string{"Fd", "Finder", "Store"}))
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring(homebrewQuestion))
	})
	It("leaves out what needs it and says why where it can't be installed", func() {
		DeferCleanup(homebrew.SetForTesting("", "no Intel"))
		Expect(names()).To(Equal([]string{"Store"}))
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(model.renderInstallPlan()).To(ContainSubstring("Not installed: Fd, Finder. They need Homebrew, which DevEx can't install here: no Intel."))
	})
	It("stops an automated setup before the first change", func() {
		// An automated setup plans for the system it runs on.
		DeferCleanup(types.PinCatalogOSForTesting(runtime.GOOS))
		for i := range model.settings.ApplicationOverrides {
			model.settings.ApplicationOverrides[i].Install[0].Platforms = []string{strings.Replace(runtime.GOOS, "darwin", "macos", 1)}
		}
		Expect(RunAutomatedSetup(context.Background(), model.repo, model.settings)).To(MatchError(And(
			ContainSubstring("this plan needs it for Fd, so nothing was changed"), ContainSubstring("devex install homebrew"), ContainSubstring("--skip-default"))))
	})
})
