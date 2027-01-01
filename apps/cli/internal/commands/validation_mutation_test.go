package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Validation before mutation", func() {
	// The fixtures model Linux catalog entries; pin them so macOS hosts agree with CI.
	BeforeEach(func() { DeferCleanup(types.PinCatalogOSForTesting("linux")) })

	var settings config.CrossPlatformSettings
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})
	It("rejects cycles in inline application overrides before selection can execute", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		settings.ApplicationOverrides = []types.CrossPlatformApp{
			{Name: "A", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"a"}}}}},
			{Name: "B", DependsOn: []string{"A"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"b"}}}}},
		}
		viper.Set("applications", []map[string]interface{}{{
			"name":       "A",
			"depends_on": []string{"B"},
			"install":    []map[string]interface{}{{"provider": "apt", "platforms": []string{"linux"}, "apt": map[string]interface{}{"packages": []string{"a"}}}},
		}})
		_, _, _, err := configuredApplications(context.Background(), settings)
		Expect(err).To(MatchError(ContainSubstring("A -> B -> A")))
	})

	It("rejects an unsupported added method before creating configuration or undo state", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{{Name: "broken", Install: []types.InstallOption{{Provider: "aptt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"broken"}}}}}}
		Expect(addApplication("broken", settings)).To(MatchError(ContainSubstring(`unknown provider "aptt"`)))
		entries, err := os.ReadDir(settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
	It("rejects cyclic import data before writing destination files even when optional validation is disabled", func() {
		input := filepath.Join(GinkgoT().TempDir(), "import.yaml")
		content := `configurations:
  default:
    applications/tools/a:
      name: A
      depends_on: [B]
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [a]
    applications/tools/b:
      name: B
      depends_on: [A]
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [b]
`
		Expect(os.WriteFile(input, []byte(content), 0600)).To(Succeed())
		err := runConfigurationImport(context.Background(), GinkgoWriter, settings, input, false, true, true, false, false, "table")
		Expect(err).To(MatchError(ContainSubstring("A -> B -> A")))
		entries, err := os.ReadDir(settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
	It("validates disk graph content even when the caller has not loaded settings", func() {
		path := filepath.Join(settings.GetConfigDir(), "applications", "bad.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("name: broken\ninstall:\n  - provider: aptt\n    platforms: [linux]\n    aptt:\n      packages: [broken]\n"), 0600)).To(Succeed())
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("File", path), HaveField("Category", config.CategoryInstallMethodUnknown))))
	})

	It("validates a chosen pair and accepts the saved choice (#179)", func(ctx SpecContext) {
		viper.Reset()
		DeferCleanup(viper.Reset)
		path := filepath.Join(settings.HomeDir, "config.yaml")
		viper.SetConfigFile(path)
		const apps = `applications:
  - name: first
    conflicts: [second]
    description: Test application
    category: Utilities
    install: [{provider: config, config_files: [{source: ~/first, destination: ~/.config/first}]}]
  - name: second
    description: Test application
    category: Utilities
    install: [{provider: config, config_files: [{source: ~/second, destination: ~/.config/second}]}]
`
		check := func(extra string) error {
			Expect(os.WriteFile(path, []byte(apps+extra), 0o600)).To(Succeed())
			Expect(viper.ReadInConfig()).To(Succeed())
			var out bytes.Buffer
			return validateConfigurationFiles(ctx, &out, settings, false, "json")
		}
		Expect(check("")).To(MatchError(ContainSubstring("validation failed")))
		Expect(check("conflict_choices: [{keep: first, leave_out: second}]")).To(Succeed())
		Expect(check("conflict_choices: [{keep: first}]")).To(HaveOccurred())
	})
	It("warns about coexisting definitions with file and field", func() {
		appA := filepath.Join(settings.GetConfigDir(), "applications", "app-a.yaml")
		appB := filepath.Join(settings.GetConfigDir(), "applications", "app-b.yaml")
		Expect(os.MkdirAll(filepath.Dir(appA), 0750)).To(Succeed())
		Expect(os.WriteFile(appA, []byte("name: app-a\nconflicts:\n  - app-b\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [app-a]\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(appB, []byte("name: app-b\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [app-b]\n"), 0600)).To(Succeed())

		var out bytes.Buffer
		err := validateConfigurationFiles(context.Background(), &out, settings, false, "table")

		Expect(err).NotTo(HaveOccurred())
		output := out.String()
		Expect(output).To(ContainSubstring("Warning:"))
		Expect(output).To(ContainSubstring(`application "app-a" conflicts with "app-b"`))
		Expect(output).To(ContainSubstring(appA + ".conflicts[0]"))
		Expect(output).NotTo(ContainSubstring("✅ No unknown install methods"))
	})

	It("prints every error diagnostic category in text output including unknown categories", func() {
		categories := []config.Category{
			config.CategorySchema,
			config.CategoryInstallMethodUnknown,
			config.CategoryDependencyCycle,
			config.CategoryApplicationConflict,
			config.CategoryDependencyNative,
			config.CategoryPluginSchema,
			config.CategoryPluginUnvalidated,
			config.Category("future_unknown_category"),
		}

		result := agentapi.ValidationResult{Valid: true}
		for _, cat := range categories {
			result.Add(agentapi.Diagnostic{
				Severity: agentapi.SeverityError,
				Category: cat,
				File:     string(cat) + ".yaml",
				Field:    "field_" + string(cat),
				Message:  "unique-error-" + string(cat),
			})
		}
		result.Add(agentapi.Diagnostic{
			Severity: agentapi.SeverityInfo,
			Category: config.CategoryDependencyNative,
			File:     "native.yaml",
			Field:    "depends_on[0]",
			Message:  "unique-info-native",
		})
		result.Add(agentapi.Diagnostic{
			Severity: agentapi.SeverityInfo,
			Category: config.Category("other_info"),
			File:     "other.yaml",
			Field:    "field",
			Message:  "unique-info-other",
		})

		var out bytes.Buffer
		renderValidationTable(&out, nil, result)
		output := out.String()

		for _, cat := range categories {
			Expect(output).To(ContainSubstring("unique-error-"+string(cat)), "missing category %s", cat)
		}
		Expect(output).To(ContainSubstring("  Note: unique-info-native in native.yaml.depends_on[0]"))
		Expect(output).NotTo(ContainSubstring("unique-info-other"))
	})
})
