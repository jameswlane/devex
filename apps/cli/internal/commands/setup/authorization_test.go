//go:build !windows

package setup

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
)

var _ = Describe("Setup authorization", func() {
	var (
		schemaCache string
		lastStdout  string
	)
	// An apt plugin on disk reports the packages in installed, as on a rerun.
	runAutomatedWithoutSudo := func(apps []types.CrossPlatformApp, installed string, dryRun bool) ([]string, *sdktest.Recorder, error) {
		if os.Geteuid() == 0 {
			Skip("root does not require sudo authorization")
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		originalDryRun := viper.GetBool("dry-run")
		viper.Set("dry-run", dryRun)
		originalInit, originalInstall, originalBatch := initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch
		DeferCleanup(func() {
			viper.Set("dry-run", originalDryRun)
			initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch = originalInit, originalInstall, originalBatch
		})

		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})

		data := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_DATA_DIR", data)
		cache := filepath.Join(data, "cache")
		schemaCache = filepath.Join(cache, "plugin-schemas")
		GinkgoT().Setenv("DEVEX_CACHE_DIR", cache)
		plugins := filepath.Join(data, "plugins")
		Expect(os.MkdirAll(plugins, 0o750)).To(Succeed())
		info, err := json.Marshal(sdk.PluginInfo{
			APIVersion: sdk.APIVersion, Name: "package-manager-apt", Version: "1.0.0", Provides: []string{"apt"},
			Schemas: []string{"item"}, Commands: []sdk.PluginCommand{{Name: sdk.CommandInstall}, {Name: sdk.CommandIsInstalled}},
		})
		Expect(err).NotTo(HaveOccurred())
		// The recorder empties PATH, so the plugin uses shell builtins only.
		script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = --plugin-info ]; then
  printf '%%s\n' '%s'
  exit 0
fi
request=$(while IFS= read -r line || [ -n "$line" ]; do printf '%%s' "$line"; done < "$2")
case "$request" in
*'"command":"schema"'*)
  printf '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}\n' > "$4" ;;
*) for id in git ripgrep; do
    status=not_installed
    [ "$id" = '%s' ] && status=installed
    case "$request" in *"\"id\":\"$id\""*) printf '{"type":"result","item":"%%s","status":"%%s"}\n' "$id" "$status" >> "$4" ;; esac
  done ;;
