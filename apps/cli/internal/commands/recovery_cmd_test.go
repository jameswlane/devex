package commands_test

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/cache"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Recover command", func() {
	var (
		settings config.CrossPlatformSettings
		dirs     devexpaths.Dirs
	)
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		settings = config.CrossPlatformSettings{HomeDir: home}
		dirs = devexpaths.ForHome(home)
		// A suite running as root must not clear the machine's own cache.
		DeferCleanup(cache.SetSystemArtifactsForTest(filepath.Join(home, "system"), false))
	})
	run := func(args ...string) (string, error) {
		cmd := commands.NewRecoveryCmd(mocks.NewMockRepository(), settings)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs(args)
		return captureCmdStdout(cmd.Execute)
	}
	recordRun := func(id string, status state.RunStatus, startedAt time.Time, message string, change func(*state.TemplateRun)) {
		path, err := state.ConfiguredDBPath()
		Expect(err).NotTo(HaveOccurred())
		store, err := state.OpenBoltStore(path, 0o600)
		Expect(err).NotTo(HaveOccurred())
		defer store.Close()
		entry := state.TemplateRun{ID: id, TemplateID: "applications", Action: templates.LifecycleInstall, Status: status, StartedAt: startedAt, Error: message}
		if change != nil {
			change(&entry)
		}
		Expect(store.CreateRun(context.Background(), entry)).To(Succeed())
	}

	Describe("--analyze-last", func() {
		It("says that no failed run is recorded and creates no state database", func() {
			output, err := run("--analyze-last")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("No failed install or template run is recorded"))
			Expect(output).NotTo(ContainSubstring("docker"))
			Expect(filepath.Join(dirs.State, "state.db")).NotTo(BeAnExistingFile())

			_, err = run("--analyze-last", "--execute", "manual-recovery")
			Expect(err).To(MatchError(ContainSubstring("no failed install or template run is recorded")))
		})

		It("reports no failure when every run succeeded or was canceled", func() {
			recordRun("ok", state.RunStatusSucceeded, time.Now(), "", nil)
			recordRun("canceled", state.RunStatusCanceled, time.Now(), "context canceled", nil)

			output, err := run("--analyze-last", "--format", "json")
			Expect(err).NotTo(HaveOccurred())
			var result struct {
				Count   int   `json:"count"`
				Options []any `json:"recovery_options"`
			}
			Expect(json.Unmarshal([]byte(output), &result)).To(Succeed())
			Expect(result.Count).To(BeZero())
			Expect(result.Options).To(And(Not(BeNil()), BeEmpty()))
		})

		It("analyzes the most recent failed run", func() {
			now := time.Now()
			recordRun("a-old", state.RunStatusFailed, now.Add(-3*time.Hour), "failed to install vim: dependency conflict", func(r *state.TemplateRun) { r.ApplicationNames = []string{"vim"} })
			recordRun("b-last", state.RunStatusFailed, now.Add(-2*time.Hour), "download of ripgrep failed: network unreachable", func(r *state.TemplateRun) { r.ApplicationNames = []string{"ripgrep", "fd"} })
			recordRun("c-older", state.RunStatusFailed, now.Add(-4*time.Hour), "older failure", nil)
			recordRun("d-ok", state.RunStatusSucceeded, now.Add(-time.Hour), "", nil)

			output, err := run("--analyze-last")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(
				ContainSubstring("Run: b-last"),
				ContainSubstring("Target: ripgrep, fd"),
				ContainSubstring("Error: download of ripgrep failed: network unreachable"),
				ContainSubstring("retry-with-fallback"),
			))
			Expect(output).NotTo(Or(ContainSubstring("vim"), ContainSubstring("older failure")))

			output, err = run("--analyze-last", "--execute", "retry-with-fallback")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("--channel"))
		})

		It("names the template of a failed template run", func() {
			recordRun("tpl", state.RunStatusFailed, time.Now(), "step failed", func(r *state.TemplateRun) { r.TemplateID = "web-stack" })
			Expect(run("--analyze-last")).To(ContainSubstring("Target: template web-stack"))
		})

		It("can't be combined with another error", func() {
			_, err := run("--analyze-last", "--error", "something")
			Expect(err).To(MatchError(ContainSubstring("none of the others can be")))
		})
	})

	It("has no --interactive flag and doesn't suggest it", func() {
		_, err := run("--interactive")
		Expect(err).To(MatchError(ContainSubstring("unknown flag: --interactive")))
		for _, args := range [][]string{{"--help"}, {"--list-options"}, {"--error", "boom"}} {
			output, err := run(args...)
			Expect(err).NotTo(HaveOccurred())
			Expect(output).NotTo(ContainSubstring("interactive"))
		}
	})

	DescribeTable("prints the steps of an option DevEx can't run, and claims no success",
		func(option, message, advice string) {
			output, err := run("--error", message, "--operation", "install", "--execute", option)
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring(advice))
			Expect(output).NotTo(ContainSubstring("completed"))
			Expect(filepath.Join(dirs.Logs(), "recovery")).NotTo(BeADirectory())
		},
		Entry("reinstall", "reinstall-application", "dependency conflict", "devex uninstall <app>"),
		Entry("package cache", "update-package-cache", "package not found", "sudo apt update"),
		Entry("other channel", "retry-with-fallback", "download failed", "devex install <app> --channel <channel>"),
		Entry("permissions", "fix-permissions", "permission denied", "chmod -R u+rwX"),
		Entry("manual", "manual-recovery", "boom", "devex config validate"),
	)

	It("lists exactly the options it can offer", func() {
		Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dirs.Config, "config", "system.yaml"), []byte("git: []\n"), 0o600)).To(Succeed())
		_, err := backup.NewBackupManager(dirs.Config).CreateBackup(backup.BackupOptions{Description: "first"})
		Expect(err).NotTo(HaveOccurred())
		_, err = backup.NewBackupManager(dirs.Config).CreateBackup(backup.BackupOptions{Description: "second"})
		Expect(err).NotTo(HaveOccurred())
		_, err = undo.NewUndoManager(dirs.Config).RecordOperation("config-change", "Changed git", "git", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dirs.Config, "config", "system.yaml"), []byte("git: [changed]\n"), 0o600)).To(Succeed())

		options, err := recovery.NewRecoveryManager(dirs.Config).AnalyzeError(recovery.RecoveryContext{
			Operation: "config install",
			Error:     "validation permission package dependency network cache",
			Timestamp: time.Now().Add(time.Minute),
		})
		Expect(err).NotTo(HaveOccurred())
		offered := make([]recovery.Strategy, 0, len(options))
		for _, option := range options {
			offered = append(offered, recovery.Strategy{ID: option.ID, Title: option.Title, Automated: option.Automated})
		}
		listed := make([]recovery.Strategy, 0, len(options))
		output, err := run("--list-options")
		Expect(err).NotTo(HaveOccurred())
		for _, strategy := range recovery.Strategies() {
			Expect(output).To(ContainSubstring(strategy.ID + ": " + strategy.Title))
			strategy.OfferedWhen = ""
			listed = append(listed, strategy)
		}
		Expect(listed).To(ConsistOf(offered))
	})

	It("prints valid YAML with the same steps as JSON", func() {
		Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		system := filepath.Join(dirs.Config, "config", "system.yaml")
		Expect(os.WriteFile(system, []byte("git: []\n"), 0o600)).To(Succeed())
		_, err := backup.NewBackupManager(dirs.Config).CreateBackup(backup.BackupOptions{Description: "before: upgrade"})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(system, []byte("git: [changed]\n"), 0o600)).To(Succeed())
		type result struct {
			Error   string                    `json:"error" yaml:"error"`
			Options []recovery.RecoveryOption `json:"recovery_options" yaml:"recovery_options"`
		}
		var fromYAML, fromJSON result
		output, err := run("--error", "timeout", "--operation", "install", "--format", "yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(yaml.Unmarshal([]byte(output), &fromYAML)).To(Succeed())
		output, err = run("--error", "timeout", "--operation", "install", "--format", "json")
		Expect(err).NotTo(HaveOccurred())
		Expect(json.Unmarshal([]byte(output), &fromJSON)).To(Succeed())

		Expect(fromYAML.Error).To(Equal("timeout"))
		Expect(fromYAML.Options).To(HaveLen(3))
		for i, option := range fromYAML.Options {
			Expect(option.Description).To(Equal(fromJSON.Options[i].Description))
			Expect(option.Steps).To(HaveLen(len(fromJSON.Options[i].Steps)))
		}
	})

	DescribeTable("cleanup-cache removes only cache files when folders are shared",
		func(shared ...string) {
			folder := filepath.Join(settings.HomeDir, "shared")
			for _, name := range shared {
				GinkgoT().Setenv("DEVEX_"+name+"_DIR", folder)
			}
			dirs = devexpaths.ForHome(settings.HomeDir)
			recordRun("earlier", state.RunStatusSucceeded, time.Now(), "", nil)

			kept := []string{
				filepath.Join(dirs.State, "state.db"),
				filepath.Join(dirs.State, "datastore.db"),
				filepath.Join(dirs.State, "artifacts", "package-manager-deb", "example.json"),
				filepath.Join(dirs.Plugins(), "devex-plugin-example"),
				filepath.Join(dirs.Backups(), "example", "metadata.json"),
				filepath.Join(dirs.Defaults(), "setup.yaml"),
			}
			removed := []string{
				filepath.Join(dirs.Cache, "artifacts", strings.Repeat("ab", 32)),
				filepath.Join(dirs.Cache, "downloads", "example.deb"),
			}
			for _, file := range append(kept[1:], removed...) {
				Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
				Expect(os.WriteFile(file, []byte("data"), 0o600)).To(Succeed())
			}

			output, err := run("--error", "cache is full", "--execute", "cleanup-cache")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(ContainSubstring("Recovery completed successfully"))
			for _, file := range kept {
				Expect(file).To(BeAnExistingFile())
			}
			for _, file := range removed {
				Expect(file).NotTo(BeAnExistingFile())
			}
		},
		Entry("not at all"),
		Entry("cache and state", "CACHE", "STATE"),
		Entry("cache and data", "CACHE", "DATA"),
		Entry("cache, state and data, as on Windows", "CACHE", "STATE", "DATA"),
	)

	DescribeTable("deletes nothing when a folder it would empty holds DevEx's state",
		func(message, option, stateDir string) {
			state := filepath.Join(settings.HomeDir, filepath.FromSlash(stateDir))
			GinkgoT().Setenv("DEVEX_CACHE_DIR", filepath.Join(settings.HomeDir, "cache"))
			GinkgoT().Setenv("DEVEX_CONFIG_DIR", filepath.Join(settings.HomeDir, "user"))
			GinkgoT().Setenv("DEVEX_STATE_DIR", state)
			pin := filepath.Join(state, "artifacts", "package-manager-deb", "example.json")
			download := filepath.Join(settings.HomeDir, "cache", "artifacts", strings.Repeat("ab", 32))
			for _, file := range []string{pin, download} {
				Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
				Expect(os.WriteFile(file, []byte("data"), 0o600)).To(Succeed())
			}

			_, err := run("--error", message, "--execute", option)
			Expect(err).To(MatchError(And(ContainSubstring("refusing to delete"), ContainSubstring("DEVEX_STATE_DIR"))))
			Expect(pin).To(BeAnExistingFile())
			Expect(download).To(BeAnExistingFile())
		},
		Entry("in the cache", "cache is full", "cleanup-cache", "cache/downloads"),
		Entry("deeper in the cache", "cache is full", "cleanup-cache", "cache/metadata/devex/state"),
		Entry("in the configuration", "validation failed", "reset-config-defaults", "user/config/state"),
	)

	It("keeps the backup a reset makes when it is in the folder to reset", func() {
		user := filepath.Join(settings.HomeDir, "user")
		GinkgoT().Setenv("DEVEX_CONFIG_DIR", user)
		GinkgoT().Setenv("DEVEX_DATA_DIR", filepath.Join(user, "config", "data"))
		file := filepath.Join(user, "config", "system.yaml")
		Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
		Expect(os.WriteFile(file, []byte("git: []\n"), 0o600)).To(Succeed())

		_, err := run("--error", "validation failed", "--execute", "reset-config-defaults")
		Expect(err).To(MatchError(And(ContainSubstring("refusing to delete"), ContainSubstring("DEVEX_DATA_DIR"))))
		Expect(file).To(BeAnExistingFile())
	})

	It("deletes no link that leads to DevEx's state", func() {
		downloads := filepath.Join(dirs.Cache, "downloads")
		elsewhere := filepath.Join(settings.HomeDir, "elsewhere")
		for _, dir := range []string{downloads, elsewhere} {
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
		}
		link := filepath.Join(downloads, "state")
		if err := os.Symlink(elsewhere, link); err != nil {
			Skip("this account can't create symlinks: " + err.Error())
		}
		GinkgoT().Setenv("DEVEX_STATE_DIR", link)

		_, err := run("--error", "cache is full", "--execute", "cleanup-cache")
		Expect(err).To(MatchError(ContainSubstring("refusing to delete")))
		Expect(link).To(BeADirectory())
	})

	It("records how much cleanup-cache removed", func() {
		files := map[string]int{"downloads/index.json": 30, "downloads/example.deb": 500, "index.json": 0}
		for name, size := range files {
			file := filepath.Join(dirs.Cache, filepath.FromSlash(name))
			Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
			Expect(os.WriteFile(file, make([]byte, size), 0o600)).To(Succeed())
		}
		result, err := recovery.NewRecoveryManager(dirs.Config).ExecuteRecovery(
			recovery.RecoveryOption{Steps: []recovery.RecoveryStep{{ID: "cache-cleanup"}}}, recovery.RecoveryContext{})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Metadata).To(HaveKeyWithValue("cache_cleaned", int64(530)))
	})

	It("says how to clear the downloads that cleanup-cache leaves to root", func() {
		system := GinkgoT().TempDir()
		Expect(os.WriteFile(filepath.Join(system, strings.Repeat("ab", 32)), []byte("data"), 0o600)).To(Succeed())
		DeferCleanup(cache.SetSystemArtifactsForTest(system, false))
		output, err := run("--error", "cache is full", "--execute", "cleanup-cache")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring(system), ContainSubstring("sudo devex cache clear")))
	})

	It("keeps the shipped command policy when config and data share a folder", func() {
		folder := filepath.Join(settings.HomeDir, "shared")
		GinkgoT().Setenv("DEVEX_CONFIG_DIR", folder)
		GinkgoT().Setenv("DEVEX_DATA_DIR", folder)
		policy := filepath.Join(devexpaths.ForHome(settings.HomeDir).Defaults(), "security.yaml")
		_, err := run("--error", "validation failed", "--execute", "reset-config-defaults")
		Expect(err).NotTo(HaveOccurred())
		Expect(policy).To(BeAnExistingFile())

		link := filepath.Join(settings.HomeDir, "link")
		if err := os.Symlink(folder, link); err != nil {
			Skip("this account can't create symlinks: " + err.Error())
		}
		GinkgoT().Setenv("DEVEX_DATA_DIR", link)
		_, err = run("--error", "validation failed", "--execute", "reset-config-defaults")
		Expect(err).NotTo(HaveOccurred())
		Expect(policy).To(BeAnExistingFile())
	})

	It("fails cleanup-cache instead of guessing which cache to clear", func() {
		manager := recovery.NewRecoveryManager(filepath.Join(settings.HomeDir, "elsewhere"))
		_, err := manager.ExecuteRecovery(recovery.RecoveryOption{Steps: []recovery.RecoveryStep{{ID: "cache-cleanup"}}}, recovery.RecoveryContext{})
		Expect(err).To(MatchError(ContainSubstring("could not find the DevEx cache")))
	})

	It("logs an executed option as JSON", func() {
		output, err := run("--error", "cache is full", "--execute", "cleanup-cache")
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Recovery completed successfully"))
		logs, err := filepath.Glob(filepath.Join(dirs.Logs(), "recovery", "recovery-*.json"))
		Expect(err).NotTo(HaveOccurred())
		Expect(logs).To(HaveLen(1))
		data, err := os.ReadFile(logs[0])
		Expect(err).NotTo(HaveOccurred())
		var entry struct {
			Error  string
			Result struct {
				Success    bool
				OptionUsed struct{ ID string } `json:"option_used"`
			}
		}
		Expect(json.Unmarshal(data, &entry)).To(Succeed())
		Expect(entry.Error).To(Equal("cache is full"))
		Expect(entry.Result.Success).To(BeTrue())
		Expect(entry.Result.OptionUsed.ID).To(Equal("cleanup-cache"))
	})

	Describe("undo-recent-operation", func() {
		const appRel = "applications/tools/kept.yaml"
		const appYAML = "# my own comment\nname: kept\ndescription: kept\ncategory: tools\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt: {packages: [kept]}\n"

		setupRemovedApp := func() {
			GinkgoHelper()
			appPath := filepath.Join(dirs.Defaults(), filepath.FromSlash(appRel))
			Expect(os.MkdirAll(filepath.Dir(appPath), 0o750)).To(Succeed())
			Expect(os.WriteFile(appPath, []byte(appYAML), 0o600)).To(Succeed())

			removeCmd := commands.NewRemoveCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil)
			removeCmd.SilenceUsage, removeCmd.SilenceErrors = true, true
			removeCmd.SetArgs([]string{"kept"})
			_, err := captureCmdStdout(removeCmd.Execute)
			Expect(err).NotTo(HaveOccurred())
			Expect(appPath).NotTo(BeAnExistingFile())
		}

		It("lists the operation risks and restores a removed application byte for byte", func() {
			setupRemovedApp()

			listed, err := run("--error", "install failed", "--operation", "install")
			Expect(err).NotTo(HaveOccurred())
			Expect(listed).To(And(
				ContainSubstring("undo-recent-operation"),
				ContainSubstring("Removed application: kept"),
				ContainSubstring("Re-adding kept may restore outdated configuration"),
			))

			output, err := run("--error", "install failed", "--operation", "install", "--execute", "undo-recent-operation")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(
				ContainSubstring("⚠️  Risks: Will reverse the effects of the recent operation, Re-adding kept may restore outdated configuration"),
				ContainSubstring("Put back "+filepath.Join(dirs.Defaults(), filepath.FromSlash(appRel))),
				ContainSubstring("Recovery completed successfully"),
			))

			restored, err := fs.ReadFile(os.DirFS(dirs.Defaults()), appRel)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(restored)).To(Equal(appYAML))

			logDir := filepath.Join(dirs.Logs(), "recovery")
			entries, err := os.ReadDir(logDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(entries).To(HaveLen(1))
			data, err := fs.ReadFile(os.DirFS(logDir), entries[0].Name())
			Expect(err).NotTo(HaveOccurred())
			var entry struct {
				Result struct {
					Success  bool                   `json:"success"`
					Metadata map[string]interface{} `json:"metadata"`
				} `json:"result"`
			}
			Expect(json.Unmarshal(data, &entry)).To(Succeed())
			Expect(entry.Result.Success).To(BeTrue())
			Expect(entry.Result.Metadata).To(HaveKeyWithValue("undo_message", ContainSubstring("kept.yaml")))
			Expect(entry.Result.Metadata).To(HaveKeyWithValue("undo_backup_id", Not(BeEmpty())))
		})

		It("restores the newest backup that differs from the configuration", func() {
			setupRemovedApp()
			appPath := filepath.Join(dirs.Defaults(), filepath.FromSlash(appRel))

			output, err := run("--error", "install failed", "--operation", "install", "--execute", "restore-recent-backup")
			Expect(err).NotTo(HaveOccurred(), output)
			Expect(appPath).To(BeARegularFile())

			_, err = run("--error", "install failed", "--operation", "install", "--execute", "restore-recent-backup")
			Expect(err).To(MatchError(ContainSubstring("not found")))
		})

		It("shows the warnings of the undo", func() {
			setupRemovedApp()
			history := filepath.Join(dirs.State, version.HistoryFile)
			Expect(os.WriteFile(history, []byte("damaged"), 0o600)).To(Succeed())

			output, err := run("--error", "install failed", "--operation", "install", "--execute", "undo-recent-operation")

			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(ContainSubstring("Warning: Failed to create undo version"), ContainSubstring(history)))
		})

		It("refuses to overwrite a file edited after remove and leaves the edit intact", func() {
			setupRemovedApp()

			edited := "name: edited-later\n"
			appPath := filepath.Join(dirs.Defaults(), filepath.FromSlash(appRel))
			Expect(os.MkdirAll(filepath.Dir(appPath), 0o750)).To(Succeed())
			Expect(os.WriteFile(appPath, []byte(edited), 0o600)).To(Succeed())

			output, err := run("--error", "install failed", "--operation", "install", "--execute", "undo-recent-operation")
			Expect(output).To(ContainSubstring("⚠️  Risks: Will reverse the effects of the recent operation, Re-adding kept may restore outdated configuration"))
			Expect(err).To(MatchError(And(
				ContainSubstring("have changed since"),
				ContainSubstring("kept.yaml"),
			)))

			current, err := fs.ReadFile(os.DirFS(dirs.Defaults()), appRel)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(current)).To(Equal(edited))
		})

		It("prints the option risks during --dry-run without executing", func() {
			setupRemovedApp()

			output, err := run("--error", "install failed", "--operation", "install", "--execute", "undo-recent-operation", "--dry-run")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(
				ContainSubstring("Would execute recovery option: Undo Recent Operation"),
				ContainSubstring("⚠️  Risks: Will reverse the effects of the recent operation, Re-adding kept may restore outdated configuration"),
			))
			Expect(filepath.Join(dirs.Defaults(), filepath.FromSlash(appRel))).NotTo(BeAnExistingFile())
		})
	})
})
