package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Install plan and Confirmation screen", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var (
		model            *SetupModel
		originalCheck    func(context.Context, []types.CrossPlatformApp) map[string]bool
		installedOnStart map[string]bool
	)

	aptDefault := func(name string) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Default: true, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{name}}}}}
	}

	BeforeEach(func() {
		installedOnStart = map[string]bool{}
		originalCheck = installedAppsCheck
		installedAppsCheck = func(_ context.Context, apps []types.CrossPlatformApp) map[string]bool {
			result := map[string]bool{}
			for _, app := range apps {
				if installedOnStart[app.Name] {
					result[app.Name] = true
				}
			}
			return result
		}
		DeferCleanup(func() { installedAppsCheck = originalCheck })

		model = &SetupModel{
			step: StepConfirmation,
			system: SystemInfo{
				shells:           []string{"bash"},
				languages:        []string{"Elixir"},
				detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"},
			},
			selections: UISelections{selectedLangs: map[int]bool{0: true}},
			repo:       mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{
				ApplicationOverrides: []types.CrossPlatformApp{
					aptDefault("bat"),
					aptDefault("gh"),
					{Name: "macos-only", Default: true, Install: []types.InstallOption{{Provider: "brew", Platforms: []string{"macos"}, Config: map[string]any{"packages": []string{"x"}}}}},
					miseCatalogEntry(),
				},
				ProgrammingLanguages: []types.CrossPlatformApp{
					miseLanguage("Elixir", "elixir@latest", "Erlang"),
					miseLanguage("Erlang", "erlang@latest", "mise"),
				},
			},
		}
	})

	It("summarizes a missing winget plugin on confirmation (#1556)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		installers.ResetUnansweredPluginsForTesting()
		DeferCleanup(installers.ResetUnansweredPluginsForTesting)
		installedAppsCheck = tui.InstalledApps
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{}, errors.New("plugin package-manager-winget is not installed")
		}))
		model.system.detectedPlatform.OS = "windows"
		model.selections.selectedLangs = nil
		model.settings.ApplicationOverrides = nil
		for _, name := range []string{"Editor", "Other"} {
			model.settings.ApplicationOverrides = append(model.settings.ApplicationOverrides, types.CrossPlatformApp{
				Name: name, Description: name, Category: "Tools", Default: true, Install: []types.InstallOption{{Provider: "winget", Config: types.ProviderConfig([]string{"Example." + name}, nil)}},
			})
		}
		model.refreshInstalledApps()
		out := model.renderInstallPlan()
		Expect(strings.Count(out, "couldn't check")).To(Equal(1))
		Expect(out).To(ContainSubstring("winget plugin isn't installed yet"))
	})

	It("shows a failed winget check on confirmation across redraws (#1556)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		installers.ResetUnansweredPluginsForTesting()
		DeferCleanup(installers.ResetUnansweredPluginsForTesting)
		installedAppsCheck = tui.InstalledApps
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			return sdk.Response{}, errors.New("exit status 0x8a150001")
		}))
		model.system.detectedPlatform.OS = "windows"
		model.selections.selectedLangs = nil
		model.settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name: "Editor", Category: "Tools", Description: "Test editor", Default: true,
			Install: []types.InstallOption{{Provider: "winget", Config: types.ProviderConfig([]string{"Example.Editor"}, nil)}},
		}}
		for range 2 {
			model.refreshInstalledApps()
			Expect(strings.Count(model.renderInstallPlan(), "couldn't check Editor")).To(Equal(1))
		}
	})

	It("installs exactly what the Confirmation screen lists", func() {
		model.refreshInstalledApps()
		view := model.View().Content

		for _, app := range model.buildAppList() {
			Expect(view).To(ContainSubstring(app.Name))
		}
	})

	It("groups defaults, dependencies with their reason, and selections", func() {
		model.refreshInstalledApps()
		view := model.View().Content

		Expect(view).To(ContainSubstring("📦 Default tools (2)"))
		Expect(view).To(ContainSubstring("🔗 Required by your selections (1)"))
		Expect(view).To(ContainSubstring("mise"))
		Expect(view).To(ContainSubstring("for languages: Elixir"))
		Expect(view).To(ContainSubstring("✨ Your selections"))
	})

	It("leaves out defaults that cannot install on this platform", func() {
		Expect(model.View().Content).NotTo(ContainSubstring("macos-only"))
		for _, app := range model.buildAppList() {
			Expect(app.Name).NotTo(Equal("macos-only"))
		}
	})

	It("marks apps that are already installed and excludes them from the total", func() {
		installedOnStart["gh"] = true
		model.refreshInstalledApps()
		view := model.View().Content

		Expect(view).To(ContainSubstring("gh"))
		Expect(view).To(ContainSubstring("already installed, will skip"))
		Expect(view).To(ContainSubstring("1 already installed"))
	})

	It("does not mark an installed app as skipped when its DevEx lifecycle is unfinished", func() {
		installedOnStart["gh"] = true
		installedOnStart["bat"] = true
		Expect(tui.RecordLifecycle(model.repo, "gh", false)).To(Succeed())
		model.refreshInstalledApps()

		Expect(model.selections.alreadyInstalled).To(Equal(map[string]bool{"bat": true}))
		Expect(model.View().Content).To(ContainSubstring("1 already installed"))
	})

	It("toggles one default without changing the others", func() {
		installedOnStart["bat"] = true
		updated, _ := model.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		model = updated.(*SetupModel)

		Expect(model.selections.excludedDefaults).To(HaveKeyWithValue("bat", true))
		Expect(model.selections.alreadyInstalled).NotTo(HaveKey("bat"))
		var defaultNames []string
		for _, item := range model.installPlan() {
			if item.group == planDefault {
				defaultNames = append(defaultNames, item.app.Name)
			}
		}
		Expect(defaultNames).To(Equal([]string{"gh"}))
		for _, app := range model.buildAppList() {
			Expect(app.Name).NotTo(Equal("bat"))
		}
		view := model.View().Content
		Expect(view).To(ContainSubstring("[ ] bat"))
		Expect(view).To(ContainSubstring("skipped"))
		Expect(view).To(ContainSubstring("[x] gh"))
		Expect(view).NotTo(ContainSubstring("apt: bat"))

		updated, _ = model.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		model = updated.(*SetupModel)
		Expect(model.selections.excludedDefaults).To(HaveKeyWithValue("bat", false))
		Expect(model.selections.alreadyInstalled).To(HaveKeyWithValue("bat", true))
		Expect(model.buildAppList()).To(ContainElement(HaveField("Name", "bat")))
	})

	It("preserves individual exclusions across a 'd' round trip", func() {
		model.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		model.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		Expect(model.selections.skipDefaultApps).To(BeTrue())
		for _, app := range model.buildAppList() {
			Expect(app.Default).To(BeFalse())
		}

		model.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		Expect(model.selections.skipDefaultApps).To(BeFalse())
		Expect(model.selections.excludedDefaults).To(HaveKeyWithValue("bat", true))
		var defaultNames []string
		for _, item := range model.installPlan() {
			if item.group == planDefault {
				defaultNames = append(defaultNames, item.app.Name)
			}
		}
		Expect(defaultNames).To(Equal([]string{"gh"}))
	})

	It("lets the user skip the default tools with 'd'", func() {
		updated, _ := model.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		model = updated.(*SetupModel)

		Expect(model.selections.skipDefaultApps).To(BeTrue())
		Expect(model.View().Content).NotTo(ContainSubstring("📦 Default tools"))
		Expect(model.View().Content).To(ContainSubstring("Default tools skipped"))
		for _, app := range model.buildAppList() {
			Expect(app.Default).To(BeFalse())
		}
	})

	It("uses the setup platform, list refresh and preview verb of a third-party provider", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", Plugin: "package-manager-other", Platforms: []string{"linux"}, Roles: []string{"system-packages"}, CatalogKnown: true, Catalog: sdk.CatalogPolicy{SetupPlatforms: []string{"ubuntu"}, RefreshLists: true, Verb: "launch"}}))
		Expect(DetectRequiredPlugins(model.system.detectedPlatform)).To(ContainElement("package-manager-other"))
		app := aptDefault("example")
		app.Install[0].Provider = "other"
		model.settings.ApplicationOverrides = []types.CrossPlatformApp{app}
		model.selections.selectedLangs = nil
		Expect(model.View().Content).To(ContainSubstring("Update package lists once"))
		Expect(model.planItemDetails(planItem{app: app})).To(ContainElement(ContainSubstring("other launch example")))
	})

	It("says how the download of a catalog entry is checked", func() {
		app := func(verification map[string]any) types.CrossPlatformApp {
			section := map[string]any{"url": "https://mise.run/powershell"}
			if verification != nil {
				section["verification"] = verification
			}
			return types.CrossPlatformApp{Name: "mise", Install: []types.InstallOption{{
				Provider: "curlpipe", Platforms: []string{"linux"}, Config: section,
			}}}
		}
		signed := app(map[string]any{
			"policy":        "required",
			"signature_url": "https://vendor.test/install.ps1.sig",
			"fingerprint":   sdk.MiseReleaseKeyFingerprint,
		})
		Expect(model.planItemDetails(planItem{app: signed})).To(ContainElement(
			"      curlpipe: https://mise.run/powershell (verified by signature from key " + sdk.MiseReleaseKeyFingerprint + ")"))
		signed.Install[0].Config["options"] = map[string]any{"signer_fingerprint": "0123456789ABCDEF0123456789ABCDEF01234567"}
		Expect(model.planItemDetails(planItem{app: signed})).To(ContainElement(
			"      curlpipe: https://mise.run/powershell (verified by signature from key 0123456789ABCDEF0123456789ABCDEF01234567)"))
		for _, unchecked := range []map[string]any{nil, {"policy": "optional"}} {
			Expect(model.planItemDetails(planItem{app: app(unchecked)})).To(ContainElement("      curlpipe: https://mise.run/powershell"))
		}
	})

	It("shows the package list update only when something installs through apt", func() {
		Expect(model.View().Content).To(ContainSubstring("Update package lists once"))

		model.selections.skipDefaultApps = true
		Expect(model.View().Content).NotTo(ContainSubstring("Update package lists once"))
	})

	It("lists missing Git aliases and each configured Git setting sorted on Confirmation", func() {
		model.settings.Dotfiles.Git = []types.GitConfig{{
			Aliases: map[string]string{"st": "status"},
			Settings: types.GitSettings{
				"url.git@github.com:.insteadOf": "https://github.com/",
				"core.editor":                   "vim",
				"credential.helper":             "!gh auth git-credential",
			},
		}}
		view := model.renderInstallPlan()
		Expect(view).To(ContainSubstring("  • Apply missing Git aliases from system/git.yaml. Existing values are kept.\n"))
		Expect(view).To(ContainSubstring(
			"  • Apply missing Git settings from system/git.yaml. Existing values are kept.\n" +
				"      core.editor = vim\n" +
				"      credential.helper = !gh auth git-credential\n" +
				"      url.git@github.com:.insteadOf = https://github.com/\n",
		))

		model.settings.Dotfiles.Git = []types.GitConfig{{
			Settings: types.GitSettings{"pull.rebase": "true"},
		}}
		settingsOnly := model.renderInstallPlan()
		Expect(settingsOnly).NotTo(ContainSubstring("Apply missing Git aliases"))
		Expect(settingsOnly).To(ContainSubstring("  • Apply missing Git settings from system/git.yaml. Existing values are kept.\n      pull.rebase = true\n"))
	})
})

