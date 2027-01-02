package commands

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Docker backend question (#1740)", func() {
	const (
		original = "# keep this\nverbose: false\n"
		filename = "project.yaml"
		question = "Which one? [1/2/n, q to cancel]"
		confirm  = "Install this plan? [y/N]"
	)
	var (
		settings  config.CrossPlatformSettings
		repo      *mocks.MockRepository
		home      string
		out       bytes.Buffer
		installed []string
	)
	read := func() string {
		b, err := fs.ReadFile(os.DirFS(home), filename)
		Expect(err).NotTo(HaveOccurred())
		return string(b)
	}
	run := func(input string, args ...string) error {
		out.Reset()
		installed = nil
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(input))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	configure := func(text string) {
		Expect(os.WriteFile(filepath.Join(home, filename), []byte(text), 0o600)).To(Succeed())
		Expect(viper.ReadInConfig()).To(Succeed())
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("PATH", home)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64")) // Docker VMM is not for Arm
		DeferCleanup(channels.SetWindowsForTesting(false, false))
		viper.SetConfigFile(filepath.Join(home, filename))
		configure(original)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		app := func(name, provider string, section map[string]any) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Category: "Utilities", Description: name, Install: []types.InstallOption{{
				Provider: provider, Official: true, Platforms: []string{"windows"}, Config: section}}}
		}
		docker := app("Docker", "vendor", map[string]any{
			"url": "https://example.test/Docker.exe", "publisher": "Docker Inc", "product": "Docker Desktop",
			"install_args": []any{"install", "--quiet", "--user", "--backend=wsl-2"},
			"verification": map[string]any{"policy": "required", "checksum_url": "https://example.test/checksums.txt"}})
		docker.Install[0].Scope = "user"
		docker.Install[0].SystemRequirements.DockerDesktop = true
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
			docker,
			app("WSL", types.InstallMethodWindowsFeature, map[string]any{"wsl": true}),
			app("Windows Hypervisor Platform", types.InstallMethodWindowsFeature, map[string]any{"features": []any{"VirtualMachinePlatform", "HypervisorPlatform"}}),
			app("Editor", "winget", map[string]any{"packages": []any{"Fixture.Editor"}}),
		}}
		oldTerm, oldStart, oldBackends := installHasTerminal, startInteractiveInstall, dockerBackends
		DeferCleanup(func() {
			installHasTerminal, startInteractiveInstall, dockerBackends = oldTerm, oldStart, oldBackends
		})
		installHasTerminal = func(*cobra.Command) bool { return true }
		dockerBackends = func(context.Context, string) ([]dockerdesktop.Backend, string) {
			return []dockerdesktop.Backend{{Name: types.BackendDockerVMM, Title: "Docker VMM", Effect: "No WSL. Turns on two Windows features."}, {Name: types.BackendWSL2, Title: "WSL 2", Effect: "Installs Windows Subsystem for Linux."}}, ""
		}
		startInteractiveInstall = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings, _ io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			for _, a := range apps {
				installed = append(installed, a.Name+"="+a.Backend)
			}
			return nil
		}
	})

	It("saves and reuses the Windows backend with a partial provider index (#1752)", func(ctx SpecContext) {
		configure("applications: [Docker]\n")
		available, err := testhelper.FirstPartyProviders()
		Expect(err).NotTo(HaveOccurred())
		var partial []providers.Provider
		for _, provider := range available {
			if provider.Name != "mise" {
				partial = append(partial, provider)
			}
		}
		DeferCleanup(providers.PinForTesting(partial...))
		viper.Set("skip-plugin-download", true)
		settings.Catalog = &catalog.Result{Source: "registry", Apps: []types.CrossPlatformApp{
			{Name: "amp-acp", Category: "Utilities", Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"windows"}, Config: map[string]any{"tools": []string{"amp-acp"}}}}},
		}}
		Expect(run("2\ny\n", "Docker")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(question))
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(question))
		Expect(installed).To(ContainElement("Docker=wsl-2"))
		Expect(agentapi.CheckConfiguredSelection(ctx, settings)).To(MatchError(ContainSubstring(`unknown provider "mise"`)))
	})
	It("reports malformed choice sections before the backend question", func() {
		configure("channels: {other: [apt]}\n")
		Expect(run("2\ny\n", "Docker")).To(MatchError(And(ContainSubstring(filepath.Join(home, filename)), ContainSubstring("channels.other must be a non-empty string"))))
		Expect(out.String()).NotTo(ContainSubstring(question))
		Expect(installed).To(BeEmpty())
	})
	It("asks, lists what the choice changes, and saves it", func() {
		Expect(run("7\n1\ny\n", "Docker", "Editor")).To(Succeed())
		Expect(out.String()).To(And(
			ContainSubstring(dockerdesktop.BackendQuestion),
			ContainSubstring("1. Docker VMM  Recommended. No WSL."),
			ContainSubstring("2. WSL 2       Installs"),
			ContainSubstring("n. Don't install Docker"),
			ContainSubstring("Enter 1, 2 or n."),
			ContainSubstring("Would install Windows Hypervisor Platform"),
			ContainSubstring("makes Docker Desktop open each time you sign in"),
			ContainSubstring("Save backends: {Docker: docker-vmm} to "),
		))
		Expect(strings.Count(out.String(), question)).To(Equal(2))
		Expect(installed).To(Equal([]string{"Windows Hypervisor Platform=", "Docker=docker-vmm", "Editor="}))
		Expect(read()).To(Equal(original + "backends:\n  Docker: docker-vmm\n"))
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(question))
		Expect(installed).To(ContainElement("Docker=docker-vmm"))
	})
	It("repeats in the plan what Docker's installer changes for all users", func() {
		viper.Set("dry-run", true)
		const users, hyperV = "adds the account that approves the installation to the docker-users group", "turns on Hyper-V"
		configure("backends: {Docker: docker-vmm}\n")
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).NotTo(Or(ContainSubstring(users), ContainSubstring(hyperV)))
		configure("backends: {Docker: hyper-v}\n")
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring(users), ContainSubstring(hyperV), ContainSubstring("an administrator must add yours")))
		settings.ApplicationOverrides[0].Install[0].Provider = "winget"
		settings.ApplicationOverrides[0].Install[0].Config = map[string]any{"packages": []any{"Docker.DockerDesktop"}}
		configure("backends: {Docker: docker-vmm}\n")
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring(users), ContainSubstring("also turns on Hyper-V where Windows has it")))
	})
	It("installs WSL as its own item, only when it is chosen", func() {
		Expect(run("2\ny\n", "Docker")).To(Succeed())
		Expect(installed).To(Equal([]string{"WSL=", "Docker=wsl-2"}))
		Expect(read()).To(ContainSubstring("Docker: wsl-2"))
	})
	It("leaves out Docker after a no and installs the rest", func() {
		Expect(run("n\n", "Docker", "Editor")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Docker won't be installed. To install it later, run 'devex install docker'."))
		Expect(out.String()).NotTo(ContainSubstring(confirm))
		Expect(installed).To(Equal([]string{"Editor="}))
		Expect(read()).To(Equal(original))
	})
	DescribeTable("changes nothing", func(input, text string) {
		Expect(run(input, "Docker")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(text))
		Expect(installed).To(BeEmpty())
		Expect(read()).To(Equal(original))
	},
		Entry("no", "n\n", "won't be installed"),
		Entry("cancel", "q\n", "Nothing was changed."),
		Entry("end of input", "", "Nothing was changed."),
		Entry("the plan refused", "1\nn\n", "Nothing was changed."))
	It("uses a configured backend without a question", func() {
		configure("backends: {docker: HYPER-V}\n")
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(dockerdesktop.BackendQuestion))
		Expect(installed).To(Equal([]string{"Docker=hyper-v"}))
	})
	It("refuses an unknown backend", func() {
		configure("backends: {Docker: podman}\n")
		Expect(run("", "Docker")).To(MatchError(ContainSubstring(`Docker has no backend "podman"; set backends: {Docker: ...} to docker-vmm, wsl-2, hyper-v`)))
		Expect(installed).To(BeEmpty())
	})
	It("uses a WSL 2 that is there and says so", func() {
		DeferCleanup(channels.SetWindowsForTesting(false, true))
		Expect(run("", "Docker")).To(Succeed())
		Expect(installed).To(Equal([]string{"WSL=", "Docker=wsl-2"}))
		Expect(read()).To(Equal(original))
	})
	It("asks when winget's install for all users would add Hyper-V to a WSL 2 that is there", func() {
		DeferCleanup(channels.SetWindowsForTesting(false, true))
		settings.ApplicationOverrides[0].Install[0].Provider = "winget"
		settings.ApplicationOverrides[0].Install[0].Config = map[string]any{"packages": []any{"Docker.DockerDesktop"}}
		Expect(run("q\n", "Docker")).To(Succeed())
		Expect(out.String()).To(ContainSubstring(dockerdesktop.BackendQuestion))
		Expect(installed).To(BeEmpty())
	})
	It("says why and installs the rest when Docker has no backend for this PC", func() {
		dockerBackends = func(context.Context, string) ([]dockerdesktop.Backend, string) { return nil, "no virtualization" }
		Expect(run("", "Docker", "Editor")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("no virtualization"), ContainSubstring("Docker won't be installed.")))
		Expect(installed).To(Equal([]string{"Editor="}))
	})
	It("neither asks for nor saves a channel of a Docker that is declined", func() {
		docker := &settings.ApplicationOverrides[0]
		docker.Install = append(docker.Install, types.InstallOption{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []any{"Docker.DockerDesktop"}}})
		docker.Install[1].SystemRequirements.DockerDesktop = true
		settings.ApplicationOverrides[3].Install[0].DependsOn = []string{"Docker"}
		Expect(run("2\nn\n", "Editor")).To(Succeed())
		Expect(strings.Count(out.String(), "Choose a channel for Docker")).To(Equal(1))
		Expect(strings.Index(out.String(), "Choose a channel")).To(BeNumerically("<", strings.Index(out.String(), question)))
		Expect(out.String()).NotTo(ContainSubstring(confirm))
		Expect(read()).To(Equal(original))
	})
	It("doesn't ask for a Docker Desktop that is installed", func() {
		DeferCleanup(channels.SetWindowsForTesting(true, false))
		Expect(run("", "Docker")).To(Succeed())
		Expect(out.String()).NotTo(ContainSubstring(dockerdesktop.BackendQuestion))
		Expect(installed).To(Equal([]string{"Docker="}))
	})
	It("stops for Docker without a terminal, lists the choices and adds nothing", func() {
		installHasTerminal = func(*cobra.Command) bool { return false }
		viper.Set("dry-run", true)
		Expect(run("", "Docker", "Editor")).To(Succeed())
		Expect(out.String()).To(And(
			ContainSubstring("FAILED backend: "+dockerdesktop.BackendQuestion),
			ContainSubstring("docker-vmm: "), ContainSubstring("wsl-2: "),
			ContainSubstring("Cannot install Docker"), ContainSubstring("Would install Editor")))
		Expect(out.String()).NotTo(ContainSubstring("Would install W"))
	})
	It("refuses Docker in the JSON plan while nobody chose", func() {
		viper.Set("dry-run", true)
		Expect(run("", "Docker", "Editor", "--format", "json")).To(HaveOccurred())
		Expect(out.String()).To(And(ContainSubstring(`"refused":"Docker system requirements failed: `), ContainSubstring("docker-vmm: ")))
		Expect(out.String()).NotTo(ContainSubstring("package_install\"],\"privileges\":\"system"))
	})
	It("shows the backend in the plan as JSON", func() {
		configure("backends: {Docker: docker-vmm}\n")
		viper.Set("dry-run", true)
		Expect(run("", "Docker", "--format", "json")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring(`"backend":"docker-vmm"`), ContainSubstring(`"dependencies":["Windows Hypervisor Platform"]`),
			ContainSubstring(`"notes":["Docker Desktop will run Linux containers with `)))
	})
})
