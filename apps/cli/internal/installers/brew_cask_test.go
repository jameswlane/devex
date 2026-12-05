package installers

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Homebrew Cask dispatch", func() {
	It("encodes shipped Cask selections into structured v2 requests", func() {
		executor := &recordingPluginExecutor{}
		installer := &PluginBasedInstaller{method: "brew", pluginBootstrap: executor, ctx: context.Background()}

		for _, name := range []string{"ghostty", "docker"} {
			data, err := os.ReadFile(filepath.Join("../../config/applications/development", name+".yaml"))
			Expect(err).NotTo(HaveOccurred())
			var catalog types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &catalog)).To(Succeed())
			// Select the macOS block on any host.
			app := types.CrossPlatformApp{Name: catalog.Name, AllPlatforms: catalog.MacOS}
			legacy := app.ToLegacyAppConfig()

			if len(legacy.Packages) > 0 || len(legacy.Options) > 0 {
				Expect(installer.InstallPackages(context.Background(), legacy.InstallCommand, legacy.Packages, legacy.Options)).To(Succeed())
			} else {
				Expect(installer.Install(legacy.InstallCommand, nil)).To(Succeed())
			}
			Expect(executor.req.Command).To(Equal(sdk.CommandInstall))
			Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
				ID:       name,
				Packages: []string{name},
				Options:  map[string]any{"cask": true},
			}}))

			installed, err := installer.IsInstalled(legacy.PackageQueryCommand())
			Expect(err).NotTo(HaveOccurred())
			Expect(installed).To(BeTrue())
			Expect(executor.req.Command).To(Equal(sdk.CommandIsInstalled))
			Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
				ID:       name,
				Packages: []string{name},
				Options:  map[string]any{"cask": true},
			}}))

			Expect(installer.Uninstall(legacy.WithKindSelector(legacy.UninstallCommand), nil)).To(Succeed())
			Expect(executor.req.Command).To(Equal(sdk.CommandUninstall))
			Expect(decodePackagesItems(executor.req)).To(Equal([]sdk.PackagesItem{{
				ID:       name,
				Packages: []string{name},
				Options:  map[string]any{"cask": true},
			}}))
		}
	})
})
