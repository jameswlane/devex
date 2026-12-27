package commands

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("A Linux host that already has Docker (#777)", func() {
	var (
		installed     []string
		pluginCalls   []string
		repairErr     error
		ready, daemon bool
		repo          *mocks.MockRepository
		out           bytes.Buffer
	)

	docker := types.CrossPlatformApp{
		Name: "Docker", Description: "Docker Engine", Category: "Development Tools",
		Verify: types.Verify{Binary: "docker"},
		Install: []types.InstallOption{{
			Provider: "apt", Platforms: []string{"linux"},
			Config:             map[string]any{"packages": []string{"docker-ce"}},
			SystemRequirements: types.SystemRequirements{RequiredCommands: []string{"devex-no-such-command"}},
		}},
	}
	database := types.CrossPlatformApp{
		Name: "Database", Description: "Database", Category: "Databases",
		Install: []types.InstallOption{{Provider: "docker", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"database"}}}},
	}

	BeforeEach(func() {
		installed, pluginCalls, repairErr, ready, daemon = nil, nil, nil, false, false
		repo = mocks.NewMockRepository()
		out.Reset()
		oldPrepare, oldInstall, oldBatch := prepareApplicationInstallers, installApplication, preparePackageBatch
		oldPath := viper.Get(state.DBPathConfigKey)
		DeferCleanup(func() {
			prepareApplicationInstallers, installApplication, preparePackageBatch = oldPrepare, oldInstall, oldBatch
			viper.Set(state.DBPathConfigKey, oldPath)
		})
		viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		installApplication = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		// Stub sudo on PATH so AuthorizeInstallation succeeds without host sudo.
		sdktest.NewRecorder(GinkgoT())
		DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return ready, true }))
		DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return daemon }))
		DeferCleanup(tui.SetRunPluginCommandForTesting(func(_ context.Context, command string) error {
			pluginCalls = append(pluginCalls, command)
			return repairErr
		}))
	})

	rollbackRun := func() error {
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		return runRollbackBatch(context.Background(), &out, []types.CrossPlatformApp{docker, database}, repo, settings, nil)
	}

	It("neither reinstalls nor registers a ready Docker under --rollback-on-failure", func() {
		ready, daemon = true, true
		Expect(rollbackRun()).To(Succeed())
		Expect(installed).To(Equal([]string{"Database"}))
		Expect(pluginCalls).To(BeEmpty())
		_, err := repo.GetApp("Docker")
		Expect(err).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("skipped Docker (already installed)"))
	})

	It("repairs a stopped daemon under --rollback-on-failure and leaves its packages alone", func() {
		daemon = true
		Expect(rollbackRun()).To(Succeed())
		Expect(pluginCalls).To(Equal([]string{installers.DockerEnsureInstalledCommand}))
		Expect(installed).To(Equal([]string{"Database"}))
	})

	It("installs nothing under --rollback-on-failure when the daemon can't be repaired", func() {
		daemon, repairErr = true, errors.New("daemon did not start")
		Expect(rollbackRun()).To(MatchError(ContainSubstring("daemon did not start")))
		Expect(installed).To(BeEmpty())
	})

	It("installs Docker under --rollback-on-failure when the host has none", func() {
		Expect(rollbackRun()).To(Succeed())
		Expect(installed).To(Equal([]string{"Docker", "Database"}))
	})

	It("doesn't treat Docker as a DevEx install to retry after a run that stopped at its requirements", func() {
		installApplication = installers.InstallCrossPlatformApp
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		err := runPlainInstall(context.Background(), &out, []types.CrossPlatformApp{docker}, repo, settings, nil)
		Expect(err).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("Docker system requirements failed: Command 'devex-no-such-command' available"))
		Expect(tui.LifecycleUnfinished(repo, "Docker")).To(BeFalse())
	})

	DescribeTable("previews what a run would do", func(isReady, hasDaemon bool, want string, checksRequirements bool) {
		ready, daemon = isReady, hasDaemon
		Expect(previewInstallationWithRepo(context.Background(), []types.CrossPlatformApp{docker}, repo, nil, &out)).To(Succeed())
		Expect(out.String()).To(ContainSubstring(want))
		if checksRequirements {
			Expect(out.String()).To(ContainSubstring("devex-no-such-command"))
		} else {
			Expect(out.String()).NotTo(ContainSubstring("devex-no-such-command"))
			Expect(out.String()).NotTo(ContainSubstring("Would install"))
		}
	},
		Entry("ready", true, true, "Would skip Docker (already installed)", false),
		Entry("ready through a remote daemon", true, false, "Would skip Docker (already installed)", false),
		Entry("stopped", false, true, "Would set up the existing Docker daemon for Docker", false),
		Entry("absent", false, false, "Would install Docker", true),
	)
})
