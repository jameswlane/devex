//go:build linux

package setup

import (
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Implicit dependency execution contract", func() {
	var catalogDocker, catalogPostgreSQL types.CrossPlatformApp

	readCatalogApp := func(path ...string) types.CrossPlatformApp {
		var app types.CrossPlatformApp
		data, err := os.ReadFile(filepath.Join(append([]string{"..", "..", "..", "config", "applications"}, path...)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		return app
	}

	BeforeEach(func() {
		catalogDocker = readCatalogApp("development", "docker.yaml")
		catalogPostgreSQL = readCatalogApp("databases", "postgresql.yaml")
	})

	databaseModel := func(apps ...types.CrossPlatformApp) *SetupModel {
		return &SetupModel{step: StepConfirmation,
			system: SystemInfo{shells: []string{"bash"}, databases: []string{"PostgreSQL"},
				detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}},
			selections: UISelections{selectedDBs: map[int]bool{0: true}, skipDefaultApps: true},
			settings:   config.CrossPlatformSettings{ApplicationOverrides: apps},
		}
	}

	install := func(model *SetupModel) {
		installer := tui.NewStreamingInstallerWithExecutor(nil, mocks.NewMockRepository(), context.Background(), tui.NewDefaultCommandExecutor(), model.settings)
		Expect(installer.InstallApps(context.Background(), model.buildAppList(), model.settings)).To(Succeed())
	}

	Context("Docker for database selections", func() {
		It("plans Docker via apt on Ubuntu when a database requires it, and shows its packages and group hook", func(ctx SpecContext) {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return false }))
			model := databaseModel(catalogDocker, catalogPostgreSQL)
			plan := model.installPlan()
			Expect(plan).To(HaveLen(2))
			Expect(plan[0].app.Name).To(Equal("Docker"))
			Expect(plan[0].group).To(Equal(planDependency))
			Expect(plan[0].reason).To(Equal("databases: PostgreSQL"))
			Expect(plan[0].pluginStep).To(BeNil())
			Expect(plan[1].app.Name).To(Equal("PostgreSQL"))
			Expect(plan[1].app.SelectedOption().DependsOn).To(ConsistOf("docker"))

			model.refreshPluginPreviews(ctx, plan)
			view := model.renderInstallPlan()
			Expect(view).To(ContainSubstring("apt: docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin"))
			Expect(view).To(ContainSubstring("Update package lists once"))
			Expect(view).To(ContainSubstring("usermod -aG docker"))
			Expect(view).To(ContainSubstring("docker run -d --name postgres16"))
		})

		It("previews the Docker plugin's changes on Fedora when a database requires it", func() {
			original := describePluginStep
			DeferCleanup(func() { describePluginStep = original })
			var described []pluginStep
			describePluginStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) (sdk.Description, error) {
				described = append(described, step)
				return sdk.Description{SchemaVersion: sdk.DescriptionSchemaVersion, Plugin: step.plugin, Command: step.command, Actions: []sdk.PlannedAction{
					{Kind: sdk.ActionRepository, Target: "/etc/yum.repos.d/docker-ce.repo", Scope: sdk.ScopeSystem, Detail: "Docker's repository from https://download.docker.com/linux/fedora/docker-ce.repo"},
					{Kind: sdk.ActionService, Target: "docker.service", Scope: sdk.ScopeSystem, Detail: "enable and start"},
					{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add dev to the group"},
				}}, nil
			}
			model := databaseModel(catalogDocker, catalogPostgreSQL)
			model.system.detectedPlatform = platform.DetectionResult{OS: "linux", Distribution: "fedora"}
			plan := model.installPlan()
			Expect(plan).To(HaveLen(2))
			Expect(plan[0].app.Name).To(Equal("Docker"))

			model.refreshPluginPreviews(context.Background(), plan)
			Expect(described).To(Equal([]pluginStep{{plugin: "package-manager-docker", command: "ensure-installed", args: []string{"--add-user"}, minVersion: "0.5.12"}}))
			view := model.renderInstallPlan()
			Expect(view).To(ContainSubstring("plugin: package-manager-docker ensure-installed --add-user"))
			Expect(view).To(ContainSubstring("download.docker.com"))
			Expect(view).To(ContainSubstring("Service: docker.service — enable and start (system, needs sudo)"))
			Expect(view).To(ContainSubstring("Group: docker — add dev to the group"))
			Expect(view).To(ContainSubstring("docker run -d --name postgres16"))
		})

		It("plans no Docker for a database configured to install another way", func() {
			postgres := types.CrossPlatformApp{Name: "PostgreSQL", Category: "Databases",
				Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"postgresql"}}}}}
			plan := databaseModel(catalogDocker, postgres).installPlan()
			Expect(plan).To(HaveLen(1))
			Expect(plan[0].app.Name).To(Equal("PostgreSQL"))
		})

		It("installs nothing for a database the catalog does not define", func() {
			Expect(databaseModel(catalogDocker).installPlan()).To(BeEmpty())
		})

		It("skips an existing Docker and runs only the displayed container command", func() {
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return true, true }))
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "apt-get", "dpkg-query")
			recorder.Script("docker", []string{"container", "inspect", "--format", "{{.State.Status}}", "postgres16"}, sdktest.Response{ExitCode: 1})
			install(databaseModel(catalogDocker, catalogPostgreSQL))

			Expect(recorder.Calls("apt-get")).To(BeEmpty())
			calls := recorder.Calls("docker")
			Expect(calls).To(HaveLen(3))
			Expect(calls[0].Args).To(Equal([]string{"info"}))
			Expect(calls[1].Args).To(Equal([]string{"container", "inspect", "--format", "{{.State.Status}}", "postgres16"}))
			Expect(calls[2].Args).To(Equal([]string{"run", "-d", "--name", "postgres16", "--restart", "unless-stopped", "-p", "127.0.0.1:5432:5432", "-e", "POSTGRES_HOST_AUTH_METHOD=trust", "postgres:16"}))
			Expect(calls[2].ElevationRequested).To(BeFalse())
		})

		It("creates the container with sudo while the session cannot reach the daemon", func() {
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return true, true }))
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "apt-get", "dpkg-query")
			recorder.Script("docker", []string{"info"}, sdktest.Response{
				Stderr:   "permission denied while trying to connect to the Docker daemon socket at unix:///var/run/docker.sock",
				ExitCode: 1,
			})
			const socket = "unix:///var/run/docker.sock"
			recorder.Script("docker", []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}, sdktest.Response{Stdout: socket + "\n"})
			recorder.Script("docker", []string{"--host", socket, "container", "inspect", "--format", "{{.State.Status}}", "postgres16"}, sdktest.Response{ExitCode: 1})
			install(databaseModel(catalogDocker, catalogPostgreSQL))

			calls := recorder.Calls("docker")
			Expect(calls).To(HaveLen(5))
			for _, call := range calls[2:] { // sudo info, inspect, run
				Expect(call.ElevationRequested).To(BeTrue())
				Expect(call.Args[:2]).To(Equal([]string{"--host", socket}))
			}
			Expect(calls[4].Args[2]).To(Equal("run"))
		})

		It("leaves an existing container unchanged", func() {
			DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return true, true }))
			recorder := sdktest.NewRecorder(GinkgoT(), "docker", "apt-get", "dpkg-query")
			recorder.Script("docker", []string{"container", "inspect", "--format", "{{.State.Status}}", "postgres16"}, sdktest.Response{
				Stdout: "running\n",
			})
			install(databaseModel(catalogDocker, catalogPostgreSQL))

			for _, call := range recorder.Calls("docker") {
				Expect(call.Args[0]).NotTo(Equal("run"))
			}
		})
	})

	Context("mise for language selections", func() {
		It("sends only the displayed mise item to the mise plugin", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "mise", "curl")
			var installs []sdk.Request
			DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
				Expect(provider).To(Equal("mise"))
				status := sdk.StatusNotInstalled
				if req.Command == sdk.CommandInstall {
					installs = append(installs, req)
					status = sdk.StatusInstalled
				}
				return sdk.Response{Results: []sdk.Result{{Item: "Node.js", Status: status}}}, nil
			}))
			model := &SetupModel{step: StepConfirmation,
				system:     SystemInfo{shells: []string{"bash"}, languages: []string{"Node.js"}, detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}},
				selections: UISelections{selectedLangs: map[int]bool{0: true}, skipDefaultApps: true},
				settings:   config.CrossPlatformSettings{ProgrammingLanguages: []types.CrossPlatformApp{miseLanguage("Node.js", "node@lts")}},
			}
			view := model.renderInstallPlan()
			Expect(view).To(ContainSubstring(`mise: {"tools":[{"tool":"node","version":"lts"}]}`))
			install(model)

			Expect(recorder.Calls("curl")).To(BeEmpty())
			Expect(recorder.Calls("mise")).To(BeEmpty())
			Expect(installs).To(HaveLen(1))
			Expect(installs[0].Items).To(HaveLen(1))
			Expect(string(installs[0].Items[0])).To(MatchJSON(`{"id":"Node.js","tools":[{"tool":"node","version":"lts"}]}`))
		})
	})
})
