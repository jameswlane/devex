//go:build !windows

package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Keeping a Mac awake during a plain install", func() {
	var (
		events   []string
		status   sdk.ResultStatus
		onCall   func() error
		cancel   context.CancelFunc
		ctx      context.Context
		settings config.CrossPlatformSettings
		apps     []types.CrossPlatformApp
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_STATE_DB", filepath.Join(home, "state.db"))
		sdktest.NewRecorder(GinkgoT())
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		oldPrepare, oldBatch, oldInstall := prepareApplicationInstallers, preparePackageBatch, installApplication
		DeferCleanup(func() {
			prepareApplicationInstallers, preparePackageBatch, installApplication = oldPrepare, oldBatch, oldInstall
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		preparePackageBatch = tui.PreparePackageBatch
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) error {
			err := installers.InstallCrossPlatformApp(ctx, app, settings, repo)
			events = append(events, "install "+app.Name)
			return errors.Join(err, onCall())
		}

		events, status, onCall = nil, sdk.StatusNotInstalled, func() error { return nil }
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		ctx, cancel = context.WithCancel(context.Background())
		DeferCleanup(cancel)
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			result := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				result = status
			} else if req.Command == sdk.CommandInstall && !req.Options.DryRun {
				events = append(events, "batch")
			}
			var response sdk.Response
			for _, raw := range req.Items {
				var item struct {
					ID string `json:"id"`
				}
				Expect(json.Unmarshal(raw, &item)).To(Succeed())
				response.Results = append(response.Results, sdk.Result{Item: item.ID, Status: result})
			}
			return response, nil
		}))
		settings = config.CrossPlatformSettings{HomeDir: home}
		apps = make([]types.CrossPlatformApp, 0, 2)
		for _, name := range []string{"bat", "fzf"} {
			apps = append(apps, types.CrossPlatformApp{Name: name, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{name}}}}})
		}
	})

	run := func() error {
		var out bytes.Buffer
		err := runPlainInstall(ctx, &out, apps, mocks.NewMockRepository(), settings, nil)
		GinkgoWriter.Print(out.String())
		return err
	}

	It("holds once from before the first app until after the last", func() {
		Expect(run()).To(Succeed())
		Expect(events).To(Equal([]string{"awake", "batch", "install bat", "install fzf", "released"}))
	})

	It("lets the Mac sleep again after a failure", func() {
		onCall = func() error { return errors.New("no network") }
		Expect(run()).To(MatchError(ContainSubstring("no network")))
		Expect(events).To(Equal([]string{"awake", "batch", "install bat", "install fzf", "released"}))
	})

	It("lets the Mac sleep again after cancellation", func() {
		onCall = func() error { cancel(); return ctx.Err() }
		Expect(run()).To(MatchError(context.Canceled))
		Expect(events).To(Equal([]string{"awake", "batch", "install bat", "released"}))
	})

	It("does nothing when every app is already installed", func() {
		status = sdk.StatusInstalled
		Expect(run()).To(Succeed())
		Expect(events).To(BeEmpty())
	})

	It("does nothing for a dry run", func() {
		settings.ApplicationOverrides = apps
		var out bytes.Buffer
		Expect(executeInstallWithOutputAndChannel(ctx, []string{"bat", "fzf"}, nil, "", false, true, mocks.NewMockRepository(), settings, &out, nil)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("Would install bat"))
		Expect(events).To(BeEmpty())
	})

	It("is on by default, and DEVEX_KEEP_AWAKE turns it off", func() {
		viper.Reset()
		GinkgoT().Setenv("DEVEX_KEEP_AWAKE", "") // an empty value counts as not set
		root := NewRootCmd("test", mocks.NewMockRepository(), settings)
		Expect(initializeConfig(root)).To(Succeed())
		Expect(viper.GetBool(keepawake.Setting)).To(BeTrue())
		GinkgoT().Setenv("DEVEX_KEEP_AWAKE", "false")
		Expect(viper.GetBool(keepawake.Setting)).To(BeFalse())
		Expect(run()).To(Succeed())
		Expect(events).To(Equal([]string{"batch", "install bat", "install fzf"}))
	})
})
