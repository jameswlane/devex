package config_test

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// stubChecker stands in for the plugin system, so configuration validation
// can be exercised without installed plugins.
type stubChecker struct {
	settings map[string][]pluginschema.Finding
	commands map[string][]pluginschema.Finding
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
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, nil, nil)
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
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, nil, nil)
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].Severity).To(Equal(config.SeverityWarning))
		Expect(diagnostics[0].Category).To(Equal(config.CategoryPluginUnvalidated))
	})

	It("checks the provider section every catalog plugin command carries", func() {
		apps := []types.CrossPlatformApp{{
			Name: "Docker",
			Linux: types.OSConfig{
				InstallMethod:    "plugin",
				InstallCommand:   "package-manager-docker ensure-installed --add-user",
				UninstallCommand: "package-manager-docker remove-engine",
				Alternatives: []types.OSConfig{{
					InstallMethod:  "plugin",
					InstallCommand: "package-manager-docker ensure-installed --add-users",
				}},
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
		diagnostics := config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, apps, sources)

		Expect(checker.asked).To(ContainElements(
			"linux.install_command=package-manager-docker ensure-installed --add-user",
			"linux.uninstall_command=package-manager-docker remove-engine",
			"linux.alternatives[0].install_command=package-manager-docker ensure-installed --add-users",
		))
		Expect(diagnostics).To(HaveLen(1))
		Expect(diagnostics[0].File).To(Equal("applications/development/docker.yaml"))
		Expect(diagnostics[0].Field).To(Equal("Docker linux.alternatives[0].install_command/add_users"))
	})

	It("ignores install commands that do not run a named plugin", func() {
		apps := []types.CrossPlatformApp{{
			Name:  "LazyDocker",
			Linux: types.OSConfig{InstallMethod: "apt", InstallCommand: "lazydocker"},
		}}
		checker := &stubChecker{}
		Expect(config.ValidatePluginSections(ctx, checker, settings.Plugins, dirs, apps, nil)).To(BeEmpty())
		Expect(checker.asked).To(BeEmpty())
	})

	It("validates nothing when the plugin system is unavailable", func() {
		Expect(config.ValidatePluginSections(ctx, nil, settings.Plugins, dirs, nil, nil)).To(BeEmpty())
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
				Linux: types.OSConfig{
					InstallMethod:  "plugin",
					InstallCommand: "package-manager-docker ensure-installed --add-users",
				},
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
			Expect(err.Error()).To(ContainSubstring("Docker linux.install_command/add_users"))
			Expect(err.Error()).To(ContainSubstring("unsupported flag --add-users"))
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
