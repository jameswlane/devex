package commands_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("js-packages stack selection (#868)", func() {
	var (
		homeDir  string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
		out      bytes.Buffer
	)

	ubuntu := platform.DetectionResult{
		OS:               "linux",
		Distribution:     "ubuntu",
		DistributionLike: []string{"debian"},
		Version:          "24.04",
		Architecture:     "amd64",
	}

	writeUserConfig := func(content string) {
		path := channels.UserConfigPath(homeDir)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}

	plan := func(names ...string) (map[string]string, []string) {
		out.Reset()
		viper.Reset()
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		cmd := commands.NewRootCmd("test", repo, loaded)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		args := append([]string{"install", "--dry-run", "--format", "json", "--offline"}, names...)
		cmd.SetArgs(args)
		Expect(cmd.Execute()).To(Succeed(), out.String())

		var env struct {
			Apps            []agentapi.PlannedApp `json:"apps"`
			DependencyOrder []string              `json:"dependency_order"`
			Warnings        []string              `json:"warnings"`
			Error           *agentapi.Error       `json:"error"`
		}
		Expect(json.Unmarshal(out.Bytes(), &env)).To(Succeed(), out.String())
		Expect(env.Error).To(BeNil())
		chosen := map[string]string{}
		for _, app := range env.Apps {
			chosen[app.Name] = app.Channel
		}
		return chosen, env.DependencyOrder
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(testhelper.PinFirstPartyProviders())
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting(ubuntu.Architecture))
		DeferCleanup(types.PinCatalogPlatformForTesting(ubuntu))

		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		// ProfileEnv leaves XDG_* alone; point them at this spec's home too, so
		// specs neither share nor overwrite a real config.yaml.
		GinkgoT().Setenv("XDG_CONFIG_HOME", filepath.Join(homeDir, ".config"))
		GinkgoT().Setenv("XDG_DATA_HOME", filepath.Join(homeDir, ".local", "share"))
		GinkgoT().Setenv("XDG_CACHE_HOME", filepath.Join(homeDir, ".cache"))
		GinkgoT().Setenv("XDG_STATE_HOME", filepath.Join(homeDir, ".local", "state"))
		for _, kind := range []string{"CONFIG", "DATA", "CACHE", "STATE"} {
			GinkgoT().Setenv("DEVEX_"+kind+"_DIR", "")
		}
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		GinkgoT().Setenv("PNPM_HOME", "")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		GinkgoT().Setenv("DEVEX_CHANNEL", "")

		settings = config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		repo = mocks.NewMockRepository()
	})

	It("picks pnpm and requires the pnpm catalog app and Node.js when stack sets js-packages: pnpm", func() {
		writeUserConfig("stack:\n  js-packages: pnpm\n  default: [official]\n")

		chosen, order := plan("TypeScript")
		Expect(chosen).To(HaveKeyWithValue("TypeScript", "pnpm"))
		Expect(chosen).To(HaveKeyWithValue("pnpm", "curlpipe"))
		// Global JS CLIs pnpm installs run on node, which standalone pnpm does
		// not put on PATH.
		Expect(chosen).To(HaveKeyWithValue("Node.js", "mise"))
		Expect(slices.Index(order, "pnpm")).To(BeNumerically(">=", 0))
		Expect(slices.Index(order, "pnpm")).To(BeNumerically("<", slices.Index(order, "TypeScript")))
		Expect(slices.Index(order, "Node.js")).To(BeNumerically(">=", 0))
		Expect(slices.Index(order, "Node.js")).To(BeNumerically("<", slices.Index(order, "TypeScript")))
	})

	It("picks npm and requires Node.js when stack sets js-packages: npm", func() {
		writeUserConfig("stack:\n  js-packages: npm\n  default: [official]\n")

		chosen, order := plan("TypeScript")
		Expect(chosen).To(HaveKeyWithValue("TypeScript", "npm"))
		Expect(chosen).To(HaveKeyWithValue("Node.js", "mise"))
		Expect(chosen).NotTo(HaveKey("pnpm"))
		Expect(slices.Index(order, "Node.js")).To(BeNumerically(">=", 0))
		Expect(slices.Index(order, "Node.js")).To(BeNumerically("<", slices.Index(order, "TypeScript")))
	})

	DescribeTable("plans Windows JS installs without Linux sandbox dependencies", func(provider string) {
		windows := platform.DetectionResult{OS: "windows", Distribution: "windows", Architecture: "amd64"}
		DeferCleanup(types.PinCatalogOSForTesting(windows.OS))
		DeferCleanup(types.PinCatalogPlatformForTesting(windows))
		writeUserConfig("stack:\n  js-packages: " + provider + "\n  default: [official]\n")

		chosen, _ := plan("TypeScript", "Codex CLI")
		Expect(chosen).To(HaveKeyWithValue("TypeScript", provider))
		Expect(chosen).To(HaveKeyWithValue("Codex CLI", provider))
		Expect(chosen).To(HaveKeyWithValue("Node.js", "mise"))
		Expect(chosen).NotTo(HaveKey("Bubblewrap"))
		if provider == "pnpm" {
			Expect(chosen).To(HaveKeyWithValue("pnpm", "curlpipe"))
		}
	},
		Entry("via npm", "npm"),
		Entry("via pnpm", "pnpm"),
	)

	It("keeps the default mise plan for TypeScript when no stack is configured", func() {
		chosen, order := plan("TypeScript")
		Expect(chosen).To(HaveKeyWithValue("TypeScript", "mise"))
		Expect(chosen).To(HaveKey("mise"))
		Expect(chosen).NotTo(HaveKey("pnpm"))
		Expect(chosen).NotTo(HaveKey("Node.js"))
		Expect(slices.Index(order, "mise")).To(BeNumerically(">=", 0))
		Expect(slices.Index(order, "mise")).To(BeNumerically("<", slices.Index(order, "TypeScript")))
	})

	It("offers npm and pnpm options on every js-packages catalog app without changing defaults", func() {
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		// Apps that cannot use a provider, with the reason in their catalog entry.
		missing := map[string][]string{
			"Dirac":         {"npm", "pnpm"}, // needs Node < 25; the shared runtime is LTS
			"MiniMax Code":  {"pnpm"},        // pnpm skips better-sqlite3's native build
			"Autohand Code": {"pnpm"},        // postinstall fails under pnpm
		}
		// Apps whose default is npm, because their own updater runs
		// `npm install -g` (#654).
		npmDefault := map[string]bool{"Gemini CLI": true}
		jsApps := 0
		for _, app := range loaded.GetAllApps() {
			if app.Role != "js-packages" {
				continue
			}
			jsApps++
			if npmDefault[app.Name] {
				Expect(app.SelectedOption().Provider).To(Equal("npm"), "app %s", app.Name)
				Expect(app.Install).To(ContainElement(HaveField("Provider", "pnpm")), "app %s", app.Name)
				continue
			}
			var providers []string
			// npm and pnpm are offered on Windows only for apps DevEx already
			// installs there another way; the rest stay Linux and macOS apps.
			onWindows := false
			for _, opt := range app.Install {
				if opt.Provider != "npm" && opt.Provider != "pnpm" && opt.AppliesToOS("windows") {
					onWindows = true
				}
			}
			for _, opt := range app.Install {
				providers = append(providers, opt.Provider)
				if opt.Provider == "npm" || opt.Provider == "pnpm" {
					Expect(opt.AppliesToOS("windows")).To(Equal(onWindows), "%s via %s", app.Name, opt.Provider)
				}
			}
			if onWindows {
				windowsDefault, ok := app.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Distribution: "windows", Architecture: "amd64"})
				Expect(ok).To(BeTrue(), "app %s", app.Name)
				Expect(windowsDefault.Provider).NotTo(BeElementOf("npm", "pnpm"), "Windows default for %s should remain unchanged", app.Name)
			}
			for _, provider := range []string{"npm", "pnpm"} {
				if slices.Contains(missing[app.Name], provider) {
					Expect(providers).NotTo(ContainElement(provider), "app %s", app.Name)
					continue
				}
				Expect(providers).To(ContainElement(provider), "app %s", app.Name)
			}
			Expect(app.SelectedOption().Provider).NotTo(BeElementOf("npm", "pnpm"), "default for %s should remain unchanged", app.Name)
		}
		Expect(jsApps).To(BeNumerically(">=", 31))
	})

	It("registers installed-state queries for both npm and pnpm", func() {
		Expect(installers.HasInstalledQuery(context.Background(), "npm", nil)).To(BeTrue())
		Expect(installers.HasInstalledQuery(context.Background(), "pnpm", nil)).To(BeTrue())
	})

	It("upgrades and uninstalls through the recorded provider after the stack changes", func() {
		for _, provider := range []string{"npm", "pnpm"} {
			other := map[string]string{"npm": "pnpm", "pnpm": "npm"}[provider]
			writeUserConfig("stack:\n  js-packages: " + other + "\n  default: [official]\n")
			loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())

			var tsApp types.CrossPlatformApp
			for _, app := range loaded.GetAllApps() {
				if app.Name == "TypeScript" {
					tsApp = app
					break
				}
			}
			Expect(tsApp.Name).To(Equal("TypeScript"))
			r := mocks.NewMockRepository()
			selected, selErr := tsApp.WithChannel(provider)
			Expect(selErr).NotTo(HaveOccurred())
			Expect(r.SaveApp(selected.ToLegacyAppConfig())).To(Succeed())

			run := func(args ...string) string {
				out.Reset()
				viper.Reset()
				cmd := commands.NewRootCmd("test", r, loaded)
				cmd.SetOut(&out)
				cmd.SetErr(&out)
				cmd.SetArgs(args)
				Expect(cmd.Execute()).To(Succeed(), out.String())
				return out.String()
			}

			// The stack now names the other provider; both commands still use the recorded one.
			Expect(run("upgrade", "--dry-run", "TypeScript")).To(ContainSubstring(
				`Plugin invocation: devex-plugin-package-manager-` + provider + ` "upgrade" "TypeScript"`))
			uninstall := run("uninstall", "--app", "TypeScript", "--dry-run")
			Expect(uninstall).To(ContainSubstring("Would uninstall TypeScript via " + provider + ": package-manager-" + provider))
			Expect(uninstall).NotTo(ContainSubstring("package-manager-" + other))
		}
	})
})
