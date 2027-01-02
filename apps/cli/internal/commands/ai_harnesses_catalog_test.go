package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var hexSHA256 = regexp.MustCompile(`^[0-9a-f]{64}$`)

var _ = Describe("AI Agent Harnesses catalog", func() {
	var (
		homeDir   string
		settings  config.CrossPlatformSettings
		harnesses map[string]types.CrossPlatformApp
		files     []string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
		}))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(platform.SetGraphicalDesktopForTesting(true))

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")

		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		settings = loaded

		harnesses = map[string]types.CrossPlatformApp{}
		files = nil
		Expect(fs.WalkDir(shipconfig.Files, "applications/ai-agents", func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return walkErr
			}
			data, readErr := fs.ReadFile(shipconfig.Files, path)
			if readErr != nil {
				return readErr
			}
			var app types.CrossPlatformApp
			if unmarshalErr := yaml.Unmarshal(data, &app); unmarshalErr != nil {
				return unmarshalErr
			}
			if app.Category != "AI Agent Harnesses" {
				return nil
			}
			harnesses[app.Name] = app
			files = append(files, filepath.Base(path))
			return nil
		})).To(Succeed())
		sort.Strings(files)
	})

	It("ships and strictly validates every AI agent harness definition", func() {
		Expect(files).To(Equal([]string{
			"amux.yaml",
			"claude-squad.yaml",
			"cmux.yaml",
			"conductor.yaml",
			"herdr.yaml",
			"openchamber.yaml",
			"orca.yaml",
			"paseo.yaml",
			"superset.yaml",
			"t3-code.yaml",
		}))

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "diagnostics: %+v", result.Diagnostics)
		Expect(result.Warnings).To(BeZero())

		for name, app := range harnesses {
			Expect(app.Default).To(BeFalse(), "%s must opt in with default: false", name)
			Expect(app.Category).To(Equal("AI Agent Harnesses"), name)
			Expect(app.ConfigFiles).To(BeEmpty(), "%s must not list user config in config_files", name)

			for _, rawOpt := range app.Install {
				opt := app.ResolvedOption(rawOpt)
				Expect(opt.CleanupFiles()).To(BeEmpty(), "%s must not list user data in cleanup_files", name)
				Expect(opt.ConfigFiles).To(BeEmpty(), "%s must not list user config in config_files", name)
				if opt.Provider != "curlpipe" {
					continue
				}
				label := opt.OptionID()
				if strings.HasPrefix(opt.DownloadURL(), "https://github.com/") {
					verification, _ := opt.Config["verification"].(map[string]any)
					sha, _ := verification["sha256"].(string)
					Expect(hexSHA256.MatchString(sha)).To(BeTrue(), "%s (%s) release archive must pin a 64-hex sha256", name, label)
					destination, _ := opt.Config["destination"].(string)
					Expect(destination).To(HavePrefix("/"), "%s (%s) release archive must declare an absolute destination", name, label)
				} else if opt.DownloadURL() != "" {
					Expect(opt.Scope).To(Equal("user"), "%s (%s) script curlpipe must use scope: user", name, label)
					Expect(opt.DownloadURL()).To(HavePrefix("https://"), "%s (%s) curlpipe must use HTTPS url", name, label)
				}
				Expect(opt.InstalledBinary()).NotTo(BeEmpty(), "%s (%s) curlpipe must declare installed_binary", name, label)
				Expect(opt.UninstallCommand()).NotTo(BeEmpty(), "%s (%s) curlpipe must declare uninstall_command", name, label)
			}
		}

		// Selecting AI Coding Agents must not pull in harnesses.
		agentApps, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{Categories: []string{"AI Coding Agents"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(agentApps).NotTo(BeEmpty())
		for _, app := range agentApps {
			Expect(harnesses).NotTo(HaveKey(app.Name))
		}
	})

	DescribeTable("resolves each Linux-supported AI agent harness on Ubuntu 24.04 amd64",
		func(name, wantMethod, wantScope string, wantGraphical, wantSelfUpdating bool, wantDeps []string) {
			app, ok := harnesses[name]
			Expect(ok).To(BeTrue(), "expected %s in AI Agent Harnesses catalog", name)

			Expect(app.RequiresGraphicalDesktop()).To(Equal(wantGraphical), name)
			if wantGraphical {
				Expect(app.DesktopEnvironments).To(Equal([]string{types.DesktopEnvironmentGraphical}), name)
			} else {
				Expect(app.DesktopEnvironments).To(Equal([]string{"all"}), name)
			}

			ubuntu := platform.DetectionResult{
				OS:               "linux",
				Distribution:     "ubuntu",
				DistributionLike: []string{"debian"},
				Version:          "24.04",
				Architecture:     "amd64",
			}
			resolved, hasOpt := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(hasOpt).To(BeTrue(), name)
			Expect(resolved.Provider).To(Equal(wantMethod), name)
			Expect(resolved.Scope).To(Equal(wantScope), name)
			Expect(resolved.SelfUpdating).To(Equal(wantSelfUpdating), name)
			Expect(resolved.Official).To(BeTrue(), name)

			if wantMethod == "deb" {
				Expect(resolved.DownloadURL()).To(HavePrefix("https://"), name)
				verification, _ := resolved.Config["verification"].(map[string]any)
				sha, _ := verification["sha256"].(string)
				Expect(hexSHA256.MatchString(sha)).To(BeTrue(), "%s .deb must pin verification.sha256", name)
				Expect(resolved.UninstallCommand()).To(Equal(resolved.InstallCommand()), name)
			}
			if wantMethod == "mise" {
				Expect(miseSpecs(resolved)).NotTo(BeEmpty(), name)
				Expect(miseRemovedTools(resolved)).NotTo(BeEmpty(), name)
			}

			// On a host without the dependencies, each is installed first (#721).
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(ContainElement(name))
			for _, dep := range wantDeps {
				if dep == "Node.js" && resolved.Provider == "mise" && strings.Contains(miseSpecs(resolved), "node@") {
					Expect(plan.DependencyOrder).NotTo(ContainElement(dep), "%s's own mise command installs Node", name)
					continue
				}
				Expect(plan.DependencyOrder).To(ContainElement(dep), "%s plan must include dependency %s", name, dep)
			}

			var planned *agentapi.PlannedApp
			for i := range plan.Apps {
				if plan.Apps[i].Name == name {
					planned = &plan.Apps[i]
					break
				}
			}
			Expect(planned).NotTo(BeNil())
			Expect(planned.Method).To(Equal(wantMethod))
			Expect(planned.Plugin).To(Equal("package-manager-" + wantMethod))

			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"install", "--dry-run", name})
			Expect(cmd.Execute()).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Would install " + name))

			if wantGraphical {
				restoreHeadless := platform.SetGraphicalDesktopForTesting(false)
				defer restoreHeadless()

				headlessPlan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
				Expect(err).NotTo(HaveOccurred())
				Expect(headlessPlan.Apps).To(BeEmpty())
				Expect(headlessPlan.Warnings).To(ContainElement(agentapi.HeadlessSkipMessage(name)))

				var headlessOut bytes.Buffer
				headlessCmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
				headlessCmd.SetOut(&headlessOut)
				headlessCmd.SetErr(&headlessOut)
				headlessCmd.SetArgs([]string{"install", "--dry-run", name})
				Expect(headlessCmd.Execute()).To(Succeed())
				Expect(headlessOut.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage(name)))
				Expect(headlessOut.String()).NotTo(ContainSubstring("Would install"))
			}
		},
		Entry("Orca", "Orca", "deb", "", true, true, nil),
		Entry("Herdr", "Herdr", "curlpipe", "user", false, true, nil),
		Entry("T3 Code", "T3 Code", "curlpipe", "user", false, true, nil),
		Entry("Claude Squad", "Claude Squad", "curlpipe", "", false, false, []string{"tmux", "git", "GitHub CLI"}),
		Entry("Superset", "Superset", "deb", "", true, true, []string{"git"}),
		Entry("OpenChamber", "OpenChamber", "mise", "", false, false, []string{"Node.js"}),
		Entry("Paseo", "Paseo", "mise", "", false, false, []string{"Node.js"}),
		Entry("amux", "amux", "curlpipe", "user", false, false, []string{"git", "tmux", "Rust"}),
	)

	DescribeTable("skips macOS-only harnesses cleanly on Linux with a clear message",
		func(name string) {
			app, ok := harnesses[name]
			Expect(ok).To(BeTrue(), "expected %s in AI Agent Harnesses catalog", name)
			Expect(app.IsSupported()).To(BeFalse())
			_, hasLinux := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(hasLinux).To(BeFalse())
			macOpt, hasMac := app.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
			Expect(hasMac).To(BeTrue())
			Expect(macOpt.Provider).To(Equal("brew"))
			Expect(macOpt.Config).To(HaveKeyWithValue("cask", true))
			Expect(macOpt.Official).To(Equal(name == "cmux"), "Conductor offers only its own download")

			wantSkip := agentapi.UnsupportedOSSkipMessage(name, "linux", []string{"macOS"})

			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Apps).To(BeEmpty())
			Expect(plan.DependencyOrder).To(BeEmpty())
			Expect(plan.Warnings).To(ContainElement(wantSkip))

			var out bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs([]string{"install", "--dry-run", name})
			Expect(cmd.Execute()).To(Succeed())
			Expect(out.String()).To(ContainSubstring(wantSkip))
			Expect(out.String()).NotTo(ContainSubstring("Would install"))

			var jsonOut bytes.Buffer
			jsonCmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			jsonCmd.SetOut(&jsonOut)
			jsonCmd.SetErr(&bytes.Buffer{})
			jsonCmd.SetArgs([]string{"install", "--dry-run", "--format", "json", name})
			Expect(jsonCmd.Execute()).To(Succeed())

			var decoded struct {
				Apps     []agentapi.PlannedApp `json:"apps"`
				Warnings []string              `json:"warnings"`
				Roots    []string              `json:"roots"`
				Digest   string                `json:"digest"`
			}
			Expect(json.Unmarshal(jsonOut.Bytes(), &decoded)).To(Succeed())
			Expect(decoded.Apps).To(BeEmpty())
			Expect(decoded.Roots).To(BeEmpty())
			Expect(decoded.Warnings).To(Equal([]string{wantSkip}))
			Expect(decoded.Digest).To(MatchRegexp(`^sha256:[0-9a-f]{64}$`))

			// On macOS, the same harness is supported.
			restoreDarwin := types.PinCatalogOSForTesting("darwin")
			defer restoreDarwin()
			Expect(app.IsSupported()).To(BeTrue())
		},
		Entry("Conductor", "Conductor"),
		Entry("cmux", "cmux"),
	)

	It("leaves the T3 Code background service to upstream's own service and uninstall commands", func() {
		app := harnesses["T3 Code"]
		opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(opt.Hooks.PostInstall).NotTo(BeEmpty())
		for _, hook := range opt.Hooks.PostInstall {
			Expect(hook.Scope).To(Or(BeEmpty(), Equal("user")))
			Expect(hook.Shell).NotTo(ContainSubstring("systemd/user"), "upstream `t3 service install` owns t3code.service")
			for _, line := range strings.Split(hook.Shell, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "echo ") {
					continue
				}
				Expect(trimmed).NotTo(ContainSubstring("systemctl"), "T3 Code install must not touch systemd")
				Expect(trimmed).NotTo(ContainSubstring("t3 service install"), "T3 Code install must not enable the service")
			}
			Expect(hook.Shell).To(ContainSubstring("t3 service install"), "must print how to enable the service")
		}
		Expect(opt.UninstallCommand()).To(ContainSubstring(`"$HOME/.local/bin/t3" uninstall --yes`))
		Expect(opt.UninstallCommand()).NotTo(ContainSubstring("rm -rf"), "t3 uninstall keeps ~/.t3/userdata and service.env")
	})

	It("installs a user systemd service for amux bound to localhost without auto-enabling, and cleans it up on uninstall", func() {
		for _, tc := range []struct {
			name        string
			unitName    string
			localhost   string
			keepDataDir string
		}{
			{name: "amux", unitName: "amux-server.service", localhost: "127.0.0.1", keepDataDir: ".amux"},
		} {
			app := harnesses[tc.name]
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(ok).To(BeTrue(), tc.name)
			Expect(opt.Hooks.PostInstall).NotTo(BeEmpty(), tc.name)
			shell := opt.Hooks.PostInstall[0].Shell
			Expect(opt.Hooks.PostInstall[0].Scope).To(Or(BeEmpty(), Equal("user")), tc.name)
			Expect(shell).To(ContainSubstring(".local/share/systemd/user"), tc.name)
			Expect(shell).To(ContainSubstring(tc.unitName), tc.name)
			Expect(shell).To(ContainSubstring(tc.localhost), tc.name)
			Expect(shell).NotTo(ContainSubstring("/etc/systemd/system"), tc.name)
			// Must NOT execute systemctl enable/start (only print instructions to enable it).
			for _, line := range strings.Split(shell, "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "echo ") || strings.HasPrefix(trimmed, "printf ") || strings.HasPrefix(trimmed, "#") {
					continue
				}
				Expect(trimmed).NotTo(ContainSubstring("systemctl --user enable"), "%s must not auto-enable service", tc.name)
				Expect(trimmed).NotTo(ContainSubstring("systemctl --user start"), "%s must not auto-start service", tc.name)
			}
			Expect(shell).To(ContainSubstring("systemctl --user enable --now "+tc.unitName), "%s must print how to enable the service", tc.name)

			uninstall := opt.UninstallCommand()
			Expect(uninstall).To(ContainSubstring("systemctl --user stop "+tc.unitName), tc.name)
			Expect(uninstall).To(ContainSubstring("systemctl --user disable "+tc.unitName), tc.name)
			Expect(uninstall).To(ContainSubstring(".local/share/systemd/user/"+tc.unitName), tc.name)
			Expect(uninstall).To(ContainSubstring("daemon-reload"), tc.name)
			Expect(uninstall).NotTo(ContainSubstring("rm -rf \"$HOME/"+tc.keepDataDir+"\""), "%s uninstall must preserve user data", tc.name)
		}
	})

	It("never auto-enables services for Herdr, OpenChamber, or Paseo and documents localhost binding", func() {
		for _, name := range []string{"Herdr", "OpenChamber", "Paseo"} {
			app := harnesses[name]
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(ok).To(BeTrue(), name)
			for _, hook := range opt.Hooks.PostInstall {
				Expect(hook.Scope).To(Or(BeEmpty(), Equal("user")), name)
				Expect(hook.Shell).NotTo(ContainSubstring("/etc/systemd/system"), name)
				Expect(hook.Shell).NotTo(ContainSubstring("systemctl --user enable --now"), name)
				Expect(hook.Shell).NotTo(ContainSubstring("systemctl enable"), name)
			}
		}
	})

	DescribeTable("installs the AppImage where the vendor has no deb (#723)",
		func(name, distribution, version, arch, wantProvider, wantFile string) {
			like := map[string][]string{"ubuntu": {"debian"}, "opensuse-tumbleweed": {"opensuse", "suse"}}[distribution]
			resolved, ok := harnesses[name].SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, DistributionLike: like, Version: version, Architecture: arch, Libc: platform.LibcGlibc,
			})
			Expect(ok).To(BeTrue())
			Expect(resolved.Provider).To(Equal(wantProvider))
			Expect(resolved.DownloadURL()).To(HaveSuffix(wantFile))
			Expect(hexSHA256.MatchString(optionSHA256(resolved))).To(BeTrue())
			Expect(resolved.Official).To(BeTrue())
			Expect(resolved.SelfUpdating).To(BeTrue())
			if wantProvider == "appimage" {
				// The app's updater keeps the file name only when it has no
				// version in it, and uninstall removes the file by this name.
				Expect(resolved.Config).To(HaveKeyWithValue("installed_binary", name+".AppImage"))
			}
		},
		Entry("Orca on Fedora", "Orca", "fedora", "45", "amd64", "appimage", "/orca-linux.AppImage"),
		Entry("Orca on Fedora arm64", "Orca", "fedora", "45", "arm64", "appimage", "/orca-linux-arm64.AppImage"),
		Entry("Orca on Arch", "Orca", "arch", "", "amd64", "appimage", "/orca-linux.AppImage"),
		Entry("Orca on Ubuntu", "Orca", "ubuntu", "24.04", "amd64", "deb", ".deb"),
		Entry("Superset on Fedora", "Superset", "fedora", "45", "amd64", "appimage", "-x86_64.AppImage"),
		Entry("Superset on openSUSE", "Superset", "opensuse-tumbleweed", "20261201", "amd64", "appimage", "-x86_64.AppImage"),
		Entry("Superset on Ubuntu", "Superset", "ubuntu", "24.04", "amd64", "deb", ".deb"),
	)

	It("reports Superset as unsupported on linux/arm64 while Orca supports both amd64 and arm64", func() {
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))

		superset := harnesses["Superset"]
		Expect(superset.IsSupported()).To(BeFalse())
		_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Superset"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Superset is not supported on linux/arm64"))

		// IsSupported reads the host distribution; resolve Ubuntu explicitly so
		// macOS and Windows runners check the same selection.
		orca := harnesses["Orca"]
		ubuntuArm64 := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "arm64"}
		resolved, ok := orca.SelectedOptionForPlatform("linux", ubuntuArm64)
		Expect(ok).To(BeTrue())
		Expect(resolved.Provider).To(Equal("deb"))
		Expect(resolved.DownloadURL()).To(ContainSubstring("arm64.deb"))
		Expect(hexSHA256.MatchString(optionSHA256(resolved))).To(BeTrue())
	})
})