var _ = Describe("Consent hook preview", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	It("describes redacted hooks on Confirmation and in the automated plan (#1757)", func(ctx SpecContext) {
		app := types.CrossPlatformApp{Name: "example", Default: true, Install: []types.InstallOption{{
			Provider: "apt", Platforms: []string{"linux"}, Config: types.ProviderConfig([]string{"example"}, nil),
			Hooks: types.Hooks{
				PreInstall: []types.InstallCommand{{Shell: "echo private-value"}, {Sleep: 2}},
				PostInstall: []types.InstallCommand{
					{ShellInit: map[string]string{"bash": "omit this", "zsh": "source <(fzf --zsh)"}, Alias: map[string]string{"ll": "ls -l"}, Path: []string{"~/.demo/bin"}},
					{Copy: &types.CopyCommand{Source: "from", Destination: "to"}},
					{Path: []string{"~/.demo/bin"}},
					{SystemdUser: &types.SystemdUserUnit{Unit: "demo.service", Source: "~/missing.service"}},
				},
			},
		}}}
		model := &SetupModel{step: StepConfirmation, system: SystemInfo{shells: []string{"zsh"}}, repo: mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{app}, Plugins: map[string]map[string]any{"tool-shell": {"token": "private-value"}}}}
		model.refreshPluginPreviews(ctx, model.installPlan())
		home, err := os.UserHomeDir()
		Expect(err).NotTo(HaveOccurred())
		rc := filepath.Join(home, ".zshrc")
		for _, view := range []string{model.renderInstallPlan(), sdktest.CaptureStdout(GinkgoT(), func() { printAutomatedSetupPlan(model) })} {
			Expect(view).NotTo(Or(ContainSubstring("Hook: {"), ContainSubstring("ShellInit"), ContainSubstring("private-value"), ContainSubstring("omit this")))
			for _, line := range []string{
				"Pre-install hook: echo [REDACTED]",
				"Pre-install wait: 2s",
				"Post-install shell_init: add source <(fzf --zsh) to " + rc,
				"Post-install alias: add alias ll='ls -l' to " + rc,
				"Post-install PATH: add ~/.demo/bin to " + rc,
				`| case ":$PATH:" in *":$HOME/.demo/bin:"*) ;; *) export PATH="$HOME/.demo/bin:$PATH" ;; esac`,
				"Post-install PATH: ~/.demo/bin is already set up in " + rc,
				"Post-install copy: from -> to",
				"Post-install systemd_user demo.service would fail:",
			} {
				Expect(strings.Count(view, line)).To(Equal(1), view)
			}
		}
		Expect(rc).NotTo(BeAnExistingFile())
	})

	It("shows a redacted reason when a hook cannot be previewed", func(ctx SpecContext) {
		app := types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{Provider: "apt", Hooks: types.Hooks{PreInstall: []types.InstallCommand{{Shell: "echo valid", Scope: "token=hunter2"}}}}}}
		changes := computeInstalledChanges(ctx, nil, config.CrossPlatformSettings{}, []planItem{{app: app}}, nil, nil)
		Expect(changes[app.Name]).To(ContainElement(ContainSubstring("Cannot preview hooks:")))
		Expect(changes[app.Name]).NotTo(ContainElement(ContainSubstring("hunter2")))
	})

	It("shows commands and conditional config destinations but only selected-shell initialization", func(ctx SpecContext) {
		model := &SetupModel{step: StepConfirmation,
			system:     SystemInfo{shells: []string{"bash"}, themes: []string{"Tokyo Night"}},
			selections: UISelections{selectedTheme: 0},
			settings: config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{{
				Name:    "example",
				Default: true,
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"linux"},
					Config:    map[string]any{"packages": []string{"example"}},
					Hooks: types.Hooks{
						PostInstall: []types.InstallCommand{{Shell: "example init"}, {ShellInit: map[string]string{"bash": "example init bash", "zsh": "example init zsh"}}, {Path: []string{"/opt/example/bin"}}},
					},
					ConfigFiles: []types.ConfigFile{{Source: "example.conf", Destination: "~/.config/example/config", RequiresAny: []string{"~/.config/example/init.lua"}}},
					Themes:      []types.Theme{{Name: "Tokyo Night", Files: []types.ConfigFile{{Source: "theme.lua", Destination: "~/.config/example/theme.lua", RequiresAny: []string{"~/.config/example/lazy-lock.json"}}}}},
				}},
			}}},
		}
		model.refreshPluginPreviews(ctx, model.installPlan())
		view := model.renderInstallPlan()
		for _, expected := range []string{"[x] example", "apt: example", "example init bash", "/opt/example/bin", "~/.config/example/config", "~/.config/example/init.lua", "~/.config/example/theme.lua", "~/.config/example/lazy-lock.json"} {
			Expect(view).To(ContainSubstring(expected))
		}
		Expect(view).NotTo(ContainSubstring("example init zsh"))
		model.selections.skipDefaultApps = true
		Expect(model.renderInstallPlan()).NotTo(ContainSubstring("example init"))
		Expect(model.renderInstallPlan()).To(ContainSubstring("[ ] Default tools skipped"))
	})
})

