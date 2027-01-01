package recovery_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/recovery"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
)

var _ = Describe("Recovery options", func() {
	var (
		dirs    devexpaths.Dirs
		manager *recovery.RecoveryManager
		undoMgr *undo.UndoManager
	)

	findUndoOption := func(ctx recovery.RecoveryContext) recovery.RecoveryOption {
		GinkgoHelper()
		options, err := manager.AnalyzeError(ctx)
		Expect(err).NotTo(HaveOccurred())
		for _, opt := range options {
			if opt.ID == "undo-recent-operation" {
				return opt
			}
		}
		Fail("undo-recent-operation was not offered")
		return recovery.RecoveryOption{}
	}

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		dirs = devexpaths.ForHome(home)
		Expect(os.MkdirAll(filepath.Join(dirs.Config, "config"), 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dirs.Config, "config", "system.yaml"), []byte("git: []\n"), 0o600)).To(Succeed())
		manager = recovery.NewRecoveryManager(dirs.Config)
		undoMgr = undo.NewUndoManager(dirs.Config)
	})

	It("includes the operation description and risks, executes with force, and records undo metadata", func() {
		op, err := undoMgr.RecordOperation("config-change", "Changed system settings", "system", map[string]interface{}{
			"change_type": "system",
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(op.UndoRisks).To(ContainElement("System configuration changes may affect other applications"))

		ctx := recovery.RecoveryContext{
			Operation: "config",
			Error:     "something failed",
			Timestamp: op.Timestamp.Add(time.Second),
		}
		option := findUndoOption(ctx)

		Expect(option.Description).To(ContainSubstring("Changed system settings"))
		Expect(option.Risks).To(Equal([]string{
			"Will reverse the effects of the recent operation",
			"System configuration changes may affect other applications",
		}))

		result, err := manager.ExecuteRecovery(option, ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Success).To(BeTrue())
		Expect(result.Metadata).To(HaveKeyWithValue("undo_message", ContainSubstring("Restored from backup")))
		Expect(result.Metadata).To(HaveKeyWithValue("undo_backup_id", Not(BeEmpty())))
	})

	Describe("restore-recent-backup", func() {
		var system string
		ctx := func() recovery.RecoveryContext {
			return recovery.RecoveryContext{Operation: "install", Error: "something failed", Timestamp: time.Now().Add(time.Minute)}
		}
		offered := func() []recovery.RecoveryOption {
			GinkgoHelper()
			options, err := manager.AnalyzeError(ctx())
			Expect(err).NotTo(HaveOccurred())
			return slices.DeleteFunc(options, func(option recovery.RecoveryOption) bool { return option.ID != "restore-recent-backup" })
		}
		newBackup := func() string {
			GinkgoHelper()
			made, err := backup.NewBackupManager(dirs.Config).CreateBackup(backup.BackupOptions{Description: "made here", Type: "manual"})
			Expect(err).NotTo(HaveOccurred())
			return made.ID
		}
		BeforeEach(func() { system = filepath.Join(dirs.Config, "config", "system.yaml") })

		It("doesn't bring back the configuration that it replaced", func() {
			newBackup()
			Expect(os.WriteFile(system, []byte("git: broken\n"), 0o600)).To(Succeed())
			options := offered()
			Expect(options).To(HaveLen(1))
			_, err := manager.ExecuteRecovery(options[0], ctx())
			Expect(err).NotTo(HaveOccurred())
			Expect(fs.ReadFile(os.DirFS(filepath.Dir(system)), "system.yaml")).To(BeEquivalentTo("git: []\n"))

			Expect(offered()).To(BeEmpty())
		})

		It("offers a backup that can be read when the configuration can't be", func() {
			usable, damaged := newBackup(), newBackup()
			folder, err := backup.NewBackupManager(dirs.Config).BackupDir(damaged)
			Expect(err).NotTo(HaveOccurred())
			Expect(os.RemoveAll(folder)).To(Succeed())
			// The lock keeps others from reading the file on Windows only.
			release, err := filelock.Wait(system, time.Second)
			Expect(err).NotTo(HaveOccurred())
			DeferCleanup(release)
			Expect(os.Chmod(system, 0)).To(Succeed())

			options := offered()
			Expect(options).To(HaveLen(1))
			Expect(options[0].Steps[0].Metadata).To(HaveKeyWithValue("backup_id", usable))
		})
	})

	DescribeTable("waits for a command that is changing the configuration", func(optionID, message string) {
		_, err := backup.NewBackupManager(dirs.Config).CreateBackup(backup.BackupOptions{Description: "before"})
		Expect(err).NotTo(HaveOccurred())
		system := filepath.Join(dirs.Config, "config", "system.yaml")
		Expect(os.WriteFile(system, []byte("git: [edited]\n"), 0o600)).To(Succeed())
		ctx := recovery.RecoveryContext{Operation: "config", Error: message, Timestamp: time.Now().Add(time.Minute)}
		options, err := manager.AnalyzeError(ctx)
		Expect(err).NotTo(HaveOccurred())
		index := slices.IndexFunc(options, func(option recovery.RecoveryOption) bool { return option.ID == optionID })
		Expect(index).To(BeNumerically(">=", 0))

		release, err := undoMgr.LockConfiguration()
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(release)
		read := func() string { // a reset removes the file
			data, _ := fs.ReadFile(os.DirFS(filepath.Dir(system)), "system.yaml")
			return string(data)
		}
		done := make(chan error, 1)
		go func() {
			_, err := manager.ExecuteRecovery(options[index], ctx)
			done <- err
		}()
		Consistently(read, "500ms").Should(ContainSubstring("edited"))
		release()
		Eventually(done, "10s").Should(Receive(BeNil()))
		Expect(read()).NotTo(ContainSubstring("edited"))
	},
		Entry("before it restores a backup", "restore-recent-backup", "something failed"),
		Entry("before it resets the configuration", "reset-config-defaults", "validation failed"),
	)

	It("reads the last failed run without changing or creating the database (#1695)", func() {
		ctx := context.Background()
		path := state.DefaultDBPath(os.Getenv("HOME"))
		Expect(recovery.LastFailedRun(ctx)).To(BeNil())
		Expect(path).NotTo(BeAnExistingFile())

		store, err := state.OpenBoltStore(path, 0o600)
		Expect(err).NotTo(HaveOccurred())
		Expect(store.CreateRun(ctx, state.TemplateRun{ID: "run-1", TemplateID: "databases", Status: state.RunStatusRunning, StartedAt: time.Unix(1, 0)})).To(Succeed())
		Expect(store.CompleteRun(ctx, "run-1", state.RunStatusFailed, "no space left")).To(Succeed())
		Expect(store.Close()).To(Succeed())
		before, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())

		GinkgoT().Setenv("TMPDIR", GinkgoT().TempDir())
		failed, err := recovery.LastFailedRun(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(failed.Error).To(ContainSubstring("no space left"))
		Expect(os.ReadFile(path)).To(Equal(before))
		Expect(os.ReadDir(os.Getenv("TMPDIR"))).To(BeEmpty(), "the copy must be gone")
	})
})
