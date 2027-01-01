//go:build !windows

package setup

import (
	"context"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Keeping a Mac awake during setup", func() {
	var (
		events   []string
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_STATE_DB", filepath.Join(home, "state.db"))
		viper.Set("offline", true)
		viper.Set("setup.shell", "bash")
		sdktest.NewRecorder(GinkgoT())
		events = nil
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{
			Name: "demo", Default: true,
			Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"packages": []string{"demo"}}}},
		}}}
		oldInstall := installAutomatedApp
		DeferCleanup(func() { installAutomatedApp = oldInstall })
		installAutomatedApp = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			keepawake.Start(ctx)
			events = append(events, "install "+app.Name)
			return nil
		}
	})

	It("holds once in unattended setup, and not in its preview", func() {
		run := func() {
			sdktest.CaptureStdout(GinkgoT(), func() {
				// The plugins for the steps after the install are not available here.
				_ = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
			})
		}
		viper.Set("dry-run", true)
		run()
		Expect(events).To(BeEmpty())
		viper.Set("dry-run", false)
		run()
		Expect(events).To(Equal([]string{"awake", "install demo", "released"}))
	})

	It("holds once for an applications list and the installs after it", func() {
		sdktest.CaptureStdout(GinkgoT(), func() {
			Expect(RunAutomatedApplicationList(context.Background(), mocks.NewMockRepository(), settings, nil, func(ctx context.Context, _ []types.CrossPlatformApp) error {
				for range 2 {
					inner, release := keepawake.NewRun(ctx)
					keepawake.Start(inner)
					events = append(events, "install")
					release()
				}
				return nil
			})).To(Succeed())
		})
		Expect(events).To(Equal([]string{"awake", "install", "install", "released"}))
	})
})
