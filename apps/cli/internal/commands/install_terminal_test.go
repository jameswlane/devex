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

		probeApp := types.CrossPlatformApp{
			Name:        "probe-app",
			Description: "Headless install probe",
			Category:    "Utilities",
			Install: []types.InstallOption{{
				Provider:  types.InstallMethodConfig,
				Platforms: []string{"linux"},
				ConfigFiles: []types.ConfigFile{{
					Source:      source,
					Destination: "~/probe-installed.conf",
				}},
			}},
		}
		conflictA := types.CrossPlatformApp{
			Name:        "conflict-a",
			Description: "Conflict A",
			Category:    "Utilities",
			Conflicts:   []string{"conflict-b"},
			Install: []types.InstallOption{{
				Provider:  types.InstallMethodConfig,
				Platforms: []string{"linux"},
				ConfigFiles: []types.ConfigFile{{
					Source:      source,
					Destination: "~/conflict-a.conf",
				}},
			}},
		}
		conflictB := types.CrossPlatformApp{
			Name:        "conflict-b",
			Description: "Conflict B",
			Category:    "Utilities",
			Conflicts:   []string{"conflict-a"},
			Install: []types.InstallOption{{
				Provider:  types.InstallMethodConfig,
				Platforms: []string{"linux"},
				ConfigFiles: []types.ConfigFile{{
					Source:      source,
					Destination: "~/conflict-b.conf",
				}},
			}},
		}
		settings = config.CrossPlatformSettings{
			HomeDir: home,
			Catalog: &catalog.Result{
				Apps:   []types.CrossPlatformApp{probeApp, conflictA, conflictB},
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

		var out bytes.Buffer
		cmd := NewInstallCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"conflict-a", "conflict-b"})

		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("conflict"))
		Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
		Expect(tuiStarted).To(BeFalse())
		Expect(filepath.Join(home, "conflict-a.conf")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(home, "conflict-b.conf")).NotTo(BeAnExistingFile())
	})

	It("stops devex setup without a terminal and names --non-interactive", func() {
		var out bytes.Buffer
		cmd := NewSetupCmd(repo, settings)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{})

		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("--non-interactive"))
		Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	})

	It("stops devex remove without arguments and without a terminal before opening a TUI", func() {
		var out bytes.Buffer
		cmd := NewRemoveCmdWithPluginProvider(repo, settings, nil)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{})

		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("devex remove <app>"))
		Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	})

	It("stops devex add without arguments and without a terminal before opening a TUI", func() {
		var out bytes.Buffer
		cmd := NewAddCmd(repo, settings)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{})

		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("specify an application name"))
		Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	})

	It("stops devex init without a terminal and names the non-interactive flags", func() {
		var out bytes.Buffer
		cmd := NewInitCmd(repo, settings)
		cmd.SetIn(strings.NewReader(""))
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs([]string{"--templates"})

		err := cmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("--profile"))
		Expect(err.Error()).NotTo(ContainSubstring("bubbletea"))
	})
})
