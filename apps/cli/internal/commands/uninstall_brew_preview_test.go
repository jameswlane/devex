package commands_test

import (
	"bytes"
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("uninstall dry-run preview for a structured brew item", func() {
	It("names the packages the plugin removes instead of an install command", func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("darwin"))
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "darwin", Architecture: "arm64"}))

		homeDir := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		repo := mocks.NewMockRepository()
		Expect(repo.AddApp("Ghostty")).To(Succeed())
		var out bytes.Buffer
		cmd := commands.NewRootCmd("test", repo, loaded)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"uninstall", "--app", "Ghostty", "--dry-run"})
		Expect(cmd.Execute()).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring("Would uninstall Ghostty via brew: remove ghostty"))
		Expect(out.String()).NotTo(ContainSubstring("brew install"))
	})
})
