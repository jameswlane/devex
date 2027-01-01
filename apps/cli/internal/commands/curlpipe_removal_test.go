package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Inline curlpipe removal", func() {
	It("checks plugin uninstall syntax before removal", func() {
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: types.InstallMethodPlugin,
			UninstallCommand: `tool-x remove "oops`}
		Expect(validateExplicitRemoval(app)).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("unclosed quote"))))
		app.UninstallCommand += `"`
		Expect(validateExplicitRemoval(app)).To(Succeed())
	})

	It("returns the typed manual-removal error with the application name", func() {
		app := types.CrossPlatformApp{Name: "neovim", Install: []types.InstallOption{{
			Provider: "curlpipe", Config: map[string]any{"url": "https://example.com/install.sh"},
		}}}
		_, err := uninstallApplication(&cobra.Command{}, app, config.CrossPlatformSettings{}, nil)
		var manual *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manual)).To(BeTrue())
		Expect(manual.Applications).To(Equal([]string{app.Name}))
	})

	It("never re-runs a plugin step's install command as its removal (#757)", func() {
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "mise"}, InstallMethod: types.InstallMethodPlugin, InstallCommand: "package-manager-mise ensure-installed"}
		installer := &recordingUninstaller{}
		_, err := uninstallConfiguredApplication(context.Background(), app, installer, nil, false)
		var manual *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manual)).To(BeTrue())
		Expect(manual.Applications).To(Equal([]string{"mise"}))
		Expect(installer.commands).To(BeEmpty())
	})

	It("runs an explicit uninstall command without requiring the curlpipe plugin", func() {
		if runtime.GOOS == "windows" {
			Skip("curlpipe inline uninstall uses POSIX sh")
		}
		marker := filepath.Join(GinkgoT().TempDir(), "removed")
		app := types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{
			Provider: "curlpipe", Config: map[string]any{"options": map[string]any{"uninstall_command": fmt.Sprintf("printf removed > '%s'", marker)}},
		}}}
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		_, err := uninstallApplication(cmd, app, config.CrossPlatformSettings{}, nil)
		Expect(err).To(Succeed())
		contents, err := os.ReadFile(marker)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(contents)).To(Equal("removed"))
	})

	It("runs a script option's uninstall command in the CLI's own shell (#1044)", func() {
		if runtime.GOOS == "windows" {
			Skip("script options run in POSIX sh")
		}
		marker := filepath.Join(GinkgoT().TempDir(), "script-probe-marker")
		Expect(os.WriteFile(marker, []byte("SCRIPT-RAN"), 0600)).To(Succeed())
		app := types.CrossPlatformApp{Name: "script-probe", Install: []types.InstallOption{{
			Provider: "script", Platforms: []string{runtime.GOOS},
			Config: map[string]any{"options": map[string]any{
				"command":           fmt.Sprintf("echo SCRIPT-RAN > '%s'", marker),
				"uninstall_command": fmt.Sprintf("rm -f '%s'", marker),
			}},
		}}}
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		_, err := uninstallApplication(cmd, app, config.CrossPlatformSettings{}, nil)
		Expect(err).To(Succeed())
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("requires manual removal for a script option with no uninstall command (#1044)", func() {
		app := types.CrossPlatformApp{Name: "script-probe", Install: []types.InstallOption{{
			Provider: "script", Platforms: []string{runtime.GOOS},
			Config: map[string]any{"options": map[string]any{"command": "true"}},
		}}}
		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		_, err := uninstallApplication(cmd, app, config.CrossPlatformSettings{}, nil)
		var manual *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manual)).To(BeTrue())
		Expect(manual.Applications).To(Equal([]string{"script-probe"}))
	})

	It("honors the caller's cancellation before running the uninstall command", func() {
		if runtime.GOOS == "windows" {
			Skip("curlpipe inline uninstall uses POSIX sh")
		}
		marker := filepath.Join(GinkgoT().TempDir(), "removed")
		app := types.CrossPlatformApp{Name: "example", Install: []types.InstallOption{{
			Provider: "curlpipe", Config: map[string]any{"options": map[string]any{"uninstall_command": fmt.Sprintf("printf removed > '%s'", marker)}},
		}}}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		cmd := &cobra.Command{}
		cmd.SetContext(ctx)
		_, err := uninstallApplication(cmd, app, config.CrossPlatformSettings{}, nil)
		Expect(errors.Is(err, context.Canceled)).To(BeTrue())
		Expect(marker).NotTo(BeAnExistingFile())
	})

	It("tells the uninstall shell about --keep-data only when it is set", func() {
		if runtime.GOOS == "windows" {
			Skip("curlpipe inline uninstall uses POSIX sh")
		}
		marker := filepath.Join(GinkgoT().TempDir(), "keep")
		app := types.AppConfig{BaseConfig: types.BaseConfig{Name: "example"}, InstallMethod: "curlpipe",
			UninstallCommand: fmt.Sprintf("printf '%%s' \"${DEVEX_UNINSTALL_KEEP_DATA:-unset}\" > '%s'", marker)}
		for _, tc := range []struct {
			keep      bool
			inherited string
			want      string
		}{{true, "", "1"}, {false, "1", "unset"}} {
			// An inherited value must neither stand in for --keep-data nor leak into a full uninstall.
			GinkgoT().Setenv("DEVEX_UNINSTALL_KEEP_DATA", tc.inherited)
			_, err := uninstallConfiguredApplication(context.Background(), app, nil, nil, tc.keep)
			Expect(err).NotTo(HaveOccurred())
			contents, err := os.ReadFile(marker)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(contents)).To(Equal(tc.want), "keepData=%v", tc.keep)
		}
	})

	It("runs Windows user-scope uninstall_command through powershell.exe (#961)", func() {
		DeferCleanup(setCurlpipeRemovalOSForTesting("windows"))
		recorder := sdktest.NewRecorder(GinkgoT(), "powershell.exe", "sh")
		const body = `Remove-Item -Force -ErrorAction SilentlyContinue "$HOME\.local\bin\mise.exe"`
		app := types.AppConfig{
			BaseConfig:       types.BaseConfig{Name: "mise"},
			InstallMethod:    "curlpipe",
			InstallScope:     "user",
			UninstallCommand: body,
		}

		_, err := uninstallConfiguredApplication(context.Background(), app, nil, nil, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("powershell.exe")).To(Equal([]sdktest.Call{{
			Args: []string{
				"-NoProfile", "-NonInteractive", "-Command",
				windowsPowerShellModulePathReset + "\nRemove-Item Env:DEVEX_UNINSTALL_KEEP_DATA -ErrorAction SilentlyContinue\n" + body,
			},
			ElevationRequested: false,
		}}))
		Expect(recorder.Calls("sh")).To(BeEmpty())

		recorder.Reset()
		_, err = uninstallConfiguredApplication(context.Background(), app, nil, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("powershell.exe")).To(Equal([]sdktest.Call{{
			Args: []string{
				"-NoProfile", "-NonInteractive", "-Command",
				windowsPowerShellModulePathReset + "\n$env:DEVEX_UNINSTALL_KEEP_DATA = '1'\n" + body,
			},
			ElevationRequested: false,
		}}))
		Expect(recorder.Calls("sh")).To(BeEmpty())
	})

	It("resets PSModulePath to the machine value before a Windows uninstall_command runs", func() {
		Expect(windowsPowerShellModulePathReset).To(Equal(
			"$env:PSModulePath = [Environment]::GetEnvironmentVariable('PSModulePath', 'Machine')"))
	})

	It("runs Windows non-user-scope uninstall_command through powershell.exe (#961)", func() {
		DeferCleanup(setCurlpipeRemovalOSForTesting("windows"))
		recorder := sdktest.NewRecorder(GinkgoT(), "powershell.exe", "sh")
		const body = `Write-Host "remove"`
		app := types.AppConfig{
			BaseConfig:       types.BaseConfig{Name: "example"},
			InstallMethod:    "curlpipe",
			UninstallCommand: body,
		}

		_, err := uninstallConfiguredApplication(context.Background(), app, nil, nil, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("powershell.exe")).To(Equal([]sdktest.Call{{
			Args: []string{
				"-NoProfile", "-NonInteractive", "-Command",
				windowsPowerShellModulePathReset + "\nRemove-Item Env:DEVEX_UNINSTALL_KEEP_DATA -ErrorAction SilentlyContinue\n" + body,
			},
			ElevationRequested: false,
		}}))
		Expect(recorder.Calls("sh")).To(BeEmpty())
	})

	It("keeps Linux user-scope uninstall_command on sh -c", func() {
		DeferCleanup(setCurlpipeRemovalOSForTesting("linux"))
		recorder := sdktest.NewRecorder(GinkgoT(), "powershell.exe", "sh")
		const body = `rm -f "$HOME/.local/bin/example"`
		app := types.AppConfig{
			BaseConfig:       types.BaseConfig{Name: "example"},
			InstallMethod:    "curlpipe",
			InstallScope:     "user",
			UninstallCommand: body,
		}

		_, err := uninstallConfiguredApplication(context.Background(), app, nil, nil, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("sh")).To(Equal([]sdktest.Call{{
			Args:               []string{"-c", "unset DEVEX_UNINSTALL_KEEP_DATA\n" + body},
			ElevationRequested: false,
		}}))
		Expect(recorder.Calls("powershell.exe")).To(BeEmpty())
	})
})

// recordingUninstaller records the commands it is asked to uninstall.
type recordingUninstaller struct {
	types.BaseInstaller
	commands []string
}

func (r *recordingUninstaller) Uninstall(command string, _ types.Repository) error {
	r.commands = append(r.commands, command)
	return nil
}
