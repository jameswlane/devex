package commands_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Provider requirements (#862)", func() {
	var settings config.CrossPlatformSettings

	pin := func(goos string, detected platform.DetectionResult) {
		DeferCleanup(channels.SetWindowsForTesting(false, false)) // a test machine can have WSL
		DeferCleanup(types.PinCatalogOSForTesting(goos))
		DeferCleanup(types.PinCatalogArchForTesting(detected.Architecture))
		DeferCleanup(types.PinCatalogPlatformForTesting(detected))
	}
	ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
	macos := platform.DetectionResult{OS: "darwin", Distribution: "macos", Version: "15.0", Architecture: "arm64"}
	windows := platform.DetectionResult{OS: "windows", Distribution: "windows", Version: "11", Architecture: "amd64"}

	selection := func(names ...string) []string {
		apps, _, err := agentapi.SelectApplications(context.Background(), settings, agentapi.PlanRequest{Names: names})
		Expect(err).NotTo(HaveOccurred())
		out := make([]string, 0, len(apps))
		for _, app := range apps {
			out = append(out, app.Name)
		}
		return out
	}

	catalogApp := func(name string) types.CrossPlatformApp {
		for _, app := range settings.GetAllApps() {
			if app.Name == name {
				return app
			}
		}
		Fail("no catalog app " + name)
		return types.CrossPlatformApp{}
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		// No mise, docker or other tool on PATH: every requirement is missing.
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded
	})

	It("plans curl before mise and Node.js on Ubuntu without curl", func() {
		pin("linux", ubuntu)
		Expect(selection("Node.js")).To(Equal([]string{"curl", "mise", "Node.js"}))

		request, err := catalogApp("mise").SelectedOption().ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"package-manager-mise", "ensure-installed"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Node.js"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"curl", "mise", "Node.js"}))

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "--dry-run", "Node.js"})
		Expect(cmd.Execute()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("Would install curl"))
		Expect(out.String()).To(ContainSubstring("Would install mise"))
		Expect(strings.Index(out.String(), "Would install curl")).To(BeNumerically("<", strings.Index(out.String(), "Would install mise")), out.String())
		Expect(strings.Index(out.String(), "Would install mise")).To(BeNumerically("<", strings.Index(out.String(), "Would install Node.js")), out.String())
	})

	It("skips curl for Node.js on Ubuntu when curl is already on PATH", func() {
		pin("linux", ubuntu)
		binDir := GinkgoT().TempDir()
		curl := "curl"
		if runtime.GOOS == "windows" {
			curl = "curl.exe"
		}
		Expect(os.WriteFile(filepath.Join(binDir, curl), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", binDir)

		Expect(selection("Node.js")).To(Equal([]string{"mise", "Node.js"}))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Node.js"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"mise", "Node.js"}))
	})

	It("plans mise before Node.js without curl on macOS", func() {
		pin("darwin", macos)
		Expect(selection("Node.js")).To(Equal([]string{"mise", "Node.js"}))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Node.js"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"mise", "Node.js"}))
	})

	It("plans curl before Claude Code on Ubuntu without curl", func() {
		pin("linux", ubuntu)
		Expect(selection("Claude Code")).To(Equal([]string{"Bubblewrap", "socat", "curl", "Claude Code"}))

		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Claude Code"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Bubblewrap", "socat", "curl", "Claude Code"}))

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "--dry-run", "Claude Code"})
		Expect(cmd.Execute()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("Would install curl"))
		Expect(strings.Index(out.String(), "Would install curl")).To(BeNumerically("<", strings.Index(out.String(), "Would install Claude Code")), out.String())
	})

	It("skips curl for Claude Code on Ubuntu when curl is already on PATH", func() {
		pin("linux", ubuntu)
		binDir := GinkgoT().TempDir()
		curl := "curl"
		if runtime.GOOS == "windows" {
			curl = "curl.exe"
		}
		Expect(os.WriteFile(filepath.Join(binDir, curl), []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", binDir)

		Expect(selection("Claude Code")).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Claude Code"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Bubblewrap", "socat", "Claude Code"}))
	})

	It("plans no curl for a curlpipe app on macOS", func() {
		pin("darwin", macos)
		Expect(selection("Kimi Code")).To(Equal([]string{"Kimi Code"}))
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Kimi Code"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Kimi Code"}))
	})

	It("plans PowerShell curlpipe mise before Node.js on Windows and keeps winget selectable", func() {
		pin("windows", windows)
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Node.js"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"mise", "Node.js"}))
		Expect(plan.Apps[0].Method).To(Equal("curlpipe"))
		Expect(plan.Apps[0].Channel).To(Equal("curlpipe"))
		Expect(plan.Apps[1].Method).To(Equal("mise"))

		miseApp := catalogApp("mise")
		opt := miseApp.SelectedOption()
		Expect(opt.Official).To(BeTrue())
		Expect(opt.Scope).To(Equal("user"))
		Expect(opt.Hooks.IsEmpty()).To(BeTrue())
		Expect(opt.DownloadURL()).To(Equal("https://github.com/jdx/mise/releases/latest/download/install.ps1"))
		Expect(opt.InstalledBinary()).To(Equal("mise"))
		Expect(opt.UninstallCommand()).To(And(
			ContainSubstring(`$HOME\.local\bin\mise.exe`),
			ContainSubstring(`$HOME\.local\bin\mise-shim.exe`),
			ContainSubstring(`Test-Path -LiteralPath $f`),
			ContainSubstring(`Remove-Item -LiteralPath $f`),
		))

		wingetApp, err := miseApp.WithChannel("winget")
		Expect(err).NotTo(HaveOccurred())
		alt := wingetApp.SelectedOption()
		Expect(alt.Provider).To(Equal("winget"))
		Expect(alt.Official).To(BeFalse())
		request, err := alt.ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"jdx.mise"}))
		Expect(request.Options).To(Equal([]string{"--scope=user"}))
		Expect(alt.UninstallCommand()).To(Equal("jdx.mise"))
	})

	It("takes the requirement from the provider, not from the catalog entry", func() {
		pin("linux", ubuntu)
		// A mise plugin whose manifest requires nothing.
		DeferCleanup(testhelper.PinFirstPartyProviders(providers.Provider{
			Name: "mise", Plugin: "package-manager-mise", Platforms: []string{"linux", "macos", "windows"}, Roles: []string{"runtimes"},
		}))
		Expect(selection("Node.js")).To(Equal([]string{"Node.js"}))
	})

	DescribeTable("plans Docker before a container database on every platform",
		func(goos string, detected platform.DetectionResult, wantProvider string) {
			pin(goos, detected)
			Expect(selection("PostgreSQL")).To(Equal([]string{"Docker", "PostgreSQL"}))
			Expect(catalogApp("Docker").SelectedOption().Provider).To(Equal(wantProvider))
		},
		Entry("Ubuntu: the apt provider installs Docker Engine", "linux", ubuntu, "apt"),
		Entry("Debian: the apt provider installs Docker Engine", "linux", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"}, "apt"),
		Entry("Fedora: the Docker plugin installs Docker Engine", "linux", platform.DetectionResult{OS: "linux", Distribution: "fedora", Architecture: "amd64"}, "plugin"),
		Entry("macOS: Docker Desktop from Docker's own download", "darwin", macos, "vendor"),
		Entry("Windows: Docker Desktop from Docker's own download", "windows", windows, "vendor"),
	)

	It("plans Flatpak before Zen Browser on Ubuntu with Flathub pre_install hook", func() {
		pin("linux", ubuntu)
		Expect(selection("Zen Browser")).To(Equal([]string{"Flatpak", "Zen Browser"}))

		opt := catalogApp("Zen Browser").SelectedOption()
		request, err := opt.ResolvePackages()
		Expect(err).NotTo(HaveOccurred())
		Expect(request.Packages).To(Equal([]string{"app.zen_browser.zen"}))
		Expect(opt.Hooks.PreInstall).To(ContainElement(SatisfyAll(
			HaveField("Scope", "system"),
			HaveField("Shell", And(
				ContainSubstring("flatpak remote-add"),
				ContainSubstring("flathub"),
			)),
		)))
	})

	It("rejects a catalog entry that lists its provider's own tool", func() {
		pin("linux", ubuntu)
		dir := filepath.Join(settings.GetConfigDir(), "applications", "custom")
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		entry := types.CrossPlatformApp{
			Name: "Custom Tool", Category: "Custom", DependsOn: []string{"mise"},
			Install: []types.InstallOption{{
				Provider: "mise",
				Config:   map[string]any{"tools": []any{map[string]any{"tool": "custom-tool", "version": "latest"}}},
			}},
		}
		data, err := yaml.Marshal(entry)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "custom-tool.yaml"), data, 0o600)).To(Succeed())

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring(`Remove "mise": the mise provider requires it`))))
	})

	It("keeps the shipped catalog free of provider-tool dependencies", func() {
		pin("linux", ubuntu)
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		for _, diagnostic := range result.Diagnostics {
			Expect(diagnostic.Message).NotTo(ContainSubstring("provider requires it"), "%+v", diagnostic)
		}
	})

	Describe("uninstall", func() {
		var (
			repo *mocks.MockRepository
			out  bytes.Buffer
		)
		run := func(dryRun bool, args ...string) error {
			out.Reset()
			viper.Set("dry-run", dryRun)
			cmd := commands.NewUninstallCmd(repo, settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(args)
			return cmd.Execute()
		}

		BeforeEach(func() {
			pin("linux", ubuntu)
			repo = mocks.NewMockRepository()
			// Real tracking rows hold only names; the provider comes from the catalog.
			for _, name := range []string{"mise", "Node.js", "Docker", "PostgreSQL"} {
				Expect(repo.AddApp(name)).To(Succeed())
			}
		})

		It("keeps mise while Node.js still installs through it", func() {
			err := run(true, "--app", "mise")
			Expect(err).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("mise is still used to install Node.js"))
			Expect(out.String()).NotTo(ContainSubstring("Would uninstall mise"))
		})

		It("keeps mise while Node.js installs through it even with no plugin metadata", func() {
			DeferCleanup(providers.PinForTesting())
			err := run(true, "--app", "mise")
			Expect(err).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("mise is still used to install Node.js"))
		})

		It("keeps mise when the cached metadata describes other providers but not mise", func() {
			DeferCleanup(providers.PinForTesting(providers.Provider{Name: "apt", Plugin: "package-manager-apt", Platforms: []string{"linux"}}))
			err := run(true, "--app", "mise")
			Expect(err).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("mise is still used to install Node.js"))
		})

		It("refuses to preview removal when provider metadata is unavailable", func() {
			DeferCleanup(providers.PinForTesting())
			Expect(run(true, "--apps", "Docker,PostgreSQL")).To(MatchError(ContainSubstring("plugin_unavailable")))
			Expect(out.String()).To(ContainSubstring("Would not remove PostgreSQL"))
			Expect(out.String()).NotTo(ContainSubstring("Would uninstall"))
		})

		It("removes Docker after PostgreSQL when both go in one command", func() {
			Expect(run(true, "--apps", "Docker,PostgreSQL")).To(Succeed(), out.String())
			text := out.String()
			Expect(text).To(ContainSubstring("Would uninstall Docker"))
			Expect(strings.Index(text, "Would uninstall PostgreSQL")).To(BeNumerically("<", strings.Index(text, "Would uninstall Docker")), text)
		})

		It("reads a tracked app's provider from its receipt when no definition resolves", func() {
			Expect(repo.AddApp("Retired Container")).To(Succeed())
			Expect(repo.Set(inventory.ReceiptKey("Retired Container"), `{"manager":"docker"}`)).To(Succeed())
			Expect(run(true, "--apps", "Docker,PostgreSQL")).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("Docker is still used to install Retired Container"))
		})

		It("removes Docker anyway with --force", func() {
			Expect(run(true, "--app", "Docker", "--force")).To(Succeed(), out.String())
			Expect(out.String()).To(ContainSubstring("Would uninstall Docker"))
		})

		DescribeTable("keeps a shared runtime while another application uses it",
			func(tool, user string) {
				if tool != "Node.js" { // tracked by BeforeEach
					Expect(repo.AddApp(tool)).To(Succeed())
				}
				Expect(run(true, "--app", tool)).To(Succeed(), out.String())

				Expect(repo.AddApp(user)).To(Succeed())
				Expect(run(true, "--app", tool)).To(HaveOccurred())
				Expect(out.String()).To(ContainSubstring(tool + " is still used to install " + user))
				Expect(out.String()).NotTo(ContainSubstring("Would uninstall " + tool))

				Expect(run(true, "--app", tool, "--force")).To(Succeed(), out.String())
				Expect(out.String()).To(ContainSubstring("Would uninstall " + tool))

				Expect(run(true, "--apps", tool+","+user)).To(Succeed(), out.String())
				text := out.String()
				Expect(text).To(And(ContainSubstring("Would uninstall "+user), ContainSubstring("Would uninstall "+tool)))
				Expect(strings.Index(text, "Would uninstall "+user)).To(BeNumerically("<", strings.Index(text, "Would uninstall "+tool)), text)
			},
			Entry("uv", "uv", "Mistral Vibe"),
			Entry("Node.js", "Node.js", "Vercel CLI"),
		)

		It("removes a runtime's users, the runtime and its provider in that order", func() {
			Expect(repo.AddApp("Vercel CLI")).To(Succeed())
			// The catalog has no uninstall command for mise, so its own removal fails.
			Expect(run(true, "--apps", "mise,Node.js,Vercel CLI")).To(MatchError(ContainSubstring("manual removal required for [mise]")))
			text := out.String()
			order := make([]int, 0, 3)
			for _, line := range []string{"Would uninstall Vercel CLI", "Would uninstall Node.js", "Would not remove mise"} {
				order = append(order, strings.Index(text, line))
			}
			Expect(order).To(HaveEach(BeNumerically(">=", 0)), text)
			Expect(slices.IsSorted(order)).To(BeTrue(), text)
		})

		It("keeps Docker when the container that used it fails to uninstall in the same run", func() {
			installer := &containerFailingInstaller{}
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return installer }))
			Expect(run(false, "--apps", "Docker,PostgreSQL", "--keep-config", "--keep-data")).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("Docker is still used to install PostgreSQL"), out.String())
			Expect(installer.calls).To(HaveLen(1), "only the container removal ran: %v", installer.calls)
			_, err := repo.GetApp("Docker")
			Expect(err).NotTo(HaveOccurred())
		})

		It("keeps Docker when a selected container without a tracking row fails to uninstall", func() {
			Expect(repo.DeleteApp("PostgreSQL")).To(Succeed())
			installer := &containerFailingInstaller{}
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return installer }))
			Expect(run(false, "--apps", "Docker,PostgreSQL", "--keep-config", "--keep-data")).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("Docker is still used to install PostgreSQL"), out.String())
			Expect(installer.calls).To(HaveLen(1), "only the container removal ran: %v", installer.calls)
		})

		It("keeps Docker and makes no removal calls without provider metadata", func() {
			DeferCleanup(providers.PinForTesting())
			Expect(repo.DeleteApp("PostgreSQL")).To(Succeed())
			installer := &containerFailingInstaller{}
			DeferCleanup(commands.SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return installer }))
			Expect(run(false, "--apps", "Docker,PostgreSQL", "--keep-config", "--keep-data")).To(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("Docker is still used to install PostgreSQL"), out.String())
			Expect(installer.calls).To(BeEmpty())
		})
	})
})

// containerFailingInstaller fails every removal, so the first one (the
// container) fails and anything after it would be recorded.
type containerFailingInstaller struct{ calls []string }

func (i *containerFailingInstaller) Install(string, types.Repository) error { return nil }
func (i *containerFailingInstaller) Uninstall(command string, _ types.Repository) error {
	i.calls = append(i.calls, command)
	return errors.New("container removal failed")
}
func (i *containerFailingInstaller) IsInstalled(string) (bool, error) { return true, nil }
