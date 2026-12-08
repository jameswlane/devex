//go:build linux

package setup

import (
	"context"
	"errors"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Installer outcome reporting", func() {
	It("records installed, already installed and failed apps from a real install run", func() {
		// One is-installed query, then one batched install that reports go failed.
		var calls []sdk.Request
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			Expect(provider).To(Equal("mise"))
			calls = append(calls, req)
			if req.Command == sdk.CommandIsInstalled {
				return sdk.Response{Results: []sdk.Result{
					{Item: "node", Status: sdk.StatusNotInstalled},
					{Item: "python", Status: sdk.StatusInstalled},
					{Item: "go", Status: sdk.StatusNotInstalled},
				}}, nil
			}
			return sdk.Response{Results: []sdk.Result{
				{Item: "node", Status: sdk.StatusInstalled},
				{Item: "go", Status: sdk.StatusFailed, Error: "no such version"},
			}}, errors.New("go: no such version")
		}))

		tool := func(name, version string) types.CrossPlatformApp {
			return types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "mise", Platforms: []string{"linux"}, Config: map[string]any{"tools": []any{map[string]any{"tool": name, "version": version}}}}}}
		}
		apps := []types.CrossPlatformApp{tool("node", "lts"), tool("python", "latest"), tool("go", "latest")}
		outcomes := tui.NewOutcomeRecorder()
		ctx := tui.WithOutcomeRecorder(context.Background(), outcomes)
		installer := tui.NewStreamingInstallerWithExecutor(nil, mocks.NewMockRepository(), ctx, tui.NewDefaultCommandExecutor(), config.CrossPlatformSettings{})
		err := installer.InstallApps(ctx, apps, config.CrossPlatformSettings{})
		Expect(err).To(HaveOccurred())

		byName := map[string]tui.AppOutcome{}
		for _, result := range outcomes.Results() {
			byName[result.Name] = result.Outcome
		}
		Expect(calls).To(HaveLen(2))
		Expect(calls[1].Command).To(Equal(sdk.CommandInstall))
		Expect(calls[1].Items).To(HaveLen(2))
		Expect(byName).To(Equal(map[string]tui.AppOutcome{
			"node":   tui.OutcomeInstalled,
			"python": tui.OutcomeSkipped,
			"go":     tui.OutcomeFailed,
		}))
	})
})
