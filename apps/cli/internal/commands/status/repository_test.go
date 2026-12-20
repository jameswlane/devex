package status_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Structured package identity in status checks", func() {
	It("omits optional diagnostics for absent plugins and plugins without query commands", func() {
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"present": {}}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(context.Context, string, sdk.Request) (sdk.Response, error) {
			Fail("unexpected query")
			return sdk.Response{}, nil
		}))
		for _, method := range []string{"missing", "present"} {
			app := types.AppConfig{InstallMethod: method, Packages: []string{"tool"}}
			Expect(status.CheckRepositoryStatus(context.Background(), &app)).To(BeEmpty())
			Expect(status.CheckSecurityAndUpdates(context.Background(), &app)).To(BeEmpty())
		}
	})
	It("queries the resolved package name instead of display name for repository and security checks", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		var calls []string
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"other": {Commands: []sdk.PluginCommand{{Name: sdk.CommandRepositoryStatus}, {Name: sdk.CommandSecurityUpdates}}}}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			Expect(provider).To(Equal("other"))
			calls = append(calls, req.Command)
			return sdk.Response{Results: []sdk.Result{{Item: "gh", Status: sdk.StatusPlanned, Data: []byte(`["finding"]`)}}}, nil
		}))
		app := (&types.CrossPlatformApp{
			Name: "GitHub CLI",
			Install: []types.InstallOption{{
				Provider: "other",
				Config:   map[string]any{"packages": []string{"gh"}},
			}},
		}).ToLegacyAppConfig()
		Expect(app.InstallCommand).To(BeEmpty())

		Expect(status.CheckRepositoryStatus(context.Background(), &app)).To(Equal([]string{"finding"}))
		Expect(status.CheckSecurityAndUpdates(context.Background(), &app)).To(Equal([]string{"finding"}))
		Expect(calls).To(Equal([]string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates}))
	})
})
