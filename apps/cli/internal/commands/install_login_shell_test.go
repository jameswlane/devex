package commands

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"go.opentelemetry.io/otel/trace"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("Login shell handling during devex install (#1753)", func() {
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "DEVEX_NONINTERACTIVE", "DEVEX_NON_INTERACTIVE", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS: "linux", Distribution: "ubuntu", Version: "24.04",
		}))
	})

	It("never runs chsh or switches the login shell after an interactive install", func() {
		DeferCleanup(testhelper.SuppressLogs)
		var logBuf bytes.Buffer
		log.InitDefaultLogger(&logBuf)

		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))

		source := filepath.Join(home, "zsh-source.conf")
		Expect(os.WriteFile(source, []byte("# zsh probe\n"), 0o600)).To(Succeed())

		var recorder *sdktest.Recorder
		if runtime.GOOS != "windows" {
			recorder = sdktest.NewRecorder(GinkgoT(), "chsh", "zsh")
		}

		oldStart, oldTerm := startInteractiveInstall, installHasTerminal
		DeferCleanup(func() { startInteractiveInstall, installHasTerminal = oldStart, oldTerm })
		installHasTerminal = func(*cobra.Command) bool { return true }
		startInteractiveInstall = func(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, _ io.Writer, _ func() error, _ func([]types.CrossPlatformApp) error) error {
			return tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, apps, settings)
		}

		app := types.CrossPlatformApp{
			Name: "zsh",
			Install: []types.InstallOption{{
				Provider:  types.InstallMethodConfig,
				Platforms: []string{"linux"},
				ConfigFiles: []types.ConfigFile{{
					Source:      source,
					Destination: "~/zsh-dest.conf",
				}},
			}},
		}
		var out bytes.Buffer
		err := installSelected(context.Background(), trace.SpanFromContext(context.Background()), nil, []types.CrossPlatformApp{app}, mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: home}, &out, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("installed zsh"))
		Expect(logBuf.String()).NotTo(ContainSubstring("Switching to zsh shell"))
		Expect(logBuf.String()).NotTo(ContainSubstring("Failed to switch to zsh shell"))
		if recorder != nil {
			Expect(recorder.Calls("chsh")).To(BeEmpty())
		}
	})

	It("keeps the catalog zsh entry free of login shell hooks and gives an explicit next step", func() {
		apps, err := config.BundledApplications()
		Expect(err).NotTo(HaveOccurred())
		var zshApp *types.CrossPlatformApp
		for _, app := range apps {
			if app.Name == "zsh" {
				copyApp := app
				zshApp = &copyApp
				break
			}
		}
		Expect(zshApp).NotTo(BeNil())
		Expect(zshApp.SetupHint).To(ContainSubstring("devex shell zsh"))
		Expect(zshApp.SetupHint).To(ContainSubstring("password"))
		for _, opt := range zshApp.Install {
			for _, hook := range append(opt.Hooks.PreInstall, opt.Hooks.PostInstall...) {
				Expect(hook.Shell).NotTo(ContainSubstring("chsh"))
			}
		}
	})

	It("explains the password prompt in devex shell --dry-run", func() {
		if runtime.GOOS == "windows" {
			Skip("chsh is not supported on Windows")
		}
		recorder := sdktest.NewRecorder(GinkgoT(), "zsh", "chsh")
		viper.Set("dry-run", true)

		out := sdktest.CaptureStdout(GinkgoT(), func() {
			cmd := NewShellCmd(nil, config.CrossPlatformSettings{})
			cmd.SetArgs([]string{"zsh"})
			Expect(cmd.ExecuteContext(context.Background())).To(Succeed())
		})
		Expect(out).To(ContainSubstring("Would change the login shell to"))
		Expect(out).To(ContainSubstring("password"))
		Expect(recorder.Calls("chsh")).To(BeEmpty())
	})
})
