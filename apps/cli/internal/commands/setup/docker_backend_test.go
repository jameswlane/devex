package setup

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Docker backend in the setup wizard (#1740)", func() {
	const blocked = "Cannot start: choose how Docker Desktop runs Linux containers"
	var (
		home  string
		model *SetupModel
	)
	app := func(name, provider string, section map[string]any) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: name, Install: []types.InstallOption{{
			Provider: provider, Official: true, Platforms: []string{"windows"}, Config: section}}}
	}
	// finish runs the check that the screen waits for.
	finish := func(cmd tea.Cmd) {
		GinkgoHelper()
		Expect(cmd).NotTo(BeNil())
		after, _ := model.Update(cmd())
		model = after.(*SetupModel)
	}
	names := func() []string {
		plan := model.installPlan()
		found := make([]string, 0, len(plan))
		for _, item := range plan {
			found = append(found, item.app.Name)
		}
		return found
	}
	// choose presses c on the question until the backend is selected.
	choose := func(backend string) {
		GinkgoHelper()
		rows := model.confirmationRows(model.installPlan())
		model.cursor = len(rows) - 1
		for range 4 {
			if model.selections.backend.answer == backend {
				return
			}
			finish(model.cycleConfirmationChannel())
			model.cursor = len(model.confirmationRows(model.installPlan())) - 1
		}
		Expect(model.selections.backend.answer).To(Equal(backend))
	}
	// planHere plans for this terminal. A Windows test machine can run as
	// administrator, where Docker waits for another one.
	planHere := func() {
		oldPlan := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = oldPlan })
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Ready: apps}
		}
	}
	start := func() {
		var cmd tea.Cmd
		model, cmd = model.nextStep()
		finish(cmd)
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64")) // Docker VMM is not for Arm
		DeferCleanup(channels.SetWindowsForTesting(false, false))
		DeferCleanup(tui.SetDesktopStateForTesting(dockerdesktop.NotInstalled))
		oldCheck, oldBackends, oldSplit := installedAppsCheck, dockerBackends, splitsByTerminal
		DeferCleanup(func() { installedAppsCheck, dockerBackends, splitsByTerminal = oldCheck, oldBackends, oldSplit })
		splitsByTerminal = true
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
		dockerBackends = func(context.Context, string) ([]dockerdesktop.Backend, string) {
			return []dockerdesktop.Backend{{Name: types.BackendDockerVMM, Title: "Docker VMM", Effect: "No WSL."}, {Name: types.BackendWSL2, Title: "WSL 2", Effect: "Installs WSL."}}, ""
		}
		docker := app("Docker", "vendor", map[string]any{"url": "https://example.test/Docker.exe", "install_args": []any{"install", "--backend=wsl-2"}})
		docker.Default = true
		docker.Install[0].SystemRequirements.DockerDesktop = true
		redis := app("Redis", "docker", map[string]any{"packages": []any{"redis:8"}})
		redis.Default = true
		model = &SetupModel{
			step:       StepGitConfig,
			system:     SystemInfo{shells: []string{"powershell"}, detectedPlatform: platform.DetectionResult{OS: "windows", Distribution: "windows"}},
			git:        GitConfiguration{gitFullName: "Ada Lovelace", gitEmail: "ada@example.com"},
			selections: UISelections{selectedChannels: map[string]string{}},
			repo:       mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{docker, redis,
				app("WSL", types.InstallMethodWindowsFeature, map[string]any{"wsl": true}),
				app("Windows Hypervisor Platform", types.InstallMethodWindowsFeature, map[string]any{"features": []any{"HypervisorPlatform"}})}},
		}
	})

	It("asks before setup can start, then plans and saves the answer", func() {
		planHere()
		start()
		view := model.renderInstallPlan()
		Expect(view).To(And(ContainSubstring(dockerdesktop.BackendQuestion), ContainSubstring("[ ] Docker VMM: Recommended. No WSL."),
			ContainSubstring("[ ] WSL 2: Installs WSL."), ContainSubstring("[ ] Don't install Docker."), ContainSubstring(blocked)))
		Expect(view).NotTo(ContainSubstring("Cannot install: "))
		Expect(model.validatePlanChannels()).To(MatchError(errChooseBackend))
		Expect(names()).To(Equal([]string{"Docker", "Redis"}))

		choose(types.BackendDockerVMM)
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(ConsistOf("Windows Hypervisor Platform", "Docker", "Redis"))
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("[x] Docker VMM"), ContainSubstring("Note: Docker's installer makes Docker Desktop open each time you sign in"), ContainSubstring("Save backends: {Docker: docker-vmm} to ")))

		choose(types.BackendWSL2)
		Expect(names()).To(ConsistOf("WSL", "Docker", "Redis"))
		Expect(model.saveChoices(model.installPlan())).To(Succeed())
		path, _ := model.choicesPath()
		saved, err := fs.ReadFile(os.DirFS(filepath.Dir(path)), filepath.Base(path))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).To(ContainSubstring("backends:\n  Docker: wsl-2"))
	})
	It("leaves out Docker after a no, keeps the question and saves nothing", func() {
		start()
		choose(types.BackendNone)
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(Equal([]string{"Redis"}))
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("[x] Don't install Docker."), ContainSubstring("waiting for Docker. Install Docker Desktop")))
		Expect(model.backendsToSave()).To(BeEmpty())
		choose(types.BackendDockerVMM)
		Expect(names()).To(ContainElement("Docker"))
	})
	It("names the configured backend in the plan", func() {
		viper.Set("backends", map[string]any{"Docker": "docker-vmm"})
		planHere()
		start()
		Expect(model.renderInstallPlan()).To(ContainSubstring("Docker Desktop will run Linux containers with Docker VMM."))
	})
	It("has no conflict with a Docker that is declined", func() {
		other := app("Other", "vendor", map[string]any{"url": "https://example.test/Other.exe"})
		other.Default, other.Conflicts = true, []string{"Docker"}
		model.settings.ApplicationOverrides = append(model.settings.ApplicationOverrides, other)
		start()
		Expect(model.validatePlanChannels()).To(MatchError(ContainSubstring("Other")))
		choose(types.BackendNone)
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(ConsistOf("Redis", "Other"))
	})
	It("leaves out Docker and says why when nothing works on this PC", func() {
		dockerBackends = func(context.Context, string) ([]dockerdesktop.Backend, string) { return nil, "no virtualization" }
		start()
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(names()).To(Equal([]string{"Redis"}))
		Expect(model.renderInstallPlan()).To(And(ContainSubstring("no virtualization"), ContainSubstring("[x] Don't install Docker.")))
	})
	DescribeTable("doesn't ask when something already decided it", func(decide func(), backend string) {
		decide()
		start()
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring(dockerdesktop.BackendQuestion))
		Expect(model.validatePlanChannels()).To(Succeed())
		Expect(planApps(model.installPlan())).To(ContainElement(And(HaveField("Name", "Docker"), HaveField("Backend", backend))))
	},
		Entry("the configuration", func() { viper.Set("backends", map[string]any{"Docker": "hyper-v"}) }, types.BackendHyperV),
		Entry("WSL 2 that is there", func() { DeferCleanup(channels.SetWindowsForTesting(false, true)) }, types.BackendWSL2),
		Entry("an installed Docker Desktop", func() { DeferCleanup(channels.SetWindowsForTesting(true, false)) }, ""))
	It("refuses only Docker in an automated setup and lists the choices", func() {
		model.git.automated = true
		plan := model.installPlan()
		Expect(model.selections.conflicts.err).NotTo(HaveOccurred())
		warnings := map[string]string{}
		Expect(desktopWarnings(context.Background(), planApps(plan), nil, warnings)).To(HaveKey("Docker"))
		Expect(warnings["Docker"]).To(And(ContainSubstring("docker-vmm: "), ContainSubstring("wsl-2: "), ContainSubstring("backends: {Docker: ")))
	})
})
