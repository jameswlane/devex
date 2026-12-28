package setup

import (
	"context"
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Automated setup plugin initialization on Windows", func() {
	It("reports a plugin failure and still installs the applications", func() {
		originalDryRun := viper.GetBool("dry-run")
		viper.Set("dry-run", false)
		originalInit, originalInstall, originalCheck := initializeAutomatedPlugins, installAutomatedApp, installedAppsCheck
		DeferCleanup(func() {
			viper.Set("dry-run", originalDryRun)
			initializeAutomatedPlugins, installAutomatedApp, installedAppsCheck = originalInit, originalInstall, originalCheck
		})
		initializeAutomatedPlugins = func(_ context.Context, model *SetupModel) error {
			model.pluginOnce.Do(func() { model.pluginError = errors.New("plugins offline") })
			return model.pluginError
		}
		var installed []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }

		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir(), ApplicationOverrides: []types.CrossPlatformApp{{
			Name: "example-tool", Default: true,
			Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "example", "version": "1"}}}}},
		}}}
		var err error
		sdktest.CaptureStdout(GinkgoT(), func() {
			err = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})

		Expect(installed).To(ContainElement("example-tool"))
		Expect(err).To(MatchError(ContainSubstring("Plugin setup: plugins offline")))
	})
})
