package setup

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/setupundo"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/vcshost"
)

var _ = Describe("Git plugins under sudo", func() {
	var (
		home      string
		installed []string
		settings  config.CrossPlatformSettings
	)

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("sudo and shell plugin fixtures need a POSIX host")
		}
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		viper.Set("setup.shell", "bash")
		viper.Set("offline", true)
		installed, settings = nil, config.CrossPlatformSettings{HomeDir: home}
		originalApp, originalWizard := installAutomatedApp, runAppInstallation
		DeferCleanup(func() { installAutomatedApp, runAppInstallation = originalApp, originalWizard })
		installAutomatedApp = func(_ context.Context, app types.CrossPlatformApp, _ config.CrossPlatformSettings, _ types.Repository) error {
			installed = append(installed, app.Name)
			return nil
		}
	})

	asSudo := func() {
		DeferCleanup(testhelper.FakeSudo(GinkgoT().TempDir(), home, "alice", os.Geteuid()+100, os.Getegid()+100))
	}
	// installPlugin adds a plugin that fails every command, so a spec that runs
	// an outdated one can't pass.
	installPlugin := func(name, version string) {
		GinkgoHelper()
		dir := devexpaths.ForHome(home).Plugins()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		script := fmt.Sprintf("#!/bin/sh\n[ \"$1\" = --plugin-info ] || exit 1\necho '{\"name\":%q,\"api_version\":2,\"version\":%q}'\n", name, version)
		path := filepath.Join(dir, "devex-plugin-"+name)
		Expect(os.RemoveAll(path)).To(Succeed())
		Expect(os.WriteFile(path, []byte(script), 0o500)).To(Succeed())
	}
	files := func() []string {
		GinkgoHelper()
		var names []string
		Expect(fs.WalkDir(os.DirFS(home), ".", func(path string, _ fs.DirEntry, err error) error {
			names = append(names, path)
			return err
		})).To(Succeed())
		return names
	}
	// loadCatalog makes the Git host's command-line app available to install.
	loadCatalog := func() {
		GinkgoHelper()
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04", Architecture: "amd64"}))
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		var err error
		settings, err = config.LoadCrossPlatformSettingsContext(context.Background(), home)
		Expect(err).NotTo(HaveOccurred())
	}

	ways := map[string]func(context.Context) error{
		"automated setup": func(ctx context.Context) error {
			viper.Set("no-defaults", true)
			return RunAutomatedSetup(ctx, mocks.NewMockRepository(), settings)
		},
		"an application list": func(ctx context.Context) error {
			return RunAutomatedApplicationList(ctx, mocks.NewMockRepository(), settings, nil, func(context.Context, []types.CrossPlatformApp) error {
				installed = append(installed, "list")
				return nil
			})
		},
		"the wizard": func(ctx context.Context) error {
			runAppInstallation = nil
			model := &SetupModel{ctx: ctx, repo: mocks.NewMockRepository(), settings: settings}
			model.selections.stack = configuredStack()
			model.selections.skipDefaultApps = true
			model.git.gitFullName, model.git.gitEmail = viper.GetString("setup.git.name"), viper.GetString("setup.git.email")
			model.installSelectedApps()
			return model.CompletionError()
		},
		"a custom flow": func(ctx context.Context) error {
			return PreflightFlowGitPlugins(ctx, &types.SetupConfig{Steps: []types.SetupStep{
				{ID: "welcome", Type: types.StepTypeInfo},
				{ID: "git", Type: types.StepTypeAction, Action: &types.StepAction{Type: types.ActionTypeConfigure, Params: map[string]any{"configure_git": true}}},
			}})
		},
	}

	DescribeTable("stops before writing anything when a plugin is too old and can't be updated",
		func(ctx SpecContext, way, flag, hint string) {
			viper.Set("offline", false)
			viper.Set(flag, true)
			viper.Set("setup.git.name", "Ada")
			installPlugin("tool-git", "0.6.4")
			asSudo()
			before := files()

			var err error
			sdktest.CaptureStdout(GinkgoT(), func() { err = ways[way](ctx) })

			Expect(err).To(MatchError(And(ContainSubstring("tool-git 0.6.4 is older than the required 0.6.5"), ContainSubstring("devex plugin update tool-git"), ContainSubstring(hint))))
			Expect(installed).To(BeEmpty())
			Expect(files()).To(Equal(before))
		},
		Entry("automated, offline", "automated setup", "offline", "while online"),
		Entry("automated, without downloads", "automated setup", "skip-plugin-download", "then retry"),
		Entry("application list, offline", "an application list", "offline", "while online"),
		Entry("application list, without downloads", "an application list", "skip-plugin-download", "then retry"),
		Entry("wizard, offline", "the wizard", "offline", "while online"),
		Entry("custom flow, offline", "a custom flow", "offline", "while online"),
	)

	DescribeTable("requires a Git host plugin that acts as the user behind sudo",
		func(ctx SpecContext, way, host string) {
			loadCatalog()
			viper.Set("stack", map[string]any{"vcs-host": host})
			installPlugin("tool-git", "0.6.5")
			installPlugin("tool-"+host, "0.1.6")
			asSudo()
			before := files()

			var err error
			sdktest.CaptureStdout(GinkgoT(), func() { err = ways[way](ctx) })

			Expect(err).To(MatchError(And(ContainSubstring("tool-"+host+" 0.1.6 is older than the required 0.1.7"), ContainSubstring("devex plugin update tool-"+host))))
			Expect(installed).To(BeEmpty())
			Expect(files()).To(Equal(before))
		},
		Entry("GitHub, automated", "automated setup", "github"),
		Entry("GitLab, application list", "an application list", "gitlab"),
		Entry("GitHub, wizard", "the wizard", "github"),
		Entry("GitLab, custom flow", "a custom flow", "gitlab"),
	)

	DescribeTable("refuses an app it can't install before it updates a plugin",
		func(ctx SpecContext, way string) {
			viper.Set("stack", map[string]any{"vcs-host": "github"})
			installPlugin("tool-github", "0.1.6")
			asSudo()

			var err error
			sdktest.CaptureStdout(GinkgoT(), func() { err = ways[way](ctx) })

			Expect(err).To(MatchError(And(ContainSubstring("requires GitHub CLI"), Not(ContainSubstring("0.1.6")))))
		},
		Entry("automated", "automated setup"),
		Entry("wizard", "the wizard"),
	)

	It("asks how to install a plugin that is missing", func(ctx SpecContext) {
		viper.Set("setup.git.email", "ada@example.com")
		asSudo()
		Expect(ways["an application list"](ctx)).To(MatchError(And(ContainSubstring("tool-git is not installed"), ContainSubstring("devex plugin install tool-git"))))
		Expect(installed).To(BeEmpty())
	})

	It("checks a plugin a custom flow runs itself", func(ctx SpecContext) {
		installPlugin("tool-git", "0.6.4")
		asSudo()
		flow := &types.SetupConfig{Steps: []types.SetupStep{{ID: "git", Type: types.StepTypeAction, Action: &types.StepAction{Type: types.ActionTypePlugin, Params: map[string]any{"plugin_name": "tool-git"}}}}}
		Expect(PreflightFlowGitPlugins(ctx, flow)).To(MatchError(ContainSubstring("required 0.6.5")))
	})

	It("lets setup go on when the plugins are new enough, unused or not run for another user", func(ctx SpecContext) {
		viper.Set("stack", map[string]any{"vcs-host": "github"})
		check := func() error {
			model := &SetupModel{selections: UISelections{stack: configuredStack()}, git: GitConfiguration{gitFullName: "Ada"}}
			return model.preflightGitPlugins(ctx)
		}
		installPlugin("tool-git", "0.6.0")
		installPlugin("tool-github", "0.1.0")
		Expect(check()).To(Succeed())

		asSudo()
		Expect(check()).NotTo(Succeed())
		Expect((&SetupModel{}).preflightGitPlugins(ctx)).To(Succeed())
		viper.Set("dry-run", true)
		Expect(check()).To(Succeed())

		viper.Set("dry-run", false)
		installPlugin("tool-git", "0.6.5")
		installPlugin("tool-github", "0.1.7")
		Expect(check()).To(Succeed())
	})

	It("does not undo Git host changes with a missing plugin or one that would change root's configuration", func(ctx SpecContext) {
		asSudo()
		change := setupundo.Change{Kind: setupundo.KindVCSHost, HostChange: &vcshost.Undo{Service: "github", Host: "github.com", KeyID: 19, Digest: fmt.Sprintf("%064d", 0)}}
		undo := func() error { return restoreChanges(ctx, setupundo.ExecRunner, home, []setupundo.Change{change}) }
		Expect(undo()).To(MatchError(And(ContainSubstring("devex plugin install tool-github"), Not(ContainSubstring("setup")))))
		installPlugin("tool-github", "0.1.6")
		Expect(undo()).To(MatchError(And(ContainSubstring("required 0.1.7"), ContainSubstring("devex plugin update tool-github"))))
	})
})

func restoreChanges(ctx context.Context, run setupundo.Runner, home string, changes []setupundo.Change) error {
	_, err := setupundo.RestoreWithMessages(ctx, run, home, changes, nil)
	return err
}
