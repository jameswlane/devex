package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/presence"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"
)

var hexFingerprint40 = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)

var _ = Describe("AI Code Editors catalog", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		editors  map[string]types.CrossPlatformApp
		files    []string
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

		editors = map[string]types.CrossPlatformApp{}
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
			if app.Category != "AI Code Editors" {
				return nil
			}
			editors[app.Name] = app
			files = append(files, filepath.Base(path))
			return nil
		})).To(Succeed())
		sort.Strings(files)
	})

	It("ships and strictly validates every AI code editor definition", func() {
		Expect(files).To(Equal([]string{
			"antigravity.yaml",
			"cursor.yaml",
			"kiro.yaml",
			"windsurf.yaml",
			"zed.yaml",
		}))

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "diagnostics: %+v", result.Diagnostics)
		Expect(result.Warnings).To(BeZero())

		ubuntu := platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}
		for name, app := range editors {
			Expect(app.Default).To(BeFalse(), "%s must opt in with default: false", name)
			Expect(app.Category).To(Equal("AI Code Editors"), name)
			Expect(app.DesktopEnvironments).To(Equal([]string{types.DesktopEnvironmentGraphical}), name)
			Expect(app.RequiresGraphicalDesktop()).To(BeTrue(), name)
			primary, hasLinux := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(hasLinux).To(BeTrue(), "%s must define a Linux install option", name)
			Expect(primary.Provider).NotTo(BeEmpty(), "%s must define a Linux install method", name)
			Expect(primary.Official).To(BeTrue(), "%s Linux primary must have official: true", name)
			Expect(primary.CleanupFiles()).To(BeEmpty(), "%s must not list user data in cleanup_files", name)
			Expect(primary.ConfigFiles).To(BeEmpty(), "%s must not list user config in config_files", name)
			_, hasMac := app.SelectedOptionForPlatform("darwin", platform.DetectionResult{OS: "darwin", Architecture: "arm64"})
			Expect(hasMac).To(BeFalse(), "%s must not declare an unverified macOS option", name)
			_, hasWin := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
			Expect(hasWin).To(Equal(name == "Antigravity"), "%s Windows support", name)

			switch primary.Provider {
			case "apt":
				Expect(primary.HasProviderSources()).To(BeTrue(), "%s apt editor must declare apt sources", name)
				rawSources, ok := primary.Config["sources"].([]any)
				Expect(ok).To(BeTrue(), "%s apt.sources must be a list", name)
				Expect(rawSources).NotTo(BeEmpty(), name)
				for _, entry := range rawSources {
					src, ok := entry.(map[string]any)
					Expect(ok).To(BeTrue(), "%s source entry must be a map", name)
					Expect(src["name"]).NotTo(BeEmpty(), name)
					Expect(src["uri"]).To(HavePrefix("https://"), name)
					Expect(src["key_url"]).To(HavePrefix("https://"), name)
					fp, _ := src["key_fingerprint"].(string)
					Expect(hexFingerprint40.MatchString(fp)).To(BeTrue(), "%s fingerprint %q must be 40 hex chars", name, fp)
					Expect(src["suites"]).NotTo(BeEmpty(), name)
				}
			case "curlpipe":
				Expect(primary.InstalledBinary()).NotTo(BeEmpty(), name)
				Expect(primary.UninstallCommand()).NotTo(BeEmpty(), name)
				if primary.IsHookDrivenCurlpipe() {
					// A hook-driven install must pin and verify what it downloads.
					Expect(primary.Hooks.PostInstall).NotTo(BeEmpty(), name)
					Expect(primary.Hooks.PostInstall[0].Shell).To(ContainSubstring("sha256sum -c"), name)
				} else {
					Expect(primary.Scope).To(Equal("user"), name)
					Expect(primary.DownloadURL()).To(HavePrefix("https://"), name)
				}
			case "deb":
				Expect(primary.DownloadURL()).To(HavePrefix("https://"), name)
				for _, rawOpt := range app.Install {
					opt := app.ResolvedOption(rawOpt)
					if opt.Provider == "deb" {
						Expect(opt.Config["verification"]).To(HaveKeyWithValue("sha256", MatchRegexp(`^[0-9a-f]{64}$`)), name)
					}
				}
			}
		}

		// Selecting AI Coding Agents must not pull in GUI editors.
		agentApps, _, err := agentapi.SelectRequestedApplications(context.Background(), settings, agentapi.PlanRequest{Categories: []string{"AI Coding Agents"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(agentApps).NotTo(BeEmpty())
		for _, app := range agentApps {
			Expect(editors).NotTo(HaveKey(app.Name))
		}
	})

	DescribeTable("resolves each AI code editor on Ubuntu 24.04 amd64 and skips on headless hosts",
		func(name, wantMethod, wantTarget, wantBinary, wantScope string, wantSelfUpdating bool, wantUninstall string) {
			app, ok := editors[name]
			Expect(ok).To(BeTrue(), "expected %s in AI Code Editors catalog", name)

			ubuntu := platform.DetectionResult{
				OS:               "linux",
				Distribution:     "ubuntu",
				DistributionLike: []string{"debian"},
				Version:          "24.04",
				Architecture:     "amd64",
			}
			resolved, hasOpt := app.SelectedOptionForPlatform("linux", ubuntu)
			Expect(hasOpt).To(BeTrue(), name)
			Expect(resolved.Provider).To(Equal(wantMethod))
			Expect(resolved.InstalledBinary()).To(Equal(wantBinary))
			Expect(resolved.Scope).To(Equal(wantScope))
			Expect(resolved.SelfUpdating).To(Equal(wantSelfUpdating))
			if wantUninstall == "" {
				Expect(resolved.UninstallCommand()).NotTo(BeEmpty())
			} else {
				Expect(resolved.UninstallCommand()).To(Equal(wantUninstall))
			}

			switch wantMethod {
			case "apt":
				Expect(resolved.InstallCommand()).To(Equal(wantTarget))
			case "curlpipe", "deb":
				Expect(resolved.DownloadURL()).To(Equal(wantTarget))
			}

			// Graphical desktop: planned and dry-run prints "Would install <name>",
			// also on a host that already has the editor, unless its binary is
			// found at an absolute path.
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(ContainElement(name))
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
			want := "Would install " + name
			if presence.BinaryInstalled(resolved) {
				want = "Already installed: " + name
			}
			Expect(out.String()).To(ContainSubstring(want))

			// Headless host: skipped cleanly with exit 0, clear message, and no "Would install".
			restoreHeadless := platform.SetGraphicalDesktopForTesting(false)
			defer restoreHeadless()

			headlessPlan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(headlessPlan.Apps).To(BeEmpty())
			Expect(headlessPlan.DependencyOrder).To(BeEmpty())
			Expect(headlessPlan.Warnings).To(ContainElement(agentapi.HeadlessSkipMessage(name)))

			var headlessOut bytes.Buffer
			headlessCmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			headlessCmd.SetOut(&headlessOut)
			headlessCmd.SetErr(&headlessOut)
			headlessCmd.SetArgs([]string{"install", "--dry-run", name})
			Expect(headlessCmd.Execute()).To(Succeed())
			Expect(headlessOut.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage(name)))
			Expect(headlessOut.String()).NotTo(ContainSubstring("Would install"))
		},
		Entry("Cursor", "Cursor", "apt", "cursor", "cursor", "", false, "cursor"),
		Entry("Windsurf", "Windsurf", "apt", "devin-desktop", "devin-desktop", "", false, "devin-desktop"),
		Entry("Zed", "Zed", "curlpipe", "https://zed.dev/install.sh", "zed", "user", true, `rm -rf "$HOME/.local/zed.app" && rm -f "$HOME/.local/bin/zed" "$HOME/.local/share/applications/dev.zed.Zed.desktop"`),
		Entry("Kiro", "Kiro", "deb", "https://prod.download.desktop.kiro.dev/releases/stable/linux-x64/signed/1.4.154/deb/kiro-ide-1.4.154-stable-linux-x64.deb", "/usr/bin/kiro", "", true, "kiro"),
		// Antigravity's uninstall behaviour is covered in ai_editors_hooks_test.go.
		Entry("Antigravity", "Antigravity", "curlpipe", "", "antigravity-ide", "", false, ""),
	)

	It("preseeds cursor/add-cursor-repo=false in Cursor's resolved apt debconf section", func() {
		cursor, ok := editors["Cursor"]
		Expect(ok).To(BeTrue())
		ubuntu := platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}
		resolved, hasOpt := cursor.SelectedOptionForPlatform("linux", ubuntu)
		Expect(hasOpt).To(BeTrue())
		Expect(resolved.Hooks.PreInstall).To(BeEmpty())
		Expect(resolved.Config["debconf"]).To(ContainElement("cursor cursor/add-cursor-repo boolean false"))
	})

	It("emits deterministic JSON plan warnings and digest when editors are skipped on headless hosts", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))

		snap1, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Cursor", "Zed", "Windsurf"}}, agentapi.ExecutionPolicy{InstallConcurrency: 1}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		snap2, err := agentapi.ResolveExecution(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Cursor", "Zed", "Windsurf"}}, agentapi.ExecutionPolicy{InstallConcurrency: 1}, agentapi.ExecutionTrust{})
		Expect(err).NotTo(HaveOccurred())
		Expect(snap1.Digest).To(Equal(snap2.Digest))
		Expect(snap1.Plan.Apps).To(BeEmpty())
		Expect(snap1.Plan.Warnings).To(Equal([]string{
			agentapi.HeadlessSkipMessage("Cursor"),
			agentapi.HeadlessSkipMessage("Zed"),
			agentapi.HeadlessSkipMessage("Windsurf"),
		}))

		runJSON := func() struct {
			Apps     []agentapi.PlannedApp `json:"apps"`
			Warnings []string              `json:"warnings"`
			Roots    []string              `json:"roots"`
			Digest   string                `json:"digest"`
		} {
			var jsonOut bytes.Buffer
			cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
			cmd.SetOut(&jsonOut)
			cmd.SetErr(&bytes.Buffer{})
			cmd.SetArgs([]string{"install", "--dry-run", "--format", "json", "cursor", "zed", "windsurf"})
			Expect(cmd.Execute()).To(Succeed())

			var decoded struct {
				Apps     []agentapi.PlannedApp `json:"apps"`
				Warnings []string              `json:"warnings"`
				Roots    []string              `json:"roots"`
				Digest   string                `json:"digest"`
			}
			Expect(json.Unmarshal(jsonOut.Bytes(), &decoded)).To(Succeed())
			return decoded
		}

		first := runJSON()
		second := runJSON()
		Expect(first.Apps).To(BeEmpty())
		Expect(first.Roots).To(BeEmpty())
		Expect(first.Warnings).To(Equal(snap1.Plan.Warnings))
		Expect(first.Digest).To(MatchRegexp(`^sha256:[0-9a-f]{64}$`))
		Expect(first.Digest).To(Equal(second.Digest))
	})

	It("exits 0 with skip messages on a non-dry-run install when all requested editors require a graphical desktop on a headless host", func() {
		DeferCleanup(platform.SetGraphicalDesktopForTesting(false))
		GinkgoT().Setenv("DEVEX_NONINTERACTIVE", "1")

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "cursor", "zed", "windsurf"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(out.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage("Cursor")))
		Expect(out.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage("Zed")))
		Expect(out.String()).To(ContainSubstring(agentapi.HeadlessSkipMessage("Windsurf")))
	})

	It("reports Windsurf as unsupported on linux/arm64 with a clear message", func() {
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))

		windsurf, ok := editors["Windsurf"]
		Expect(ok).To(BeTrue())
		Expect(windsurf.IsSupported()).To(BeFalse())
		_, arm64OK := windsurf.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "arm64"})
		Expect(arm64OK).To(BeFalse())
		_, amd64OK := windsurf.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: "amd64"})
		Expect(amd64OK).To(BeTrue())

		_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Windsurf"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Windsurf is not supported on linux/arm64"))
		Expect(err.Error()).To(ContainSubstring("amd64"))

		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", mocks.NewMockRepository(), settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"install", "--dry-run", "windsurf"})
		err = cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Windsurf is not supported on linux/arm64"))
	})
	It("supports Cursor only on the architectures its apt repo serves", func() {
		cursor := editors["Cursor"]
		ubuntu := func(arch string) platform.DetectionResult {
			return platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Architecture: arch}
		}
		_, amd64OK := cursor.SelectedOptionForPlatform("linux", ubuntu("amd64"))
		_, arm64OK := cursor.SelectedOptionForPlatform("linux", ubuntu("arm64"))
		_, armOK := cursor.SelectedOptionForPlatform("linux", ubuntu("arm"))
		Expect(amd64OK).To(BeTrue())
		Expect(arm64OK).To(BeTrue())
		Expect(armOK).To(BeFalse())
	})

	It("plans no curl or gpg for Cursor, Windsurf, Eza and GitHub CLI (#1271)", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
			Architecture:     "amd64",
		}))

		for _, name := range []string{"Cursor", "Windsurf", "Eza", "GitHub CLI"} {
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred(), "planning %s failed", name)
			Expect(plan.DependencyOrder).To(Equal([]string{name}))
		}
	})
})
