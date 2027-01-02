package commands

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// configFileApp installs by copying one file, so it needs no package manager.
func configFileApp(name, source, destination string, conflicts ...string) types.CrossPlatformApp {
	return types.CrossPlatformApp{
		Name:        name,
		Description: "Headless install probe",
		Category:    "Utilities",
		Conflicts:   conflicts,
		Install: []types.InstallOption{{
			Provider:    types.InstallMethodConfig,
			Platforms:   []string{"linux"},
			ConfigFiles: []types.ConfigFile{{Source: source, Destination: destination}},
		}},
	}
}

// runWithoutTerminal runs cmd with no terminal and returns its error, which
// must not come from the full-screen interface.
func runWithoutTerminal(cmd *cobra.Command, args ...string) error {
	GinkgoHelper()
	var out bytes.Buffer
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append([]string{}, args...)) // nil would read the arguments of the test run
	err := cmd.Execute()
	Expect(err).To(HaveOccurred())
	Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	return err
}

var _ = Describe("Headless terminal handling (#1754)", func() {
	var (
		home     string
		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		GinkgoT().Setenv("TERM", "xterm-256color")
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04",
		}))

		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		repo = mocks.NewMockRepository()

		source := filepath.Join(home, "probe.conf")
		Expect(os.WriteFile(source, []byte("ok=1\n"), 0o600)).To(Succeed())

		settings = config.CrossPlatformSettings{
			HomeDir: home,
			Catalog: &catalog.Result{
				Apps: []types.CrossPlatformApp{
					configFileApp("probe-app", source, "~/probe-installed.conf"),
					configFileApp("conflict-a", source, "~/conflict-a.conf", "conflict-b"),
					configFileApp("conflict-b", source, "~/conflict-b.conf", "conflict-a"),
				},
				Source: "bundled",
			},
		}
	})

	It("falls back to plain install with a one-line notice when no terminal is attached", func() {
		inPipe, outPipe, err := os.Pipe()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_ = inPipe.Close()
			_ = outPipe.Close()
		})

		oldStart, oldPrepare, oldInstallApp := startInteractiveInstall, prepareApplicationInstallers, installApplication
		DeferCleanup(func() {
			startInteractiveInstall = oldStart
			prepareApplicationInstallers = oldPrepare
			installApplication = oldInstallApp
		})

		tuiStarted := false
		startInteractiveInstall = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings, io.Writer, func() error, func([]types.CrossPlatformApp) error) error {
			tuiStarted = true
			return nil
		}
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		sawUnattended := false
		installApplication = func(ctx context.Context, _ types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			sawUnattended = sdk.IsUnattended(ctx)
			return nil
		}

		var out bytes.Buffer
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(inPipe)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"probe-app"})

		Expect(cmd.Execute()).To(Succeed())
		Expect(tuiStarted).To(BeFalse())
		Expect(sawUnattended).To(BeTrue())
		Expect(out.String()).To(ContainSubstring("No interactive terminal detected; using plain output (same as --non-interactive)."))
		Expect(out.String()).To(ContainSubstring("installed probe-app"))
		Expect(out.String()).NotTo(ContainSubstring("bubbletea"))
	})

	It("stops before changing anything when an install without a terminal has an unresolved conflict", func() {
		oldStart := startInteractiveInstall
		DeferCleanup(func() { startInteractiveInstall = oldStart })
		tuiStarted := false
		startInteractiveInstall = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings, io.Writer, func() error, func([]types.CrossPlatformApp) error) error {
			tuiStarted = true
			return nil
		}

		err := runWithoutTerminal(NewInstallCmdWithPluginProvider(repo, settings, nil), "conflict-a", "conflict-b")
		Expect(err.Error()).To(ContainSubstring("conflict"))
		Expect(tuiStarted).To(BeFalse())
		Expect(filepath.Join(home, "conflict-a.conf")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(home, "conflict-b.conf")).NotTo(BeAnExistingFile())
	})

	It("stops devex setup without a terminal and names --non-interactive", func() {
		err := runWithoutTerminal(NewSetupCmd(repo, settings))
		Expect(err.Error()).To(ContainSubstring("--non-interactive"))
	})

	It("stops devex remove without arguments and without a terminal before opening a TUI", func() {
		err := runWithoutTerminal(NewRemoveCmdWithPluginProvider(repo, settings, nil))
		Expect(err.Error()).To(ContainSubstring("devex remove <app>"))
	})

	It("stops devex add without arguments and without a terminal before opening a TUI", func() {
		err := runWithoutTerminal(NewAddCmd(repo, settings))
		Expect(err.Error()).To(ContainSubstring("specify an application name"))
	})

	It("stops devex init without a terminal and names the non-interactive flags", func() {
		err := runWithoutTerminal(NewInitCmd(repo, settings), "--templates")
		Expect(err.Error()).To(ContainSubstring("--profile"))
	})
})
