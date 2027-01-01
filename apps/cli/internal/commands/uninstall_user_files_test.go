package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("Undoing an install's changes to the user's files", func() {
	const bashrc = "# mine\n"
	var (
		home, conf string
		repo       *mocks.MockRepository
		settings   config.CrossPlatformSettings
		out        *bytes.Buffer
	)

	read := func(path string) string {
		GinkgoHelper()
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	rc := func() string { GinkgoHelper(); return read(filepath.Join(home, ".bashrc")) }
	backups := func() []string {
		GinkgoHelper()
		found, err := filepath.Glob(conf + ".*.devex-bak")
		Expect(err).NotTo(HaveOccurred())
		return found
	}
	// install records name as an install does, with its files and shell lines.
	install := func(name string, hook types.InstallCommand, files []types.ConfigFile, cleanup ...string) types.CrossPlatformApp {
		GinkgoHelper()
		app := types.CrossPlatformApp{Name: name, Category: "Utilities", ConfigFiles: files, Hooks: types.Hooks{PostInstall: []types.InstallCommand{hook}}, Install: []types.InstallOption{{
			Provider: "apt", Config: map[string]any{"packages": []string{name}, "options": map[string]any{"uninstall_command": name, "cleanup_files": cleanup}},
		}}}
		Expect(configfiles.Apply(context.Background(), name, files, false, nil).Warnings).To(BeEmpty())
		Expect(utils.ApplyShellActions(context.Background(), name, hook)).To(Succeed())
		Expect(inventory.RegisterInstalled(context.Background(), repo, app, nil)).To(Succeed())
		return app
	}
	run := func(cmd *cobra.Command, args ...string) error {
		out.Reset()
		cmd.SetOut(out)
		cmd.SetErr(out)
		cmd.SetArgs(args)
		return cmd.Execute()
	}
	uninstall := func(args ...string) error {
		return run(NewUninstallCmd(repo, settings), append(args, "--force")...)
	}

	demoHook := types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=1"}, Path: []string{"~/.demo/bin", "~/.shared/bin"}}
	var demoFiles []types.ConfigFile

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "debian"}))
		viper.Reset()
		DeferCleanup(viper.Reset)
		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		repo, out = mocks.NewMockRepository(), &bytes.Buffer{}
		settings = config.CrossPlatformSettings{HomeDir: home, Catalog: &catalog.Result{}}
		DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return &channelTestInstaller{} }))

		conf = filepath.Join(home, ".config", "demo", "app.conf")
		Expect(os.MkdirAll(filepath.Dir(conf), 0o700)).To(Succeed())
		Expect(os.WriteFile(conf, []byte("original\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), []byte(bashrc), 0o600)).To(Succeed())
		source := filepath.Join(GinkgoT().TempDir(), "src.conf")
		Expect(os.WriteFile(source, []byte("managed\n"), 0o600)).To(Succeed())
		demoFiles = []types.ConfigFile{{Source: source, Destination: conf}}
	})

	It("restores the original file and the startup file", func() {
		install("demo", demoHook, demoFiles)
		Expect(uninstall("--app", "demo")).To(Succeed())
		Expect(read(conf)).To(Equal("original\n"))
		Expect(backups()).To(BeEmpty())
		Expect(rc()).To(Equal(bashrc))
		Expect(out.String()).To(And(ContainSubstring("Restore "+conf), ContainSubstring("export DEMO=1")))
		record, err := configfiles.ReadResult("demo")
		Expect(err).NotTo(HaveOccurred())
		Expect(record.Files).To(BeEmpty())
	})

	It("keeps files and startup lines the user changed since", func() {
		install("demo", demoHook, demoFiles)
		Expect(os.WriteFile(conf, []byte("my edits\n"), 0o600)).To(Succeed())
		edited := bytes.ReplaceAll([]byte(rc()), []byte("DEMO=1"), []byte("DEMO=2"))
		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), append(edited, "export LATER=1\n"...), 0o600)).To(Succeed())

		Expect(uninstall("--app", "demo")).To(Succeed())
		Expect(read(conf)).To(Equal("my edits\n"))
		Expect(backups()).To(HaveLen(1))
		Expect(read(backups()[0])).To(Equal("original\n"))
		Expect(out.String()).To(ContainSubstring("The original is still at " + backups()[0]))
		Expect(rc()).To(And(HavePrefix(bashrc), ContainSubstring("export DEMO=2"), ContainSubstring("export LATER=1"), Not(ContainSubstring(".demo/bin"))))
	})

	It("keeps startup lines until the last application that needs them is gone", func() {
		install("demo", demoHook, nil)
		install("other", types.InstallCommand{ShellInit: demoHook.ShellInit, Path: []string{filepath.Join(home, ".shared", "bin")}}, nil)
		Expect(uninstall("--app", "demo")).To(Succeed())
		Expect(rc()).To(And(ContainSubstring("export DEMO=1"), ContainSubstring(".shared/bin"), Not(ContainSubstring(".demo/bin"))))
		Expect(uninstall("--app", "other")).To(Succeed())
		Expect(rc()).To(Equal(bashrc))
	})

	It("removes shared startup lines when both applications go in one run, and previews that", func() {
		install("demo", demoHook, demoFiles)
		install("other", demoHook, nil)
		before := rc()
		viper.Set("dry-run", true)
		Expect(uninstall("--apps", "demo,other")).To(Succeed())
		Expect(out.String()).To(And(ContainSubstring("Would restore configuration: "+conf), ContainSubstring("Would remove from "+filepath.Join(home, ".bashrc")+": export DEMO=1")))
		Expect(rc()).To(Equal(before))
		Expect(read(conf)).To(Equal("managed\n"))
		viper.Set("dry-run", false)
		Expect(uninstall("--apps", "demo,other")).To(Succeed())
		Expect(rc()).To(Equal(bashrc))
	})

	It("keeps the lines, and says so, when another application's definition is unavailable", func() {
		install("demo", demoHook, nil)
		Expect(repo.AddApp("mystery-tool")).To(Succeed())
		before := rc()
		Expect(uninstall("--app", "demo")).To(Succeed())
		Expect(rc()).To(Equal(before))
		Expect(out.String()).To(ContainSubstring("the definition of mystery-tool is unavailable"))
	})

	It("leaves everything with --keep-config", func() {
		install("demo", demoHook, demoFiles)
		before := rc()
		Expect(uninstall("--app", "demo", "--keep-config")).To(Succeed())
		Expect(read(conf)).To(Equal("managed\n"))
		Expect(rc()).To(Equal(before))
	})

	It("does not delete the original through cleanup_files, also when a failed uninstall is run again", func() {
		data := filepath.Join(home, ".cache", "demo")
		Expect(os.MkdirAll(data, 0o700)).To(Succeed())
		install("demo", demoHook, demoFiles, "~/.config/demo", data)
		damaged := bytes.ReplaceAll([]byte(rc()), []byte("# <<< devex <<<\n"), nil)
		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), damaged, 0o600)).To(Succeed())

		Expect(uninstall("--app", "demo")).To(MatchError(And(ContainSubstring("shell startup cleanup failed"), ContainSubstring("tracking retained"))))
		Expect(rc()).To(Equal(string(damaged)))
		Expect(read(conf)).To(Equal("original\n"))
		Expect(data).NotTo(BeADirectory())
		Expect(out.String()).To(ContainSubstring("Keep data: ~/.config/demo"))

		Expect(os.WriteFile(filepath.Join(home, ".bashrc"), append(damaged, "# <<< devex <<<\n"...), 0o600)).To(Succeed())
		Expect(uninstall("--app", "demo")).To(Succeed())
		Expect(read(conf)).To(Equal("original\n"))
		Expect(rc()).To(Equal(bashrc))
	})

	It("undoes the changes for an inline application that devex remove uninstalls (same cause)", func() {
		install("demo", demoHook, demoFiles)
		original := uninstallApplication
		DeferCleanup(func() { uninstallApplication = original })
		uninstallApplication = func(*cobra.Command, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) (sdk.Response, error) {
			return sdk.Response{}, nil
		}
		originalPrepare := prepareApplicationInstallers
		DeferCleanup(func() { prepareApplicationInstallers = originalPrepare })
		prepareApplicationInstallers = func(context.Context, pluginBootstrapProvider) error { return nil }
		cmd := &cobra.Command{}
		cmd.SetOut(out)
		cmd.SetContext(context.Background())
		var app types.CrossPlatformApp
		saved, err := repo.Get("installed-app-definition:demo")
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal([]byte(saved), &app)).To(Succeed())
		Expect(removeInlineApplication(cmd, app, settings, repo)).To(Succeed())
		Expect(read(conf)).To(Equal("original\n"))
		Expect(rc()).To(Equal(bashrc))
	})

	DescribeTable("removes the selected scope (#1619)", func(switching bool) {
		app := install("demo", demoHook, nil)
		app.Install[0].Scope = "user"
		var scopes []string
		DeferCleanup(SetUninstallInstallerForTest(func(ctx context.Context, _ string) types.BaseInstaller {
			scopes = append(scopes, installers.ItemScopeForTesting(ctx))
			return &channelTestInstaller{}
		}))
		if switching {
			Expect((&channelSwitchRun{settings: settings}).switchUninstallOldChannel(context.Background(), out, channelSwitchPlan{App: app, OldConfig: app.ToLegacyAppConfig()}, repo)).To(Succeed())
		} else {
			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			_, err := uninstallApplication(cmd, app, settings, repo)
			Expect(err).To(Succeed())
		}
		Expect(scopes).To(Equal([]string{"user"}))
	},
		Entry("old channel", true),
		Entry("inline definition", false),
	)

	It("reports not installed and clears records when inline uninstall returns StatusNotInstalled", func() {
		app := install("pip-demo", types.InstallCommand{}, nil)
		original := uninstallApplication
		DeferCleanup(func() { uninstallApplication = original })
		uninstallApplication = func(*cobra.Command, types.CrossPlatformApp, config.CrossPlatformSettings, types.Repository) (sdk.Response, error) {
			return sdk.Response{Results: []sdk.Result{{Item: "pip-demo", Status: sdk.StatusNotInstalled}}}, nil
		}
		cmd := &cobra.Command{}
		cmd.SetOut(out)
		cmd.SetContext(context.Background())

		Expect(removeInlineApplication(cmd, app, settings, repo)).To(Succeed())
		Expect(out.String()).To(ContainSubstring("pip-demo was not installed (cleared installation records)"))
		Expect(out.String()).NotTo(ContainSubstring("removed pip-demo"))
		_, err := repo.GetApp("pip-demo")
		Expect(err).To(HaveOccurred())
	})

	It("removes the old channel's startup lines on a channel switch (same cause)", func() {
		old := install("demo", demoHook, demoFiles)
		Expect((&channelSwitchRun{settings: settings}).switchUninstallOldChannel(context.Background(), out, channelSwitchPlan{App: old, OldConfig: old.ToLegacyAppConfig()}, repo)).To(Succeed())
		Expect(rc()).To(Equal(bashrc))
		record, err := configfiles.ReadResult("demo")
		Expect(err).NotTo(HaveOccurred())
		Expect(record.Files).To(HaveLen(1), "the new channel takes over the record of the original")
	})

	Describe("after a reinstall with other startup lines (#1566)", func() {
		laterHook := types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=2"}, Path: []string{"~/.demo2/bin", "~/.shared/bin"}}

		It("removes the lines of both definitions, and previews that", func() {
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			before := rc()
			Expect(before).To(And(ContainSubstring("DEMO=1"), ContainSubstring("DEMO=2"), ContainSubstring(".demo/bin")), "the reinstall itself keeps them")

			viper.Set("dry-run", true)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(out.String()).To(And(ContainSubstring("export DEMO=1"), ContainSubstring("export DEMO=2")))
			Expect(rc()).To(Equal(before))
			viper.Set("dry-run", false)

			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
			Expect(shellrc.Recorded("demo")).To(Equal(shellrc.Actions{}))
		})

		It("removes them when the first install was by a DevEx version that kept no record", func() {
			install("demo", demoHook, nil)
			Expect(shellrc.Forget("demo")).To(Succeed())
			install("demo", laterHook, nil)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
		})

		It("keeps a line another installed application declares, until that one goes too", func() {
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			other := types.InstallCommand{ShellInit: demoHook.ShellInit}
			install("other", other, nil)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(And(ContainSubstring("DEMO=1"), Not(ContainSubstring("DEMO=2")), Not(ContainSubstring(".demo/bin"))))

			install("other", types.InstallCommand{ShellInit: map[string]string{"bash": "export OTHER=1"}}, nil)
			Expect(uninstall("--app", "other")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
		})

		It("keeps a line that was in the block before the first install", func() {
			_, err := shellrc.ApplyHook(context.Background(), types.InstallCommand{ShellInit: demoHook.ShellInit})
			Expect(err).NotTo(HaveOccurred())
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(And(ContainSubstring("DEMO=1"), Not(ContainSubstring("DEMO=2")), Not(ContainSubstring(".demo/bin"))))
		})

		It("leaves them with --keep-config, and removes them after the next install", func() {
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			before := rc()
			Expect(uninstall("--app", "demo", "--keep-config")).To(Succeed())
			Expect(rc()).To(Equal(before))
			install("demo", laterHook, nil)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
		})

		It("removes them after a channel switch, which itself takes out only the old definition's", func() {
			install("demo", demoHook, nil)
			old := install("demo", laterHook, nil)
			Expect((&channelSwitchRun{settings: settings}).switchUninstallOldChannel(context.Background(), out, channelSwitchPlan{App: old, OldConfig: old.ToLegacyAppConfig()}, repo)).To(Succeed())
			Expect(rc()).To(And(ContainSubstring("DEMO=1"), Not(ContainSubstring("DEMO=2"))))
			install("demo", types.InstallCommand{ShellInit: map[string]string{"bash": "export DEMO=3"}}, nil)
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
		})

		It("lists them in an MCP uninstall plan", func(ctx SpecContext) {
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			executor := &mcpExecutor{repo: repo, settings: settings, log: out}
			targets, err := executor.PlanUninstall(ctx, []string{"demo"}, mcpserver.UninstallOptions{RemoveConfig: true})
			Expect(err).NotTo(HaveOccurred())
			Expect(targets[0].ShellEntries).To(ConsistOf("bash: export DEMO=1", "bash: export DEMO=2", "PATH: ~/.demo/bin", "PATH: ~/.demo2/bin", "PATH: ~/.shared/bin"))
		})

		It("keeps lines for an application without a definition, and removes them with that one", func() {
			install("demo", demoHook, nil)
			install("demo", laterHook, nil)
			before := rc()
			Expect(repo.AddApp("mystery-tool")).To(Succeed())
			Expect(uninstall("--app", "demo")).To(Succeed())
			Expect(rc()).To(Equal(before))
			install("mystery-tool", types.InstallCommand{ShellInit: map[string]string{"bash": "export MYSTERY=1"}}, nil)
			Expect(uninstall("--app", "mystery-tool")).To(Succeed())
			Expect(rc()).To(Equal(bashrc))
		})

		It("keeps the replaced definition when its lines can't be recorded", func() {
			install("demo", demoHook, nil)
			before, err := repo.Get("installed-app-definition:demo")
			Expect(err).NotTo(HaveOccurred())
			found, err := filepath.Glob(filepath.Join(records.Dir(home, "shell-lines"), "*.json"))
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(HaveLen(1))
			Expect(os.WriteFile(found[0], []byte("{"), 0o600)).To(Succeed())
			Expect(inventory.RegisterInstalled(context.Background(), repo, types.CrossPlatformApp{Name: "demo"}, nil)).NotTo(Succeed())
			Expect(repo.Get("installed-app-definition:demo")).To(Equal(before))
		})

		It("keeps the application when its record can't be read", func() {
			install("demo", demoHook, nil)
			found, err := filepath.Glob(filepath.Join(records.Dir(home, "shell-lines"), "*.json"))
			Expect(err).NotTo(HaveOccurred())
			Expect(found).To(HaveLen(1))
			Expect(os.WriteFile(found[0], []byte("{"), 0o600)).To(Succeed())
			Expect(uninstall("--app", "demo")).To(MatchError(ContainSubstring("tracking retained")))
			Expect(rc()).To(ContainSubstring("DEMO=1"))
		})
	})

	It("lists the startup lines in an MCP uninstall plan that removes configuration", func(ctx SpecContext) {
		install("demo", demoHook, demoFiles)
		executor := &mcpExecutor{repo: repo, settings: settings, log: out}
		targets, err := executor.PlanUninstall(ctx, []string{"demo"}, mcpserver.UninstallOptions{RemoveConfig: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(targets[0].ShellEntries).To(Equal([]string{"bash: export DEMO=1", "PATH: ~/.demo/bin", "PATH: ~/.shared/bin"}))
		targets, err = executor.PlanUninstall(ctx, []string{"demo"}, mcpserver.UninstallOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(targets[0].ShellEntries).To(BeEmpty())
	})

	DescribeTable("agrees with status on which names DevEx knows before devex init (#1463)", func(ctx SpecContext, name string, known bool) {
		Expect(settings.GetConfigDir()).NotTo(BeADirectory())
		statusSettings := settings
		statusSettings.Catalog = &catalog.Result{}
		Expect(config.LoadCatalogOffline(ctx, statusSettings)).To(Succeed())
		_, statusErr := agentapi.Status(ctx, statusSettings, repo, agentapi.StatusRequest{Names: []string{name}}, nil)
		viper.Set("dry-run", true)
		err := uninstall("--app", name)
		if known {
			Expect(statusErr).NotTo(HaveOccurred())
			Expect(err).NotTo(HaveOccurred())
			Expect(out.String()).To(ContainSubstring("Would uninstall "))
			return
		}
		var apiErr *agentapi.Error
		Expect(errors.As(statusErr, &apiErr)).To(BeTrue())
		Expect(apiErr.Category).To(Equal("not_found"))
		Expect(err).To(MatchError(ContainSubstring("not tracked by DevEx")))
	},
		Entry("a catalog application", "git", true),
		Entry("its kebab-case form", "claude-code", true),
		Entry("an unknown name", "no-such-app", false),
	)
})
