package status_test

import (
	"context"
	"encoding/json"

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

	It("asks about the image of a docker command that only bash can run (#1524)", func() {
		var items []json.RawMessage
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"docker": {Commands: []sdk.PluginCommand{{Name: sdk.CommandRepositoryStatus}}}}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			items = req.Items
			return sdk.Response{Results: []sdk.Result{{Item: "app:1", Status: sdk.StatusPlanned, Data: []byte(`[]`)}}}, nil
		}))
		app := types.AppConfig{InstallMethod: "docker", InstallCommand: "docker run --name web -v ~/data:/data app:1 ls *.txt"}
		status.CheckRepositoryStatus(context.Background(), &app)
		Expect(items).To(HaveLen(1))
		Expect(string(items[0])).To(And(ContainSubstring(`"app:1"`), Not(ContainSubstring("*.txt"))))
	})

	DescribeTable("asks about the kind of package the app installs (#893)", func(app types.AppConfig, item string) {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		var items []json.RawMessage
		DeferCleanup(installers.SetProviderPluginInfoForTesting(map[string]sdk.PluginInfo{"zypper": {Commands: []sdk.PluginCommand{{Name: sdk.CommandRepositoryStatus}}}}))
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			items = req.Items
			return sdk.Response{Results: []sdk.Result{{Item: "devel_basis", Status: sdk.StatusPlanned, Data: []byte(`[]`)}}}, nil
		}))
		Expect(status.CheckRepositoryStatus(context.Background(), &app)).To(BeEmpty())
		Expect(items).To(HaveLen(1))
		Expect(items[0]).To(MatchJSON(item))
	},
		Entry("a pattern from the catalog", (&types.CrossPlatformApp{
			Name: "Basic development tools",
			Install: []types.InstallOption{{Provider: "zypper", Config: map[string]any{
				"packages": []any{"devel_basis"},
				"options":  map[string]any{"flags": []any{"--type=pattern"}},
			}}},
		}).ToLegacyAppConfig(), `{"id":"devel_basis","packages":["devel_basis"],"options":{"type":"pattern"}}`),
		Entry("a pattern from an install command", types.AppConfig{
			InstallMethod:  "zypper",
			InstallCommand: "zypper install -t pattern devel_basis",
		}, `{"id":"devel_basis","packages":["devel_basis"],"options":{"type":"pattern"}}`),
		Entry("a plain package", types.AppConfig{InstallMethod: "zypper", Packages: []string{"devel_basis"}}, `{"id":"devel_basis","packages":["devel_basis"]}`),
	)
})
