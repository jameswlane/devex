//go:build linux

package setup

import (
	"context"
	"encoding/json"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Confirmation execution contract", func() {
	It("sends only the displayed apt packages in one provider install request", func() {
		sdktest.NewRecorder(GinkgoT())
		var calls []sdk.Request
		restore := installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, req)
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				status = sdk.StatusNotInstalled
			}
			results := make([]sdk.Result, 0, len(req.Items))
			for _, raw := range req.Items {
				var env struct {
					ID string `json:"id"`
				}
				Expect(json.Unmarshal(raw, &env)).To(Succeed())
				res := sdk.Result{Item: env.ID, Status: status}
				if req.Command == "add-repository" {
					res.Data = json.RawMessage(`{"lists":"refreshed"}`)
				}
				results = append(results, res)
			}
			return sdk.Response{Results: results}, nil
		})
		DeferCleanup(restore)

		model := &SetupModel{step: StepConfirmation,
			system:     SystemInfo{hasDesktop: true, shells: []string{"bash"}, desktopAppDetails: []types.CrossPlatformApp{{Name: "editor", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"editor"}}}}}}},
			selections: UISelections{selectedDesktopApps: map[string]bool{"editor": true}, excludedDefaults: map[string]bool{"bat": true}},
			settings: config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{
				{Name: "bat", Default: true, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"bat"}}}}},
				{Name: "editor", Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"editor"}}}}},
			}},
		}
		view := model.renderInstallPlan()
		Expect(view).To(ContainSubstring("[ ] bat"))
		Expect(view).To(ContainSubstring("skipped"))
		Expect(view).NotTo(ContainSubstring("apt: bat"))
		Expect(view).To(ContainSubstring("apt: editor"))
		Expect(view).To(ContainSubstring("Update package lists once"))
		apps := model.buildAppList()
		installer := tui.NewStreamingInstallerWithExecutor(nil, mocks.NewMockRepository(), context.Background(), tui.NewDefaultCommandExecutor(), model.settings)
		Expect(installer.InstallApps(context.Background(), apps, model.settings)).To(Succeed())

		// One plugin call installs the batch: no preparation call is needed
		// when every apt app can join it.
		// The install batch is followed by version probes for the receipts.
		Expect(calls).To(HaveLen(3))
		for _, probe := range (calls)[2:] {
			Expect(probe.Command).To(Equal(sdk.CommandIsInstalled))
		}
		Expect(calls[0].Command).To(Equal(sdk.CommandIsInstalled))
		Expect(calls[1].Command).To(Equal(sdk.CommandInstall))
		Expect(calls[1].Items).To(HaveLen(1))
		Expect(string(calls[1].Items[0])).To(ContainSubstring(`"id":"editor"`))
		Expect(string(calls[1].Items[0])).NotTo(ContainSubstring(`"bat"`))
		Expect(string(calls[1].Settings)).NotTo(ContainSubstring("skip_update"))
	})
})
