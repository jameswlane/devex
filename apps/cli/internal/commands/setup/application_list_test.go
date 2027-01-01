package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// installNothing stands in for the applications of an explicit list.
func installNothing(context.Context, []types.CrossPlatformApp) error { return nil }

var _ = Describe("Automated setup with an applications list", func() {
	const original = "# mine\n"
	var (
		home, bashrc string
		settings     config.CrossPlatformSettings
	)

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
		bashrc = filepath.Join(home, ".bashrc")
		Expect(os.WriteFile(bashrc, []byte(original), 0o600)).To(Succeed())
		viper.Set("offline", true)
		viper.Set("setup.shell", "bash")
	})

	run := func(ctx context.Context, apps []types.CrossPlatformApp, install func(context.Context, []types.CrossPlatformApp) error) (string, error) {
		GinkgoHelper()
		var err error
		out := sdktest.CaptureStdout(GinkgoT(), func() {
			err = RunAutomatedApplicationList(ctx, mocks.NewMockRepository(), settings, apps, install)
		})
		return out, err
	}
	addStartupLine := func(ctx context.Context) {
		GinkgoHelper()
		_, err := shellrc.ApplyHook(ctx, types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(bashrc)).To(ContainSubstring("export DEMO=1"))
	}
	expectUndoRestoresBashrc := func() {
		GinkgoHelper()
		result, err := undoNewest(undo.NewUndoManager(devexpaths.ForHome(home).Config), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(os.ReadFile(bashrc)).To(BeEquivalentTo(original))
	}
	existingIdentity := func(name, email string) {
		readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
			return gitplugin.Identity{Name: name, Email: email, NameSet: name != "", EmailSet: email != ""}, nil
		}
	}

	DescribeTable("shows the Git identity a dry run would write",
		func(existingName, existingEmail, name, email, want string) {
			viper.Set("dry-run", true)
			viper.Set("setup.git.name", name)
			viper.Set("setup.git.email", email)
			existingIdentity(existingName, existingEmail)
			out, err := run(context.Background(), nil, installNothing)
			Expect(err).NotTo(HaveOccurred())
			Expect(out).To(Equal(want))
		},
		Entry("new identity", "", "", "Ada", "ada@example.com", "  • Git identity: Ada <ada@example.com>\n"),
		Entry("missing email", "Existing", "", "Ada", "ada@example.com", "  • Git identity: Existing <ada@example.com>\n"),
		Entry("only an email", "", "", "", "ada@example.com", "  • Git identity: <ada@example.com>\n"),
		Entry("only a name", "", "", "Ada", "", "  • Git identity: Ada\n"),
		Entry("kept identity", "Existing", "old@example.com", "Ada", "ada@example.com", ""),
		Entry("kept name", "Existing", "", "Ada", "", ""),
		Entry("nothing configured", "", "", "", "", ""),
	)

	It("says so when a dry run cannot read the current identity", func() {
		viper.Set("dry-run", true)
		viper.Set("setup.git.name", "Ada")
		readGlobalGitIdentity = func(context.Context) (gitplugin.Identity, error) {
			return gitplugin.Identity{}, errors.New("tool-git is not installed")
		}
		out, err := run(context.Background(), nil, installNothing)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(Equal("  • Git identity: Ada (unless already set; the current identity could not be read)\n"))
	})

	It("previews and applies system/git.yaml without a configured identity", func() {
		settings.Dotfiles.Git = []types.GitConfig{{Aliases: map[string]string{"st": "status"}, Settings: types.GitSettings{"pull.rebase": "true"}}}
		viper.Set("dry-run", true)
		out, err := run(context.Background(), nil, installNothing)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(And(ContainSubstring("Apply missing Git aliases"), ContainSubstring("pull.rebase = true")))

		// Offline without tool-git, applying them can only fail.
		viper.Set("dry-run", false)
		_, err = run(context.Background(), nil, installNothing)
		Expect(err).To(MatchError(ContainSubstring("tool-git is not installed")))
	})

	It("records the startup files before the first app, so undo restores them", func() {
		out, err := run(context.Background(), nil, func(ctx context.Context, _ []types.CrossPlatformApp) error {
			addStartupLine(ctx)
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(ContainSubstring("Undo the setup changes with: devex undo setup-"))
		expectUndoRestoresBashrc()
	})

	It("still configures Git and records undo after an app fails", func() {
		viper.Set("setup.git.name", "Ada")
		appErr := errors.New("app failed")
		_, err := run(context.Background(), nil, func(ctx context.Context, _ []types.CrossPlatformApp) error {
			addStartupLine(ctx)
			return appErr
		})
		Expect(err).To(MatchError(appErr))
		Expect(err).To(MatchError(ContainSubstring("tool-git is not installed")), "Git setup must have been tried")
		expectUndoRestoresBashrc()
	})

	DescribeTable("stops but records undo", func(cancelRun bool, stop error) {
		viper.Set("setup.git.name", "Ada")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := run(ctx, nil, func(ctx context.Context, _ []types.CrossPlatformApp) error {
			addStartupLine(ctx)
			if cancelRun {
				cancel()
			}
			return stop
		})
		Expect(err).To(MatchError(stop))
		Expect(err).NotTo(MatchError(ContainSubstring("Git configuration")))
		expectUndoRestoresBashrc()
	},
		Entry("when canceled", true, context.Canceled),
		Entry("when sudo authorization is lost", false, tui.ErrSudoAuthorization),
	)

	It("prints each app's setup hint once", func() {
		apps := []types.CrossPlatformApp{{Name: "a", SetupHint: "Run a login"}, {Name: "b", SetupHint: " Run a login "}, {Name: "c"}}
		out, err := run(context.Background(), apps, installNothing)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(Equal("Next step: Run a login\n"))
	})

	Describe("Oh My Zsh", func() {
		var events []string
		var describeErr error

		BeforeEach(func() {
			events, describeErr = nil, nil
			viper.Set("setup.shell", "zsh")
			viper.Set("setup.oh_my_zsh.enabled", true)
			originalInit, originalDescribe, originalEnsure, originalRun := initializeAutomatedPlugins, describePluginStep, ensurePreviewPlugin, runOhMyZshStep
			DeferCleanup(func() {
				initializeAutomatedPlugins, describePluginStep, ensurePreviewPlugin, runOhMyZshStep = originalInit, originalDescribe, originalEnsure, originalRun
			})
			initializeAutomatedPlugins = func(_ context.Context, model *SetupModel) (err error) {
				model.pluginBootstrap, err = bootstrap.NewPluginBootstrap(true)
				return err
			}
			ensurePreviewPlugin = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) error { return nil }
			describePluginStep = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) (sdk.Description, error) {
				events = append(events, "check")
				return sdk.Description{}, describeErr
			}
			runOhMyZshStep = func(context.Context, *bootstrap.PluginBootstrap, pluginStep) (pluginStepResult, error) {
				events = append(events, "apply")
				return pluginStepResult{changes: []string{"Oh My Zsh installed"}}, nil
			}
		})
		install := func(context.Context, []types.CrossPlatformApp) error {
			events = append(events, "apps")
			return nil
		}

		It("is checked before the apps and applied after them", func() {
			out, err := run(context.Background(), nil, install)
			Expect(err).NotTo(HaveOccurred())
			Expect(events).To(Equal([]string{"check", "apps", "apply"}))
			Expect(out).To(ContainSubstring("Oh My Zsh installed"))
		})

		It("stops before the apps when it cannot be applied", func() {
			describeErr = errors.New("conflicting ZSH assignment")
			_, err := run(context.Background(), nil, install)
			Expect(err).To(MatchError(ContainSubstring("oh-my-zsh setup:")))
			Expect(events).NotTo(ContainElements("apps"))
			Expect(events).NotTo(ContainElements("apply"))
		})

		It("is only previewed in a dry run", func() {
			viper.Set("dry-run", true)
			out, err := run(context.Background(), nil, install)
			Expect(err).NotTo(HaveOccurred())
			Expect(events).To(Equal([]string{"apps", "check"}))
			Expect(out).To(ContainSubstring("• Oh My Zsh:"))
		})
	})
})

// undoNewest undoes the newest operation, as `devex undo` does.
func undoNewest(manager *undo.UndoManager, force bool) (*undo.UndoResult, error) {
	last, err := manager.Last()
	if err != nil {
		return nil, err
	}
	return manager.UndoOperation(last.ID, force)
}
