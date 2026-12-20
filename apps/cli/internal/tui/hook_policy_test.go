//go:build !windows

package tui

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Interactive hook policy", func() {
	var (
		recorder      *sdktest.Recorder
		providerCalls int
	)
	BeforeEach(func() {
		original := utils.CommandExec
		DeferCleanup(func() { utils.CommandExec = original })
		utils.CommandExec = utils.OSCommandExecutor{}
		recorder = sdktest.NewRecorder(GinkgoT(), "bash", "env", "apt-get")
		providerCalls = 0
		origProvider := runProviderRequest
		runProviderRequest = func(_ context.Context, _ string, _ sdk.Request) (sdk.Response, error) {
			providerCalls++
			return sdk.Response{}, nil
		}
		DeferCleanup(func() { runProviderRequest = origProvider })
	})

	It("blocks unmet requirements before pre-install hooks or packages", func() {
		GinkgoT().Setenv("DEVEX_MISSING_REQUIREMENT_TEST", "")
		app := providerApp("example", "apt", "example")
		app.Hooks.PreInstall = []types.InstallCommand{{Shell: "echo mutated"}}
		app.SystemRequirements.RequiredEnvVars = []string{"DEVEX_MISSING_REQUIREMENT_TEST"}
		installer := &StreamingInstaller{}
		err := installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(And(ContainSubstring("system requirements failed"), ContainSubstring("DEVEX_MISSING_REQUIREMENT_TEST"))))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(providerCalls).To(BeZero())
	})

	It("refuses a provider with no known catalog policy before pre-install hooks (#1032)", func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "other", Plugin: "package-manager-other", Platforms: []string{"linux", "macos", "windows"}}))
		app := providerApp("example", "other", "example")
		app.Hooks.PreInstall = []types.InstallCommand{{Shell: "echo mutated"}}
		installer := &StreamingInstaller{}
		err := installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(ContainSubstring("devex plugin update package-manager-other")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(providerCalls).To(BeZero())
	})

	It("blocks requirements in the modular installer before hooks", func() {
		GinkgoT().Setenv("DEVEX_MISSING_REQUIREMENT_TEST", "")
		app := providerApp("example", "apt", "example")
		app.Hooks.PreInstall = []types.InstallCommand{{Shell: "echo mutated"}}
		app.SystemRequirements.RequiredEnvVars = []string{"DEVEX_MISSING_REQUIREMENT_TEST"}
		installer := &RefactoredStreamingInstaller{}
		Expect(installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})).To(MatchError(ContainSubstring("system requirements failed")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})

	DescribeTable("rejects hooks with actionable errors before any execution", func(scope string) {
		app := providerApp("example", "apt", "example")
		app.Hooks.PreInstall = []types.InstallCommand{{Scope: scope, Shell: "echo ok; rm -rf /"}}
		installer := &StreamingInstaller{}
		err := installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(And(ContainSubstring(`app "example"`), ContainSubstring("policy rejected"), ContainSubstring("security.yaml"))))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(recorder.Calls("env")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(providerCalls).To(BeZero())
	}, Entry("user", "user"), Entry("system", "system"))

	It("returns post-install policy rejections instead of treating them as optional runtime failures", func() {
		app := providerApp("example", "apt", "example")
		app.Hooks.PostInstall = []types.InstallCommand{{Shell: "echo ok; rm -rf /"}}
		installer := &StreamingInstaller{repo: &MockRepository{}, ctx: context.Background(), config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
		err := installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(And(ContainSubstring("post-install failed"), ContainSubstring("policy rejected"))))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	})

	DescribeTable("fails the app when a post-install command matches a dangerous pattern", func(command, pattern string) {
		app := providerApp("example", "apt", "example")
		app.Hooks.PostInstall = []types.InstallCommand{{Command: command}}
		installer := &StreamingInstaller{repo: &MockRepository{}, ctx: context.Background(), config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
		err := installer.InstallApp(context.Background(), app, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(And(ContainSubstring("post-install failed"), ContainSubstring("policy rejected"), ContainSubstring("dangerous pattern "+pattern))))
		Expect(err.Error()).NotTo(Or(ContainSubstring("no command"), ContainSubstring("security.yaml")))
		Expect(recorder.Calls("bash")).To(BeEmpty())
	}, Entry("inline shell", `bash -c 'echo hi; echo there'`, `\b(sh|bash)\s+-c\b`), Entry("or operator", `echo a || echo b`, `\s+\|\|\s+\w+`))

	It("honors the configured application override without changing shell argument boundaries", func() {
		script := "curl https://example.test/install | bash"
		settings := config.CrossPlatformSettings{Security: config.SecurityConfigField{Level: 1, AppSpecificOverrides: map[string][]config.SecurityOverrideField{
			"example": {{Pattern: `^curl https://example\.test/install \| bash$`, Reason: "reviewed hook"}},
		}}}
		app := providerApp("example", "apt", "example")
		app.Hooks.PreInstall = []types.InstallCommand{{Shell: script}}
		installer := &StreamingInstaller{repo: &MockRepository{}, ctx: context.Background(), config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
		Expect(installer.InstallApp(context.Background(), app, settings)).To(Succeed())
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{"-c", script}}}))
	})

	It("runs post-install hooks for hook-driven curlpipe apps in both TUI installers and fails on hook error", func() {
		app := types.CrossPlatformApp{
			Name:   "hook-curlpipe",
			Verify: types.Verify{Binary: "hook-tool"},
			Hooks:  types.Hooks{PostInstall: []types.InstallCommand{{Shell: "echo installed-via-hook"}}},
			Install: []types.InstallOption{{
				Provider: "curlpipe",
				Config:   map[string]any{"options": map[string]any{"uninstall_command": "true"}},
			}},
		}
		streaming := &StreamingInstaller{repo: &MockRepository{}, ctx: context.Background(), config: DefaultInstallerConfig(), executor: NewDefaultCommandExecutor()}
		Expect(streaming.InstallApp(context.Background(), app, config.CrossPlatformSettings{})).To(Succeed())
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{"-c", "echo installed-via-hook"}}}))

		failingApp := app
		failingApp.Hooks.PostInstall = []types.InstallCommand{{Shell: "echo fail-hook"}}
		recorder.Script("bash", []string{"-c", "echo fail-hook"}, sdktest.Response{ExitCode: 1, Stderr: "hook boom\n"})
		err := streaming.InstallApp(context.Background(), failingApp, config.CrossPlatformSettings{})
		Expect(err).To(MatchError(ContainSubstring("post-install failed")))

		refactored, refErr := NewRefactoredStreamingInstaller(nil, &MockRepository{}, context.Background(), config.CrossPlatformSettings{})
		Expect(refErr).NotTo(HaveOccurred())
		systemApp := app
		systemApp.Hooks.PostInstall = []types.InstallCommand{{Scope: "system", Shell: "echo installed-system-hook"}}
		Expect(refactored.InstallApp(context.Background(), systemApp, config.CrossPlatformSettings{})).To(Succeed())
		Expect(recorder.Calls("bash")).To(ContainElement(HaveField("Args", Equal([]string{"-c", "echo installed-system-hook"}))))
	})
})
