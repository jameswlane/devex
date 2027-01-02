package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"charm.land/bubbles/v2/list"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Non-interactive application commands", func() {
	var settings config.CrossPlatformSettings
	var repo *mocks.MockRepository
	var out bytes.Buffer
	var installed, removed []string
	var prepared int
	app := func(name string, defaultApp bool) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Default: defaultApp, Category: "Utilities",
			Install: []types.InstallOption{{
				Provider: "apt",
				Config: map[string]any{
					"packages": []string{name},
					"options":  map[string]any{"uninstall_command": name},
				},
			}},
		}
	}
	setEnv := func(key, value string) {
		old, present := os.LookupEnv(key)
		Expect(os.Setenv(key, value)).To(Succeed())
		DeferCleanup(func() {
			if present {
				_ = os.Setenv(key, old)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
	run := func(cmd *cobra.Command, args ...string) error {
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{}, args...))
		return cmd.Execute()
	}
	BeforeEach(func() {
		viper.Reset()
		viper.SetConfigType("yaml")
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM"} {
			setEnv(key, "")
		}
		interaction.BindEnvironment()
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: []types.CrossPlatformApp{app("git", true), app("ripgrep", false)}}}
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		out.Reset()
		installed = nil
		removed = nil
		prepared = 0
		oldInstall, oldPrepare, oldRemove, oldQuery := installApplication, prepareApplicationInstallers, uninstallApplication, nativeApplicationInstalled
		DeferCleanup(func() {
			installApplication = oldInstall
			prepareApplicationInstallers = oldPrepare
			uninstallApplication = oldRemove
			nativeApplicationInstalled = oldQuery
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { prepared++; return nil }
		nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return false, nil }
		installApplication = func(_ context.Context, a types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, a.Name)
			return nil
		}
		uninstallApplication = func(_ *cobra.Command, a types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) (sdk.Response, error) {
			removed = append(removed, a.Name)
			return sdk.Response{}, nil
		}
	})
	It("reports a skipped install even in quiet mode", func() {
		viper.Set("quiet", true)
		settings.Terminal.Utilities[0].Install[0].Platforms = []string{"ubunut"}
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "git", "--non-interactive")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("Skipped git:"), ContainSubstring("ubunut")))
		Expect(installed).To(BeEmpty())
	})

	It("previews failed and skipped requirements without bootstrapping or installing", func() {
		setEnv("DEVEX_MISSING_REQUIREMENT_TEST", "")
		settings.Terminal.Utilities[0].Install[0].SystemRequirements = types.SystemRequirements{RequiredEnvVars: []string{"DEVEX_MISSING_REQUIREMENT_TEST"}, RubyVersion: "3.0+"}
		viper.Set("dry-run", true)
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "git", "--non-interactive")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("FAILED Environment variable"), ContainSubstring("SKIPPED Ruby"), ContainSubstring("Would install git")))
		Expect(prepared).To(BeZero())
		Expect(installed).To(BeEmpty())
	})
	It("keeps requirement diagnostics on stderr for JSON previews", func() {
		setEnv("DEVEX_MISSING_REQUIREMENT_TEST", "")
		settings.Terminal.Utilities[0].Install[0].SystemRequirements.RequiredEnvVars = []string{"DEVEX_MISSING_REQUIREMENT_TEST"}
		var diagnostics bytes.Buffer
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetOut(&out)
		cmd.SetErr(&diagnostics)
		viper.Set("dry-run", true)
		cmd.SetArgs([]string{"git", "--format", "json"})
		Expect(cmd.Execute()).To(Succeed())
		Expect(json.Valid(out.Bytes())).To(BeTrue(), out.String())
		Expect(diagnostics.String()).To(ContainSubstring("FAILED Environment variable"))
		Expect(prepared).To(BeZero())
		Expect(installed).To(BeEmpty())
	})

	It("installs defaults in plain mode and records them, safely repeating", func() {
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		Expect(run(cmd, "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"git"}))
		Expect(prepared).To(Equal(1))
		Expect(out.String()).To(Equal("installing git...\ninstalled git\ninstalled 1 of 1 applications\n"))
		Expect(repo.GetApp("git")).NotTo(BeNil())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
	})
	It("continues in request order after failures and names failures", func() {
		installApplication = func(_ context.Context, a types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, a.Name)
			if a.Name == "ripgrep" {
				return fmt.Errorf("package unavailable")
			}
			return nil
		}
		err := run(NewInstallCmdWithPluginProvider(repo, settings, nil), "ripgrep", "git", "--non-interactive")
		Expect(err).To(MatchError(ContainSubstring("ripgrep")))
		Expect(installed).To(Equal([]string{"ripgrep", "git"}))
		Expect(out.String()).To(ContainSubstring("failed ripgrep: package unavailable\n"))
		Expect(out.String()).To(ContainSubstring("installed 1 of 2 applications"))
		Expect(repo.GetApp("git")).NotTo(BeNil())
		_, err = repo.GetApp("ripgrep")
		Expect(err).To(HaveOccurred())
	})
	It("selects categories without opening a TUI", func() {
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--categories", "Utilities", "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"git", "ripgrep"}))
	})
	It("keeps dry runs free of installer and bootstrap calls", func() {
		viper.Set("dry-run", true)
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	})
	It("replaces defaults with names and inline definitions, while explicit args win", func() {
		Expect(viper.ReadConfig(strings.NewReader(`applications:
 - ripgrep
 - name: jq
   category: Utilities
   install:
     - provider: apt
       apt:
         packages: [jq]
         options:
           uninstall_command: jq
non-interactive: true
`))).To(Succeed())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil))).To(Succeed())
		Expect(installed).To(Equal([]string{"ripgrep", "jq"}))
		installed = nil
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "jq", "git")).To(Succeed())
		Expect(installed).To(Equal([]string{"jq", "git"}))
	})
	It("rejects unknown names before initializing or installing anything", func() {
		viper.Set("applications", []any{"git", "missing-app", "another-missing-app"})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(MatchError(ContainSubstring("missing-app")))
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	})
	It("reports bootstrap failures for every resolved application", func() {
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return fmt.Errorf("plugin download failed") }
		err := run(NewInstallCmdWithPluginProvider(repo, settings, nil), "git", "ripgrep", "--non-interactive")
		Expect(err).To(MatchError(ContainSubstring("git, ripgrep")))
		Expect(installed).To(BeEmpty())
		Expect(out.String()).To(ContainSubstring("installing git...\nfailed git: plugin download failed"))
		Expect(out.String()).To(ContainSubstring("installing ripgrep...\nfailed ripgrep: plugin download failed"))
		Expect(out.String()).To(ContainSubstring("installed 0 of 2 applications"))
	})
	It("lists successfully installed inline applications", func() {
		viper.Set("applications", []any{map[string]any{"name": "jq", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"jq"}}}}}})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		out.Reset()
		Expect(run(NewListCmd(repo, settings), "installed")).To(Succeed())
		apps, err := repo.ListApps()
		Expect(err).NotTo(HaveOccurred())
		Expect(apps).To(HaveLen(1))
		Expect(apps[0].Name).To(Equal("jq"))
		Expect(out.String()).To(ContainSubstring("jq"))
		viper.Reset()
		out.Reset()
		Expect(run(NewListCmd(repo, settings), "installed")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("jq"))
	})
	It("honors an empty replacement list", func() {
		viper.Set("applications", []any{})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		Expect(installed).To(BeEmpty())
		Expect(out.String()).To(ContainSubstring("installed 0 of 0 applications"))
	})
	DescribeTable("rejects --config files without an applications list", func(filename, content string) {
		path := filepath.Join(GinkgoT().TempDir(), filename)
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		viper.Set("config", path)
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		err := run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")
		Expect(err).To(MatchError(And(ContainSubstring(filepath.Base(path)), ContainSubstring("no applications list"))))
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	},
		Entry("null applications key", "null.yaml", "applications:\n"),
		Entry("misspelled applications key", "typo.yaml", "applicationz:\n  - ripgrep\n"),
		Entry("empty file", "empty.yaml", ""),
	)
	It("keeps catalog defaults when the standard config only contains a config key", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("config: other.yaml\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"git"}))
	})
	It("installs named applications even when --config has a misspelled applications key", func() {
		path := filepath.Join(GinkgoT().TempDir(), "typo.yaml")
		Expect(os.WriteFile(path, []byte("applicationz:\n  - ripgrep\n"), 0o600)).To(Succeed())
		viper.Set("config", path)
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "git", "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"git"}))
	})
	It("rejects a null applications key in the standard config", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("applications:\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		err := run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")
		Expect(err).To(MatchError(And(
			ContainSubstring(filepath.Base(path)),
			ContainSubstring("no value"),
			ContainSubstring("applications: []"),
		)))
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	})
	It("selects nothing when the standard config has an empty applications list", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("applications: []\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		Expect(installed).To(BeEmpty())
		Expect(out.String()).To(ContainSubstring("installed 0 of 0 applications"))
	})
	It("installs named applications even when the standard config has a null applications key", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("applications:\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "git", "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"git"}))
	})
	It("uses configured applications during automated setup", func() {
		viper.Set("applications", []any{"ripgrep"})
		Expect(run(NewSetupCmd(repo, settings), "--non-interactive")).To(Succeed())
		Expect(installed).To(Equal([]string{"ripgrep"}))
	})
	DescribeTable("rejects a null applications key during automated setup", func(filename string, explicitConfig, dryRun bool) {
		path := filepath.Join(GinkgoT().TempDir(), filename)
		Expect(os.WriteFile(path, []byte("applications:\n"), 0o600)).To(Succeed())
		if explicitConfig {
			viper.Set("config", path)
		}
		if dryRun {
			viper.Set("dry-run", true)
		}
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		err := run(NewSetupCmd(repo, settings), "--non-interactive")
		Expect(err).To(MatchError(And(
			ContainSubstring(filepath.Base(path)),
			ContainSubstring("no value"),
			ContainSubstring("applications: []"),
		)))
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	},
		Entry("standard config", "config.yaml", false, false),
		Entry("standard config with dry-run", "config.yaml", false, true),
		Entry("--config file", "null.yaml", true, false),
		Entry("--config file with dry-run", "null.yaml", true, true),
	)
	DescribeTable("keeps default selections during automated setup when the applications key is missing", func(filename string, explicitConfig bool) {
		path := filepath.Join(GinkgoT().TempDir(), filename)
		Expect(os.WriteFile(path, []byte("verbose: false\n"), 0o600)).To(Succeed())
		if explicitConfig {
			viper.Set("config", path)
		}
		viper.Set("dry-run", true)
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())

		orig := os.Stdout
		r, w, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		os.Stdout = w
		defer func() { os.Stdout = orig }()
		done := make(chan string, 1)
		go func() {
			var buf bytes.Buffer
			_, _ = io.Copy(&buf, r)
			done <- buf.String()
		}()

		runErr := run(NewSetupCmd(repo, settings), "--non-interactive")
		Expect(w.Close()).To(Succeed())
		stdout := <-done
		_ = r.Close()

		Expect(runErr).NotTo(HaveOccurred())
		Expect(stdout).To(And(
			ContainSubstring("Starting automated DevEx setup"),
			ContainSubstring("git [apt]"),
		))
		Expect(installed).To(BeEmpty())
		Expect(prepared).To(BeZero())
	},
		Entry("standard config", "config.yaml", false),
		Entry("--config file", "no-apps.yaml", true),
	)
	It("installs nothing during automated setup when applications is empty", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config.yaml")
		Expect(os.WriteFile(path, []byte("applications: []\n"), 0o600)).To(Succeed())
		viper.SetConfigFile(path)
		Expect(viper.ReadInConfig()).To(Succeed())
		Expect(run(NewSetupCmd(repo, settings), "--non-interactive")).To(Succeed())
		Expect(installed).To(BeEmpty())
		Expect(out.String()).To(ContainSubstring("installed 0 of 0 applications"))
	})
	It("removes inline applications through the installer without prompting", func() {
		viper.Set("applications", []any{map[string]any{"name": "jq", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"jq"}, "options": map[string]any{"uninstall_command": "jq"}}}}}})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "jq", "--force")).To(Succeed())
		Expect(removed).To(Equal([]string{"jq"}))
		_, err := repo.GetApp("jq")
		Expect(err).To(HaveOccurred())
	})
	It("removes installed inline apps after the original config is gone", func() {
		viper.Set("applications", []any{map[string]any{"name": "jq", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"jq"}}}}}})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		viper.Reset()
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "jq", "--force")).To(Succeed())
		Expect(removed).To(Equal([]string{"jq"}))
	})
	It("leaves bundled apps to the regular removal flow", func() {
		viper.Set("applications", []any{"ripgrep"})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		_, found, err := findInlineApplication(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", settings, repo)
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeFalse())
	})
	It("removes both catalog config entries and installed inline apps in one call", func() {
		home := GinkgoT().TempDir()
		settings.HomeDir = home
		cfgDir := settings.GetConfigDir()
		Expect(os.MkdirAll(cfgDir, 0o750)).To(Succeed())
		appsYAML := "applications:\n  - name: ripgrep\n    description: Fast grep\n    category: Utilities\n    install:\n      - provider: apt\n        apt:\n          packages: [ripgrep]\n"
		Expect(os.WriteFile(filepath.Join(cfgDir, "applications.yaml"), []byte(appsYAML), 0o600)).To(Succeed())

		// Install an inline app, then drop the config so it lives in repo state.
		viper.Set("applications", []any{map[string]any{"name": "custom-tool", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"custom-tool"}}}}}})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		viper.Reset()

		// Without --force, fails before removing ripgrep from config or custom-tool from repo.
		err := run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "custom-tool")
		Expect(err).To(MatchError(ContainSubstring("requires --force")))
		Expect(removed).To(BeEmpty())
		remaining, loadErr := config.LoadApplicationConfigs(cfgDir)
		Expect(loadErr).NotTo(HaveOccurred())
		Expect(remaining).To(HaveLen(1))

		// Dry-run previews both without modifying either.
		out.Reset()
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "custom-tool", "--dry-run")).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would remove application 'ripgrep'"))
		Expect(out.String()).To(ContainSubstring("Would remove application 'custom-tool'"))
		Expect(removed).To(BeEmpty())

		// With --force, removes both in one call.
		out.Reset()
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "custom-tool", "--force")).To(Succeed())
		Expect(removed).To(Equal([]string{"custom-tool"}))
		remaining, loadErr = config.LoadApplicationConfigs(cfgDir)
		Expect(loadErr).NotTo(HaveOccurred())
		Expect(remaining).To(BeEmpty())
		_, err = repo.GetApp("custom-tool")
		Expect(err).To(HaveOccurred())
	})
	It("removes nothing when a later installed app has no install option for this platform", func() {
		viper.Set("applications", []any{map[string]any{"name": "first", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"first"}}}}}})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		viper.Reset()
		other := "windows"
		if types.CatalogOS() == other {
			other = "linux"
		}
		Expect(repo.Set("installed-app-definition:second", `{"Name":"second","Install":[{"Provider":"apt","Platforms":["`+other+`"]}]}`)).To(Succeed())

		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "first", "second", "--force")).To(MatchError(ContainSubstring("second has no install option for this platform")))
		Expect(removed).To(BeEmpty())
	})
	It("removes installed inline apps that the active config doesn't list", func() {
		app := func(name string) map[string]any {
			return map[string]any{"name": name, "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{name}}}}}
		}
		viper.Set("applications", []any{app("first")})
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
		viper.Set("applications", []any{app("second")})
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "second", "first", "--force")).To(Succeed())
		Expect(removed).To(Equal([]string{"second", "first"}))
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "neither", "--force")).To(MatchError(ContainSubstring("neither")))
	})
	It("removes nothing when the command policy denies a later app's uninstall command", func() {
		settings.HomeDir = GinkgoT().TempDir()
		viper.Set("applications", []any{
			map[string]any{"name": "first", "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{"first"}}}}},
			map[string]any{"name": "denied", "install": []any{map[string]any{"provider": "script", "script": map[string]any{"options": map[string]any{"command": "true", "uninstall_command": "rm -rf /"}}}}},
		})
		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "first", "denied", "--force")).To(MatchError(ContainSubstring("policy rejected")))
		Expect(removed).To(BeEmpty())
	})
	It("removes nothing when a later app can only be removed by hand", func() {
		settings.HomeDir = GinkgoT().TempDir()
		cfgDir := settings.GetConfigDir()
		Expect(os.MkdirAll(cfgDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(cfgDir, "applications.yaml"), []byte("applications:\n  - name: ripgrep\n    install:\n      - provider: apt\n        apt:\n          packages: [ripgrep]\n"), 0o600)).To(Succeed())
		viper.Set("applications", []any{map[string]any{"name": "by-hand", "install": []any{map[string]any{"provider": "script", "script": map[string]any{"options": map[string]any{"command": "true"}}}}}})

		Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "by-hand", "--force")).To(MatchError(ContainSubstring("by-hand")))
		Expect(config.LoadApplicationConfigs(cfgDir)).To(HaveLen(1))
	})
	Describe("removing inline apps and their dependents", func() {
		var cfgDir string
		inline := func(name string, dependsOn ...any) map[string]any {
			return map[string]any{"name": name, "depends_on": dependsOn, "install": []any{map[string]any{"provider": "apt", "apt": map[string]any{"packages": []any{name + "-pkg"}}}}}
		}
		entry := func(name, dependsOn string) {
			path := filepath.Join(cfgDir, "applications", "development", name+".yaml")
			Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
			Expect(os.WriteFile(path, []byte("name: "+name+"\ndescription: x\ncategory: Development\ndepends_on: ["+dependsOn+"]\ninstall:\n  - provider: apt\n    apt:\n      packages: ["+name+"]\n"), 0o600)).To(Succeed())
			settings.Terminal.Utilities = append(settings.Terminal.Utilities, app(name, false))
		}
		entries := func() []string {
			apps, err := config.LoadApplicationConfigs(cfgDir)
			Expect(err).NotTo(HaveOccurred())
			names := make([]string, 0, len(apps))
			for _, app := range apps {
				names = append(names, app.Name)
			}
			return names
		}
		// removals returns the apps that the output names, in order.
		removals := func(pattern string) []string {
			matches := regexp.MustCompile(pattern).FindAllStringSubmatch(out.String(), -1)
			names := make([]string, 0, len(matches))
			for _, match := range matches {
				names = append(names, match[1])
			}
			return names
		}
		// expectRemoval checks that the preview and the run remove exactly want, in order.
		expectRemoval := func(want []string, args ...string) {
			GinkgoHelper()
			before := entries()
			out.Reset()
			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), append(args, "--dry-run")...)).To(Succeed())
			Expect(removals(`Would remove (?:application|dependent app) '([^']+)'`)).To(Equal(want))
			Expect(entries()).To(Equal(before))
			Expect(removed).To(BeEmpty())
			out.Reset()
			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), args...)).To(Succeed())
			Expect(removals(`(?m)(?:^removed |emoved dependent app '|uccessfully removed ')([^'\n]+)`)).To(Equal(want))
		}
		BeforeEach(func() {
			settings.HomeDir = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), settings.HomeDir)
			cfgDir = settings.GetConfigDir()
			entry("ripgrep", "")
		})

		DescribeTable("uninstalls an inline app that overrides a bundled one and keeps the bundled entry", func(name string) {
			viper.Set("applications", []any{inline("ripgrep")})
			Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())

			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), name)).To(MatchError(ContainSubstring("requires --force")))
			expectRemoval([]string{"ripgrep"}, name, "--force")
			Expect(removed).To(Equal([]string{"ripgrep"}))
			Expect(entries()).To(Equal([]string{"ripgrep"}))
		}, Entry("by name", "ripgrep"), Entry("in another case", "RipGrep"))

		It("removes the bundled app when an inline app only installs the same package", func() {
			other := inline("my-search")
			other["install"].([]any)[0].(map[string]any)["apt"] = map[string]any{"packages": []any{"ripgrep"}}
			viper.Set("applications", []any{other})
			expectRemoval([]string{"ripgrep"}, "ripgrep")
			Expect(removed).To(BeEmpty())
			Expect(entries()).To(BeEmpty())
		})

		It("still removes a bundled app when the config file only names it", func() {
			viper.Set("applications", []any{"ripgrep"})
			expectRemoval([]string{"ripgrep"}, "ripgrep")
			Expect(removed).To(BeEmpty())
			Expect(entries()).To(BeEmpty())
		})

		It("cascades through inline apps and config entries, dependents first", func() {
			entry("base", "")
			entry("top", "middle")
			entry("bystander", "ripgrep")
			viper.Set("applications", []any{inline("middle", "base")})
			Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())

			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base")).To(MatchError(ContainSubstring("required by middle")))
			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base", "--cascade")).To(MatchError(ContainSubstring(`"middle" requires --force`)))
			Expect(entries()).To(ConsistOf("ripgrep", "base", "top", "bystander"))
			expectRemoval([]string{"top", "middle", "base"}, "base", "--cascade", "--force")
			Expect(removed).To(Equal([]string{"middle"}))
			Expect(entries()).To(ConsistOf("ripgrep", "bystander"))
		})

		Context("when a dependency is written as what an app installs (#1530)", func() {
			// installs gives an entry another package or command than its name.
			installs := func(name, provider, section string) {
				path := filepath.Join(cfgDir, "applications", "development", name+".yaml")
				Expect(os.WriteFile(path, []byte("name: "+name+"\ndescription: x\ncategory: Development\ninstall:\n  - provider: "+provider+"\n    "+provider+": "+section+"\n"), 0o600)).To(Succeed())
			}

			DescribeTable("finds the dependents of a config entry", func(provider, section, dependency string) {
				entry("base", "")
				installs("base", provider, section)
				entry("middle", dependency)
				entry("top", "middle")

				out.Reset()
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base", "--dry-run")).To(Succeed())
				Expect(out.String()).To(ContainSubstring("Required by middle; removal requires --force or --cascade"))
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base")).To(MatchError(ContainSubstring("cannot remove 'base': required by middle")))
				Expect(entries()).To(ConsistOf("ripgrep", "base", "middle", "top"))
				Expect(NewRemoveModel(settings).list.Items()).To(ContainElement(
					WithTransform(func(item list.Item) string { return item.(RemoveAppItem).Description() }, ContainSubstring("Required by: middle"))))

				expectRemoval([]string{"top", "middle", "base"}, "base", "--cascade")
				Expect(entries()).To(Equal([]string{"ripgrep"}))
			},
				Entry("by its package", "apt", "{packages: [base-pkg]}", "base-pkg"),
				Entry("in another case", "apt", "{packages: [base-pkg]}", "Base-Pkg"),
				Entry("by one of several packages", "apt", "{packages: [base-a, base-b]}", "base-b"),
				Entry("by its tool", "mise", "{tools: [{tool: base-tool}]}", "base-tool"),
			)

			It("finds the dependents of an inline app, and those that are one", func() {
				entry("top", "middle-pkg")
				entry("base", "")
				installs("base", "apt", "{packages: [base-pkg]}")
				viper.Set("applications", []any{inline("middle", "base-pkg")})
				Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())

				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base")).To(MatchError(ContainSubstring("required by middle")))
				expectRemoval([]string{"top", "middle", "base"}, "base", "--cascade", "--force")
			})

			It("follows the application that install would take for the name", func() {
				entry("base", "")
				installs("base", "apt", "{packages: [other]}")
				entry("other", "")
				entry("middle", "other")

				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "base")).To(Succeed())
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "other")).To(MatchError(ContainSubstring("required by middle")))
			})

			It("uses the entry in the configuration, not the catalog's app of the same name", func() {
				entry("base", "")
				settings.ApplicationOverrides = []types.CrossPlatformApp{app("base", false)}
				settings.ApplicationOverrides[0].Install = []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"old-pkg"}}}}
				entry("other", "")
				installs("other", "apt", "{packages: [old-pkg]}")
				entry("middle", "old-pkg")

				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "other")).To(MatchError(ContainSubstring("required by middle")))
			})
		})

		It("cascades from an inline app to its dependents", func() {
			entry("top", "middle")
			viper.Set("applications", []any{inline("middle")})
			Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
			expectRemoval([]string{"top", "middle"}, "middle", "--cascade", "--force")
			Expect(entries()).To(Equal([]string{"ripgrep"}))
		})

		It("uninstalls the inline definition of a dependent and keeps its bundled entry", func() {
			entry("base", "")
			entry("middle", "base")
			viper.Set("applications", []any{inline("middle", "base")})
			Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
			expectRemoval([]string{"middle", "base"}, "base", "--cascade", "--force")
			Expect(removed).To(Equal([]string{"middle"}))
			Expect(entries()).To(ConsistOf("ripgrep", "middle"))
		})

		It("skips an inline dependent that isn't installed", func() {
			entry("base", "")
			entry("top", "middle")
			viper.Set("applications", []any{inline("middle", "base")})
			expectRemoval([]string{"top", "base"}, "base", "--cascade")
			Expect(out.String()).To(ContainSubstring("Skipping dependent app 'middle'"))
			Expect(removed).To(BeEmpty())
		})

		Context("when the app was installed through another option than the default", func() {
			var used []types.AppConfig
			option := func(id, provider string, section map[string]any) map[string]any {
				return map[string]any{"id": id, "provider": provider, provider: section}
			}
			script := func(id, uninstall string) map[string]any {
				return option(id, "script", map[string]any{"options": map[string]any{"command": "true", "uninstall_command": uninstall}})
			}
			apt := func(id, pkg string) map[string]any {
				return option(id, "apt", map[string]any{"packages": []any{pkg}})
			}
			define := func(options ...any) {
				viper.Set("applications", []any{map[string]any{"name": "ripgrep", "install": options}})
			}
			// installBeta records the app as installed through its beta option.
			installBeta := func(options ...any) {
				define(options...)
				_, merged, _, err := configuredApplications(context.Background(), settings)
				Expect(err).NotTo(HaveOccurred())
				apps, err := resolveAppsByName(merged, []string{"ripgrep"})
				Expect(err).NotTo(HaveOccurred())
				beta, err := apps[0].WithChannel("beta")
				Expect(err).NotTo(HaveOccurred())
				Expect(inventory.RegisterInstalled(context.Background(), repo, beta, nil)).To(Succeed())
			}
			BeforeEach(func() {
				used = nil
				uninstallApplication = func(_ *cobra.Command, a types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) (sdk.Response, error) {
					used = append(used, a.ToLegacyAppConfig())
					return sdk.Response{}, nil
				}
			})

			It("removes it through that option", func() {
				installBeta(script("stable", "remove-stable"), script("beta", "remove-beta"))
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "--force")).To(Succeed())
				Expect(used).To(ConsistOf(HaveField("UninstallCommand", "remove-beta")))
			})
			It("uses an uninstall command that was fixed in the config file", func() {
				installBeta(script("stable", "remove-stable"), script("beta", "broken"))
				define(script("stable", "remove-stable"), script("beta", "fixed"))
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "--force")).To(Succeed())
				Expect(used).To(ConsistOf(HaveField("UninstallCommand", "fixed")))
			})
			It("removes the installed package after the config file changed it", func() {
				installBeta(apt("stable", "stable-pkg"), apt("beta", "old-pkg"))
				define(apt("stable", "stable-pkg"), apt("beta", "new-pkg"))
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "--force")).To(Succeed())
				Expect(used).To(ConsistOf(HaveField("Packages", ConsistOf("old-pkg"))))
			})
			It("uses the saved definition when the config file dropped the option", func() {
				installBeta(script("stable", "remove-stable"), script("beta", "remove-beta"))
				define(script("stable", "remove-stable"))
				Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "--force")).To(Succeed())
				Expect(used).To(ConsistOf(HaveField("UninstallCommand", "remove-beta")))
			})
		})

		It("says in a dry run that a provider plugin wasn't checked", func() {
			viper.Set("applications", []any{inline("ripgrep")})
			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "ripgrep", "--dry-run")).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Not checked: whether the apt plugin is available"))
		})

		It("refuses in a dry run what the command policy denies in the real run", func() {
			viper.Set("applications", []any{map[string]any{"name": "denied", "install": []any{map[string]any{"provider": "script", "script": map[string]any{"options": map[string]any{"command": "true", "uninstall_command": "rm -rf /"}}}}}})
			Expect(run(NewRemoveCmdWithPluginProvider(repo, settings, nil), "denied", "--dry-run")).To(MatchError(ContainSubstring("policy rejected")))
		})

		// pick selects the only app in the interactive list.
		pick := func(args ...string) error {
			oldRemoveTerm := removeHasTerminal
			oldNonInteractive := viper.GetBool("non-interactive")
			removeHasTerminal = func(*cobra.Command) bool { return true }
			viper.Set("non-interactive", false)
			defer func() {
				removeHasTerminal = oldRemoveTerm
				viper.Set("non-interactive", oldNonInteractive)
			}()
			cmd := NewRemoveCmdWithPluginProvider(repo, settings, nil)
			cmd.SetIn(strings.NewReader("\r"))
			return run(cmd, args...)
		}
		It("treats an app picked from the list like a named one", func() {
			viper.Set("applications", []any{inline("ripgrep")})
			Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil), "--non-interactive")).To(Succeed())
			Expect(pick()).To(MatchError(ContainSubstring("requires --force")))
			Expect(pick("--force")).To(Succeed())
			Expect(removed).To(Equal([]string{"ripgrep"}))
			Expect(entries()).To(Equal([]string{"ripgrep"}))
		})
		It("cascades from an app picked from the list", func() {
			Expect(os.Remove(filepath.Join(cfgDir, "applications", "development", "ripgrep.yaml"))).To(Succeed())
			entry("a-base", "")
			entry("middle", "a-base")
			entry("top", "middle")
			Expect(pick()).To(MatchError(ContainSubstring("required by middle")))
			Expect(entries()).To(HaveLen(3))
			Expect(pick("--cascade")).To(Succeed())
			Expect(entries()).To(BeEmpty())
		})
	})
	DescribeTable("detects automation", func(key string) {
		setEnv(key, "1")
		viper.SetDefault("non-interactive", false)
		Expect(interaction.IsInteractiveMode()).To(BeFalse())
		Expect(run(NewInstallCmdWithPluginProvider(repo, settings, nil))).To(Succeed())
		Expect(installed).To(Equal([]string{"git"}))
	}, Entry("legacy environment variable", "DEVEX_NONINTERACTIVE"), Entry("CI", "CI"), Entry("GitHub Actions", "GITHUB_ACTIONS"))
	It("applies flag then environment then config precedence", func() {
		viper.SetConfigType("yaml")
		Expect(viper.ReadConfig(strings.NewReader("non-interactive: true\n"))).To(Succeed())
		setEnv("DEVEX_NONINTERACTIVE", "0")
		Expect(interaction.IsInteractiveMode()).To(BeTrue())
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		Expect(cmd.Flags().Set("non-interactive", "true")).To(Succeed())
		Expect(interaction.IsInteractiveMode()).To(BeFalse())
	})
})