var _ = Describe("Docker repair preview on the Confirmation screen (#777)", func() {
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	newDockerSetupModel := func() *SetupModel {
		docker := types.CrossPlatformApp{
			Name:     "Docker",
			Category: "Development Tools",
			Verify:   types.Verify{Binary: "docker"},
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"ubuntu"},
				Official:  true,
				Config:    map[string]any{"packages": []string{"docker-ce", "docker-ce-cli"}},
				Hooks:     types.Hooks{PostInstall: []types.InstallCommand{{Shell: "usermod -aG docker demo"}}},
			}},
		}
		postgres := types.CrossPlatformApp{
			Name:     "PostgreSQL",
			Category: "Databases",
			Install: []types.InstallOption{{
				Provider:  "docker",
				Platforms: []string{"linux"},
				Official:  true,
				Config:    map[string]any{"packages": []string{"postgres:16"}},
			}},
		}
		return &SetupModel{
			step: StepConfirmation,
			system: SystemInfo{
				shells:           []string{"bash"},
				databases:        []string{"PostgreSQL"},
				detectedPlatform: platform.DetectionResult{OS: "linux", Distribution: "ubuntu"},
			},
			selections: UISelections{
				skipDefaultApps: true,
				selectedDBs:     map[int]bool{0: true},
			},
			repo: mocks.NewMockRepository(),
			settings: config.CrossPlatformSettings{
				ApplicationOverrides: []types.CrossPlatformApp{docker, postgres},
			},
		}
	}

	It("previews the Docker plugin repair step instead of apt packages when dockerd exists and Docker is not satisfied", func() {
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
		origInstalled := installedAppsCheck
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
		DeferCleanup(func() { installedAppsCheck = origInstalled })

		var described []pluginStep
		origDescribe := describePluginStep
		describePluginStep = func(_ context.Context, _ *bootstrap.PluginBootstrap, step pluginStep) (sdk.Description, error) {
			described = append(described, step)
			return sdk.Description{
				SchemaVersion: sdk.DescriptionSchemaVersion,
				Plugin:        step.plugin,
				Command:       step.command,
				Actions: []sdk.PlannedAction{
					{Kind: sdk.ActionService, Target: "docker", Scope: sdk.ScopeSystem, Detail: "enable and start"},
					{Kind: sdk.ActionGroup, Target: "docker", Scope: sdk.ScopeSystem, Detail: "add you to the group"},
				},
			}, nil
		}
		DeferCleanup(func() { describePluginStep = origDescribe })

		origEnsure := ensurePreviewPlugin
		ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error { return nil }
		DeferCleanup(func() { ensurePreviewPlugin = origEnsure })

		model := newDockerSetupModel()
		model.refreshInstalledApps()
		view := model.renderInstallPlan()

		Expect(described).To(Equal([]pluginStep{{
			plugin:     "package-manager-docker",
			command:    "ensure-installed",
			args:       []string{"--add-user"},
			minVersion: "0.5.12",
		}}))
		Expect(view).To(ContainSubstring("plugin: package-manager-docker ensure-installed --add-user"))
		Expect(view).To(ContainSubstring("Service: docker — enable and start (system, needs sudo)"))
		Expect(view).To(ContainSubstring("Group: docker — add you to the group (system, needs sudo)"))
		Expect(view).NotTo(Or(ContainSubstring("docker-ce"), ContainSubstring("usermod")))
	})

	It("keeps showing 'already installed, will skip' when Docker is satisfied even if dockerd exists", func() {
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
		origInstalled := installedAppsCheck
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool {
			return map[string]bool{"Docker": true}
		}
		DeferCleanup(func() { installedAppsCheck = origInstalled })

		described := false
		origDescribe := describePluginStep
		describePluginStep = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) (sdk.Description, error) {
			described = true
			return sdk.Description{}, nil
		}
		DeferCleanup(func() { describePluginStep = origDescribe })

		model := newDockerSetupModel()
		model.refreshInstalledApps()
		view := model.renderInstallPlan()

		Expect(described).To(BeFalse())
		Expect(view).To(ContainSubstring("Docker"))
		Expect(view).To(ContainSubstring("already installed, will skip"))
		Expect(view).NotTo(ContainSubstring("package-manager-docker"))
	})
})
