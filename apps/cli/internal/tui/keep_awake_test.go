//go:build !windows

package tui

import (
	"context"
	"errors"
	"io"

	tea "charm.land/bubbletea/v2"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Keeping a Mac awake during a TUI install", func() {
	DescribeTable("holds only while it installs", func(installed bool, outcome string, want ...string) {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		sdktest.NewRecorder(GinkgoT())
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		originalProgram, originalRequest := newInstallationProgram, runProviderRequest
		DeferCleanup(func() { newInstallationProgram, runProviderRequest = originalProgram, originalRequest })
		newInstallationProgram = func(m *Model, ctx context.Context) *tea.Program {
			return tea.NewProgram(m, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler(), tea.WithContext(ctx))
		}
		events := []string{}
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runProviderRequest = func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				if !installed {
					status = sdk.StatusNotInstalled
				}
			} else {
				events = append(events, "install")
				switch outcome {
				case "failure":
					return sdk.Response{}, errors.New("no network")
				case "cancellation":
					cancel()
					return sdk.Response{}, ctx.Err()
				}
			}
			return sdk.Response{Results: []sdk.Result{{Item: "jq", Status: status}}}, nil
		}
		err := StartInstallation(ctx, []types.CrossPlatformApp{providerApp("jq", "apt", "jq")}, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()})
		Expect(err != nil).To(Equal(outcome != "success"))
		Expect(events).To(Equal(append([]string{}, want...)))
	},
		Entry("success", false, "success", "awake", "install", "released"),
		Entry("failure, which retries the app on its own", false, "failure", "awake", "install", "install", "released"),
		Entry("cancellation", false, "cancellation", "awake", "install", "released"),
		Entry("already installed", true, "success"),
	)
})
