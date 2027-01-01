package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const regWriteFailedMsg = "registration write failed"

type toggleFailSetRepo struct {
	*mocks.MockRepository
	failSet bool
}

func (r *toggleFailSetRepo) Set(key, value string) error {
	if r.failSet && strings.HasPrefix(key, "installed-app-definition:") {
		return errors.New(regWriteFailedMsg)
	}
	return r.MockRepository.Set(key, value)
}

// snapshotState holds all files below home and all records.
func snapshotState(home string, repo *mocks.MockRepository) map[string]any {
	GinkgoHelper()
	tree := map[string]any{}
	root := os.DirFS(home)
	Expect(fs.WalkDir(root, ".", func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Not d.Info(): on Windows a listing can hold an old time of a folder.
		info, err := os.Lstat(filepath.Join(home, path))
		if err != nil {
			return err
		}
		var content []byte
		if info.Mode().IsRegular() {
			content, err = fs.ReadFile(root, path)
		}
		tree[path] = []any{info.Mode(), info.ModTime(), content}
		return err
	})).To(Succeed())
	all, err := repo.GetAll()
	Expect(err).NotTo(HaveOccurred())
	tree["database"] = all
	apps, err := repo.ListApps()
	Expect(err).NotTo(HaveOccurred())
	for _, app := range apps {
		tree["tracked:"+app.Name] = app
	}
	return tree
}

