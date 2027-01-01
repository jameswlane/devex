package commands

import (
	"bytes"
	"context"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("devex setup --non-interactive with an applications list", func() {
	var (
		home      string
		installed []string
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}))
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		viper.Set("offline", true)
		viper.Set("applications", []any{"Demo"})

		oldPlan, oldBatch, oldPrepare, oldInstall := planTerminalInstalls, preparePackageBatch, prepareApplicationInstallers, installApplication
		DeferCleanup(func() {
			planTerminalInstalls, preparePackageBatch, prepareApplicationInstallers, installApplication = oldPlan, oldBatch, oldPrepare, oldInstall
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Ready: apps}
		}
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		installed = nil
		installApplication = func(ctx context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			_, err := shellrc.ApplyHook(ctx, types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=bash", "zsh": "export DEMO=zsh"}})
			return err
		}
	})

	run := func() error {
		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{
			Name:    "Demo",
			Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "demo", "version": "1"}}}}},
		}}}
		cmd := NewSetupCmd(mocks.NewMockRepository(), settings)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs([]string{"--non-interactive"})
		var err error
		sdktest.CaptureStdout(GinkgoT(), func() { err = cmd.Execute() })
		return err
	}

	DescribeTable("writes startup lines for the configured shell",
		func(configured, current, wantFile, wantLine string) {
			GinkgoT().Setenv("SHELL", current)
			if configured != "" {
				viper.Set("setup.shell", configured)
			}
			Expect(run()).To(Succeed())
			Expect(os.ReadFile(filepath.Join(home, wantFile))).To(ContainSubstring(wantLine))
			for _, name := range []string{".bashrc", ".zshrc"} {
				if name != wantFile {
					Expect(filepath.Join(home, name)).NotTo(BeAnExistingFile())
				}
			}
		},
		Entry("setup.shell over $SHELL", "bash", "/bin/zsh", ".bashrc", "DEMO=bash"),
		Entry("setup.shell without $SHELL", "zsh", "", ".zshrc", "DEMO=zsh"),
		Entry("$SHELL without setup.shell", "", "/bin/zsh", ".zshrc", "DEMO=zsh"),
		Entry("bash without either", "", "", ".bashrc", "DEMO=bash"),
	)

	It("rejects an unsupported setup.shell before installing anything", func() {
		viper.Set("setup.shell", "tcsh")
		Expect(run()).To(MatchError(ContainSubstring(`unsupported setup shell "tcsh"`)))
		Expect(installed).To(BeEmpty())
	})

	It("lets undo restore the startup file the apps changed", func() {
		viper.Set("setup.shell", "bash")
		bashrc := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrc, []byte("# mine\n"), 0o600)).To(Succeed())
		Expect(run()).To(Succeed())
		Expect(os.ReadFile(bashrc)).To(ContainSubstring("DEMO=bash"))

		_, err := undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(bashrc)).To(BeEquivalentTo("# mine\n"))
	})
})
