package tui

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type startFailExecutor struct{}

func (startFailExecutor) ExecuteCommand(ctx context.Context, _ string) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, "/devex-nonexistent-command-for-test"), nil
}

func (startFailExecutor) ValidateCommand(string) error { return nil }

var _ = Describe("Plugin output streaming in the setup TUI (#770)", func() {
	pluginAndCurlpipeApps := func() []types.CrossPlatformApp {
		return []types.CrossPlatformApp{
			{
				Name: "mise",
				Install: []types.InstallOption{{
					Provider:  types.InstallMethodPlugin,
					Platforms: []string{"linux", "macos", "windows"},
					Config:    map[string]any{"options": map[string]any{"command": "package-manager-mise ensure-installed"}},
				}},
			},
			{
				Name: "starship",
				Install: []types.InstallOption{{
					Provider:  "curlpipe",
					Scope:     "user",
					Platforms: []string{"linux", "macos", "windows"},
					Config: map[string]any{
						"url":              "https://example.test/install.sh",
						"installed_binary": "starship-nonexistent-test-bin",
					},
				}},
			},
		}
	}

	It("routes plugin stdout and stderr to the TUI and persistent log with nil stdin, including a trailing line without a newline", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		var persistentLog bytes.Buffer
		log.InitDefaultLogger(&persistentLog)
		DeferCleanup(log.InitTestLogger)

		origPluginCmd := runPluginCommand
		DeferCleanup(func() { runPluginCommand = origPluginCmd })
		origProviderReq := runProviderRequest
		DeferCleanup(func() { runProviderRequest = origProviderReq })

		pluginCmdSawStreams := false
		providerReqSawStreams := 0

		runPluginCommand = func(ctx context.Context, _ string) error {
			streams, finish, ok := installers.PluginStreamsForTesting(ctx)
			Expect(ok).To(BeTrue(), "plugin command context must carry TUI streams")
			defer finish()
			Expect(streams.Stdin).To(BeNil())
			Expect(streams.Stdout).NotTo(BeNil())
			Expect(streams.Stderr).NotTo(BeNil())
			pluginCmdSawStreams = true

			_, err := fmt.Fprint(streams.Stdout, "plugin stdout line\nplugin trailing without newline")
			Expect(err).NotTo(HaveOccurred())
			_, err = fmt.Fprintln(streams.Stderr, "plugin stderr notice")
			Expect(err).NotTo(HaveOccurred())
			return nil
		}

		runProviderRequest = func(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			streams, finish, ok := installers.PluginStreamsForTesting(ctx)
			Expect(ok).To(BeTrue(), "provider request context must carry TUI streams")
			defer finish()
			Expect(streams.Stdin).To(BeNil())
			providerReqSawStreams++

			if req.Command == sdk.CommandIsInstalled {
				_, err := fmt.Fprintln(streams.Stderr, "probe stderr detail")
				Expect(err).NotTo(HaveOccurred())
				return sdk.Response{Results: []sdk.Result{{Item: "starship", Status: sdk.StatusNotInstalled}}}, nil
			}
			_, err := fmt.Fprint(streams.Stdout, "curlpipe final no-newline")
			Expect(err).NotTo(HaveOccurred())
			return sdk.Response{Results: []sdk.Result{{Item: "starship", Status: sdk.StatusInstalled}}}, nil
		}

		apps := pluginAndCurlpipeApps()
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		model := NewModel(apps)
		program := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
		installer := NewStreamingInstaller(program, &MockRepository{}, ctx, settings)
		defer installer.cancel()
		installer.performanceAnalyzer = nil

		Expect(runInstallationProgram(ctx, cancel, model, program, func() error {
			return installer.InstallApps(ctx, apps, settings)
		})).To(Succeed())

		Expect(pluginCmdSawStreams).To(BeTrue())
		Expect(providerReqSawStreams).To(BeNumerically(">=", 2))

		tuiLogs := strings.Join(model.logs.GetAll(), "\n")
		for _, expected := range []string{
			"plugin stdout line",
			"plugin trailing without newline",
			"plugin stderr notice",
			"probe stderr detail",
			"curlpipe final no-newline",
		} {
			Expect(tuiLogs).To(ContainSubstring(expected))
			Expect(persistentLog.String()).To(ContainSubstring(expected))
		}
	})

	It("does not attach plugin streams when running without a TUI program", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		origPluginCmd := runPluginCommand
		DeferCleanup(func() { runPluginCommand = origPluginCmd })
		origProviderReq := runProviderRequest
		DeferCleanup(func() { runProviderRequest = origProviderReq })

		pluginCalls := 0
		providerCalls := 0
		runPluginCommand = func(ctx context.Context, _ string) error {
			pluginCalls++
			_, _, ok := installers.PluginStreamsForTesting(ctx)
			Expect(ok).To(BeFalse())
			return nil
		}
		runProviderRequest = func(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			providerCalls++
			_, _, ok := installers.PluginStreamsForTesting(ctx)
			Expect(ok).To(BeFalse())
			status := sdk.StatusInstalled
			if req.Command == sdk.CommandIsInstalled {
				status = sdk.StatusNotInstalled
			}
			return sdk.Response{Results: []sdk.Result{{Item: "starship", Status: status}}}, nil
		}

		apps := pluginAndCurlpipeApps()
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		installer := NewStreamingInstaller(nil, &MockRepository{}, ctx, settings)
		defer installer.cancel()
		installer.performanceAnalyzer = nil

		Expect(installer.InstallApps(ctx, apps, settings)).To(Succeed())
		Expect(pluginCalls).To(Equal(1))
		Expect(providerCalls).To(BeNumerically(">=", 1))
	})

	It("keeps logging a plugin's last lines after the user cancels", func() {
		var persistentLog bytes.Buffer
		log.InitDefaultLogger(&persistentLog)
		DeferCleanup(log.InitTestLogger)
		ctx, cancel := context.WithCancel(context.Background())
		program := tea.NewProgram(NewModel(nil), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
		installer := NewStreamingInstaller(program, &MockRepository{}, ctx, config.CrossPlatformSettings{})
		defer installer.cancel()

		stdout, _, finish := installer.openLogStreams()
		cancel()
		_, err := fmt.Fprint(stdout, "rolling back\nrollback finished")
		Expect(err).NotTo(HaveOccurred())
		finish()

		Expect(persistentLog.String()).To(ContainSubstring("rolling back"))
		Expect(persistentLog.String()).To(ContainSubstring("rollback finished"))
	})

	DescribeTable("keeps the line that follows", func(output string, expected ...string) {
		var persistentLog bytes.Buffer
		log.InitDefaultLogger(&persistentLog)
		DeferCleanup(log.InitTestLogger)
		installer := NewStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		defer installer.cancel()

		stdout, _, finish := installer.openLogStreams()
		_, err := fmt.Fprint(stdout, output)
		Expect(err).NotTo(HaveOccurred())
		finish()

		for _, line := range expected {
			Expect(persistentLog.String()).To(ContainSubstring(line))
		}
		Expect(persistentLog.String()).NotTo(ContainSubstring("database ... 5%"))
	},
		Entry("dpkg progress", "(Reading database ... 5%\r(Reading database ... 75138 files installed.)\nPreparing to unpack jq.deb\n", "75138 files installed", "Preparing to unpack jq.deb"),
		Entry("a line over the scanner limit", strings.Repeat("x", 70*1024)+"\ninstallation failed\n", "installation failed"),
	)

	It("cleans up stream readers without hanging when executeCommandStream fails to start", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		installer := NewStreamingInstallerWithExecutor(nil, &MockRepository{}, ctx, startFailExecutor{}, config.CrossPlatformSettings{})
		defer installer.cancel()
		installer.performanceAnalyzer = nil

		err := installer.executeCommandStream(ctx, "missing-binary")
		Expect(err).To(HaveOccurred())
	})

	It("marks plugin contexts unattended in the TUI on Linux and not elsewhere", func() {
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")

		origPluginCmd := runPluginCommand
		DeferCleanup(func() { runPluginCommand = origPluginCmd })
		origProviderReq := runProviderRequest
		DeferCleanup(func() { runProviderRequest = origProviderReq })

		var pluginUnattended, providerUnattended bool
		runPluginCommand = func(ctx context.Context, _ string) error {
			pluginUnattended = sdk.IsUnattended(ctx)
			return nil
		}
		runProviderRequest = func(ctx context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			if req.Command == sdk.CommandInstall {
				providerUnattended = sdk.IsUnattended(ctx)
				return sdk.Response{Results: []sdk.Result{{Item: "starship", Status: sdk.StatusInstalled}}}, nil
			}
			return sdk.Response{Results: []sdk.Result{{Item: "starship", Status: sdk.StatusNotInstalled}}}, nil
		}

		apps := pluginAndCurlpipeApps()
		settings := config.CrossPlatformSettings{HomeDir: GinkgoT().TempDir()}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		model := NewModel(apps)
		program := tea.NewProgram(model, tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
		installer := NewStreamingInstaller(program, &MockRepository{}, ctx, settings)
		defer installer.cancel()
		installer.performanceAnalyzer = nil

		Expect(runInstallationProgram(ctx, cancel, model, program, func() error {
			return installer.InstallApps(ctx, apps, settings)
		})).To(Succeed())

		Expect(pluginUnattended).To(Equal(runtime.GOOS == "linux"))
		Expect(providerUnattended).To(Equal(runtime.GOOS == "linux"))

		pluginUnattended, providerUnattended = true, true
		headlessCtx := context.Background()
		headless := NewStreamingInstaller(nil, &MockRepository{}, headlessCtx, settings)
		defer headless.cancel()
		headless.performanceAnalyzer = nil
		Expect(headless.InstallApps(headlessCtx, apps, settings)).To(Succeed())
		Expect(pluginUnattended).To(BeFalse())
		Expect(providerUnattended).To(BeFalse())
	})
})