var _ = Describe("Removing old startup lines on reinstall", func() {
	const (
		bashrcRel   = ".bashrc"
		zshrcRel    = ".zshrc"
		userBashrc  = "# user bashrc\n"
		osLinux     = "linux"
		catUtil     = "Utilities"
		appStay     = "stay"
		appA        = "app-a"
		appB        = "app-b"
		appC        = "app-c"
		appMystery  = "mystery-tool"
		v1Line      = "export PROBE_stay=v1"
		v2Line      = "export PROBE_stay=v2"
		keepLine    = "export PROBE_stay_keep=1"
		sharedLine  = "export SHARED_LINE=1"
		setupLine   = "export SETUP_LINE=1"
		v1ZshLine   = "export PROBE_stay_zsh=v1"
		v1Dir       = "~/stay-v1"
		v2Dir       = "~/stay-v2"
		keepDir     = "~/stay-keep"
		v1DirPart   = "stay-v1"
		v2DirPart   = "stay-v2"
		keepDirPart = "stay-keep"
		removePref  = "  Remove from "
		wouldRemPre = "  Would remove from "
		cmdInstall  = "install"
		flagApp     = "--app"
		flagDryRun  = "--dry-run"
		flagFormat  = "--format"
		flagForce   = "--force"
	)

	var (
		home     string
		repo     *toggleFailSetRepo
		settings config.CrossPlatformSettings
		out      bytes.Buffer
		errOut   bytes.Buffer
	)

	readFile := func(rel string) string {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(home), rel)
		Expect(err).NotTo(HaveOccurred())
		return string(data)
	}
	bashrc := func() string { GinkgoHelper(); return readFile(bashrcRel) }
	bashrcPath := func() string { return filepath.Join(home, bashrcRel) }
	zshrcPath := func() string { return filepath.Join(home, zshrcRel) }

	scriptApp := func(name, command string, post ...types.InstallCommand) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name:        name,
			Description: "reinstall test app",
			Category:    catUtil,
			Install: []types.InstallOption{{
				Provider: "script",
				Config:   map[string]any{"options": map[string]any{"command": command, "uninstall_command": "true"}},
				Hooks:    types.Hooks{PostInstall: post},
			}},
		}
	}
	bashHook := func(line string, dirs ...string) types.InstallCommand {
		return types.InstallCommand{ShellInit: map[string]string{"bash": line}, Path: dirs}
	}

	plainInstall := func(ctx context.Context, apps ...types.CrossPlatformApp) error {
		out.Reset()
		return runPlainInstall(ctx, &out, apps, repo, settings, nil)
	}

	uninstallApps := func(args ...string) error {
		out.Reset()
		errOut.Reset()
		cmd := NewUninstallCmd(repo, settings)
		cmd.SetOut(&out)
		cmd.SetErr(&errOut)
		cmd.SetArgs(append(args, flagForce))
		return cmd.Execute()
	}

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("requires POSIX shell for script provider")
		}
		DeferCleanup(types.PinCatalogOSForTesting(osLinux))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: osLinux, Distribution: "ubuntu", Version: "24.04"}))
		viper.Reset()
		DeferCleanup(viper.Reset)

		var err error
		home, err = filepath.EvalSymlinks(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		GinkgoT().Setenv("DEVEX_DISABLE_UPDATE_CHECK", "true")
		GinkgoT().Setenv("DEVEX_PLUGIN_REGISTRY_URL", "http://127.0.0.1:1")
		Expect(os.WriteFile(bashrcPath(), []byte(userBashrc), 0o600)).To(Succeed())
		Expect(os.WriteFile(zshrcPath(), []byte(userBashrc), 0o600)).To(Succeed())

		repo = &toggleFailSetRepo{MockRepository: mocks.NewMockRepository()}
		settings = config.CrossPlatformSettings{HomeDir: home, Catalog: &catalog.Result{}}
		out.Reset()
		errOut.Reset()

		oldPrepare := prepareApplicationInstallers
		oldBatch := preparePackageBatch
		oldPlan := planTerminalInstalls
		oldAuth := authorizeApplicationInstall
		oldNative := nativeApplicationInstalled
		DeferCleanup(func() {
			prepareApplicationInstallers = oldPrepare
			preparePackageBatch = oldBatch
			planTerminalInstalls = oldPlan
			authorizeApplicationInstall = oldAuth
			nativeApplicationInstalled = oldNative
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

	Describe("installed declarative updates", func() {
		const (
			src1      = "source-one"
			src2      = "source-two"
			copyName  = "regular"
			edited    = "edited"
			deleted   = "deleted"
			matched   = "matched"
			added     = "added"
			dropped   = "dropped"
			missing   = "missing"
			original  = "mine"
			first     = "version one"
			second    = "version two"
			defKey    = "installed-app-definition:stay"
			lifecycle = "installed-app-lifecycle:stay"
		)
		write := func(name, body string) {
			GinkgoHelper()
			Expect(os.WriteFile(filepath.Join(home, name), []byte(body), 0600)).To(Succeed())
		}
		mapping := func(source, dest string) types.ConfigFile {
			return types.ConfigFile{Source: filepath.Join(home, source), Destination: "~/" + dest}
		}
		snapshot := func() map[string]any { GinkgoHelper(); return snapshotState(home, repo.MockRepository) }
		present := func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ config.CrossPlatformSettings) (tui.PackageBatch, error) {
			found := map[string]bool{}
			for _, app := range apps {
				found[app.Name] = true
			}
			return tui.PackageBatch{Preinstalled: found}, nil
		}
		definition := func() types.CrossPlatformApp {
			GinkgoHelper()
			data, err := repo.Get(defKey)
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(json.Unmarshal([]byte(data), &app)).To(Succeed())
			return app
		}
		BeforeEach(func() {
			viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
			viper.Set("non-interactive", true)
			write(src1, first)
			write(src2, second)
		})
		Describe("keeping the plan, the run and the user's files in step", func() {
			preview := func(ctx context.Context, apps ...types.CrossPlatformApp) string {
				GinkgoHelper()
				out.Reset()
				Expect(previewInstallationWithSettings(ctx, apps, repo, settings, nil, &out, nil)).To(Succeed())
				return out.String()
			}
			resolve := func(ctx context.Context, apps ...types.CrossPlatformApp) agentapi.ExecutionSnapshot {
				GinkgoHelper()
				settings.ApplicationOverrides = apps
				settings.Catalog = nil
				names := make([]string, 0, len(apps))
				for _, app := range apps {
					names = append(names, app.Name)
				}
				plan, err := (&mcpExecutor{repo: repo, settings: settings}).ResolveInstall(ctx, agentapi.PlanRequest{Names: names})
				Expect(err).NotTo(HaveOccurred())
				return plan
			}
			DescribeTable("uses the previous mapping's copy and keeps the first backup", func(ctx SpecContext, recorded bool) {
				write(copyName, original)
				app := scriptApp(appStay, "true")
				if recorded {
					app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName)}
				}
				Expect(plainInstall(ctx, app)).To(Succeed())
				app.Verify.Binary = "sh"
				app.ConfigFiles = []types.ConfigFile{mapping(src2, added), mapping(src2, copyName), mapping(src1, copyName), mapping(missing, copyName)}
				lines := preview(ctx, app)
				preparePackageBatch = present
				Expect(plainInstall(ctx, app)).To(Succeed())
				Expect(readFile(copyName)).To(Equal(first))
				Expect(strings.Count(lines, "Update ")).To(Equal(strings.Count(out.String(), "Update ")))
				Expect(definition().ConfigFiles).To(Equal(app.ConfigFiles[:3]))
				Expect(uninstallApps(flagApp, appStay)).To(Succeed())
				Expect(readFile(copyName)).To(Equal(original))
			}, Entry("new destination", false), Entry("recorded destination after append", true))
			It("does not revive shadowed hooks", func(ctx SpecContext) {
				app := scriptApp(appStay, "true", bashHook(v1Line))
				app.Hooks.PreInstall = []types.InstallCommand{{Shell: "false"}}
				app.Hooks.PostInstall = []types.InstallCommand{{Sleep: 1}}
				Expect(plainInstall(ctx, app)).To(Succeed())
				preparePackageBatch = present
				Expect(plainInstall(ctx, scriptApp(appStay, "false"))).To(Succeed())
				Expect(definition().SelectedOption().Hooks.IsEmpty()).To(BeTrue())
			})
			DescribeTable("rejects confirmed work that became a skip", func(ctx SpecContext, deleted bool) {
				app := scriptApp(appStay, "true")
				app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName)}
				Expect(plainInstall(ctx, app)).To(Succeed())
				app.Verify.Binary = "sh"
				write(src1, second)
				plan := resolve(ctx, app)
				Expect(plan.Plan.Apps[0].InstalledChanges).To(ContainElement(ContainSubstring("Update ")))
				if deleted {
					Expect(os.Remove(filepath.Join(home, copyName))).To(Succeed())
				} else {
					write(copyName, original)
				}
				before := snapshot()
				err := executeSnapshotObserved(ctx, &out, &errOut, plan, repo, nil, nil)
				Expect(err).To(MatchError(ContainSubstring(agentapi.PlanChangedMessage)))
				Expect(snapshot()).To(Equal(before))
			}, Entry("edited", false), Entry("deleted", true))
			DescribeTable("skips invisible differences without writing", func(ctx SpecContext, change string) {
				app := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
				app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName), mapping(src2, added)}
				Expect(plainInstall(ctx, app)).To(Succeed())
				app.Verify.Binary = "sh"
				switch change {
				case "drop":
					app.ConfigFiles = app.ConfigFiles[:1]
				case "order":
					app.ConfigFiles[0], app.ConfigFiles[1] = app.ConfigFiles[1], app.ConfigFiles[0]
				case "path":
					app.Install[0].Hooks.PostInstall[0].Path = []string{"$HOME/stay-v1"}
				case "inactive":
					app.Install[0].Hooks.PostInstall[0].ShellInit["zsh"] = v1ZshLine
				}
				preparePackageBatch = present
				Expect(preview(ctx, app)).To(ContainSubstring("Already installed: stay"))
				before := snapshot()
				Expect(plainInstall(ctx, app)).To(Succeed())
				Expect(out.String()).To(ContainSubstring("skipped stay"))
				Expect(snapshot()).To(Equal(before))
			}, Entry("drop", "drop"), Entry("order", "order"), Entry("path", "path"), Entry("inactive", "inactive"))
			It("cancels queued copies without warnings", func(ctx SpecContext) {
				app := scriptApp(appStay, "true")
				Expect(plainInstall(ctx, app)).To(Succeed())
				app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName)}
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				updates := applyPlainUpdates(canceled, repo, settings, []types.CrossPlatformApp{app})
				out.Reset()
				var got string
				reportInstalledUpdates(&out, updates, func(_, status string, _ error) { got = status })
				Expect(got).To(Equal("cancelled"))
				Expect(updates[0].Outcome()).To(Equal(tui.OutcomeCanceled))
				Expect(out.String()).NotTo(ContainSubstring("Warning:"))
				Expect(filepath.Join(home, copyName)).NotTo(BeAnExistingFile())
			})
			It("ignores deferred apps when confirming shared lines", func(ctx SpecContext) {
				Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(sharedLine)))).To(Succeed())
				app := scriptApp(appStay, "false")
				app.Verify.Binary = "sh"
				other := scriptApp(appB, "false", bashHook(sharedLine))
				planTerminalInstalls = func(_ context.Context, apps []types.CrossPlatformApp, _ types.Repository, _ *sdk.ExecutableManager, _ bool) tui.TerminalPlan {
					p := tui.TerminalPlan{}
					for _, a := range apps {
						if a.Name == appB {
							p.Other = []string{appB}
						} else {
							p.Ready = append(p.Ready, a)
						}
					}
					return p
				}
				plan := resolve(ctx, app, other)
				Expect(plan.Plan.Apps[0].InstalledChanges).To(ContainElement(ContainSubstring(wouldRemPre)))
				planned := []plannedInstall{{PlannedApp: plan.Plan.Apps[0]}, {PlannedApp: plan.Plan.Apps[1]}}
				Expect(describePlannedInstalls(ctx, repo, &plan, planned, newInstallDescriber(false, nil))).To(Succeed())
				Expect(planned[1].Hooks).To(ContainElement(HaveField("Line", sharedLine)))
				Expect(executeSnapshotObserved(ctx, &out, &errOut, plan, repo, nil, nil)).To(MatchError(tui.ErrPendingInstalls))
				Expect(bashrc()).To(Equal(userBashrc))
			})
			Describe("existing Docker", func() {
				var ready bool
				var app types.CrossPlatformApp
				BeforeEach(func() {
					ready = true
					DeferCleanup(installers.SetDockerDaemonPresentForTesting(func() bool { return true }))
					DeferCleanup(installers.SetDockerReadyCheckForTesting(func(context.Context) (bool, bool) { return ready, true }))
					DeferCleanup(installers.SetDockerSetupRefusalForTesting(func(context.Context) error { return nil }))
					app = scriptApp(appStay, "true", bashHook(v1Line))
				})
				It("keeps a ready daemon out of the run journal", func(ctx SpecContext) {
					Expect(plainInstall(ctx, app)).To(Succeed())
					app.Verify.Binary = "docker"
					preparePackageBatch = present
					before := snapshot()
					Expect(plainInstall(ctx, app)).To(Succeed())
					Expect(snapshot()).To(Equal(before))
				})
				It("confirms daemon repair together with changed lines", func(ctx SpecContext) {
					Expect(plainInstall(ctx, app)).To(Succeed())
					app.Verify.Binary = "docker"
					app.Install[0].Hooks.PostInstall = []types.InstallCommand{bashHook(v2Line)}
					ready = false
					lines := preview(ctx, app)
					Expect(lines).To(And(ContainSubstring("Would set up"), ContainSubstring(v2Line)))
					plan := resolve(ctx, app)
					Expect(plan.Plan.Apps[0].InstalledChanges).To(ContainElement(ContainSubstring(v2Line)))
					Expect(plan.Plan.Apps[0].Effects).To(Equal([]string{"docker_daemon_setup"}))
					Expect(plan.Plan.Apps[0].AlreadyInstalled).To(BeFalse())
					repaired := false
					preparePackageBatch = func(ctx context.Context, apps []types.CrossPlatformApp, r types.Repository, s config.CrossPlatformSettings) (tui.PackageBatch, error) {
						repaired = len(apps) == 1 && apps[0].Name == appStay
						return present(ctx, apps, r, s)
					}
					Expect(executeSnapshotObserved(ctx, &out, &errOut, plan, repo, nil, nil)).To(Succeed())
					Expect(repaired).To(BeTrue())
					Expect(bashrc()).To(ContainSubstring(v2Line))
				})
				It("includes the ready daemon when previewing shared removals", func(ctx SpecContext) {
					other := scriptApp(appB, "true", bashHook(v1Line))
					Expect(plainInstall(ctx, other)).To(Succeed())
					Expect(plainInstall(ctx, app)).To(Succeed())
					app.Verify.Binary = "docker"
					app.Install[0].Hooks = types.Hooks{}
					other.Install[0].Hooks = types.Hooks{}
					plan := resolve(ctx, other, app)
					planned := make([]plannedInstall, len(plan.Plan.Apps))
					for i, a := range plan.Plan.Apps {
						planned[i].PlannedApp = a
					}
					Expect(describePlannedInstalls(ctx, repo, &plan, planned, newInstallDescriber(false, nil))).To(Succeed())
					Expect(planned[0].Hooks).To(ContainElement(HaveField("Line", v1Line)))
				})
			})
		})
		DescribeTable("updates files and option hooks once, preserving user edits and the original installation", func(ctx SpecContext, stream bool) {
			for _, name := range []string{copyName, added} {
				write(name, original)
			}
			write(matched, first)
			oldHook := bashHook(v1Line, v1Dir)
			oldHook.Shell = "true"
			v1 := scriptApp(appStay, "true", oldHook, bashHook(keepLine))
			for _, name := range []string{copyName, edited, deleted, matched, dropped} {
				v1.ConfigFiles = append(v1.ConfigFiles, mapping(src1, name))
			}
			Expect(plainInstall(ctx, v1)).To(Succeed())
			before := definition()
			receipt, err := repo.Get(inventory.ReceiptKey(appStay))
			Expect(err).NotTo(HaveOccurred())
			write(edited, original)
			Expect(os.Remove(filepath.Join(home, deleted))).To(Succeed())
			write(bashrcRel, strings.ReplaceAll(bashrc(), keepLine+"\n", ""))
			hook := bashHook(v2Line, v2Dir)
			hook.Shell = "false"
			v2 := scriptApp(appStay, "false", hook, bashHook(keepLine))
			v2.Verify.Binary = "sh"
			v2.Description = "not installed"
			for _, name := range []string{copyName, edited, deleted, matched, added} {
				v2.Install[0].ConfigFiles = append(v2.Install[0].ConfigFiles, mapping(src2, name))
			}
			preparePackageBatch = present
			apply := func() error {
				if stream {
					return tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, []types.CrossPlatformApp{v2}, settings)
				}
				return plainInstall(ctx, v2)
			}
			Expect(apply()).To(Succeed())
			Expect(readFile(copyName)).To(Equal(second))
			Expect(readFile(added)).To(Equal(second))
			Expect(readFile(edited)).To(Equal(original))
			Expect(readFile(matched)).To(Equal(first))
			Expect(readFile(dropped)).To(Equal(first))
			Expect(filepath.Join(home, deleted)).NotTo(BeAnExistingFile())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), ContainSubstring(v2DirPart), Not(ContainSubstring(keepLine)), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))
			Expect(definition().Description).To(Equal(before.Description))
			Expect(definition().Install[0].Config).To(Equal(before.Install[0].Config))
			Expect(definition().SelectedOption().Hooks.PostInstall).To(ContainElement(HaveField("Shell", "true")))
			Expect(definition().SelectedOption().Hooks.PostInstall).NotTo(ContainElement(HaveField("Shell", "false")))
			Expect(repo.Get(inventory.ReceiptKey(appStay))).To(Equal(receipt))
			Expect(repo.Get(lifecycle)).To(Equal("complete"))
			record, err := configfiles.ReadResult(appStay)
			Expect(err).NotTo(HaveOccurred())
			Expect(record.Files).To(HaveLen(5))
			for _, name := range []string{copyName, added} {
				info, err := os.Stat(filepath.Join(home, name))
				Expect(err).NotTo(HaveOccurred())
				Expect(info.Mode().Perm()).To(Equal(fs.FileMode(0600)))
				backups, err := filepath.Glob(filepath.Join(home, name+".*.devex-bak"))
				Expect(err).NotTo(HaveOccurred())
				Expect(backups).To(HaveLen(1))
				Expect(readFile(filepath.Base(backups[0]))).To(Equal(original))
			}
			if !stream {
				Expect(out.String()).To(And(ContainSubstring("updated stay (already installed)"), ContainSubstring("installed 0 of 1 applications, updated 1"), ContainSubstring("edited: changed since DevEx copied it"), ContainSubstring("deleted: deleted since DevEx copied it"), ContainSubstring("matched: not copied by DevEx")))
			}
			after := snapshot()
			Expect(apply()).To(Succeed())
			Expect(snapshot()).To(Equal(after))
			if !stream {
				Expect(out.String()).To(And(ContainSubstring("skipped stay"), Not(ContainSubstring(", updated"))))
			}
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			for _, name := range []string{copyName, added, edited} {
				Expect(readFile(name)).To(Equal(original))
			}
			Expect(readFile(matched)).To(Equal(first))
			Expect(filepath.Join(home, dropped)).NotTo(BeAnExistingFile())
			Expect(bashrc()).To(Equal(userBashrc))
		}, Entry("plain", false), Entry("TUI", true))

		DescribeTable("adds, changes and removes aliases like shell_init lines (#849)", func(ctx SpecContext, stream bool) {
			aliases := func(pairs map[string]string) types.CrossPlatformApp {
				return scriptApp(appStay, "true", types.InstallCommand{Alias: pairs})
			}
			v1 := aliases(map[string]string{"..": "cd ..", "say": "echo 'one'", "gone": "true"})
			v2 := aliases(map[string]string{"..": "cd ..", "say": "echo 'two'", "new": "ls | wc -l"})
			apply := func(app types.CrossPlatformApp) string {
				GinkgoHelper()
				before := snapshot()
				out.Reset()
				Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, repo, settings, nil, &out, nil)).To(Succeed())
				lines := out.String()
				Expect(snapshot()).To(Equal(before), "the dry run changes nothing")
				if stream {
					Expect(tui.NewStreamingInstaller(nil, repo, ctx, settings).InstallApps(ctx, []types.CrossPlatformApp{app}, settings)).To(Succeed())
				} else {
					Expect(plainInstall(ctx, app)).To(Succeed())
				}
				return lines
			}
			block := func(lines ...string) string {
				return userBashrc + managed.Start + "\n" + managed.Comment + "\n" + strings.Join(lines, "\n") + "\n" + managed.End + "\n"
			}
			const parent, two, count = `alias ..='cd ..'`, `alias say='echo '\''two'\'''`, `alias new='ls | wc -l'`

			lines := apply(v1)
			for _, line := range []string{parent, `alias gone='true'`, `alias say='echo '\''one'\'''`} {
				Expect(lines).To(ContainSubstring("  Post-install alias: add " + line + " to " + bashrcPath() + "\n"))
			}
			Expect(bashrc()).To(Equal(block(parent, `alias gone='true'`, `alias say='echo '\''one'\'''`)))

			v1.Verify.Binary, v2.Verify.Binary = "sh", "sh"
			preparePackageBatch = present
			lines = apply(v2)
			Expect(lines).To(And(
				ContainSubstring("  Post-install alias: add "+count+" to "+bashrcPath()+"\n"),
				ContainSubstring("  Post-install alias: add "+two+" to "+bashrcPath()+"\n"),
				ContainSubstring(wouldRemPre+bashrcPath()+": alias gone='true'\n"),
				ContainSubstring(wouldRemPre+bashrcPath()+`: alias say='echo '\''one'\'''`),
				Not(ContainSubstring(parent)),
			))
			Expect(bashrc()).To(Equal(block(parent, count, two)))
			Expect(definition().SelectedOption().Hooks).To(Equal(v2.SelectedOption().Hooks))

			after := snapshot()
			lines = apply(v2)
			Expect(lines).NotTo(ContainSubstring("alias"))
			Expect(snapshot()).To(Equal(after), "a second run changes nothing")

			viper.Set("dry-run", true)
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			viper.Set("dry-run", false)
			Expect(out.String()).To(And(ContainSubstring(wouldRemPre+bashrcPath()+": "+parent), ContainSubstring(wouldRemPre+bashrcPath()+": "+two)))
			Expect(snapshot()).To(Equal(after))
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
		}, Entry("plain", false), Entry("TUI", true))

		It("retries missing sources and missing previously unrecorded files without taking over a user's copy", func(ctx SpecContext) {
			write(matched, first)
			write(added, original)
			v1 := scriptApp(appStay, "true")
			v1.ConfigFiles = []types.ConfigFile{mapping(src1, matched), mapping(missing, copyName)}
			Expect(plainInstall(ctx, v1)).To(Succeed())
			v2 := scriptApp(appStay, "false")
			v2.ConfigFiles = []types.ConfigFile{mapping(missing, matched), mapping(missing, added), mapping(src2, copyName)}
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("read source"))
			Expect(definition().ConfigFiles).To(ConsistOf(mapping(src1, matched), mapping(src2, copyName)))
			Expect(readFile(copyName)).To(Equal(second))
			write(missing, second)
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(readFile(matched)).To(Equal(first))
			Expect(readFile(added)).To(Equal(second))
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			Expect(readFile(added)).To(Equal(original))
		})

		It("keeps a machine-only app and a tracked app without a definition untouched", func(ctx SpecContext) {
			preparePackageBatch = present
			Expect(repo.AddApp(appA)).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appA, "false", bashHook(v1Line)), scriptApp(appB, "false", bashHook(v2Line)))).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
			Expect(out.String()).To(And(ContainSubstring("skipped "+appA), ContainSubstring("skipped "+appB)))
		})

		It("hands over a shared line and previews a single removal when both apps drop it", func(ctx SpecContext) {
			a, b := scriptApp(appA, "true", bashHook(sharedLine)), scriptApp(appB, "true")
			Expect(plainInstall(ctx, a, b)).To(Succeed())
			a.Install[0].Hooks, b.Install[0].Hooks = b.Install[0].Hooks, a.Install[0].Hooks
			preparePackageBatch = present
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
			preview := func() {
				GinkgoHelper()
				out.Reset()
				Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{a, b}, repo, settings, nil, &out, nil)).To(Succeed())
			}
			preview()
			Expect(out.String()).NotTo(ContainSubstring(sharedLine))
			Expect(plainInstall(ctx, a, b)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring(sharedLine))
			rec, err := shellrc.Recorded(appB)
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.Init["bash"]).To(ContainElement(sharedLine))
			b.Install[0].Hooks = types.Hooks{}
			preview()
			Expect(strings.Count(out.String(), wouldRemPre)).To(Equal(1))
			Expect(plainInstall(ctx, a, b)).To(Succeed())
			Expect(strings.Count(out.String(), removePref)).To(Equal(1))
			Expect(bashrc()).To(Equal(userBashrc))
		})

		It("previews and keeps a line that an unknown tracked app may need", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(sharedLine)))).To(Succeed())
			Expect(repo.AddApp(appMystery)).To(Succeed())
			v2 := scriptApp(appStay, "false")
			v2.Verify.Binary = "sh"
			preparePackageBatch = present
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{v2}, repo, settings, nil, &out, nil)).To(Succeed())
			keep := "  Keep in " + bashrcPath() + ", because the definition of " + appMystery + " is unavailable"
			Expect(out.String()).To(ContainSubstring(keep))
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(out.String()).To(ContainSubstring(keep))
			Expect(bashrc()).To(ContainSubstring(sharedLine))
		})

		It("skips an unchanged app that the policy denies, and fails only when it has something to change", func(ctx SpecContext) {
			app := scriptApp(appStay, "true", bashHook(v1Line))
			Expect(plainInstall(ctx, app, scriptApp(appB, "true"))).To(Succeed())
			systemPolicy := security.SystemOrgPolicyPath
			DeferCleanup(func() { security.SystemOrgPolicyPath = systemPolicy })
			security.SystemOrgPolicyPath = filepath.Join(home, "policy.yaml")
			write("policy.yaml", "version: \"1\"\napplications:\n  deny: ["+appStay+"]\n")
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
			Expect(plainInstall(ctx, app, scriptApp(appB, "true"))).To(Succeed())
			Expect(out.String()).To(ContainSubstring("skipped stay"))

			before := bashrc()
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(v2Line)))).NotTo(Succeed())
			Expect(out.String()).To(ContainSubstring("failed stay"))
			Expect(bashrc()).To(Equal(before))
		})

		It("keeps edits quiet until the recorded source changes and applies newly eligible markers", func(ctx SpecContext) {
			app := scriptApp(appStay, "true")
			app.ConfigFiles = []types.ConfigFile{mapping(src1, edited), mapping(src1, deleted)}
			Expect(plainInstall(ctx, app)).To(Succeed())
			write(edited, original)
			Expect(os.Remove(filepath.Join(home, deleted))).To(Succeed())
			pending := mapping(src2, added)
			pending.RequiresAny = []string{"~/marker"}
			app.ConfigFiles = append(app.ConfigFiles, pending)
			preparePackageBatch = present
			Expect(plainInstall(ctx, app)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring("Keep "))
			Expect(readFile(edited)).To(Equal(original))
			Expect(filepath.Join(home, deleted)).NotTo(BeAnExistingFile())
			Expect(filepath.Join(home, added)).NotTo(BeAnExistingFile())
			write("marker", "yes")
			Expect(plainInstall(ctx, app)).To(Succeed())
			Expect(readFile(added)).To(Equal(second))
		})

		It("rejects unsafe destinations without replacing directories, links or records", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true"))).To(Succeed())
			write(edited, original)
			Expect(os.Symlink(edited, filepath.Join(home, copyName))).To(Succeed())
			Expect(os.Mkdir(filepath.Join(home, added), 0700)).To(Succeed())
			v2 := scriptApp(appStay, "false")
			for _, dest := range []string{added, copyName, ".config/devex/danger", "../escape"} {
				v2.ConfigFiles = append(v2.ConfigFiles, mapping(src2, dest))
			}
			preparePackageBatch = present
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(strings.Count(out.String(), "Warning: ")).To(Equal(4))
			Expect(readFile(edited)).To(Equal(original))
			Expect(filepath.Join(home, added)).To(BeADirectory())
			Expect(definition().ConfigFiles).To(BeEmpty())
		})

		It("does not change a running lifecycle or the definition of a different channel", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(v1Line)))).To(Succeed())
			preparePackageBatch = present
			v2 := scriptApp(appStay, "false", bashHook(v2Line))
			Expect(tui.RecordLifecycle(repo, appStay, false)).To(Succeed())
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(bashrc()).NotTo(ContainSubstring(v2Line))
			Expect(tui.RecordLifecycle(repo, appStay, true)).To(Succeed())
			v2.Install[0].ID = "other"
			Expect(runPlainInstallObserved(ctx, &out, []types.CrossPlatformApp{v2}, repo, settings, nil, nil, false)).NotTo(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v1Line), Not(ContainSubstring(v2Line))))
		})

		It("continues after a startup file fails and retries from the saved definition", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(v1Line)), scriptApp(appB, "true"))).To(Succeed())
			good := bashrc()
			write(bashrcRel, strings.ReplaceAll(good, managed.End, ""))
			changed := scriptApp(appStay, "false", bashHook(v2Line))
			other := scriptApp(appB, "false")
			other.ConfigFiles = []types.ConfigFile{mapping(src2, added)}
			preparePackageBatch = present
			Expect(plainInstall(ctx, changed, other)).NotTo(Succeed())
			Expect(readFile(added)).To(Equal(second))
			Expect(definition().SelectedOption().Hooks.PostInstall[0].ShellInit["bash"]).To(Equal(v1Line))
			write(bashrcRel, good)
			Expect(plainInstall(ctx, changed)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})
		It("adds a line that another app failed to add in the same run", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appA, "true"), scriptApp(appB, "true"))).To(Succeed())
			Expect(records.Save(home, records.Dir(home, "shell-lines"), appA, "damaged")).To(Succeed())
			preparePackageBatch = present
			Expect(plainInstall(ctx, scriptApp(appA, "false", bashHook(sharedLine)), scriptApp(appB, "false", bashHook(sharedLine)))).NotTo(Succeed())
			Expect(out.String()).To(And(ContainSubstring("failed app-a"), ContainSubstring("updated app-b")))
			Expect(bashrc()).To(ContainSubstring(sharedLine))
		})
		It("saves the mapping of a copy on retry when the first save failed", func(ctx SpecContext) {
			app := scriptApp(appStay, "true")
			app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName)}
			Expect(plainInstall(ctx, app)).To(Succeed())
			app.ConfigFiles = []types.ConfigFile{mapping(src2, copyName)}
			app.Verify.Binary = "sh"
			preparePackageBatch = present
			repo.failSet = true
			Expect(plainInstall(ctx, app)).To(MatchError(ContainSubstring(regWriteFailedMsg)))
			Expect(readFile(copyName)).To(Equal(second))
			Expect(definition().ConfigFiles).To(ConsistOf(mapping(src1, copyName)))
			repo.failSet = false
			Expect(plainInstall(ctx, app)).To(Succeed())
			Expect(definition().ConfigFiles).To(ConsistOf(mapping(src2, copyName)))
			after := snapshot()
			Expect(plainInstall(ctx, app)).To(Succeed())
			Expect(snapshot()).To(Equal(after))
		})
		It("pins an MCP update through execution, including app-level startup declarations", func(ctx SpecContext) {
			app := scriptApp(appStay, "true")
			app.ConfigFiles = []types.ConfigFile{mapping(src1, copyName)}
			app.Hooks.PreInstall = []types.InstallCommand{bashHook(v1Line)}
			Expect(plainInstall(ctx, app)).To(Succeed())
			previous := initializeMCPPlugins
			DeferCleanup(func() { initializeMCPPlugins = previous })
			initializeMCPPlugins = func(context.Context) (*bootstrap.PluginBootstrap, error) { return &bootstrap.PluginBootstrap{}, nil }
			app.ConfigFiles = []types.ConfigFile{mapping(src2, copyName)}
			app.Hooks.PreInstall = []types.InstallCommand{bashHook(v2Line)}
			app.Verify.Binary = "sh"
			settings.ApplicationOverrides = []types.CrossPlatformApp{app}
			settings.Catalog = nil
			executor := &mcpExecutor{repo: repo, settings: settings, log: &out}
			plan, err := executor.ResolveInstall(ctx, agentapi.PlanRequest{Names: []string{appStay}})
			Expect(err).NotTo(HaveOccurred())
			data, err := json.Marshal(plan.Plan)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).To(And(ContainSubstring(`"already_installed":true`), ContainSubstring("Pre-install shell_init"), ContainSubstring(wouldRemPre), ContainSubstring("Update ")))
			write(src2, "different")
			outcomes, err := executor.Install(ctx, plan)
			Expect(err).To(MatchError(ContainSubstring(agentapi.PlanChangedMessage)))
			Expect(outcomes[0].Status).To(Equal("failed"))
			Expect(readFile(copyName)).To(Equal(first))
			Expect(bashrc()).To(ContainSubstring(v1Line))
			write(src2, second)
			outcomes, err = executor.Install(ctx, plan)
			Expect(err).NotTo(HaveOccurred())
			Expect(outcomes[0].Status).To(Equal("installed"))
			Expect(readFile(copyName)).To(Equal(second))
			Expect(definition().Hooks.PreInstall[0].ShellInit["bash"]).To(Equal(v2Line))
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})

		It("applies terminal-present changes, reports a failed save and retries it", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(v1Line)))).To(Succeed())
			planTerminalInstalls = func(context.Context, []types.CrossPlatformApp, types.Repository, *sdk.ExecutableManager, bool) tui.TerminalPlan {
				return tui.TerminalPlan{Present: []string{appStay}}
			}
			v2 := scriptApp(appStay, "false", bashHook(v2Line))
			repo.failSet = true
			Expect(plainInstall(ctx, v2)).To(MatchError(ContainSubstring(regWriteFailedMsg)))
			Expect(definition().SelectedOption().Hooks.PostInstall[0].ShellInit["bash"]).To(Equal(v1Line))
			repo.failSet = false
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
			// The first attempt wrote the lines. The retry only commits the definition.
			Expect(out.String()).To(ContainSubstring("skipped stay"))
			Expect(definition().SelectedOption().Hooks.PostInstall[0].ShellInit["bash"]).To(Equal(v2Line))
		})
	})
	Describe("plain install lifecycle (items 1 and 2)", func() {
		It("removes old shell_init and PATH lines across shells, keeps shared and non-recorded lines, and keeps the record", func(ctx SpecContext) {
			outsideLine := "export USER_OUTSIDE=1\n"
			Expect(os.WriteFile(bashrcPath(), []byte(userBashrc+outsideLine), 0o600)).To(Succeed())
			_, err := managed.Merge(bashrcPath(), []string{setupLine})
			Expect(err).NotTo(HaveOccurred())

			v1 := scriptApp(appStay, "true", types.InstallCommand{
				ShellInit: map[string]string{"bash": v1Line, "zsh": v1ZshLine},
				Path:      []string{v1Dir, keepDir},
			}, bashHook(keepLine), bashHook(setupLine))
			Expect(plainInstall(shellrc.WithShell(ctx, "zsh"), v1)).To(Succeed())
			Expect(plainInstall(shellrc.WithShell(ctx, "bash"), v1)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v1DirPart), ContainSubstring(keepLine), ContainSubstring(keepDirPart)))
			Expect(readFile(zshrcRel)).To(ContainSubstring(v1ZshLine))

			v2 := scriptApp(appStay, "true", bashHook(v2Line, v2Dir, keepDir), bashHook(keepLine))
			Expect(plainInstall(shellrc.WithShell(ctx, "bash"), v2)).To(Succeed())

			content := bashrc()
			Expect(content).To(HavePrefix(userBashrc + outsideLine))
			Expect(content).To(And(
				ContainSubstring(setupLine),
				ContainSubstring(keepLine),
				ContainSubstring(keepDirPart),
				ContainSubstring(v2Line),
				ContainSubstring(v2DirPart),
				Not(ContainSubstring(v1Line)),
				Not(ContainSubstring(v1DirPart)),
			))
			Expect(strings.Index(content, keepLine)).To(BeNumerically("<", strings.Index(content, v2Line)), "shared line is not removed and re-added")
			Expect(readFile(zshrcRel)).To(And(ContainSubstring(keepDirPart), Not(ContainSubstring(v1ZshLine)), Not(ContainSubstring(v1DirPart))))

			Expect(out.String()).To(ContainSubstring(removePref + bashrcPath() + ": " + v1Line))
			Expect(out.String()).To(ContainSubstring(removePref + zshrcPath() + ": " + v1ZshLine))

			rec, err := shellrc.Recorded(appStay)
			Expect(err).NotTo(HaveOccurred())
			Expect(rec.Init["bash"]).To(ContainElements(v1Line, keepLine, v2Line))
			Expect(rec.Dirs).To(ContainElements(v1Dir, keepDir, v2Dir))
		})

		It("removes old lines from a pre-record legacy install when reinstalled with v2", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
			Expect(plainInstall(ctx, v1)).To(Succeed())
			Expect(shellrc.Forget(appStay)).To(Succeed())

			v2 := scriptApp(appStay, "true", bashHook(v2Line))
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))
		})

		It("keeps lines shared with another tracked app, hands them over, and keeps lines when another app's definition is unavailable", func(ctx SpecContext) {
			sharedHook := bashHook(sharedLine)
			Expect(plainInstall(ctx, scriptApp(appA, "true", sharedHook))).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appB, "true", sharedHook))).To(Succeed())

			Expect(plainInstall(ctx, scriptApp(appA, "true"))).To(Succeed())
			Expect(bashrc()).To(ContainSubstring(sharedLine))
			recB, err := shellrc.Recorded(appB)
			Expect(err).NotTo(HaveOccurred())
			Expect(recB.Init["bash"]).To(Equal([]string{sharedLine}))

			Expect(repo.AddApp(appMystery)).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appB, "true"))).To(Succeed())
			Expect(bashrc()).To(ContainSubstring(sharedLine))
			Expect(out.String()).To(ContainSubstring(
				"  Keep in " + bashrcPath() + ", because the definition of " + appMystery + " is unavailable and it may need this line: " + sharedLine,
			))
		})

		It("leaves old lines intact when install or registration fails, and removes them on retry", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line))
			Expect(plainInstall(ctx, v1)).To(Succeed())

			Expect(plainInstall(ctx, scriptApp(appStay, "false", bashHook(v2Line)))).NotTo(Succeed())
			Expect(bashrc()).To(ContainSubstring(v1Line))

			repo.failSet = true
			v2 := scriptApp(appStay, "true", bashHook(v2Line))
			Expect(plainInstall(ctx, v2)).To(MatchError(ContainSubstring(regWriteFailedMsg)))
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v2Line)))

			repo.failSet = false
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})

		It("warns without failing the install when removing old lines fails, and later uninstall cleans up", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line))
			Expect(plainInstall(ctx, v1)).To(Succeed())

			damaged := strings.ReplaceAll(bashrc(), managed.End+"\n", "")
			Expect(os.WriteFile(bashrcPath(), []byte(damaged), 0o600)).To(Succeed())

			v2 := scriptApp(appStay, "true")
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(out.String()).To(And(
				ContainSubstring("installed "+appStay),
				ContainSubstring("Warning: could not remove old startup lines"),
			))
			Expect(bashrc()).To(ContainSubstring(v1Line))

			Expect(os.WriteFile(bashrcPath(), []byte(damaged+managed.End+"\n"), 0o600)).To(Succeed())
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
		})

		It("redacts credentials in dry run, JSON plan, and real removal output", func(ctx SpecContext) {
			const secret = "review-dummy-credential"
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook("export DEMO_TOKEN="+secret)))).To(Succeed())

			app := scriptApp(appA, "true")
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{app}, repo, settings, nil, &out, nil)).To(Succeed())
			preview := out.String()
			byApp, warnings := tui.PreviewOldStartupLines(ctx, repo, settings, []types.CrossPlatformApp{app}, nil, nil)
			Expect(warnings).To(BeEmpty())
			encoded, err := json.Marshal(byApp[appA])
			Expect(err).NotTo(HaveOccurred())

			Expect(plainInstall(ctx, app)).To(Succeed())
			Expect(bashrc()).NotTo(ContainSubstring(secret))
			Expect([]string{preview, string(encoded), out.String()}).NotTo(ContainElement(ContainSubstring(secret)))
			Expect(preview).To(ContainSubstring("export DEMO_TOKEN=[REDACTED]"))
			Expect(out.String()).To(ContainSubstring("export DEMO_TOKEN=[REDACTED]"))
		})

		It("still cleans up already-registered apps when the run is cancelled mid-way", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line))
			Expect(plainInstall(ctx, v1)).To(Succeed())

			runCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			Expect(runPlainInstallObserved(runCtx, &out, []types.CrossPlatformApp{
				scriptApp(appStay, "true", bashHook(v2Line)),
				scriptApp(appB, "true"),
			}, repo, settings, nil, func(app, _ string, _ error) {
				if app == appStay {
					cancel()
				}
			}, true)).To(MatchError(context.Canceled))
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})
	})

	Describe("other install paths and rollback (item 2)", func() {
		It("removes old startup lines after rollback-on-failure batch registration succeeds, and keeps them on failure", func(ctx SpecContext) {
			oldPath := viper.Get(state.DBPathConfigKey)
			DeferCleanup(func() { viper.Set(state.DBPathConfigKey, oldPath) })
			viper.Set(state.DBPathConfigKey, filepath.Join(GinkgoT().TempDir(), "state.db"))

			v1 := scriptApp(appStay, "true", bashHook(v1Line))
			Expect(plainInstall(ctx, v1)).To(Succeed())

			repo.failSet = true
			v2 := scriptApp(appStay, "true", bashHook(v2Line))
			var batchOut bytes.Buffer
			Expect(runRollbackBatch(ctx, &batchOut, []types.CrossPlatformApp{v2}, repo, settings, nil)).To(MatchError(ContainSubstring(regWriteFailedMsg)))
			Expect(bashrc()).To(ContainSubstring(v1Line))

			repo.failSet = false
			batchOut.Reset()
			Expect(runRollbackBatch(ctx, &batchOut, []types.CrossPlatformApp{v2}, repo, settings, nil)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
			Expect(batchOut.String()).To(ContainSubstring(removePref + bashrcPath() + ": " + v1Line))
		})

		It("removes old startup lines when devex upgrade installs a new hook-driven definition", func(ctx SpecContext) {
			binDir := testhost.TempDir(GinkgoT())
			binPath := testhelper.Executable(binDir, "hook-tool")
			exe, err := os.Executable()
			Expect(err).NotTo(HaveOccurred())
			testhost.Symlink(GinkgoT(), exe, binPath)

			hookApp := func(ver, line string) types.CrossPlatformApp {
				return types.CrossPlatformApp{
					Name: "HookTool", Category: catUtil, Default: true,
					Install: []types.InstallOption{{
						Provider: "curlpipe", Platforms: []string{osLinux}, Scope: "user",
						Hooks:  types.Hooks{PostInstall: []types.InstallCommand{{Scope: "user", ShellInit: map[string]string{"bash": line}}}},
						Config: map[string]any{"installed_binary": binPath, "options": map[string]any{"version": ver}},
					}},
				}
			}

			v1 := hookApp("1.0", v1Line)
			Expect(shellrc.InstallHook(ctx, v1.Name, types.InstallCommand{ShellInit: map[string]string{"bash": v1Line}})).To(Succeed())
			Expect(inventory.RegisterInstalled(ctx, repo, v1, nil)).To(Succeed())
			Expect(bashrc()).To(ContainSubstring(v1Line))

			v2 := hookApp("2.0", v2Line)
			upgradeSettings := config.CrossPlatformSettings{
				HomeDir:  home,
				Terminal: config.TerminalApplicationsConfig{Utilities: []types.CrossPlatformApp{v2}},
			}
			cmd := newPackageMaintenanceCmdWithRepo("upgrade", repo, upgradeSettings, nil)
			out.Reset()
			errOut.Reset()
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{v2.Name})
			Expect(cmd.Execute()).To(Succeed(), errOut.String())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
			Expect(out.String()).To(ContainSubstring(removePref + bashrcPath() + ": " + v1Line))
		})

		It("keeps devex rollback ending with the backup's startup lines", func(ctx SpecContext) {
			app := types.CrossPlatformApp{
				Name: appStay, Category: catUtil,
				Hooks: types.Hooks{PostInstall: []types.InstallCommand{bashHook(v1Line, v1Dir)}},
				Install: []types.InstallOption{{
					Provider: "apt", Config: map[string]any{"packages": []string{appStay}, "options": map[string]any{"uninstall_command": appStay}},
				}},
			}
			DeferCleanup(SetUninstallInstallerForTest(func(context.Context, string) types.BaseInstaller { return &channelTestInstaller{} }))
			Expect(shellrc.InstallHook(ctx, app.Name, types.InstallCommand{ShellInit: map[string]string{"bash": v1Line}, Path: []string{v1Dir}})).To(Succeed())
			Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
			Expect(uninstallApps(flagApp, appStay, "--backup")).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))

			installers.EnableTestMode()
			DeferCleanup(installers.DisableTestMode)
			cmd := NewRollbackCmd(repo, settings)
			out.Reset()
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs([]string{flagApp, appStay, "--restore-config", flagForce})
			Expect(cmd.Execute()).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v1DirPart)))
		})
	})

	Describe("dry run, shared lines across a run, JSON plan, and --expect-plan (item 3)", func() {
		writeConfig := func(yamlText string) string {
			GinkgoHelper()
			cfgPath := filepath.Join(GinkgoT().TempDir(), "config.yaml")
			Expect(os.WriteFile(cfgPath, []byte(yamlText), 0o600)).To(Succeed())
			return cfgPath
		}

		runCLI := func(cfgPath string, args ...string) error {
			out.Reset()
			errOut.Reset()
			viper.Reset()
			cmd := newRootCmd("test", repo, config.CrossPlatformSettings{HomeDir: home}, rootOptions{})
			cmd.SetOut(&out)
			cmd.SetErr(&errOut)
			cmd.SetArgs(append(args, "--non-interactive", "--config", cfgPath))
			return cmd.Execute()
		}

		It("confirms installed declarative updates by name and binds source content, destination state and startup lines", func(ctx SpecContext) {
			source := filepath.Join(home, "input")
			dest := filepath.Join(home, "output")
			write := func(content string) {
				GinkgoHelper()
				Expect(os.WriteFile(source, []byte(content), 0600)).To(Succeed())
			}
			write("first")
			app := scriptApp(appStay, "true", bashHook(v1Line))
			app.ConfigFiles = []types.ConfigFile{{Source: source, Destination: dest}}
			Expect(plainInstall(ctx, app)).To(Succeed())
			write("second")
			preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
				return tui.PackageBatch{Preinstalled: map[string]bool{appStay: true}}, nil
			}
			cfg := writeConfig(`applications:
  - name: stay
    category: Utilities
    description: updated
    verify: {binary: sh}
    install:
      - provider: script
        script: {options: {command: "false"}}
    config_files: [{source: ~/input, destination: ~/output}]
    hooks: {post_install: [{shell_init: {bash: export PROBE_stay=v2}}]}
`)
			digest := func() string {
				GinkgoHelper()
				Expect(runCLI(cfg, cmdInstall, flagDryRun, flagFormat, "json", appStay)).To(Succeed(), errOut.String())
				var plan struct {
					Digest string `json:"digest"`
					Apps   []struct {
						Installed bool     `json:"already_installed"`
						Changes   []string `json:"installed_changes"`
					} `json:"apps"`
				}
				Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed(), out.String())
				Expect(plan.Apps).To(HaveLen(1))
				Expect(plan.Apps[0].Installed).To(BeTrue())
				Expect(strings.Join(plan.Apps[0].Changes, "\n")).To(And(ContainSubstring(v2Line), ContainSubstring(wouldRemPre), ContainSubstring(dest)))
				return plan.Digest
			}
			approved := digest()
			Expect(digest()).To(Equal(approved))
			write("third")
			Expect(digest()).NotTo(Equal(approved))
			Expect(runCLI(cfg, cmdInstall, "--expect-plan", approved, appStay)).To(MatchError(ContainSubstring(agentapi.PlanChangedMessage)))
			write("second")
			Expect(os.WriteFile(dest, []byte("edited"), 0600)).To(Succeed())
			Expect(digest()).NotTo(Equal(approved))
			Expect(os.WriteFile(dest, []byte("first"), 0600)).To(Succeed())
			Expect(runCLI(cfg, cmdInstall, "--expect-plan", approved, appStay)).To(Succeed(), out.String())
			Expect(readFile("output")).To(Equal("second"))
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})
		It("lists Would remove in table dry run and shell_remove in JSON plan, with a stable --expect-plan digest", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
			Expect(plainInstall(ctx, v1)).To(Succeed())
			before := bashrc()

			cfgV2 := writeConfig(`applications:
  - name: stay
    description: probe
    category: Utilities
    hooks:
      post_install:
        - shell_init: {bash: export PROBE_stay=v2}
          path: [~/stay-v2]
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
`)
			Expect(runCLI(cfgV2, cmdInstall, flagDryRun, appStay)).To(Succeed())
			text := out.String()
			Expect(text).To(ContainSubstring(wouldRemPre + bashrcPath() + ": " + v1Line))
			Expect(strings.Index(text, "Would install "+appStay)).To(BeNumerically("<", strings.Index(text, wouldRemPre+bashrcPath()+": "+v1Line)))
			Expect(bashrc()).To(Equal(before))

			Expect(runCLI(cfgV2, cmdInstall, flagDryRun, flagFormat, "json", appStay)).To(Succeed())
			var plan struct {
				Apps   []plannedInstall `json:"apps"`
				Digest string           `json:"digest"`
			}
			Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed(), out.String())
			Expect(plan.Digest).To(HavePrefix("sha256:"))
			Expect(plan.Apps).To(HaveLen(1))
			Expect(plan.Apps[0].Hooks).To(ContainElement(tui.HookStep{
				Stage:  "post_install",
				Action: "shell_remove",
				Scope:  "user",
				Line:   v1Line,
				File:   bashrcPath(),
			}))
			Expect(bashrc()).To(Equal(before))

			Expect(runCLI(cfgV2, cmdInstall, "--expect-plan", plan.Digest, appStay)).To(Succeed(), errOut.String())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), ContainSubstring(v2DirPart), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))
		})

		DescribeTable("keeps a shared line in place without churn when A drops it and C declares it", func(ctx SpecContext, cFirst bool, concurrency int) {
			sharedHook := bashHook(sharedLine)
			Expect(plainInstall(ctx, scriptApp(appA, "true", sharedHook))).To(Succeed())

			apps := []types.CrossPlatformApp{
				scriptApp(appA, "true", bashHook(v2Line)),
				scriptApp(appC, "true", sharedHook),
			}
			if cFirst {
				apps[0], apps[1] = apps[1], apps[0]
			}
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, apps, repo, settings, nil, &out, nil)).To(Succeed())
			preview := out.String()

			viper.Set("install-concurrency", concurrency)
			Expect(plainInstall(ctx, apps...)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(sharedLine), ContainSubstring(v2Line)))
			Expect([]string{preview, out.String()}).NotTo(ContainElement(ContainSubstring(bashrcPath() + ": " + sharedLine)))

			recC, err := shellrc.Recorded(appC)
			Expect(err).NotTo(HaveOccurred())
			Expect(recC.Init["bash"]).To(Equal([]string{sharedLine}))
		},
			Entry("A before C, concurrency 1", false, 1),
			Entry("C before A, concurrency 1", true, 1),
			Entry("A before C, concurrency 4", false, 4),
			Entry("C before A, concurrency 4", true, 4),
		)

		It("removes the shared line when A drops it and C fails to install, and removes once when A and B both drop it", func(ctx SpecContext) {
			sharedHook := bashHook(sharedLine)
			Expect(plainInstall(ctx, scriptApp(appA, "true", sharedHook), scriptApp(appB, "true", sharedHook))).To(Succeed())
			before := bashrc()

			// Only A drops: neither dry run nor real run removes it.
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{
				scriptApp(appA, "true"),
				scriptApp(appB, "true", sharedHook),
			}, repo, settings, nil, &out, nil)).To(Succeed())
			Expect(out.String()).NotTo(ContainSubstring(wouldRemPre))

			// Both A and B drop: dry run lists it once, real run removes it once.
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{
				scriptApp(appA, "true"),
				scriptApp(appB, "true"),
			}, repo, settings, nil, &out, nil)).To(Succeed())
			Expect(strings.Count(out.String(), wouldRemPre+bashrcPath()+": "+sharedLine)).To(Equal(1))
			Expect(bashrc()).To(Equal(before))

			Expect(plainInstall(ctx, scriptApp(appA, "true"), scriptApp(appB, "true"))).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
			Expect(strings.Count(out.String(), removePref+bashrcPath()+": "+sharedLine)).To(Equal(1))

			// A drops sharedLine while C (declaring sharedLine) fails to install: sharedLine is removed.
			Expect(plainInstall(ctx, scriptApp(appA, "true", sharedHook))).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(v2Line)), scriptApp(appC, "false", sharedHook))).NotTo(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(sharedLine))))
		})

		It("omits removals for skipped or unknown apps, handles damaged blocks in JSON plans as warnings, and lists shared JSON removals once", func(ctx SpecContext) {
			sharedHook := bashHook(sharedLine)
			Expect(plainInstall(ctx, scriptApp(appA, "true", sharedHook), scriptApp(appB, "true", sharedHook))).To(Succeed())

			// Pre-record legacy install: JSON plan lists removal once on app-a (whose record holds it).
			Expect(shellrc.Forget(appA)).To(Succeed())
			cfgBothDrop := writeConfig(`applications:
  - name: app-a
    description: a
    category: Utilities
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
  - name: app-b
    description: b
    category: Utilities
    install:
      - provider: script
        platforms: [linux]
        script: {options: {command: "true", uninstall_command: "true"}}
`)
			Expect(runCLI(cfgBothDrop, cmdInstall, flagDryRun, flagFormat, "json", appA, appB)).To(Succeed())
			var plan struct {
				Apps []plannedInstall `json:"apps"`
			}
			Expect(json.Unmarshal(out.Bytes(), &plan)).To(Succeed(), out.String())
			removeCount := 0
			for _, app := range plan.Apps {
				for _, step := range app.Hooks {
					if step.Action == "shell_remove" && step.Line == sharedLine {
						removeCount++
						Expect(app.Name).To(Equal(appA))
					}
				}
			}
			Expect(removeCount).To(Equal(1))

			// Unknown tracked app: table dry run prints Keep in; JSON plan lists no removal.
			Expect(repo.AddApp(appMystery)).To(Succeed())
			Expect(runCLI(cfgBothDrop, cmdInstall, flagDryRun, appA, appB)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("  Keep in " + bashrcPath() + ", because the definition of " + appMystery + " is unavailable"))
			Expect(out.String()).NotTo(ContainSubstring(wouldRemPre))

			Expect(runCLI(cfgBothDrop, cmdInstall, flagDryRun, flagFormat, "json", appA, appB)).To(Succeed())
			var keptPlan struct {
				Apps []plannedInstall `json:"apps"`
			}
			Expect(json.Unmarshal(out.Bytes(), &keptPlan)).To(Succeed(), out.String())
			for _, app := range keptPlan.Apps {
				Expect(app.Hooks).To(BeEmpty())
			}

			// Damaged DevEx block: JSON plan succeeds with a warning rather than failing.
			Expect(repo.DeleteApp(appMystery)).To(Succeed())
			damaged := strings.ReplaceAll(bashrc(), managed.End+"\n", "")
			Expect(os.WriteFile(bashrcPath(), []byte(damaged), 0o600)).To(Succeed())
			Expect(runCLI(cfgBothDrop, cmdInstall, flagDryRun, flagFormat, "json", appA, appB)).To(Succeed())
			var warnPlan struct {
				Warnings []string `json:"warnings"`
			}
			Expect(json.Unmarshal(out.Bytes(), &warnPlan)).To(Succeed(), out.String())
			Expect(warnPlan.Warnings).To(ContainElement(ContainSubstring("Warning: old startup lines of " + appA + " could not be previewed")))

			// Skipped already-installed app never lists Would remove.
			Expect(os.WriteFile(bashrcPath(), []byte(damaged+managed.End+"\n"), 0o600)).To(Succeed())
			nativeApplicationInstalled = func(context.Context, types.CrossPlatformApp) (bool, error) { return true, nil }
			out.Reset()
			Expect(previewInstallationWithSettings(ctx, []types.CrossPlatformApp{scriptApp(appA, "true")}, repo, settings, nil, &out, nil)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Already installed: " + appA))
			Expect(out.String()).NotTo(ContainSubstring(wouldRemPre))
		})
	})

	Describe("record retention, setup undo, later app B, MCP plan, and status (items 4 and 5)", func() {
		DescribeTable("leaves nothing after v1 setup -> v2 setup -> devex undo -> devex uninstall (item 4)", func(ctx SpecContext, installed bool) {
			runSetup := func(app types.CrossPlatformApp) {
				GinkgoHelper()
				viper.Reset()
				viper.Set(state.DBPathConfigKey, filepath.Join(home, "state.db"))
				viper.Set("offline", true)
				viper.Set("setup.shell", "bash")
				viper.Set("applications", []any{app.Name})
				cmd := NewSetupCmd(repo, config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{app}})
				out.Reset()
				cmd.SetOut(&out)
				cmd.SetErr(&errOut)
				cmd.SetArgs([]string{"--non-interactive"})
				var err error
				sdktest.CaptureStdout(GinkgoT(), func() { err = cmd.Execute() })
				Expect(err).NotTo(HaveOccurred())
			}

			runSetup(scriptApp(appStay, "true", bashHook(v1Line, v1Dir)))
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v1DirPart)))

			if installed {
				preparePackageBatch = func(context.Context, []types.CrossPlatformApp, types.Repository, config.CrossPlatformSettings) (tui.PackageBatch, error) {
					return tui.PackageBatch{Preinstalled: map[string]bool{appStay: true}}, nil
				}
			}
			runSetup(scriptApp(appStay, "true", bashHook(v2Line, v2Dir)))
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))

			undoCmd := NewUndoCmd(repo, config.CrossPlatformSettings{HomeDir: home})
			out.Reset()
			undoCmd.SetOut(&out)
			undoCmd.SetErr(&errOut)
			undoCmd.SetArgs([]string{flagForce})
			var undoErr error
			sdktest.CaptureStdout(GinkgoT(), func() { undoErr = undoCmd.Execute() })
			Expect(undoErr).NotTo(HaveOccurred())
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(v1DirPart), Not(ContainSubstring(v2Line))))

			viper.Reset()
			Expect(uninstallApps(flagApp, appStay)).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
		}, Entry("reinstall", false), Entry("installed declarative updates", true))

		It("does not let uninstall of A remove a line kept in A's record that B added later and still declares (item 4)", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(sharedLine)))).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(v2Line)))).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(sharedLine))))
			recA, err := shellrc.Recorded(appA)
			Expect(err).NotTo(HaveOccurred())
			Expect(recA.Init["bash"]).To(ContainElement(sharedLine))

			Expect(plainInstall(ctx, scriptApp(appB, "true", bashHook(sharedLine)))).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), ContainSubstring(sharedLine)))

			Expect(uninstallApps(flagApp, appA)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(sharedLine), Not(ContainSubstring(v2Line))))

			Expect(uninstallApps(flagApp, appB)).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
		})

		It("keeps an MCP plan valid when its first uninstall hands a shared line over", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(sharedLine)), scriptApp(appB, "true", bashHook(sharedLine)))).To(Succeed())
			executor := &mcpExecutor{repo: repo, settings: settings}
			options := mcpserver.UninstallOptions{RemoveConfig: true}
			targets, err := executor.PlanUninstall(ctx, []string{appA, appB}, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(targets).To(HaveLen(2))

			Expect(uninstallApps(flagApp, appA)).To(Succeed())
			Expect(bashrc()).To(ContainSubstring(sharedLine))
			again, err := executor.PlanUninstall(ctx, []string{appB}, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(targets[1:]))
		})

		It("keeps an MCP plan valid when its first uninstall takes out a line of the second one's history", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(sharedLine)), scriptApp(appB, "true", bashHook(sharedLine)))).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(v2Line)))).To(Succeed())
			executor := &mcpExecutor{repo: repo, settings: settings}
			options := mcpserver.UninstallOptions{RemoveConfig: true}
			targets, err := executor.PlanUninstall(ctx, []string{appB, appA}, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(targets).To(HaveLen(2))

			Expect(uninstallApps(flagApp, appB)).To(Succeed())
			Expect(bashrc()).NotTo(ContainSubstring(sharedLine))
			again, err := executor.PlanUninstall(ctx, []string{appA}, options)
			Expect(err).NotTo(HaveOccurred())
			Expect(again[0].Definition).To(Equal(targets[1].Definition))
			Expect(again[0].ShellEntries).To(ConsistOf("bash: " + v2Line))
		})

		It("leaves an old line that was put back in the DevEx block, until uninstall", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(v1Line, v1Dir)))).To(Succeed())
			Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(v2Line)))).To(Succeed())
			putBack := strings.Replace(bashrc(), v2Line, v1Line+"\n"+v2Line, 1)
			Expect(os.WriteFile(bashrcPath(), []byte(putBack), 0o600)).To(Succeed())

			v3 := scriptApp(appA, "true", bashHook(keepLine))
			steps, warnings := tui.PreviewOldStartupLines(ctx, repo, settings, []types.CrossPlatformApp{v3}, nil, nil)
			Expect(warnings).To(BeEmpty())
			Expect(steps[appA]).To(HaveLen(1))
			Expect(steps[appA][0].Line).To(Equal(v2Line))
			Expect(plainInstall(ctx, v3)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v1Line), ContainSubstring(keepLine), Not(ContainSubstring(v2Line))))

			Expect(uninstallApps(flagApp, appA)).To(Succeed())
			Expect(bashrc()).To(Equal(userBashrc))
		})

		It("takes out a line again that the app declared, dropped, declared and dropped", func(ctx SpecContext) {
			for _, line := range []string{v1Line, v2Line, v1Line, v2Line} {
				Expect(plainInstall(ctx, scriptApp(appA, "true", bashHook(line)))).To(Succeed())
			}
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line))))
		})

		It("previews the removals that a damaged startup file of another shell doesn't stop", func(ctx SpecContext) {
			Expect(plainInstall(ctx, scriptApp(appStay, "true", bashHook(v1Line, v1Dir)))).To(Succeed())
			Expect(os.WriteFile(zshrcPath(), []byte(strings.ReplaceAll(bashrc(), managed.End+"\n", "")), 0o600)).To(Succeed())

			v2 := scriptApp(appStay, "true")
			steps, warnings := tui.PreviewOldStartupLines(ctx, repo, settings, []types.CrossPlatformApp{v2}, nil, nil)
			Expect(warnings).To(HaveLen(1))
			Expect(steps[appStay]).To(HaveLen(2))
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(out.String()).To(ContainSubstring("Warning: could not remove old startup lines"))
			Expect(bashrc()).To(Equal(userBashrc))
		})

		It("omits already-removed historical lines from MCP PlanUninstall and reports no missing lines in devex status (item 5)", func(ctx SpecContext) {
			v1 := scriptApp(appStay, "true", bashHook(v1Line, v1Dir))
			Expect(plainInstall(ctx, v1)).To(Succeed())
			v2 := scriptApp(appStay, "true", bashHook(v2Line, v2Dir))
			Expect(plainInstall(ctx, v2)).To(Succeed())
			Expect(bashrc()).To(And(ContainSubstring(v2Line), Not(ContainSubstring(v1Line)), Not(ContainSubstring(v1DirPart))))

			executor := &mcpExecutor{repo: repo, settings: settings}
			targets, err := executor.PlanUninstall(ctx, []string{appStay}, mcpserver.UninstallOptions{RemoveConfig: true})
			Expect(err).NotTo(HaveOccurred())
			Expect(targets).To(HaveLen(1))
			Expect(targets[0].ShellEntries).To(ConsistOf("bash: "+v2Line, "PATH: "+v2Dir))
			Expect(targets[0].ShellEntries).NotTo(ContainElement(ContainSubstring(v1Line)))

			statusSettings := config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{v2}}
			statuses, err := agentapi.Status(ctx, statusSettings, repo, agentapi.StatusRequest{Names: []string{appStay}}, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses).To(HaveLen(1))
			for _, issue := range statuses[0].Issues {
				Expect(issue).NotTo(Or(ContainSubstring(v1Line), ContainSubstring(v1DirPart), ContainSubstring("startup")))
			}
		})
	})
})
