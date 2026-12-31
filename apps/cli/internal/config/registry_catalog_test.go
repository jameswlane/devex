package config_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Registry settings integration", func() {
	BeforeEach(func() { viper.Reset(); viper.SetEnvPrefix("DEVEX"); viper.AutomaticEnv() })
	AfterEach(func() { viper.Reset() })
	It("keeps bundled definitions online, merges local definitions over them and preserves custom applications", func() {
		fixture, err := os.ReadFile("../catalog/testdata/applications.json")
		Expect(err).NotTo(HaveOccurred())
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(fixture) }))
		defer server.Close()
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", server.URL)
		GinkgoT().Setenv("DEVEX_OFFLINE", "false")
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_CACHE_DIR", filepath.Join(home, "cache"))
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(home, "data"))
		GinkgoT().Setenv("DEVEX_CONFIG_DIR", filepath.Join(home, "config"))
		// GetUserConfigDir identifies the canonical override root.
		settings := config.CrossPlatformSettings{HomeDir: home}
		dir := filepath.Join(settings.GetUserConfigDir(), "applications", "development")
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "git.yaml"), []byte("name: GIT\ndescription: local override\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [custom-git]\n"), 0600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dir, "custom.yaml"), []byte("name: custom\ninstall:\n  - provider: mise\n    mise:\n      tools:\n        - tool: custom\n"), 0600)).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		loaded.Catalog = &catalog.Result{}
		Expect(config.RefreshCatalog(context.Background(), loaded)).To(Succeed())
		Expect(loaded.Catalog.Source).To(Equal("registry"))
		ubuntu := platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64"}
		linuxOpt := func(a types.CrossPlatformApp) types.InstallOption {
			opt, _ := a.SelectedOptionForPlatform("linux", ubuntu)
			return opt
		}
		Expect(loaded.GetAllApps()).To(ContainElement(SatisfyAll(
			HaveField("Name", "GIT"),
			WithTransform(func(a types.CrossPlatformApp) string { return linuxOpt(a).InstallCommand() }, Equal("custom-git")),
		)))
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "custom")))
		// The registry fixture's apps are all bundled, so the bundled
		// definitions are kept rather than replaced by the lossy registry ones.
		Expect(loaded.GetAllApps()).To(ContainElement(SatisfyAll(
			HaveField("Name", "Docker"),
			WithTransform(func(a types.CrossPlatformApp) string { return linuxOpt(a).Provider }, Not(BeEmpty())),
		)))
		Expect(loaded.GetAllApps()).To(ContainElement(SatisfyAll(
			HaveField("Name", "Eza"),
			WithTransform(func(a types.CrossPlatformApp) string { return linuxOpt(a).Provider }, Equal("apt")),
		)))
	})
	It("provides embedded definitions on a fresh offline home without network", func() {
		GinkgoT().Setenv("DEVEX_OFFLINE", "true")
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		home := GinkgoT().TempDir()
		for _, key := range []string{"DEVEX_DATA_DIR", "DEVEX_CONFIG_DIR", "DEVEX_CACHE_DIR"} {
			GinkgoT().Setenv(key, filepath.Join(home, key))
		}
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
		loaded.Catalog = &catalog.Result{}
		Expect(config.RefreshCatalog(context.Background(), loaded)).To(Succeed())
		Expect(loaded.Catalog.Source).To(Equal("bundled"))
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		// Programming languages ship outside applications/ but are catalog
		// entries too (#466).
		Expect(loaded.GetAllApps()).To(ContainElement(SatisfyAll(
			HaveField("Name", "Go"),
			WithTransform(func(a types.CrossPlatformApp) string { return a.Install[0].Provider }, Equal("mise")),
		)))
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "Python")))
	})
})
