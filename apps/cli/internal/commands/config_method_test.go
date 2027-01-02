package commands

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// unreadableAppRepo can't read which applications are installed.
type unreadableAppRepo struct{ *mocks.MockRepository }

func (*unreadableAppRepo) GetApp(string) (*types.AppConfig, error) {
	return nil, errors.New("database is locked")
}

var _ = Describe("Applications that install no package (#847)", func() {
	const (
		name     = "ssh-config"
		original = "Host mine\n"
		work     = "Host work\n"
		later    = "Host later\n"
		rc       = "# mine\n"
	)
	var (
		home, source, placed, bashrc string

		repo     *mocks.MockRepository
		settings config.CrossPlatformSettings
		out      bytes.Buffer
	)
	write := func(path, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	content := func(path string) string {
		GinkgoHelper()
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	app := func(hooks ...types.InstallCommand) types.CrossPlatformApp {
		return types.CrossPlatformApp{Name: name, Description: "test app", Category: "Utilities", Install: []types.InstallOption{{
			Provider:    types.InstallMethodConfig,
			ConfigFiles: []types.ConfigFile{{Source: source, Destination: placed}},
			Hooks:       types.Hooks{PostInstall: hooks},
		}}}
	}
	alias := func(name string) types.InstallCommand {
		return types.InstallCommand{Alias: map[string]string{name: "ssh work"}}
	}
	// unchanged runs a dry run and checks that it is one.
	unchanged := func(run func() error) string {
		GinkgoHelper()
		before := snapshotState(home, repo)
		out.Reset()
		Expect(run()).To(Succeed())
		Expect(snapshotState(home, repo)).To(Equal(before), "the dry run changes nothing")
		return out.String()
	}
	preview := func(ctx context.Context, app types.CrossPlatformApp) string {
		GinkgoHelper()
		return unchanged(func() error {
			return previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, repo, settings, nil, &out, nil)
		})
	}
	install := func(ctx context.Context, apps ...types.CrossPlatformApp) error {
		out.Reset()
		return runPlainInstall(ctx, &out, apps, repo, settings, nil)
	}
	command := func(args ...string) error {
		out.Reset()
		viper.Reset()
		viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
		cmd := newRootCmd("test", repo, settings, rootOptions{})
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append(args, "--non-interactive"))
		return cmd.Execute()
	}
	check := func(ctx context.Context, app types.CrossPlatformApp) status.AppStatus {
		legacy := app.ToLegacyAppConfig()
		return checkAppStatus(ctx, &legacy, repo, settings, true)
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
		source, placed, bashrc = filepath.Join(home, "files", "ssh"), filepath.Join(home, ".ssh", "config"), filepath.Join(home, ".bashrc")
		write(source, work)
		write(placed, original)
		write(bashrc, rc)
		repo = mocks.NewMockRepository()
		settings = config.CrossPlatformSettings{HomeDir: home, Catalog: &catalog.Result{}}

		previous := getUninstallInstaller
		DeferCleanup(func() { getUninstallInstaller = previous })
		getUninstallInstaller = func(_ context.Context, method string) types.BaseInstaller {
			Fail("asked for an installer of " + method)
			return nil
		}
	})

	DescribeTable("applies, updates and takes back its files and startup lines", func(ctx SpecContext, goos string, stream bool) {
		DeferCleanup(types.PinCatalogOSForTesting(goos))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: goos}))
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
		v1 := app(alias("one"))
		Expect(check(ctx, v1).Installed).To(BeFalse())
		Expect(apply(v1)).To(And(ContainSubstring("Copy "+source+" -> "+placed), ContainSubstring("alias one="),
			MatchRegexp(`Would configure ssh-config.* \(installs no package\)`), Not(ContainSubstring("Would install"))))
		Expect(content(placed)).To(Equal(work))
		Expect(content(bashrc)).To(ContainSubstring("alias one='ssh work'"))
		Expect(check(ctx, v1)).To(And(HaveField("Installed", true), HaveField("Status", "healthy"), HaveField("Issues", BeEmpty())))

		after := snapshotState(home, repo)
		Expect(apply(v1)).To(ContainSubstring("Already installed: " + name))
		Expect(snapshotState(home, repo)).To(Equal(after), "a second run changes nothing")

		write(source, later)
		v2 := app(alias("two"))
		Expect(apply(v2)).To(And(ContainSubstring("Update "+placed), ContainSubstring("alias two="), ContainSubstring("Would remove from "+bashrc)))
		Expect(content(placed)).To(Equal(later))
		Expect(content(bashrc)).To(And(ContainSubstring("alias two="), Not(ContainSubstring("alias one="))))

		settings.ApplicationOverrides = []types.CrossPlatformApp{v2}
		lines := unchanged(func() error { return command("uninstall", "--app", name, "--force", "--dry-run", "--cleanup-system") })
		Expect(lines).To(And(ContainSubstring("Would uninstall ssh-config via config: it installed no package"),
			ContainSubstring("Would restore configuration: "+placed), Not(ContainSubstring("system files"))))
		Expect(command("uninstall", "--app", name, "--force")).To(Succeed(), out.String())
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))
		Expect(repo.GetApp(name)).Error().To(HaveOccurred())
		Expect(check(ctx, v2).Installed).To(BeFalse())
		Expect(command("uninstall", "--app", name, "--force")).To(Succeed(), "nothing is left to take back")
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))
	},
		Entry("plain on Linux", "linux", false), Entry("TUI on Linux", "linux", true),
		Entry("plain on macOS", "darwin", false), Entry("TUI on macOS", "darwin", true),
		Entry("plain on Windows", "windows", false), Entry("TUI on Windows", "windows", true),
	)

	DescribeTable("fails when it can't apply what it is for, and tries again on the next run", func(ctx SpecContext, stream bool) {
		broken := app()
		Expect(os.Remove(source)).To(Succeed())
		run := func() error {
			if stream {
				return tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, []types.CrossPlatformApp{broken}, settings)
			}
			return install(ctx, broken)
		}
		Expect(preview(ctx, broken)).To(ContainSubstring("Would fail to configure " + name))
		Expect(run()).NotTo(Succeed())
		Expect(content(placed)).To(Equal(original))
		Expect(check(ctx, broken).Installed).To(BeFalse())

		write(source, work)
		Expect(run()).To(Succeed())
		Expect(content(placed)).To(Equal(work))
		Expect(check(ctx, broken).Installed).To(BeTrue())
	}, Entry("plain", false), Entry("TUI", true))

	It("is healthy when it has only hooks", func(ctx SpecContext) {
		hooksOnly := app(alias("one"))
		hooksOnly.Install[0].ConfigFiles = nil
		Expect(install(ctx, hooksOnly)).To(Succeed())
		Expect(check(ctx, hooksOnly)).To(And(HaveField("Installed", true), HaveField("Status", "healthy"), HaveField("Issues", BeEmpty())))
	})

	It("warns when its last install did not finish", func(ctx SpecContext) {
		Expect(install(ctx, app())).To(Succeed())
		Expect(tui.RecordLifecycle(repo, name, false)).To(Succeed())
		Expect(check(ctx, app())).To(And(HaveField("Installed", true), HaveField("Status", "warning"),
			HaveField("Issues", ConsistOf(ContainSubstring("did not finish")))))
		Expect(install(ctx, app())).To(Succeed())
		Expect(check(ctx, app())).To(HaveField("Status", "healthy"))
	})

	DescribeTable("fails when it can't apply a changed configuration, and tries again on the next run", func(ctx SpecContext, stream bool) {
		missing, added := source+"-2", placed+"-2"
		v2 := app(alias("one"), alias("two"))
		v2.Install[0].ConfigFiles = append(v2.Install[0].ConfigFiles, types.ConfigFile{Source: missing, Destination: added})
		run := func() error {
			if stream {
				return tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, []types.CrossPlatformApp{v2}, settings)
			}
			return install(ctx, v2)
		}
		Expect(install(ctx, app(alias("one")))).To(Succeed())
		Expect(preview(ctx, v2)).To(And(ContainSubstring("failed "+name), Not(ContainSubstring("alias two="))))
		Expect(run()).To(MatchError(ContainSubstring("apply configuration files")))
		Expect(content(placed)).To(Equal(work))
		Expect(content(bashrc)).NotTo(ContainSubstring("alias two="))

		write(missing, later)
		Expect(run()).To(Succeed())
		Expect(content(added)).To(Equal(later))
		Expect(content(bashrc)).To(ContainSubstring("alias two="))
		settings.ApplicationOverrides = []types.CrossPlatformApp{v2}
		Expect(command("uninstall", "--app", name, "--force")).To(Succeed(), out.String())
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))
		Expect(added).NotTo(BeAnExistingFile())
	}, Entry("plain", false), Entry("TUI", true))

	It("is not touched by an uninstall that can't read whether it is installed", func(ctx SpecContext) {
		Expect(install(ctx, app(alias("one")))).To(Succeed())
		installed := app(alias("one"))
		err := executeUninstall(ctx, []types.AppConfig{installed.ToLegacyAppConfig()}, nil, uninstallExecution{force: true}, &unreadableAppRepo{repo}, &out, &out)
		Expect(err).To(MatchError(ContainSubstring("database is locked")))
		Expect(content(placed)).To(Equal(work))
		Expect(content(bashrc)).To(ContainSubstring("alias one="))
	})

	It("doesn't take a program with its name for an applied configuration, nor uninstall it", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("the program is a shell script")
		}
		bin := filepath.Join(home, "bin")
		write(filepath.Join(bin, "git"), "#!/bin/sh\necho git version 2\n")
		Expect(os.Chmod(filepath.Join(bin, "git"), 0o700)).To(Succeed()) //nolint:gosec // it must be executable
		GinkgoT().Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		demo := app()
		demo.Name = "git"
		demo.Verify.Binary = "git"
		Expect(check(ctx, demo).Installed).To(BeFalse())
		Expect(preview(ctx, demo)).To(ContainSubstring("Would configure git"))
		Expect(install(ctx, demo)).To(Succeed())
		Expect(content(placed)).To(Equal(work))
		got := check(ctx, demo)
		Expect(got).To(And(HaveField("Installed", true), HaveField("Version", BeEmpty()), HaveField("Issues", BeEmpty()), HaveField("UninstallInfo.CanUninstall", true)))

		settings.ApplicationOverrides = []types.CrossPlatformApp{demo}
		Expect(command("uninstall", "--app", "git", "--force")).To(Succeed(), out.String())
		Expect(content(placed)).To(Equal(original))
		Expect(filepath.Join(bin, "git")).To(BeAnExistingFile())
	})

	It("reports a placed file that is gone, and not one that the user changed", func(ctx SpecContext) {
		demo := app()
		Expect(install(ctx, demo)).To(Succeed())
		write(placed, "Host edited\n")
		Expect(check(ctx, demo).Issues).To(BeEmpty())
		Expect(os.Remove(placed)).To(Succeed())
		Expect(check(ctx, demo).Issues).To(ConsistOf(ContainSubstring("Configuration file " + placed + " is missing")))
	})

	It("runs its hooks once, and fails with them", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("the hooks are POSIX shell")
		}
		ran := filepath.Join(home, "ran")
		demo := app(types.InstallCommand{Shell: "echo x >> " + ran}, types.InstallCommand{Shell: "test -e " + filepath.Join(home, "ready")})
		Expect(install(ctx, demo)).NotTo(Succeed())
		Expect(check(ctx, demo).Installed).To(BeFalse())
		write(filepath.Join(home, "ready"), "")
		Expect(install(ctx, demo)).To(Succeed())
		Expect(install(ctx, demo)).To(Succeed())
		Expect(content(ran)).To(Equal("x\nx\n"))
	})

	It("does not skip a config check with a stale receipt", func(ctx SpecContext) {
		demo := app()
		demo.Verify.RecheckConfig = true
		Expect(install(ctx, demo)).To(Succeed())
		present, err := nativeApplicationInstalled(ctx, demo)
		Expect(err).NotTo(HaveOccurred())
		Expect(present).To(BeFalse())
	})

	It("is planned as a dependency until it has been applied", func(ctx SpecContext) {
		tool := types.CrossPlatformApp{Name: "tool", Description: "test app", Category: "Utilities", DependsOn: []string{name}, Install: []types.InstallOption{{
			Provider: types.InstallMethodConfig, Hooks: types.Hooks{PostInstall: []types.InstallCommand{alias("tool")}},
		}}}
		settings.ApplicationOverrides = []types.CrossPlatformApp{app(), tool}
		settings.Catalog = nil
		planned := func() []string {
			GinkgoHelper()
			plan, err := (&mcpExecutor{repo: repo, settings: settings, log: &out}).ResolveInstall(ctx, agentapi.PlanRequest{Names: []string{"tool"}})
			Expect(err).NotTo(HaveOccurred())
			names := make([]string, 0, len(plan.Plan.Apps))
			for _, step := range plan.Plan.Apps {
				names = append(names, step.Name)
				Expect(step.Effects).NotTo(ContainElement("package_install"))
			}
			return names
		}
		Expect(planned()).To(Equal([]string{name, "tool"}))
		Expect(install(ctx, app())).To(Succeed())
		Expect(planned()).To(Equal([]string{"tool"}))
	})

	It("is left out of upgrades, with a word about what applies a change", func(ctx SpecContext) {
		demo := app()
		Expect(install(ctx, demo)).To(Succeed())
		settings.ApplicationOverrides = []types.CrossPlatformApp{demo}
		Expect(command("upgrade", name)).To(Succeed(), out.String())
		Expect(out.String()).To(ContainSubstring(`ssh-config installs no package; 'devex install "ssh-config"' applies a changed configuration`))
		Expect(content(placed)).To(Equal(work))
	})

	It("is switched to and from a channel with a package", func(ctx SpecContext) {
		if runtime.GOOS == "windows" {
			Skip("the other channel is a POSIX shell command")
		}
		marker := filepath.Join(home, "package")
		both := app(alias("one"))
		both.Install = append(both.Install, types.InstallOption{
			Provider: "script",
			Config:   map[string]any{"options": map[string]any{"command": "touch " + marker, "uninstall_command": "rm " + marker}},
		})
		settings.ApplicationOverrides = []types.CrossPlatformApp{both}
		Expect(command("install", name, "--channel", "config")).To(Succeed(), out.String())
		Expect(content(placed)).To(Equal(work))

		Expect(command("install", name, "--channel", "script")).To(Succeed(), out.String())
		Expect(marker).To(BeAnExistingFile())
		Expect(content(bashrc)).NotTo(ContainSubstring("alias one="))

		Expect(command("install", name, "--channel", "config")).To(Succeed(), out.String())
		Expect(marker).NotTo(BeAnExistingFile())
		Expect(content(placed)).To(Equal(work))
		Expect(content(bashrc)).To(ContainSubstring("alias one="))

		Expect(command("uninstall", "--app", name, "--force")).To(Succeed(), out.String())
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))
	})

	It("is taken back by devex remove and comes back with a rollback", func(ctx SpecContext) {
		cfg := filepath.Join(home, "config.yaml")
		write(cfg, `applications:
  - name: ssh-config
    description: test app
    category: Utilities
    install:
      - provider: config
        config_files: [{source: ~/files/ssh, destination: ~/.ssh/config}]
        hooks: {post_install: [{alias: {one: ssh work}}]}
`)
		settings = config.CrossPlatformSettings{HomeDir: home}
		Expect(command("install", name, "--config", cfg)).To(Succeed(), out.String())
		Expect(content(placed)).To(Equal(work))
		Expect(command("uninstall", "--app", name, "--force", "--backup", "--config", cfg)).To(Succeed(), out.String())
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))

		rollback := []string{"rollback", "--app", name, "--force", "--config", cfg} // it needs no --restore-config
		lines := unchanged(func() error { return command(append(slices.Clone(rollback), "--dry-run")...) })
		Expect(lines).To(ContainSubstring("Would restore configuration from"))
		Expect(lines).NotTo(Or(ContainSubstring("reinstall"), ContainSubstring("services")))

		Expect(os.RemoveAll(filepath.Dir(placed))).To(Succeed())
		write(filepath.Dir(placed), "in the way")
		Expect(command(rollback...)).NotTo(Succeed())
		Expect(tui.LifecycleUnfinished(repo, name)).To(BeTrue(), "an install must not skip it")
		Expect(os.Remove(filepath.Dir(placed))).To(Succeed())
		write(placed, original)
		Expect(command(rollback...)).To(Succeed(), out.String())
		Expect(tui.LifecycleUnfinished(repo, name)).To(BeFalse())
		Expect(content(placed)).To(Equal(work))
		Expect(content(bashrc)).To(ContainSubstring("alias one="))

		Expect(command("remove", name, "--force", "--config", cfg)).To(Succeed(), out.String())
		Expect([]string{content(placed), content(bashrc)}).To(Equal([]string{original, rc}))
	})
})
