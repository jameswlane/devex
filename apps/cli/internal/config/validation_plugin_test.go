package config_test

import (
	"context"
	"os"
	"path/filepath"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// stubChecker stands in for the plugin system, so configuration validation
// can be exercised without installed plugins.
type stubChecker struct {
	settings map[string][]pluginschema.Finding
	commands map[string][]pluginschema.Finding
	sections map[string][]pluginschema.Finding
	asked    []string
}

func (s *stubChecker) CheckSettings(_ context.Context, file string, blocks map[string]map[string]any) []pluginschema.Finding {
	var findings []pluginschema.Finding
	for plugin := range blocks {
		for _, finding := range s.settings[plugin] {
			finding.File = file
			findings = append(findings, finding)
		}
	}
	return findings
}

func (s *stubChecker) CheckPluginCommand(_ context.Context, file, app, field, command string) []pluginschema.Finding {
	s.asked = append(s.asked, field+"="+command)
	findings := make([]pluginschema.Finding, 0, len(s.commands[command]))
	for _, finding := range s.commands[command] {
		finding.File, finding.App, finding.Field = file, app, field+finding.Field
		findings = append(findings, finding)
	}
	return findings
}

func (s *stubChecker) CheckProviderSection(_ context.Context, file, app, field, provider string, section map[string]any) []pluginschema.Finding {
	s.asked = append(s.asked, field+"="+provider)
	findings := make([]pluginschema.Finding, 0, len(s.sections[provider]))
	for _, finding := range s.sections[provider] {
		finding.File, finding.App, finding.Field = file, app, field+finding.Field
		findings = append(findings, finding)
	}
	return findings
}

var _ = Describe("Plugin-owned configuration sections", func() {
	var (
		ctx      context.Context
		home     string
		dirs     []string
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		ctx = context.Background()
		home = GinkgoT().TempDir()
		configDir := filepath.Join(home, "config")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "plugins.yaml"), []byte("plugins: {}\n"), 0o600)).To(Succeed())
		dirs = []string{configDir}
		settings = config.CrossPlatformSettings{
			HomeDir: home,
			Plugins: map[string]map[string]any{"package-manager-sample": {"tap": true}},
		}
	})

	It("reports a settings block its plugin rejected, with the file it came from", func() {
		checker := &stubChecker{settings: map[string][]pluginschema.Finding{
			"package-manager-sample": {{
				Plugin:  "package-manager-sample",
				Field:   "plugins.package-manager-sample/tap",
				Message: "expected string, got true",
			}},
		}}
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, nil, nil, nil, false)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].Severity).To(Equal(config.SeverityError))
		Expect(diagnostics[0].Category).To(Equal(config.CategoryPluginSchema))
		Expect(diagnostics[0].File).To(Equal(filepath.Join(home, "config", "plugins.yaml")))
		Expect(diagnostics[0].Field).To(Equal("plugins.package-manager-sample/tap"))
	})

	It("reports a section it could not check as a warning, not an error", func() {
		checker := &stubChecker{settings: map[string][]pluginschema.Finding{
			"package-manager-sample": {{
				Plugin:      "package-manager-sample",
				Field:       "plugins.package-manager-sample",
				Message:     "not checked: plugin package-manager-sample is not installed",
				Unvalidated: true,
			}},
		}}
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, nil, nil, nil, false)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].Severity).To(Equal(config.SeverityWarning))
		Expect(diagnostics[0].Category).To(Equal(config.CategoryPluginUnvalidated))
	})

	It("checks the provider section every catalog plugin command carries", func() {
		apps := []types.CrossPlatformApp{{
			Name: "Docker",
			Install: []types.InstallOption{
				{
					Provider:  "plugin",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"package-manager-docker", "ensure-installed"},
						"options": map[string]any{
							"flags":             []string{"--add-user"},
							"uninstall_command": "package-manager-docker remove-engine",
							"upgrade_command":   "package-manager-dnf upgrade docker-ce",
						},
					},
				},
				{
					ID:        "plugin-alt",
					Provider:  "plugin",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"package-manager-docker", "ensure-installed"},
						"options":  map[string]any{"flags": []string{"--add-users"}},
					},
				},
			},
		}}
		checker := &stubChecker{commands: map[string][]pluginschema.Finding{
			"package-manager-docker ensure-installed --add-users": {{
				Plugin:  "package-manager-docker",
				Field:   "/add_users",
				Message: "unsupported flag --add-users; this provider accepts add_user",
			}},
		}}
		sources := map[string]string{"docker": "applications/development/docker.yaml"}
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, apps, nil, sources, false)

		Expect(checker.asked).To(ContainElements(
			"install[0].plugin.packages=package-manager-docker ensure-installed --add-user",
			"install[0].plugin.options.uninstall_command=package-manager-docker remove-engine",
			"install[0].plugin.options.upgrade_command=package-manager-dnf upgrade docker-ce",
			"install[1].plugin.packages=package-manager-docker ensure-installed --add-users",
		))
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].File).To(Equal("applications/development/docker.yaml"))
		Expect(diagnostics[0].Field).To(Equal("Docker install[1].plugin.packages/add_users"))
	})

	It("checks provider sections on non-plugin options through CheckProviderSection", func() {
		apps := []types.CrossPlatformApp{{
			Name: "LazyDocker",
			Install: []types.InstallOption{{
				Provider:  "apt",
				Platforms: []string{"linux"},
				Config:    map[string]any{"packages": []string{"lazydocker"}},
			}},
		}}
		checker := &stubChecker{sections: map[string][]pluginschema.Finding{
			"apt": {{
				Plugin:  "package-manager-apt",
				Field:   "/options/unknown_flag",
				Message: "additional properties not allowed",
			}},
		}}
		sources := map[string]string{"lazydocker": "applications/development/lazydocker.yaml"}
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, apps, nil, sources, false)
		Expect(checker.asked).To(ContainElement("install[0].apt=apt"))
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].File).To(Equal("applications/development/lazydocker.yaml"))
		Expect(diagnostics[0].Field).To(Equal("LazyDocker install[0].apt/options/unknown_flag"))
	})

	It("validates nothing when the plugin system is unavailable", func() {
		Expect(config.ValidatePluginSections(ctx, nil, settings.Plugins, dirs, nil, nil, nil, false)).To(BeEmpty())
	})

	Describe("sections whose plugin is not installed (#1469)", func() {
		// With no store, no plugin can be asked.
		checker := pluginschema.NewChecker(nil)
		apt := func(name, pkg string, platforms ...string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{
				Provider: "apt", Platforms: platforms, Config: map[string]any{"packages": []string{pkg}},
			}}}
		}
		validate := func(strict bool, catalogApps []types.CrossPlatformApp, apps ...types.CrossPlatformApp) []config.Diagnostic {
			return config.ValidatePluginSections(ctx, checker, nil, dirs, apps, catalogApps, map[string]string{"mine": "mine.yaml"}, strict)
		}
		BeforeEach(func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}}))
			DeferCleanup(providers.PinForTesting(
				providers.Provider{Name: "apt", Plugin: "package-manager-apt", Platforms: []string{"linux"}, Distributions: []string{"debian", "ubuntu"}},
				providers.Provider{Name: "dnf", Plugin: "package-manager-dnf", Platforms: []string{"linux"}, Distributions: []string{"fedora"}},
				providers.Provider{Name: "winget", Plugin: "package-manager-winget", Platforms: []string{"windows"}},
			))
		})

		It("reports the ones the user defined, and fails strict validation", func() {
			Expect(validate(false, nil, apt("Mine", "mine", "linux"))).To(ConsistOf(config.Diagnostic{
				Severity: config.SeverityWarning, Category: config.CategoryPluginUnvalidated,
				File: "mine.yaml", Field: "Mine install[0].apt", Message: "not checked: no plugin schemas are available",
			}))
			Expect(validate(true, nil, apt("Mine", "mine", "linux"))).To(ConsistOf(HaveField("Severity", config.SeverityError)))
		})

		It("reports the flags of a plugin command the user defined", func() {
			app := types.CrossPlatformApp{Name: "Mine", Install: []types.InstallOption{{Provider: "plugin", Platforms: []string{"linux"}, Config: map[string]any{
				"packages": []string{"package-manager-apt", "ensure-installed"},
				"options":  map[string]any{"flags": []string{"--whatever"}},
			}}}}
			Expect(validate(true, nil, app)).To(ConsistOf(And(
				HaveField("Severity", config.SeverityError), HaveField("Field", "Mine install[0].plugin.packages"))))
		})

		It("leaves out what this platform never installs and built-in methods", func() {
			dnf, winget := apt("Mine", "mine", "linux"), apt("Mine", "mine")
			dnf.Install[0].Provider, winget.Install[0].Provider = "dnf", "winget"
			script := types.CrossPlatformApp{Name: "Mine", Install: []types.InstallOption{{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "true"}}}}}
			Expect(validate(true, nil, apt("Mine", "mine", "macos"), dnf, winget, script)).To(BeEmpty())
		})

		It("leaves out sections of the shipped and the registry catalog until the user changes them", func() {
			data, err := shipconfig.Files.ReadFile("applications/ai-agents/goose.yaml")
			Expect(err).NotTo(HaveOccurred())
			var goose types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &goose)).To(Succeed())
			DeferCleanup(testhelper.PinFirstPartyProviders())
			Expect(validate(true, nil, goose)).To(BeEmpty())
			registryOnly := apt("Mine", "mine", "linux")
			Expect(validate(true, []types.CrossPlatformApp{registryOnly}, registryOnly)).To(BeEmpty())
			Expect(validate(true, []types.CrossPlatformApp{registryOnly}, apt("Mine", "changed", "linux"))).To(HaveLen(1))
		})

		It("fails strict validation of a plugins: block that installing the plugin here would check", func() {
			severity := func(plugin string, block map[string]any) config.Severity {
				diagnostics := config.ValidatePluginSections(ctx, checker, map[string]map[string]any{plugin: block}, dirs, nil, nil, nil, true)
				Expect(diagnostics).To(HaveLen(1))
				return diagnostics[0].Severity
			}
			Expect(severity("package-manager-apt", map[string]any{"tap": true})).To(Equal(config.SeverityError))
			Expect(severity("tool-git", map[string]any{"tap": true})).To(Equal(config.SeverityError))
			Expect(severity("package-manager-winget", map[string]any{"tap": true})).To(Equal(config.SeverityWarning))
			Expect(severity("package-manager-apt", map[string]any{"enabled": false})).To(Equal(config.SeverityWarning))
		})

		It("keeps normal config validate ignoring another platform's option while UncheckedChecker reports it (#1538)", func() {
			macOpt := apt("Mine", "mine", "macos")
			winOpt := types.CrossPlatformApp{Name: "WinApp", Install: []types.InstallOption{{
				Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"Win.App"}},
			}}}
			blocks := map[string]map[string]any{
				"package-manager-winget": {"tap": true},
				"package-manager-apt":    {"enabled": false},
			}

			// Normal config validate checker leaves out other-platform options and
			// keeps other-platform / enabled-only plugin blocks as warnings.
			Expect(validate(true, nil, macOpt, winOpt)).To(BeEmpty())
			normalBlocks := config.ValidatePluginSections(ctx, checker, blocks, dirs, nil, nil, nil, true)
			Expect(normalBlocks).To(ConsistOf(
				HaveField("Severity", config.SeverityWarning),
				HaveField("Severity", config.SeverityWarning),
			))

			// UncheckedChecker reports every user-written section regardless of
			// platform and promotes all of them under strict, while still leaving
			// out unchanged shipped catalog sections.
			unchecked := pluginschema.NewUncheckedChecker("not checked: plugins not run")
			warnDiag := config.ValidatePluginSections(ctx, unchecked, blocks, dirs, []types.CrossPlatformApp{macOpt, winOpt}, nil, map[string]string{"mine": "mine.yaml", "winapp": "win.yaml"}, false)
			Expect(warnDiag).To(HaveLen(4))
			for _, d := range warnDiag {
				Expect(d.Severity).To(Equal(config.SeverityWarning))
				Expect(d.Category).To(Equal(config.CategoryPluginUnvalidated))
			}

			strictDiag := config.ValidatePluginSections(ctx, unchecked, blocks, dirs, []types.CrossPlatformApp{macOpt, winOpt}, nil, map[string]string{"mine": "mine.yaml", "winapp": "win.yaml"}, true)
			Expect(strictDiag).To(HaveLen(4))
			for _, d := range strictDiag {
				Expect(d.Severity).To(Equal(config.SeverityError))
				Expect(d.Category).To(Equal(config.CategoryPluginUnvalidated))
			}
		})
	})

	It("fails strict validation of what it can't check when there is no provider list (#1469)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}))
		DeferCleanup(providers.PinForTesting())
		blocks := map[string]map[string]any{"package-manager-apt": {"tap": true}}
		command := types.CrossPlatformApp{Name: "Mine", Install: []types.InstallOption{{Provider: "plugin", Platforms: []string{"linux"}, Config: map[string]any{
			"packages": []string{"package-manager-apt", "ensure-installed"},
			"options":  map[string]any{"flags": []string{"--whatever"}},
		}}}}
		// Reported once, as provider_unchecked.
		section := types.CrossPlatformApp{Name: "Other", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"x"}}}}}
		Expect(config.ValidatePluginSections(ctx, pluginschema.NewChecker(nil), blocks, dirs, []types.CrossPlatformApp{command, section}, nil, nil, true)).To(ConsistOf(
			And(HaveField("Severity", config.SeverityError), HaveField("Field", HavePrefix("plugins.package-manager-apt"))),
			And(HaveField("Severity", config.SeverityError), HaveField("Field", "Mine install[0].plugin.packages")),
		))
	})

	Describe("the gate before planning", func() {
		It("stops a command when a plugin rejected its configuration", func() {
			checker := &stubChecker{settings: map[string][]pluginschema.Finding{
				"package-manager-sample": {{
					Plugin:  "package-manager-sample",
					Field:   "plugins.package-manager-sample/tap",
					Message: "expected string, got true",
				}},
			}}
			err := config.RequirePluginConfig(ctx, checker, settings)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("plugins.package-manager-sample/tap"))
			Expect(err.Error()).To(ContainSubstring("expected string, got true"))
		})

		It("names the file a catalog plugin command came from", func() {
			defaults := config.EffectiveConfigDirs(settings)[0]
			definition := filepath.Join(defaults, "applications", "development", "docker.yaml")
			Expect(os.MkdirAll(filepath.Dir(definition), 0o750)).To(Succeed())
			Expect(os.WriteFile(definition, []byte("name: Docker\n"), 0o600)).To(Succeed())

			gated := settings
			gated.Plugins = nil
			gated.ApplicationOverrides = []types.CrossPlatformApp{{
				Name: "Docker",
				Install: []types.InstallOption{{
					Provider:  "plugin",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"package-manager-docker", "ensure-installed"},
						"options":  map[string]any{"flags": []string{"--add-users"}},
					},
				}},
			}}
			checker := &stubChecker{commands: map[string][]pluginschema.Finding{
				"package-manager-docker ensure-installed --add-users": {{
					Plugin:  "package-manager-docker",
					Field:   "/add_users",
					Message: "unsupported flag --add-users",
				}},
			}}
			err := config.RequirePluginConfig(ctx, checker, gated)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(definition))
			Expect(err.Error()).To(ContainSubstring("Docker install[0].plugin.packages/add_users"))
			Expect(err.Error()).To(ContainSubstring("unsupported flag --add-users"))
		})

		It("ignores an older plugin that rejects a section DevEx ships, and still checks one the user changed", func() {
			data, err := shipconfig.Files.ReadFile("applications/ai-agents/goose.yaml")
			Expect(err).NotTo(HaveOccurred())
			var goose types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &goose)).To(Succeed())
			checker := &stubChecker{sections: map[string][]pluginschema.Finding{
				"curlpipe": {{Plugin: "package-manager-curlpipe", Field: "/install_env", Message: `unknown field "install_env"`}},
			}}
			gated := settings
			gated.Plugins = nil
			gated.ApplicationOverrides = []types.CrossPlatformApp{goose}
			Expect(config.RequirePluginConfig(ctx, checker, gated)).To(Succeed())
			Expect(checker.asked).To(ContainElement(HaveSuffix(".curlpipe=curlpipe")))

			for _, opt := range goose.Install {
				if opt.Provider == "curlpipe" {
					opt.Config["install_env"] = map[string]any{"CONFIGURE": "true"}
				}
			}
			Expect(config.RequirePluginConfig(ctx, checker, gated)).To(MatchError(ContainSubstring("install_env")))
		})

		It("lets a command run when a section could only not be checked", func() {
			checker := &stubChecker{settings: map[string][]pluginschema.Finding{
				"package-manager-sample": {{
					Plugin:      "package-manager-sample",
					Field:       "plugins.package-manager-sample",
					Message:     "not checked: plugin package-manager-sample is not installed",
					Unvalidated: true,
				}},
			}}
			Expect(config.RequirePluginConfig(ctx, checker, settings)).To(Succeed())
		})
	})
})

var _ = Describe("Plugin settings in a run fingerprint", func() {
	It("is unchanged by the checker a command attaches, and changes with the settings", func() {
		GinkgoT().Setenv("DEVEX_STATE_DIR", filepath.Join(GinkgoT().TempDir(), "state"))
		apps := []types.CrossPlatformApp{{Name: "git"}}
		plain := config.CrossPlatformSettings{HomeDir: "/home/user"}
		withChecker := plain
		withChecker.PluginSchemas = &stubChecker{}

		// The checker is a runtime object: an interrupted install resumes
		// whether or not the command that resumes it attached one.
		first, err := state.ApplicationFingerprint(apps, plain)
		Expect(err).NotTo(HaveOccurred())
		second, err := state.ApplicationFingerprint(apps, withChecker)
		Expect(err).NotTo(HaveOccurred())
		Expect(second).To(Equal(first))

		// Plugin settings are configuration: changing them ends the resume.
		configured := plain
		configured.Plugins = map[string]map[string]any{"package-manager-brew": {"cask": true}}
		changed, err := state.ApplicationFingerprint(apps, configured)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed).NotTo(Equal(first))
	})
})
