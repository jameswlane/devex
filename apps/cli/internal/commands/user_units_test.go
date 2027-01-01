package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// heldInstaller fails to uninstall while err is set.
type heldInstaller struct {
	channelTestInstaller
	err error
}

func (i *heldInstaller) Uninstall(string, types.Repository) error { return i.err }

var _ = Describe("systemd user units of applications (#848)", func() {
	const (
		name    = "stay"
		unit    = "demo.service"
		second  = "second.service"
		running = "enabled active"
		one     = "[Service]\nExecStart=/bin/sleep 1\n[Install]\nWantedBy=default.target\n"
		two     = "[Service]\nExecStart=/bin/sleep 2\n[Install]\nWantedBy=default.target\n"
	)
	var (
		home, source string
		fake         testhelper.Systemctl
		repo         *mocks.MockRepository
		settings     config.CrossPlatformSettings
		out          bytes.Buffer
	)
	path := func(unit string) string { return filepath.Join(home, ".config", "systemd", "user", unit) }
	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	read := func(path string) string {
		GinkgoHelper()
		rel, err := filepath.Rel(home, path)
		Expect(err).NotTo(HaveOccurred())
		data, err := fs.ReadFile(os.DirFS(home), rel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	app := func(name, uninstall string, units ...string) types.CrossPlatformApp {
		hooks := make([]types.InstallCommand, 0, len(units))
		for _, unit := range units {
			hooks = append(hooks, types.InstallCommand{SystemdUser: &types.SystemdUserUnit{Unit: unit, Source: source}})
		}
		return types.CrossPlatformApp{Name: name, Description: "test app", Category: "Utilities", Install: []types.InstallOption{{
			Provider: "script",
			Config:   map[string]any{"options": map[string]any{"command": "true", "uninstall_command": uninstall}},
			Hooks:    types.Hooks{PostInstall: hooks},
		}}}
	}
	// unchanged runs a dry run and checks that it is one.
	unchanged := func(run func()) string {
		GinkgoHelper()
		fake.Calls()
		before := snapshotState(home, repo)
		out.Reset()
		run()
		Expect(snapshotState(home, repo)).To(Equal(before), "the dry run changes nothing")
		Expect(fake.Calls()).To(BeEmpty(), "the dry run changes nothing")
		return out.String()
	}
	preview := func(ctx context.Context, app types.CrossPlatformApp) string {
		GinkgoHelper()
		return unchanged(func() {
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, repo, settings, nil, &out, nil)).To(Succeed())
		})
	}
	install := func(ctx context.Context, apps ...types.CrossPlatformApp) error {
		out.Reset()
		return runPlainInstall(ctx, &out, apps, repo, settings, nil)
	}
	uninstall := func(args ...string) error {
		out.Reset()
		cmd := NewUninstallCmd(repo, settings)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append(args, "--force"))
		return cmd.Execute()
	}
	present := func() {
		preparePackageBatch = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) (tui.PackageBatch, error) {
			found := map[string]bool{}
			for _, app := range apps {
				found[app.Name] = true
			}
			return tui.PackageBatch{Preinstalled: found}, nil
		}
	}

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		viper.Set("non-interactive", true)
		fake = testhelper.FakeSystemctl(GinkgoT())
		source = filepath.Join(home, "files", unit)
		write(source, one)
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, Catalog: &catalog.Result{}}
		out.Reset()

		oldPrepare, oldBatch, oldPlan, oldAuth, oldNative := prepareApplicationInstallers, preparePackageBatch, planTerminalInstalls, authorizeApplicationInstall, nativeApplicationInstalled
		DeferCleanup(func() {
			prepareApplicationInstallers, preparePackageBatch, planTerminalInstalls, authorizeApplicationInstall, nativeApplicationInstalled = oldPrepare, oldBatch, oldPlan, oldAuth, oldNative
		})
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
			return tui.PackageBatch{}, nil
		}
		planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
			return tui.TerminalPlan{Ready: apps}
		}
		authorizeApplicationInstall = func(context.Context, []types.CrossPlatformApp, bool) error { return nil }
		nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return false, nil }
	})

	DescribeTable("installs, updates, drops and uninstalls units", func(ctx SpecContext, stream bool) {
		apply := func(app types.CrossPlatformApp) string {
			GinkgoHelper()
			lines := preview(ctx, app)
			if stream {
				Expect(tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, []types.CrossPlatformApp{app}, settings)).To(Succeed())
			} else {
				Expect(install(ctx, app)).To(Succeed())
			}
			return lines
		}
		v1 := app(name, "true", unit, second)
		lines := apply(v1)
		for _, line := range []string{
			"install " + path(unit) + " from " + source, "reload the unit files of the user's systemd", "enable " + unit, "start " + unit, "start " + second,
		} {
			Expect(lines).To(ContainSubstring("  Post-install systemd_user: " + line + "\n"))
		}
		Expect(read(path(unit))).To(Equal(one))
		Expect([]string{fake.State(unit), fake.State(second)}).To(Equal([]string{running, running}))

		v1.Verify.Binary = "sh"
		present()
		after := snapshotState(home, repo)
		Expect(apply(v1)).NotTo(ContainSubstring("systemd"))
		Expect(fake.Calls()).To(BeEmpty(), "a second run changes nothing")
		Expect(snapshotState(home, repo)).To(Equal(after), "a second run changes nothing")

		write(source, two)
		v2 := app(name, "true", unit)
		v2.Verify.Binary = "sh"
		lines = apply(v2)
		Expect(lines).To(And(
			ContainSubstring("update "+path(unit)+" from "+source+"\n"), ContainSubstring("restart "+unit+"\n"),
			ContainSubstring("  Would stop "+second+"\n"), ContainSubstring("  Would disable "+second+"\n"), ContainSubstring("  Would remove "+path(second)+"\n"),
			Not(ContainSubstring("enable "+unit)),
		))
		Expect(read(path(unit))).To(Equal(two))
		Expect([]string{fake.State(unit), fake.State(second)}).To(Equal([]string{running, ""}))
		Expect(path(second)).NotTo(BeAnExistingFile())
		Expect(apply(v2)).NotTo(ContainSubstring("systemd"))

		lines = unchanged(func() {
			viper.Set("dry-run", true)
			Expect(uninstall("--app", name)).To(Succeed())
			viper.Set("dry-run", false)
		})
		Expect(lines).To(And(ContainSubstring("  Would stop "+unit), ContainSubstring("  Would disable "+unit), ContainSubstring("  Would remove "+path(unit))))
		Expect(uninstall("--app", name)).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("  Stop "+unit), ContainSubstring("  Disable "+unit), ContainSubstring("  Remove "+path(unit))))
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(path(unit)).NotTo(BeAnExistingFile())
		Expect(systemduser.Recorded(name)).To(BeEmpty())
	}, Entry("plain", false), Entry("TUI", true))

	It("retires the units of an earlier definition on a reinstall", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "true", unit))).To(Succeed())
		next := app(name, "true", second)
		Expect(preview(ctx, next)).To(And(ContainSubstring("start "+second), ContainSubstring("  Would remove "+path(unit))))
		Expect(install(ctx, next)).To(Succeed())
		Expect([]string{fake.State(unit), fake.State(second)}).To(Equal([]string{"", running}))
		Expect(path(unit)).NotTo(BeAnExistingFile())
	})

	It("says that there is no user systemd and doesn't call it a success", func(ctx SpecContext) {
		fake.Set(GinkgoT(), "off", "")
		demo := app(name, "true", unit)
		const reason = "no user systemd is running here"
		Expect(preview(ctx, demo)).To(ContainSubstring("  Post-install systemd_user " + unit + " would fail: systemd user unit " + unit + ": " + reason))
		Expect(install(ctx, demo)).NotTo(Succeed())
		Expect(out.String()).To(And(ContainSubstring("failed "+name), ContainSubstring(reason), ContainSubstring("installed 0 of 1 applications")))
		Expect(path(unit)).NotTo(BeAnExistingFile())

		Expect(os.Remove(fake.Path("off"))).To(Succeed())
		Expect(install(ctx, demo)).To(Succeed())
		Expect(fake.State(unit)).To(Equal(running))
	})

	It("keeps the unit file with --keep-config", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "true", unit))).To(Succeed())
		viper.Set("keep-config", true)
		Expect(uninstall("--app", name, "--keep-config")).To(Succeed())
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(read(path(unit))).To(Equal(one))
	})

	It("starts the units again when the uninstall fails", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "false", unit))).To(Succeed())
		Expect(uninstall("--app", name)).NotTo(Succeed())
		Expect(fake.State(unit)).To(Equal(running))
		Expect(path(unit)).To(BeAnExistingFile())
	})

	It("uninstalls nothing when a unit can't be stopped", func(ctx SpecContext) {
		marker := filepath.Join(home, "removed")
		Expect(install(ctx, app(name, "touch "+marker, unit))).To(Succeed())
		fake.Set(GinkgoT(), "refuse-stop", "")
		Expect(uninstall("--app", name)).To(MatchError(ContainSubstring("stop the systemd user units of " + name)))
		Expect(marker).NotTo(BeAnExistingFile())
		Expect(path(unit)).To(BeAnExistingFile())
		Expect(repo.GetApp(name)).NotTo(BeNil())
	})

	It("keeps a unit that another application uses until both are gone", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "true", unit), app("other", "true", unit))).To(Succeed())
		Expect(uninstall("--app", name)).To(Succeed())
		Expect(fake.State(unit)).To(Equal(running))
		Expect(install(ctx, app(name, "true", unit))).To(Succeed())
		Expect(uninstall("--apps", name+",other")).To(Succeed())
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(path(unit)).NotTo(BeAnExistingFile())
	})

	It("reports its units in devex status", func(ctx SpecContext) {
		demo := app(name, "true", unit)
		Expect(install(ctx, demo)).To(Succeed())
		legacy := demo.ToLegacyAppConfig()
		check := func() status.AppStatus { return checkAppStatus(ctx, &legacy, repo, settings, false) }
		Expect(check().Services).To(Equal([]status.ServiceStatus{{Name: unit, Active: true, Status: "active"}}))
		Expect(check().Issues).NotTo(ContainElement(ContainSubstring(unit)))
		Expect(os.Remove(fake.Path("active/" + unit))).To(Succeed())
		Expect(check().Issues).To(ContainElement("Systemd user unit " + unit + ": it isn't running"))

		var diagnosed status.AppStatus
		diagnosed.Name = name
		statusDiagnostics(repo, false)(ctx, settings, legacy, &diagnosed)
		Expect(diagnosed.Issues).To(ConsistOf("Systemd user unit " + unit + ": it isn't running"))
	})

	It("takes its units back when --rollback-on-failure undoes the install", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "true", unit))).To(Succeed())
		removal := &heldInstaller{err: errors.New("held")}
		previous := getBatchRollbackInstaller
		DeferCleanup(func() { getBatchRollbackInstaller = previous })
		getBatchRollbackInstaller = func(context.Context, string) types.BaseInstaller { return removal }
		undo := templateexec.Compensation{Kind: "package-remove", AppName: name, Request: templates.ExecutionRequest{Plugin: "package-manager-apt", Args: []string{"demo"}}}
		executor := batchStepExecutor{repo: repo, settings: settings}
		Expect(executor.Compensate(ctx, undo)).To(MatchError(ContainSubstring("held")))
		Expect(fake.State(unit)).To(Equal(running))
		removal.err = nil
		Expect(executor.Compensate(ctx, undo)).To(Succeed())
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(path(unit)).NotTo(BeAnExistingFile())
	})

	It("stops the units of the old channel and starts those of the new one", func(ctx SpecContext) {
		old := app(name, "true", unit)
		Expect(install(ctx, old)).To(Succeed())
		run := channelSwitchRun{settings: settings}
		plan := channelSwitchPlan{App: old, OldConfig: old.ToLegacyAppConfig()}
		fake.Calls()
		out.Reset()
		Expect(run.switchUninstallOldChannel(ctx, &out, plan, repo)).To(Succeed())
		Expect(fake.Calls()).To(Equal([]string{"stop " + unit, "disable " + unit}))
		Expect(path(unit)).To(BeAnExistingFile(), "the new channel may use it")
		Expect(install(ctx, old)).To(Succeed())
		Expect(fake.State(unit)).To(Equal(running))

		broken := app(name, "false", unit)
		plan.OldConfig = broken.ToLegacyAppConfig()
		Expect(run.switchUninstallOldChannel(ctx, &out, plan, repo)).NotTo(Succeed())
		Expect(fake.State(unit)).To(Equal(running))
	})

	It("shows the units to an agent and binds its plan to their source", func(ctx SpecContext) {
		demo := app(name, "true", unit)
		demo.Install[0].Hooks.PostInstall[0].SystemdUser.Source = "~/files/" + unit
		settings.ApplicationOverrides = []types.CrossPlatformApp{demo}
		settings.Catalog = nil
		executor := &mcpExecutor{repo: repo, settings: settings, log: &out}
		plan, err := executor.ResolveInstall(ctx, agentapi.PlanRequest{Names: []string{name}})
		Expect(err).NotTo(HaveOccurred())
		write(source, two)
		Expect(executeSnapshotObserved(ctx, &out, &out, plan, repo, nil, nil)).To(MatchError(execinputs.ErrChanged))
		Expect(path(unit)).NotTo(BeAnExistingFile())
		write(source, one)
		Expect(executeSnapshotObserved(ctx, &out, &out, plan, repo, nil, nil)).To(Succeed())
		Expect(fake.State(unit)).To(Equal(running))

		resolved, err := executor.resolveTrackedUninstall(ctx, settings, name, mcpserver.UninstallOptions{})
		Expect(err).NotTo(HaveOccurred())
		data, err := json.Marshal(resolved.target)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(ContainSubstring(`"systemd_user_units":["` + unit + `"]`))
	})

	It("shows and undoes the units with devex remove", func(ctx SpecContext) {
		cfg := filepath.Join(home, "config.yaml")
		write(cfg, `applications:
  - name: stay
    description: test app
    category: Utilities
    install:
      - provider: script
        script: {options: {command: "true", uninstall_command: "true"}}
        hooks: {post_install: [{systemd_user: {unit: demo.service, source: ~/files/demo.service}}]}
`)
		run := func(args ...string) {
			GinkgoHelper()
			out.Reset()
			viper.Reset()
			cmd := newRootCmd("test", repo, config.CrossPlatformSettings{HomeDir: home}, rootOptions{})
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append(args, "--non-interactive", "--config", cfg))
			Expect(cmd.Execute()).To(Succeed(), out.String())
		}
		run("install", name)
		Expect(fake.State(unit)).To(Equal(running))
		fake.Calls()
		run("remove", name, "--dry-run")
		Expect(fake.Calls()).To(BeEmpty())
		Expect(out.String()).To(And(ContainSubstring("  Would stop "+unit), ContainSubstring("  Would remove "+path(unit))))
		run("remove", name, "--force")
		Expect(fake.State(unit)).To(BeEmpty())
		Expect(path(unit)).NotTo(BeAnExistingFile())
	})

	It("lists both failures when the units can't start again either", func(ctx SpecContext) {
		Expect(install(ctx, app(name, "true", unit))).To(Succeed())
		stopped, err := stopUserUnits(ctx, name, nil, &out)
		Expect(err).NotTo(HaveOccurred())
		fake.Set(GinkgoT(), "refuse-start", "")
		cause := errors.New("removal failed")
		err = joinRestart(ctx, name, stopped, cause)
		Expect(err).To(MatchError(cause))
		Expect(err).To(MatchError(ContainSubstring("start the systemd user units of " + name + " again")))
	})
})
