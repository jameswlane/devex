package commands

import (
	"context"
	"os"
	"path/filepath"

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
		Expect(addSpecificApp("broken", settings, false)).To(MatchError(ContainSubstring(`unknown provider "aptt"`)))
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
		err := importConfiguration(context.Background(), settings, input, false, true, true, false, false)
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
})