esac
`, info, installed)
		Expect(os.WriteFile(filepath.Join(plugins, "devex-plugin-package-manager-apt"), []byte(script), 0o700)).To(Succeed()) //nolint:gosec // the fixture must be executable
		sandboxed := sdk.NewCommandContext                                                                                    // the recorder restores the original
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if filepath.Dir(name) == plugins {
				return exec.CommandContext(ctx, name, args...) //nolint:gosec // the fixture above
			}
			return sandboxed(ctx, name, args...)
		}

		initializeAutomatedPlugins = func(ctx context.Context, model *SetupModel) error {
			// A failed initialization must not leave the check's plugins registered.
			Expect(installers.IsInstallerSupported(ctx, "apt")).To(BeFalse())
			// Finalization reuses this result, so the spec never downloads plugins.
			model.pluginOnce.Do(func() { model.pluginError = errors.New("plugins offline") })
			return model.pluginError
		}
		var installedNames []string
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installedNames = append(installedNames, app.Name)
			return nil
		}
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}

		settings := config.CrossPlatformSettings{
			HomeDir:              GinkgoT().TempDir(),
			ApplicationOverrides: apps,
		}
		lastStdout = sdktest.CaptureStdout(GinkgoT(), func() {
			err = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})
		return installedNames, recorder, err
	}

	It("stops automated setup before installing anything when credentials are missing", func() {
		if os.Geteuid() == 0 {
			Skip("root does not require sudo authorization")
		}
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-get")
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		settings := config.CrossPlatformSettings{ApplicationOverrides: []types.CrossPlatformApp{{Name: "git", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}}}}}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		err := RunAutomatedSetup(ctx, mocks.NewMockRepository(), settings)
		Expect(err).To(MatchError(ContainSubstring("sudo authorization expired; run `sudo -v` and retry")))
		Expect(ctx.Err()).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: []string{"-n", "-v"}}, {Args: []string{"-n", "true"}}}))
	})
	It("skips sudo preflight when every elevated app is already installed", func() {
		apps := []types.CrossPlatformApp{
			{Name: "git", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}}},
			{Name: "example-tool", Default: true, Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "example", "version": "1"}}}}}},
		}
		installedNames, recorder, err := runAutomatedWithoutSudo(apps, "git", false)
		Expect(err).NotTo(MatchError(ContainSubstring("sudo authorization expired; run `sudo -v` and retry")))
		Expect(installedNames).To(Equal([]string{"example-tool"}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(schemaCache).To(BeADirectory()) // the plugin was asked
	})
	It("asks the plugin but writes no schema cache", func() {
		apps := []types.CrossPlatformApp{
			{Name: "git", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}}},
		}
		installedNames, recorder, err := runAutomatedWithoutSudo(apps, "git", true)
		Expect(err).NotTo(HaveOccurred())
		Expect(installedNames).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(lastStdout).To(ContainSubstring("already installed, will skip"))
		Expect(lastStdout).To(ContainSubstring("Total: 0 apps to install, 1 already installed"))
		Expect(lastStdout).To(ContainSubstring("Applications by configuration tier:\n  catalog: git\nMachine name: "))
		Expect(schemaCache).NotTo(BeAnExistingFile())
	})
	It("still requires sudo preflight when another elevated app is not installed", func() {
		apps := []types.CrossPlatformApp{
			{Name: "git", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}}},
			{Name: "example-tool", Default: true, Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "example", "version": "1"}}}}}},
			{Name: "ripgrep", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"ripgrep"}}}}},
		}
		installedNames, _, err := runAutomatedWithoutSudo(apps, "git", false)
		Expect(err).To(MatchError(ContainSubstring("sudo authorization expired; run `sudo -v` and retry")))
		Expect(installedNames).To(BeEmpty())
	})
	It("records the startup files changed before sudo authorization was lost", func() {
		if os.Geteuid() == 0 {
			Skip("root does not require sudo authorization")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		viper.Set("setup.shell", "bash")
		recorder := sdktest.NewRecorder(GinkgoT())
		recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{})
		// The recorder points HOME at its own sandbox, so this comes after it.
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		bashrc := filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrc, []byte("# mine\n"), 0o600)).To(Succeed())
		originalInit, originalInstall, originalBatch, originalCheck := initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch, installedAppsCheck
		DeferCleanup(func() {
			initializeAutomatedPlugins, installAutomatedApp, preparePackageBatch, installedAppsCheck = originalInit, originalInstall, originalBatch, originalCheck
		})
		initializeAutomatedPlugins = func(context.Context, *SetupModel) error { return nil }
		installedAppsCheck = func(context.Context, []types.CrossPlatformApp) map[string]bool { return map[string]bool{} }
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		installAutomatedApp = func(ctx context.Context, _ types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			_, err := shellrc.ApplyHook(ctx, types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=1"}})
			Expect(err).NotTo(HaveOccurred())
			recorder.Script("sudo", []string{"-n", "-v"}, sdktest.Response{ExitCode: 1})
			recorder.Script("sudo", []string{"-n", "true"}, sdktest.Response{ExitCode: 1})
			return errors.New("post-install failed")
		}

		settings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{{
			Name: "git", Default: true, Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}},
		}}}
		var err error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			err = RunAutomatedSetup(context.Background(), mocks.NewMockRepository(), settings)
		})
		Expect(err).To(MatchError(tui.ErrSudoAuthorization))
		Expect(out).To(ContainSubstring("Undo the setup changes with: devex undo setup-"))
		Expect(os.ReadFile(bashrc)).To(ContainSubstring("export DEMO=1"))
		_, err = undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(bashrc)).To(BeEquivalentTo("# mine\n"))
	})
	It("only requests elevation for selected system operations", func() {
		app := types.CrossPlatformApp{Install: []types.InstallOption{{Provider: "mise", Config: map[string]any{"tools": []any{map[string]any{"tool": "node"}}}}}}
		Expect(tui.NeedsElevation([]types.CrossPlatformApp{app})).To(BeFalse())
		app.Install[0].Hooks.PreInstall = []types.InstallCommand{{Scope: "system", Shell: "mkdir /opt/example"}}
		Expect(tui.NeedsElevation([]types.CrossPlatformApp{app})).To(BeTrue())
		app.Install[0].Hooks.PreInstall = nil
		app.Install[0].Provider = "apt"
		Expect(tui.NeedsElevation([]types.CrossPlatformApp{app})).To(BeTrue())
	})
})
