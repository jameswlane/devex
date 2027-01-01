//go:build !windows

package commands

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"
	"go.opentelemetry.io/otel/trace"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type switchRemover struct {
	channelTestInstaller
	remove func(string) error
}

func (r *switchRemover) Uninstall(command string, _ types.Repository) error {
	r.uninstalled = append(r.uninstalled, command)
	if r.remove != nil {
		return r.remove(command)
	}
	return nil
}

type undeletableRepository struct{ *mocks.MockRepository }

func (r *undeletableRepository) DeleteApp(string) error { return errors.New("database is locked") }

var _ = Describe("Safe channel switches", func() {
	var (
		home     string
		settings config.CrossPlatformSettings
		repo     *mocks.MockRepository
		out      bytes.Buffer
		remover  *switchRemover
	)
	const marker = "installed-app-lifecycle:probe"
	const probe = "probe"
	script := func(command, remove string) types.InstallOption {
		return types.InstallOption{Provider: "script", Config: map[string]any{"options": map[string]any{"command": command, "uninstall_command": remove}}}
	}
	apt := func(pkg string) types.InstallOption {
		return types.InstallOption{Provider: "apt", Config: map[string]any{"packages": []string{pkg}, "options": map[string]any{"uninstall_command": pkg}}}
	}
	switching := func(name string, old, next types.InstallOption) types.CrossPlatformApp {
		GinkgoHelper()
		app := types.CrossPlatformApp{Name: name, Install: []types.InstallOption{old, next}}
		Expect(repo.SaveApp(app.ToLegacyAppConfig())).To(Succeed())
		Expect(repo.Set(inventory.ReceiptKey(name), fmt.Sprintf(`{"channel":%q,"manager":%q}`, old.OptionID(), old.Provider))).To(Succeed())
		selected, err := app.WithChannel(next.OptionID())
		Expect(err).NotTo(HaveOccurred())
		return selected
	}
	run := func(ctx context.Context, interactive bool, apps ...types.CrossPlatformApp) error {
		out.Reset()
		viper.Set("non-interactive", !interactive)
		return installSelected(ctx, trace.SpanFromContext(ctx), apps, repo, settings, &out, nil)
	}
	preview := func(app types.CrossPlatformApp) string {
		GinkgoHelper()
		out.Reset()
		err := previewInstallationWithSettings(context.Background(), []types.CrossPlatformApp{app}, repo, settings, nil, &out, nil)
		if strings.Contains(out.String(), "Would keep ") {
			// The real run fails too.
			Expect(err).To(MatchError("these applications would fail: " + app.Name))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
		return out.String()
	}
	kept := func(channel string) {
		GinkgoHelper()
		tracked, err := repo.GetApp(probe)
		Expect(err).NotTo(HaveOccurred())
		Expect(tracked.Channel).To(Equal(channel))
		receipt, ok := inventory.ReadReceipt(repo, probe)
		Expect(ok).To(BeTrue())
		Expect(receipt.Channel).To(Equal(channel))
		Expect(tui.LifecycleUnfinished(repo, probe)).To(BeFalse())
		_, err = repo.Get(marker)
		Expect(err).To(HaveOccurred())
		Expect(remover.uninstalled).To(BeEmpty())
	}
	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		for _, key := range []string{"CI", "GITHUB_ACTIONS", "GITLAB_CI", "TERM"} {
			GinkgoT().Setenv(key, "")
		}
		settings = config.CrossPlatformSettings{HomeDir: home}
		repo = mocks.NewMockRepository()
		remover = &switchRemover{}
		DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return remover }))
		oldPrepare := prepareApplicationInstallers
		DeferCleanup(func() { prepareApplicationInstallers = oldPrepare })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
	})
	DescribeTable("keeps the old install when the plugin refuses a dry request", func(interactive bool, missing bool) {
		server := httptest.NewServer(http.NotFoundHandler())
		DeferCleanup(server.Close)
		dir := sdk.PathsForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0700)).To(Succeed())
		folder, err := os.OpenRoot(dir)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(folder.Close)
		result := `{"type":"result","status":"failed","item":"probe","error":"release archive needs an absolute destination"}`
		reason := "absolute destination"
		if missing {
			result = `{"type":"result","status":"planned","item":"probe"}`
			reason = "HTTP 404"
		}
		plugin := `#!/bin/sh
if [ "$1" = --plugin-info ]; then
 echo '{"name":"package-manager-curlpipe","version":"1.0.0","api_version":2,"supports_describe":true,"schemas":["item"],"commands":[{"name":"install"}]}'
 exit 0
fi
request=$(cat "$2")
case "$request" in
 *'"command":"schema"'*) echo '{"type":"result","item":"schema","status":"installed","data":{"properties":{"item":{"type":"object"}}}}' > "$4";;
 *'"command":"describe"'*) echo '{"type":"result","status":"planned","data":{"schema_version":1,"plugin":"package-manager-curlpipe","command":"install","downloads":[{"url":"` + server.URL + `"}]}}' > "$4";;
 *'"command":"install"'*'"dry_run":true'*) echo "$DEVEX_PRE_INSTALL_HOOKS" >> "$HOME/checks"; echo '` + result + `' > "$4";;
 *) exit 1;;
esac
`
		Expect(folder.WriteFile("devex-plugin-package-manager-curlpipe", []byte(plugin), 0700)).To(Succeed())
		boot, err := bootstrap.NewPluginBootstrap(true)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(installers.UsePluginBootstrap(boot))
		app := switching(probe, apt(probe), types.InstallOption{Provider: "curlpipe", Scope: "user", Config: map[string]any{"url": server.URL}})
		app.Hooks.PreInstall = []types.InstallCommand{{Shell: "touch ~/unexpected"}, {ShellInit: map[string]string{"bash": "export UNEXPECTED=1"}}}
		app.ConfigFiles = []types.ConfigFile{{Source: filepath.Join(home, "checks"), Destination: filepath.Join(home, "copied")}}
		Expect(preview(app)).To(And(ContainSubstring("Would keep probe on channel apt"), ContainSubstring(reason), Not(ContainSubstring("Would install probe"))))
		kept("apt")
		Expect(run(context.Background(), interactive, app)).To(HaveOccurred())
		Expect(out.String()).To(And(ContainSubstring("kept probe on channel apt: channel curlpipe"), ContainSubstring(reason)))
		kept("apt")
		checks, err := fs.ReadFile(os.DirFS(home), "checks")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(checks)).To(Equal("1\n1\n"))
		if missing {
			viper.Set("offline", true)
			Expect(preview(app)).To(And(ContainSubstring("Would switch probe"), Not(ContainSubstring("HTTP 404"))))
			kept("apt")
		}
		for _, file := range []string{"unexpected", "copied", ".bashrc"} {
			Expect(filepath.Join(home, file)).NotTo(BeAnExistingFile())
		}
	}, Entry("plain", false, false), Entry("TUI", true, false), Entry("a missing download", false, true), Entry("a missing download in the TUI", true, true))

	It("keeps the channel when the plugin transport fails and redacts its URL", func() {
		app := switching(probe, apt(probe), types.InstallOption{Provider: "snap", Config: map[string]any{"packages": []string{probe}}})
		var calls []sdk.Request
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, _ string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, req)
			return sdk.Response{}, errors.New("request failed for https://alice:password@example.org/deb?auth=hidden")
		}))
		Expect(run(context.Background(), false, app)).To(HaveOccurred())
		Expect(calls).To(HaveLen(1))
		Expect(calls[0].Options.DryRun).To(BeTrue())
		Expect(out.String()).To(And(ContainSubstring("request failed"), Not(ContainSubstring("alice")), Not(ContainSubstring("hidden"))))
		kept("apt")
	})

	It("distinguishes an unavailable preview plugin from a refused real install", func() {
		app := switching(probe, apt(probe), types.InstallOption{Provider: "snap", Config: map[string]any{"packages": []string{probe}}})
		Expect(preview(app)).To(MatchRegexp("Would switch probe .*couldn't check"))
		Expect(run(context.Background(), false, app)).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("kept probe on channel apt"))
		kept("apt")
	})

	const missingRequirement = "DEVEX_CHANNEL_SWITCH_TEST_REQUIREMENT"
	DescribeTable("refuses a switch without running either lifecycle", func(old, next types.InstallOption, reason string) {
		GinkgoT().Setenv(missingRequirement, "")
		app := switching(probe, old, next)
		Expect(preview(app)).To(And(ContainSubstring("Would keep probe"), ContainSubstring(reason), Not(ContainSubstring("Would install probe"))))
		Expect(run(context.Background(), false, app)).To(MatchError(ContainSubstring("failed to install applications: probe")))
		Expect(out.String()).To(ContainSubstring(reason))
		kept(old.OptionID())
	}, Entry("script without removal", script("true", ""), apt(probe), "uninstall_command"),
		Entry("script without installation", apt(probe), script("", "true"), "no command"),
		Entry("denied uninstall command", script("true", "rm -rf /"), apt(probe), "uninstall command refused"),
		Entry("denied script", apt(probe), script("rm -rf /", "true"), "can't be installed"),
		Entry("denied post-install hook", apt(probe), types.InstallOption{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "true"}}, Hooks: types.Hooks{PostInstall: []types.InstallCommand{{Shell: "rm -rf /"}}}}, "can't be installed"),
		Entry("system requirements", apt(probe), types.InstallOption{Provider: "script", Config: map[string]any{"options": map[string]any{"command": "true"}}, SystemRequirements: types.SystemRequirements{RequiredEnvVars: []string{missingRequirement}}}, "system requirements failed"))

	denyProbe := func() {
		GinkgoHelper()
		team := filepath.Join(home, "team")
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", team)
		Expect(os.MkdirAll(team, 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(team, "policy.yaml"), []byte("version: '1'\napplications:\n  deny: [probe]\n"), 0600)).To(Succeed())
		app := switching(probe, apt(probe), script("true", "true"))
		settings.ApplicationOverrides = []types.CrossPlatformApp{app}
	}

	It("checks policy for a switch deferred to another terminal", func() {
		denyProbe()
		original := planTerminalInstalls
		DeferCleanup(func() { planTerminalInstalls = original })
		planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
			return tui.TerminalPlan{Other: []string{probe}}
		}
		err := executeInstallWithOutputAndChannel(context.Background(), []string{probe}, nil, "script", false, true, repo, settings, &out, nil)
		Expect(err).To(MatchError(ContainSubstring("applications.deny")))
		kept("apt")
	})

	It("checks organization policy separately for switches", func() {
		denyProbe()
		app := settings.ApplicationOverrides[0]
		Expect(executeInstallWithOutputAndChannel(context.Background(), []string{probe}, nil, "script", false, true, repo, settings, &out, nil)).To(MatchError("these applications would fail: " + probe))
		Expect(out.String()).To(ContainSubstring("Would keep probe on channel apt"))
		Expect(run(context.Background(), false, app)).To(HaveOccurred())
		Expect(out.String()).To(ContainSubstring("applications.deny"))
		kept("apt")
	})

	It("runs the new package step even if the old binary remains on PATH", func() {
		sdktest.NewRecorder(GinkgoT(), "bash", probe)
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		app := switching(probe, script("true", "true"), types.InstallOption{Provider: "apt", Config: types.ProviderConfig([]string{probe}, nil)})
		app.Verify.Binary = probe
		Expect(tui.BinaryPresent(app.SelectedOption())).To(BeTrue())
		preparePackageBatch = tui.PreparePackageBatch
		var installed []string
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			if !req.Options.DryRun && req.Command == sdk.CommandInstall {
				installed = append(installed, provider)
			}
			return sdk.Response{Results: []sdk.Result{{Item: probe, Status: sdk.StatusInstalled}}}, nil
		}))
		Expect(run(context.Background(), false, app)).To(Succeed(), out.String())
		Expect(installed).To(Equal([]string{"apt"}), out.String())
		Expect(repo.Get(marker)).To(Equal("complete"))
	})

	It("defers occupied ports until the old channel has been removed", func() {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(listener.Close)
		next := script("true", "true")
		next.SystemRequirements.RequiredPorts = []int{listener.Addr().(*net.TCPAddr).Port}
		app := switching(probe, apt(probe), next)
		Expect(preview(app)).To(ContainSubstring("Would switch probe"))
		Expect(app.SelectedOption().SystemRequirements.RequiredPorts).To(HaveLen(1))
	})

	DescribeTable("discounts only conflicts removed with the old channel", func(extra bool) {
		recorder := sdktest.NewRecorder(GinkgoT(), "sh")
		recorder.Fallback("sh", sdktest.Response{Stdout: "installed\n"})
		next := script("true", "true")
		const oldPackage = "docker.io"
		conflicts := []string{oldPackage}
		if extra {
			conflicts = append(conflicts, "containerd")
		}
		next.SystemRequirements.ConflictingPackages = append([]string(nil), conflicts...)
		app := switching(probe, apt(oldPackage), next)
		result := preview(app)
		if extra {
			Expect(result).To(And(ContainSubstring("Would keep probe"), ContainSubstring("containerd"), Not(ContainSubstring(oldPackage))))
		} else {
			Expect(result).To(ContainSubstring("Would switch probe"))
		}
		Expect(app.SelectedOption().SystemRequirements.ConflictingPackages).To(Equal(conflicts))
	}, Entry("only its own", false), Entry("another package", true))

	It("runs an old script's uninstall command once under the configured policy", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "bash")
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		app := switching(probe, script("echo install", "echo remove"), apt(probe))
		Expect(preview(app)).To(ContainSubstring("Would switch probe"))
		Expect(recorder.Calls("bash")).To(BeEmpty())
		Expect(run(context.Background(), false, app)).To(Succeed(), out.String())
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{"-c", "echo remove"}}}))
		receipt, ok := inventory.ReadReceipt(repo, probe)
		Expect(ok).To(BeTrue())
		Expect(receipt.Channel).To(Equal("apt"))
	})

	It("keeps refusals and failed uninstalls out of the batch while other switches and dependents finish", func() {
		blocked := switching("blocked", script("true", ""), apt("blocked"))
		broken := switching("broken", apt("broken"), script("true", "true"))
		good := switching("good", apt("good"), script("true", "true"))
		good.DependsOn = []string{"blocked", "broken"}
		remover.remove = func(pkg string) error {
			if pkg == "broken" {
				return errors.New("busy")
			}
			return nil
		}
		err := run(context.Background(), false, blocked, broken, good)
		Expect(err).To(MatchError(ContainSubstring("failed to install applications: blocked, broken")))
		Expect(remover.uninstalled).To(Equal([]string{"broken", "good"}))
		Expect(out.String()).To(And(ContainSubstring("installed 1 of 3"), ContainSubstring("busy"), Not(ContainSubstring("To bring"))))
		for name, channel := range map[string]string{"good": "script", "broken": "apt", "blocked": "script"} {
			receipt, ok := inventory.ReadReceipt(repo, name)
			Expect(ok).To(BeTrue())
			Expect(receipt.Channel).To(Equal(channel))
		}
	})

	DescribeTable("keeps a Mac awake from the removal on, and lets it sleep after cancellation", func(interactive bool) {
		var events []string
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		remover.remove = func(string) error { events = append(events, "remove"); cancel(); return nil }
		app := switching(probe, apt(probe), script("true", "true"))
		Expect(run(ctx, interactive, app)).To(MatchError(context.Canceled))
		Expect(events).To(Equal([]string{"awake", "remove", "released"}))
	}, Entry("plain", false), Entry("interactive", true))

	DescribeTable("reports every removed app even on cancellation before the install starts", func(interactive bool) {
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		app := switching("My Tool", apt(probe), script("true", "true"))
		app.Install = app.Install[1:]
		viper.Set("config", "team's config.yaml")
		remover.remove = func(string) error { cancel(); return nil }
		Expect(errors.Is(run(ctx, interactive, app), context.Canceled)).To(BeTrue())
		_, ok := inventory.ReadReceipt(repo, app.Name)
		Expect(ok).To(BeFalse())
		path, err := filepath.Abs("team's config.yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(out.String()).To(And(ContainSubstring("its apt version was removed"), ContainSubstring("First put channel apt back"), ContainSubstring("devex install 'My Tool' --channel apt --config "+tui.InstallArg(path))))
	}, Entry("plain", false), Entry("TUI", true))

	It("quotes the recovery option terminator for PowerShell", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		Expect(recoveryCommand("-tool", "winget")).To(Equal("devex install --channel winget '--' -tool"))
	})

	It("does not print a refusal on preview cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		app := switching(probe, apt(probe), script("true", "true"))
		plan, ok := detectChannelSwitch(repo, app)
		Expect(ok).To(BeTrue())
		out.Reset()
		Expect(plan.preview(ctx, &out, repo, settings, nil, &tui.HookPreview{})).To(BeFalse())
		Expect(out.String()).To(BeEmpty())
	})

	DescribeTable("propagates cancellation instead of a switch refusal", func(stage string) {
		ctx, cancel := context.WithCancel(context.Background())
		DeferCleanup(cancel)
		app := switching(probe, apt(probe), script("true", "true"))
		switch stage {
		case "check":
			cancel()
		case "authorize":
			original := authorizeApplicationInstall
			DeferCleanup(func() { authorizeApplicationInstall = original })
			authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error {
				cancel()
				return ctx.Err()
			}
		case "remove":
			remover.remove = func(string) error { cancel(); return ctx.Err() }
		}
		switches := channelSwitchRun{settings: settings}
		err := switches.prepareChannelSwitches(ctx, &out, []types.CrossPlatformApp{app}, repo)
		Expect(err).To(Equal(context.Canceled))
	}, Entry("checking", "check"), Entry("authorizing", "authorize"), Entry("removing", "remove"))

	It("keeps a Docker Desktop whose uninstaller would delete data", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		for _, name := range []string{"APPDATA", "ProgramData"} {
			GinkgoT().Setenv(name, "")
		}
		local := GinkgoT().TempDir()
		GinkgoT().Setenv("LOCALAPPDATA", local)
		Expect(os.MkdirAll(filepath.Join(local, "Docker", "wsl"), 0o700)).To(Succeed())
		app := types.CrossPlatformApp{Name: "Docker"}
		plan := channelSwitchPlan{App: app, OldChannel: "winget", NewChannel: "vendor", CanRemove: true,
			OldConfig: types.AppConfig{BaseConfig: types.BaseConfig{Name: "Docker"}, InstallMethod: "winget"}}
		Expect(plan.check(context.Background(), settings, true, nil)).To(MatchError(And(
			ContainSubstring("set 'docker: winget' under channels"), ContainSubstring("--remove-docker-data"))))

		By("looking again right before it is removed")
		original := authorizeApplicationInstall
		DeferCleanup(func() { authorizeApplicationInstall = original })
		authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
		run := channelSwitchRun{settings: settings}
		err := run.removeAuthorizedChannels(context.Background(), &out, repo, []channelSwitchPlan{plan}, nil)
		Expect(err).To(MatchError(ContainSubstring("kept Docker on channel winget")))
		Expect(run.removed).To(BeEmpty())
	})

	It("redacts secrets from plugin settings and the recorded uninstall definition", func() {
		old := apt(probe)
		old.Config["password"] = "old-value"
		app := switching(probe, old, script("true", "true"))
		app.Install = app.Install[1:]
		settings.Plugins = map[string]map[string]any{"package-manager-apt": {"token": "configured-value"}}
		remover.remove = func(string) error { return errors.New("refused old-value configured-value") }
		Expect(run(context.Background(), false, app)).To(HaveOccurred())
		Expect(out.String()).To(And(ContainSubstring("refused"), Not(ContainSubstring("old-value")), Not(ContainSubstring("configured-value"))))
	})

	It("reports both the failed switch and the dependent switch that never started", func() {
		app := switching(probe, apt(probe), script("true", "true"))
		other := switching("theme", apt("theme"), script("true", "true"))
		other.DependsOn = []string{probe}
		original := authorizeApplicationInstall
		DeferCleanup(func() { authorizeApplicationInstall = original })
		var authorized []string
		authorizeApplicationInstall = func(_ context.Context, apps []types.CrossPlatformApp, _ bool) error {
			if len(remover.uninstalled) == 0 {
				return nil
			}
			authorized = append(authorized, apps[0].Name)
			return tui.ErrSudoAuthorization
		}
		Expect(run(context.Background(), false, app, other)).To(HaveOccurred())
		Expect(authorized).To(Equal([]string{probe}))
		Expect(remover.uninstalled).To(Equal([]string{probe, "theme"}))
		for _, name := range remover.uninstalled {
			_, ok := inventory.ReadReceipt(repo, name)
			Expect(ok).To(BeFalse())
			Expect(out.String()).To(ContainSubstring("devex install " + name + " --channel apt"))
		}
	})

	DescribeTable("asks for sudo before it removes anything, and only once", func(interactive bool) {
		original := authorizeApplicationInstall
		DeferCleanup(func() { authorizeApplicationInstall = original })
		var asked []bool
		authorizeApplicationInstall = func(_ context.Context, _ []types.CrossPlatformApp, ask bool) error {
			asked = append(asked, ask)
			return tui.ErrSudoAuthorization
		}
		app := switching(probe, apt(probe), script("true", "true"))
		other := switching("theme", apt("theme"), script("true", "true"))
		Expect(run(context.Background(), interactive, app, other)).To(HaveOccurred())
		Expect(asked).To(Equal([]bool{interactive, false}))
		Expect(out.String()).To(And(ContainSubstring("kept probe on channel apt: channel script can't be installed here"), ContainSubstring("kept theme"), Not(ContainSubstring("isn't installed now"))))
		kept("apt")
	}, Entry("plain", false), Entry("TUI", true))

	It("names the recovery command when the old record can't be cleared", func() {
		app := switching(probe, apt(probe), script("true", "true"))
		stuck := &undeletableRepository{MockRepository: repo}
		viper.Set("non-interactive", true)
		Expect(installSelected(context.Background(), trace.SpanFromContext(context.Background()), []types.CrossPlatformApp{app}, stuck, settings, &out, nil)).To(HaveOccurred())
		Expect(remover.uninstalled).To(Equal([]string{probe}))
		Expect(out.String()).To(And(ContainSubstring("DevEx's record of it wasn't"), ContainSubstring("To bring the apt version back: devex install probe --channel apt")))
	})

	It("restores the package after a failed hook even when the other binary remains", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "bash")
		recorder.Script("bash", []string{"-c", "exit 42"}, sdktest.Response{ExitCode: 42})
		installers.EnableTestMode()
		DeferCleanup(installers.DisableTestMode)
		app := switching(probe, apt(probe), script("echo install", "true"))
		app.Install[1].Hooks.PostInstall = []types.InstallCommand{{Shell: "exit 42"}}
		Expect(run(context.Background(), false, app)).To(HaveOccurred())
		Expect(repo.Get(marker)).To(Equal("incomplete:*"))
		Expect(out.String()).To(ContainSubstring("To bring the apt version back: devex install probe --channel apt"))
		old, err := app.WithChannel("apt")
		Expect(err).NotTo(HaveOccurred())
		old.Verify.Binary = "sudo"
		preparePackageBatch = tui.PreparePackageBatch
		Expect(preview(old)).To(ContainSubstring("Would install probe"))
		var calls []string
		DeferCleanup(installers.SetProviderRequestRunnerForTesting(func(_ context.Context, provider string, req sdk.Request) (sdk.Response, error) {
			calls = append(calls, strings.Join([]string{provider, req.Command}, " "))
			return sdk.Response{Results: []sdk.Result{{Item: probe, Status: sdk.StatusInstalled}}}, nil
		}))
		Expect(run(context.Background(), false, old)).To(Succeed())
		Expect(calls).To(ContainElement("apt install"))
		Expect(repo.Get(marker)).To(Equal("complete"))
		receipt, ok := inventory.ReadReceipt(repo, probe)
		Expect(ok).To(BeTrue())
		Expect(receipt.Channel).To(Equal("apt"))
	})
})
