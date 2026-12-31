package commands

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

type commandBuilder = func(types.Repository, config.CrossPlatformSettings) *cobra.Command

func withoutPlugins(newCmd func(types.Repository, config.CrossPlatformSettings, pluginBootstrapProvider) *cobra.Command) commandBuilder {
	return func(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
		return newCmd(repo, settings, nil)
	}
}

var _ = Describe("Undoing add, remove and init (#1536)", func() {
	const (
		ripgrep = "applications/utilities/ripgrep.yaml"
		fzf     = "applications/utilities/fzf.yaml"
	)
	var (
		settings config.CrossPlatformSettings
		dirs     devexpaths.Dirs
	)
	app := func(name string, dependencies ...string) types.CrossPlatformApp {
		return types.CrossPlatformApp{
			Name: name, Description: name, Category: "utilities", DependsOn: dependencies,
			Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{name}}}},
		}
	}
	write := func(dir, name, content string) {
		GinkgoHelper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	}
	// files returns the content of every configuration file, and "" for each
	// folder. Only undo's own records are left out.
	files := func() map[string]string {
		GinkgoHelper()
		found := map[string]string{}
		for part, dir := range map[string]string{"config": dirs.Config, "data": dirs.Defaults()} {
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				continue
			}
			root := os.DirFS(dir)
			Expect(fs.WalkDir(root, ".", func(name string, entry fs.DirEntry, err error) error {
				if err != nil || name == "." {
					return err
				}
				if entry.IsDir() {
					found[part+"/"+name+"/"] = ""
					return nil
				}
				content, err := fs.ReadFile(root, name)
				found[part+"/"+name] = string(content)
				return err
			})).To(Succeed())
		}
		return found
	}
	execute := func(cmd *cobra.Command, args ...string) (string, error) {
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetIn(strings.NewReader(""))
		cmd.SilenceUsage = true
		cmd.SetArgs(args)
		var err error
		printed := sdktest.CaptureStdout(GinkgoT(), func() { err = cmd.Execute() })
		return printed + out.String(), err
	}
	run := func(newCmd commandBuilder, args ...string) {
		GinkgoHelper()
		output, err := execute(newCmd(mocks.NewMockRepository(), settings), args...)
		Expect(err).NotTo(HaveOccurred(), output)
	}
	undoLast := func(args ...string) (string, error) {
		return execute(NewUndoCmd(mocks.NewMockRepository(), settings), append([]string{"--force"}, args...)...)
	}
	configUndoLast := func() (string, error) {
		return execute(NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil), "undo", "last", "--force")
	}

	BeforeEach(func() {
		viper.Reset()
		DeferCleanup(viper.Reset)
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "dev")
		dirs = devexpaths.ForHome(home)
		settings = config.CrossPlatformSettings{HomeDir: home, ApplicationOverrides: []types.CrossPlatformApp{
			app("ripgrep"), app("fzf", "ripgrep"), app("bat"),
		}}
		write(filepath.Join(dirs.Config, "config"), "system/git.yaml", "git: mine\n")
		write(dirs.Config, "config.yaml", "verbose: false\n")
		write(dirs.Defaults(), "applications/tools/kept.yaml", "# my own comment\nname: kept\ndescription: kept\ncategory: tools\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt: {packages: [kept]}\n")
	})

	Describe("Configuration version rollback", func() {
		contents := func() map[string]string {
			all := files()
			for name := range all {
				if strings.HasSuffix(name, "/") {
					delete(all, name)
				}
			}
			return all
		}
		rollback := func(number string) (string, error) {
			return execute(NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil), "version", "rollback", number, "--force")
		}
		It("reverses remove and add including dependencies, and saves later edits", func() {
			run(withoutPlugins(NewConfigCmdWithPluginProvider), "version", "update")
			original := contents()
			run(NewAddCmd, "fzf", "--yes")
			added := contents()
			Expect(added).To(HaveKey("data/" + ripgrep))
			Expect(added).To(HaveKey("data/" + fzf))
			run(withoutPlugins(NewRemoveCmdWithPluginProvider), "ripgrep", "--cascade")
			Expect(contents()).To(Equal(original))

			output, err := rollback("0.0.2")
			Expect(err).NotTo(HaveOccurred(), output)
			Expect(contents()).To(Equal(added))
			Expect(output).To(And(ContainSubstring("Put back"), ContainSubstring("ripgrep.yaml")))

			write(dirs.Defaults(), fzf, "name: edited\n")
			output, err = rollback("0.0.2")
			Expect(err).NotTo(HaveOccurred(), output)
			Expect(contents()).To(Equal(added))
			bm := backup.NewBackupManager(dirs.Config)
			backups, err := bm.ListBackups("", 0)
			Expect(err).NotTo(HaveOccurred())
			var id string
			for _, b := range backups {
				if b.Type == "pre-rollback" && strings.Contains(output, "Backup "+b.ID+" holds the configuration from before the rollback") {
					id = b.ID
				}
			}
			Expect(id).NotTo(BeEmpty())
			sums, err := bm.BackupChecksums(id)
			Expect(err).NotTo(HaveOccurred())
			Expect(sums[backup.File{Part: backup.PartDefaults, Path: fzf}]).To(Equal(fmt.Sprintf("%x", sha256.Sum256([]byte("name: edited\n")))))

			write(dirs.Defaults(), "personal.yaml", "mine: true\n")
			output, err = rollback("0.0.1")
			Expect(err).NotTo(HaveOccurred(), output)
			original["data/personal.yaml"] = "mine: true\n"
			Expect(contents()).To(Equal(original))
			Expect(output).To(And(ContainSubstring("Removed"), ContainSubstring("fzf.yaml"), ContainSubstring("personal.yaml"), ContainSubstring("no version holds")))
		})
		It("records a version only after a running change has finished", func() {
			release, err := undo.NewUndoManager(dirs.Config).LockConfiguration()
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(release)
			vm := version.NewVersionManager(dirs.Config)
			updated := make(chan error, 1)
			update := newConfigVersionUpdateCmd(settings)
			update.SetArgs([]string{})
			go func() { updated <- update.Execute() }()
			Consistently(vm.ListVersions, "500ms").Should(BeEmpty())
			release()
			Eventually(updated, "10s").Should(Receive(BeNil()))
			Expect(vm.ListVersions()).To(HaveLen(1))
		})
		It("refuses a user-only version before touching any file", func() {
			bm := backup.NewBackupManager(dirs.Config)
			old, err := bm.CreateBackup(backup.BackupOptions{Type: "version", Compress: true})
			Expect(err).NotTo(HaveOccurred())
			write(dirs.State, version.HistoryFile, fmt.Sprintf(`{"current":{"version":"0.0.1","backup_id":%q}}`, old.ID))
			write(filepath.Join(dirs.Config, "config"), "system/git.yaml", "git: later\n")
			before := contents()
			_, err = rollback("0.0.1")
			Expect(err).To(MatchError(And(ContainSubstring("nothing was rolled back"), ContainSubstring("no copy of the applications"), ContainSubstring("devex config backup restore "+old.ID))))
			Expect(contents()).To(Equal(before))
		})
	})

	It("removes what add wrote and nothing else", func() {
		before := files()
		run(NewAddCmd, "fzf", "--yes")
		Expect(filepath.Join(dirs.Defaults(), ripgrep)).To(BeAnExistingFile())
		Expect(filepath.Join(dirs.Defaults(), fzf)).To(BeAnExistingFile())

		output, err := configUndoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(before))
		Expect(output).To(And(ContainSubstring("Removed "+filepath.Join(dirs.Defaults(), filepath.FromSlash(fzf))), Not(ContainSubstring("kept.yaml"))))
	})

	DescribeTable("puts back what remove deleted, byte for byte", func(args ...string) {
		run(NewAddCmd, "fzf", "--yes")
		write(dirs.Defaults(), "applications/utilities/own.yaml", "# mine\nname: own\ndescription: own\ncategory: utilities\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt: {packages: [own]}\n")
		before := files()
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), args...)
		Expect(files()).NotTo(Equal(before))

		_, err := undoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(before))
	},
		Entry("one application", "own"),
		Entry("several applications", "own", "fzf", "kept"),
		Entry("an application and its dependents", "ripgrep", "--cascade"),
	)

	It("undoes each of several changes in turn", func() {
		start := files()
		run(NewAddCmd, "bat", "--yes")
		added := files()
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept")

		_, err := undoLast()
		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(added))
		_, err = undoLast()
		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(start))
	})

	It("removes the files init wrote, and keeps those from before it", func() {
		before := files()
		run(NewInitCmd, "--profile", "backend", "--interactive=false", "--force")
		Expect(len(files())).To(BeNumerically(">", len(before)+10))

		_, err := undoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(before))
	})

	It("keeps edits of files that the command did not change", func() {
		run(NewAddCmd, "bat", "--yes")
		write(filepath.Join(dirs.Config, "config"), "system/git.yaml", "git: edited\n")
		write(dirs.Config, "config.yaml", "verbose: true\n")
		write(dirs.Defaults(), "applications/tools/new.yaml", "name: new\n")
		expected := files()
		delete(expected, "data/applications/utilities/bat.yaml")
		delete(expected, "data/applications/utilities/")

		_, err := undoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(expected))
	})

	It("refuses to lose an edit of a file that the command changed, and says which", func() {
		run(NewAddCmd, "fzf", "--yes")
		write(dirs.Defaults(), fzf, "name: edited\n")
		edited := files()

		for range 2 {
			output, err := configUndoLast()
			Expect(err).To(MatchError(And(
				ContainSubstring("nothing was undone"),
				ContainSubstring(filepath.Join(dirs.Defaults(), filepath.FromSlash(fzf))),
				Not(ContainSubstring("ripgrep.yaml")))))
			Expect(output).NotTo(ContainSubstring("Restored"))
			Expect(files()).To(Equal(edited))
		}
	})

	DescribeTable("refuses to overwrite an application that was added again after remove", func(name string) {
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept")
		write(dirs.Defaults(), "applications/tools/"+name, "name: another\n")
		if _, err := os.Stat(filepath.Join(dirs.Defaults(), "applications", "tools", "kept.yaml")); err != nil {
			Skip("this disk tells names apart by case")
		}
		edited := files()

		_, err := undoLast()

		Expect(err).To(MatchError(ContainSubstring("have changed since")))
		Expect(files()).To(Equal(edited))
	}, Entry("with the same name", "kept.yaml"), Entry("with a name that differs only in case", "Kept.yaml"))

	It("says that a change without a backup can't be undone, and doesn't undo an earlier one instead", func() {
		run(NewAddCmd, "bat", "--yes")
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept", "--no-backup")
		removed := files()

		for _, last := range []func() (string, error){func() (string, error) { return undoLast() }, configUndoLast} {
			_, err := last()
			Expect(err).To(MatchError(And(ContainSubstring("--no-backup"), ContainSubstring("kept"))))
			Expect(files()).To(Equal(removed))
		}
	})

	It("undoes the part that a failed change made", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs a folder that can't be written to")
		}
		run(NewAddCmd, "bat", "--yes")
		before := files()
		locked := filepath.Join(dirs.Defaults(), "applications", "tools")
		folder, err := os.Stat(locked)
		Expect(err).NotTo(HaveOccurred())
		var readOnly fs.FileMode = 0o500
		Expect(os.Chmod(locked, readOnly)).To(Succeed())
		unlock := func() { _ = os.Chmod(locked, folder.Mode()) }
		DeferCleanup(unlock)
		_, err = execute(NewRemoveCmdWithPluginProvider(mocks.NewMockRepository(), settings, nil), "bat", "kept")
		Expect(err).To(MatchError(ContainSubstring("failed to remove application 'kept'")))
		unlock()
		Expect(files()).NotTo(Equal(before))

		_, err = undoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(before))
	})

	It("keeps a backup of the applications when the undo history is damaged", func() {
		write(dirs.State, undo.UndoHistoryFile, "{not json")

		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept")

		manager := backup.NewBackupManager(dirs.Config)
		saved, err := manager.ListBackups("pre-operation", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		Expect(manager.RestoreBackup(saved[0].ID, "")).To(Succeed())
		Expect(files()).To(HaveKeyWithValue("data/applications/tools/kept.yaml", ContainSubstring("# my own comment")))
	})

	DescribeTable("fails for an operation that an older version recorded without the files it changed",
		func(operation, hint string) {
			write(dirs.State, undo.UndoHistoryFile, `{"operations":[{"id":"old-1","timestamp":"`+time.Now().Format(time.RFC3339)+
				`","operation":"`+operation+`","description":"Older change","target":"kept","backup_id":"backup-1","can_undo":true}]}`)
			before := files()

			for _, args := range [][]string{nil, {"old-1"}} {
				_, err := undoLast(args...)
				Expect(err).To(MatchError(And(ContainSubstring("recorded by an older version"), ContainSubstring(hint))))
				Expect(files()).To(Equal(before))
			}
		},
		Entry("add", "add", "devex remove kept"),
		Entry("remove", "remove", "devex add kept"),
		Entry("init", "init", "the files it changed"),
	)

	It("changes nothing when the backup no longer holds the files from before", func() {
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept")
		removed := files()
		manager := backup.NewBackupManager(dirs.Config)
		saved, err := manager.ListBackups("pre-operation", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved).To(HaveLen(1))
		dir, err := manager.BackupDir(saved[0].ID)
		Expect(err).NotTo(HaveOccurred())
		other, err := manager.CreateBackup(backup.BackupOptions{Compress: true, Parts: backup.EveryPart()})
		Expect(err).NotTo(HaveOccurred())
		otherDir, err := manager.BackupDir(other.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Rename(filepath.Join(otherDir, "defaults.tar.gz"), filepath.Join(dir, "defaults.tar.gz"))).To(Succeed())

		_, err = undoLast()

		Expect(err).To(MatchError(And(ContainSubstring("no longer holds"), ContainSubstring("kept.yaml"))))
		Expect(files()).To(Equal(removed))
	})

	It("keeps an edit that was made while the command ran", func() {
		manager := undo.NewUndoManager(dirs.Config)
		operation, err := manager.RecordOperation("add", "Added application: bat", "bat", nil)
		Expect(err).NotTo(HaveOccurred())
		write(dirs.Defaults(), "applications/utilities/bat.yaml", "name: bat\n")
		write(filepath.Join(dirs.Config, "config"), "system/git.yaml", "git: edited\n")
		write(dirs.Config, "config.yaml", "verbose: true\n")
		Expect(manager.UpdateOperation(operation.ID)).To(Succeed())

		_, err = undoLast()

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(And(
			Not(HaveKey("data/applications/utilities/bat.yaml")),
			HaveKeyWithValue("config/config/system/git.yaml", "git: edited\n"),
			HaveKeyWithValue("config/config.yaml", "verbose: true\n")))
	})

	It("records the changes of commands that run at the same time apart", func() {
		var group sync.WaitGroup
		names := []string{"one", "two", "three", "four"}
		errs := make([]error, len(names))
		for i, name := range names {
			group.Go(func() { errs[i] = saveApplications(settings, []types.CrossPlatformApp{app(name)}, false) })
		}
		group.Wait()
		Expect(errors.Join(errs...)).NotTo(HaveOccurred())

		operations, err := undo.NewUndoManager(dirs.Config).GetUndoableOperations(0)
		Expect(err).NotTo(HaveOccurred())
		Expect(operations).To(HaveLen(len(names)))
		for _, operation := range operations {
			Expect(operation.Changes).To(HaveExactElements(HaveField("Path", "applications/utilities/"+operation.Target+".yaml")))
		}
	})

	It("undoes a change with risks once they are confirmed", func() {
		before := files()
		run(withoutPlugins(NewRemoveCmdWithPluginProvider), "kept")
		manager := undo.NewUndoManager(dirs.Config)
		last, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())
		Expect(last.UndoRisks).NotTo(BeEmpty())
		_, err = undoNewest(manager, false)
		Expect(err).To(MatchError(ContainSubstring("has risks")))

		_, err = undoLast(last.ID)

		Expect(err).NotTo(HaveOccurred())
		Expect(files()).To(Equal(before))
	})

	It("warns on --force when undoing an earlier add removes a later application's dependency", func() {
		Expect(saveApplications(settings, []types.CrossPlatformApp{app("basetool")}, false)).To(Succeed())
		manager := undo.NewUndoManager(dirs.Config)
		baseOp, err := manager.Last()
		Expect(err).NotTo(HaveOccurred())

		Expect(saveApplications(settings, []types.CrossPlatformApp{app("dependent", "basetool")}, false)).To(Succeed())

		listOut, err := execute(NewUndoCmd(mocks.NewMockRepository(), settings), "--list", "--format", "json")
		Expect(err).NotTo(HaveOccurred())
		Expect(listOut).To(ContainSubstring("Application dependent would lose its dependency basetool"))

		forceOut, err := undoLast(baseOp.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(forceOut).To(ContainSubstring("Warnings:"))
		Expect(forceOut).To(ContainSubstring("Application dependent would lose its dependency basetool"))
	})
})
