package undo_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/filelock"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Undo history concurrency, locking, and unique IDs", func() {
	var (
		baseDir   string
		configDir string
		stateDir  string
		manager   *undo.UndoManager
	)

	BeforeEach(func() {
		baseDir = GinkgoT().TempDir()
		configDir = filepath.Join(baseDir, "config")
		stateDir = version.StateDir(baseDir)
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("state: initial\n"), 0o600)).To(Succeed())
		manager = undo.NewUndoManager(baseDir)
	})

	It("assigns unique IDs in the same second so consecutive UndoLast calls succeed", func() {
		DeferCleanup(undo.FreezeClock(time.Date(2026, 12, 30, 9, 8, 9, 0, time.UTC)))

		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("v0\n"), 0o600)).To(Succeed())
		op1, err := manager.RecordOperation("config-change", "add a", "a", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		op2, err := manager.RecordOperation("config-change", "add b", "b", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("v2\n"), 0o600)).To(Succeed())
		op3, err := manager.RecordOperation("config-change", "add c", "c", nil)
		Expect(err).NotTo(HaveOccurred())

		Expect(op1.ID).To(Equal("config-change-20261230-090809"))
		Expect(op2.ID).To(Equal("config-change-20261230-090809-1"))
		Expect(op3.ID).To(Equal("config-change-20261230-090809-2"))

		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("v3\n"), 0o600)).To(Succeed())

		res, err := manager.UndoLast(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.OperationID).To(Equal(op3.ID))
		Expect(fs.ReadFile(os.DirFS(configDir), "config.yaml")).To(BeEquivalentTo("v2\n"))

		res, err = manager.UndoLast(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.OperationID).To(Equal(op2.ID))
		Expect(fs.ReadFile(os.DirFS(configDir), "config.yaml")).To(BeEquivalentTo("v1\n"))

		res, err = manager.UndoLast(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.OperationID).To(Equal(op1.ID))
		Expect(fs.ReadFile(os.DirFS(configDir), "config.yaml")).To(BeEquivalentTo("v0\n"))
	})

	It("does not use the ID of an operation again that left the history", func() {
		DeferCleanup(undo.FreezeClock(time.Date(2026, 12, 30, 9, 8, 9, 0, time.UTC)))
		used := map[string]bool{}
		for range undo.MaxUndoHistory + 3 {
			op, err := manager.RecordOperation("config-change", "add a", "a", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(used).NotTo(HaveKey(op.ID))
			used[op.ID] = true
		}
	})

	It("makes no backup when the history can't be read", func() {
		_, err := manager.RecordOperation("config-change", "add a", "a", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(stateDir, undo.UndoHistoryFile), []byte("broken"), 0o600)).To(Succeed())

		_, err = manager.RecordOperation("config-change", "add b", "b", nil)

		Expect(err).To(MatchError(ContainSubstring("failed to get history")))
		Expect(backup.NewBackupManager(baseDir).ListBackups("", 0)).To(HaveLen(1))
	})

	It("keeps concurrent RecordOperation and UpdateOperation changes in history", func() {
		seed, err := manager.RecordOperation("config-change", "seed", "seed", nil)
		Expect(err).NotTo(HaveOccurred())

		var calls atomic.Int32
		firstInWrite := make(chan struct{})
		othersDone := make(chan struct{})
		DeferCleanup(undo.OnHistoryWrite(func(file *os.File, data []byte) error {
			if calls.Add(1) == 1 {
				close(firstInWrite)
				select {
				case <-othersDone:
				case <-time.After(150 * time.Millisecond):
				}
			}
			_, err := file.Write(data)
			return err
		}))

		var (
			opA, opB *undo.UndoOperation
			errA     error
			errB     error
			errUpd   error
			wg       sync.WaitGroup
		)

		wg.Go(func() {
			m := undo.NewUndoManager(baseDir)
			opA, errA = m.RecordOperation("config-change", "op A", "a", nil)
		})

		Eventually(firstInWrite, time.Second).Should(BeClosed())

		var othersWG sync.WaitGroup
		othersWG.Go(func() {
			m := undo.NewUndoManager(baseDir)
			opB, errB = m.RecordOperation("config-change", "op B", "b", nil)
		})
		othersWG.Go(func() {
			m := undo.NewUndoManager(baseDir)
			errUpd = m.UpdateOperation(seed.ID)
		})
		go func() {
			othersWG.Wait()
			close(othersDone)
		}()

		wg.Wait()
		<-othersDone

		Expect(errA).NotTo(HaveOccurred())
		Expect(errB).NotTo(HaveOccurred())
		Expect(errUpd).NotTo(HaveOccurred())
		Expect(opA.ID).NotTo(Equal(opB.ID))

		ops, err := manager.GetUndoableOperations(0)
		Expect(err).NotTo(HaveOccurred())
		Expect(ops).To(ConsistOf(
			HaveField("ID", seed.ID),
			HaveField("ID", opA.ID),
			HaveField("ID", opB.ID),
		))

		updated, err := manager.GetOperationDetails(seed.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(updated.VersionTo).NotTo(BeEmpty())
		Expect(filepath.Glob(filepath.Join(stateDir, undo.UndoHistoryFile+".tmp-*"))).To(BeEmpty())
		Expect(filepath.Join(stateDir, undo.UndoLockFile)).NotTo(BeAnExistingFile())
	})

	It("does not hold the history lock during UndoOperation restore and preserves concurrent records", func() {
		opA, err := manager.RecordOperation("config-change", "op A", "a", nil)
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(undo.SetLockTimeout(150 * time.Millisecond))

		var (
			opB  *undo.UndoOperation
			errB error
		)
		DeferCleanup(undo.AfterUndoRestore(func() {
			other := undo.NewUndoManager(baseDir)
			opB, errB = other.RecordOperation("config-change", "op B during restore", "b", nil)
		}))

		res, err := manager.UndoOperation(opA.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(res.Success).To(BeTrue())
		Expect(errB).NotTo(HaveOccurred())
		Expect(opB).NotTo(BeNil())

		// opB must still be undoable while opA is marked undone and LastUndo is set.
		gotA, err := manager.GetOperationDetails(opA.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(gotA.CanUndo).To(BeFalse())

		gotB, err := manager.GetOperationDetails(opB.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(gotB.CanUndo).To(BeTrue())

		summary, err := manager.GetUndoSummary()
		Expect(err).NotTo(HaveOccurred())
		Expect(summary.LastUndo).NotTo(BeNil())
	})

	It("keeps the previous history file intact when an atomic write fails halfway", func() {
		seed, err := manager.RecordOperation("config-change", "seed", "seed", nil)
		Expect(err).NotTo(HaveOccurred())

		before, err := fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(undo.OnHistoryWrite(func(file *os.File, data []byte) error {
			_, _ = file.Write(data[:len(data)/2])
			return errors.New("no space left on device")
		}))

		_, err = manager.RecordOperation("config-change", "fails", "x", nil)
		Expect(err).To(MatchError(ContainSubstring("no space left on device")))

		Expect(fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)).To(Equal(before))
		Expect(filepath.Glob(filepath.Join(stateDir, undo.UndoHistoryFile+".tmp-*"))).To(BeEmpty())

		ops, err := manager.GetUndoableOperations(0)
		Expect(err).NotTo(HaveOccurred())
		Expect(ops).To(ConsistOf(HaveField("ID", seed.ID)))
	})

	It("fails write operations without changing history when another command holds the lock", func() {
		seed, err := manager.RecordOperation("config-change", "seed", "seed", nil)
		Expect(err).NotTo(HaveOccurred())
		before, err := fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(undo.SetLockTimeout(120 * time.Millisecond))
		release, err := filelock.Try(filepath.Join(stateDir, undo.UndoLockFile))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(release)

		busy := MatchError(And(
			ContainSubstring("another devex command is still updating the undo history"),
			ContainSubstring("the history was not changed"),
		))
		_, err = manager.RecordOperation("config-change", "blocked", "b", nil)
		Expect(err).To(busy)
		Expect(manager.UpdateOperation(seed.ID)).To(busy)
		Expect(manager.CleanupOldOperations()).To(busy)

		Expect(fs.ReadFile(os.DirFS(stateDir), undo.UndoHistoryFile)).To(Equal(before))
	})

	It("undoes nothing while another command changes the configuration", func() {
		DeferCleanup(undo.SetLockTimeout(100 * time.Millisecond))
		operation, err := manager.RecordOperation("init", "Initialized", "", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(configDir, "new.yaml"), []byte("new: true\n"), 0o600)).To(Succeed())
		Expect(manager.UpdateOperation(operation.ID)).To(Succeed())
		release, err := manager.LockConfiguration()
		Expect(err).NotTo(HaveOccurred())

		_, err = manager.UndoLast(true)
		Expect(err).To(MatchError(ContainSubstring("another devex command is still changing the configuration")))
		Expect(filepath.Join(configDir, "new.yaml")).To(BeAnExistingFile())

		release()
		_, err = manager.UndoLast(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(configDir, "new.yaml")).NotTo(BeAnExistingFile())
	})

	It("keeps other commands out until its version is recorded", func() {
		operation, err := manager.RecordOperation("init", "Initialized", "", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(configDir, "new.yaml"), []byte("new: true\n"), 0o600)).To(Succeed())
		Expect(manager.UpdateOperation(operation.ID)).To(Succeed())
		var lockErr error
		DeferCleanup(undo.AfterUndoRestore(func() {
			restore := undo.SetLockTimeout(50 * time.Millisecond)
			defer restore()
			var release func()
			if release, lockErr = undo.NewUndoManager(baseDir).LockConfiguration(); lockErr == nil {
				release()
			}
		}))

		_, err = manager.UndoLast(true)
		Expect(err).NotTo(HaveOccurred())
		Expect(lockErr).To(MatchError(ContainSubstring("another devex command is still changing the configuration")))
	})

	It("rolls back to the version from before when the backup is damaged", func() {
		vm := version.NewVersionManager(baseDir)
		before, err := vm.UpdateVersion("before", nil)
		Expect(err).NotTo(HaveOccurred())
		operation, err := manager.RecordOperation("config-change", "changed", "config", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(operation.VersionFrom).To(Equal(before.Version))
		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("state: changed\n"), 0o600)).To(Succeed())
		damaged, err := backup.NewBackupManager(baseDir).BackupDir(operation.BackupID)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.RemoveAll(damaged)).To(Succeed())
		Expect(os.MkdirAll(damaged, 0o750)).To(Succeed())

		result, err := manager.UndoOperation(operation.ID, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.RestoredFrom).To(Equal("version"))
		Expect(fs.ReadFile(os.DirFS(configDir), "config.yaml")).To(BeEquivalentTo("state: initial\n"))
	})

	It("locks CleanupOldOperations and does not create state dir when no history exists", func() {
		emptyBase := GinkgoT().TempDir()
		emptyState := version.StateDir(emptyBase)
		Expect(undo.NewUndoManager(emptyBase).CleanupOldOperations()).To(Succeed())
		Expect(filepath.Join(emptyState, undo.UndoHistoryFile)).NotTo(BeAnExistingFile())

		// Write more than MaxUndoHistory entries directly, then run
		// CleanupOldOperations concurrently with RecordOperation.
		var rawOps string
		for i := range undo.MaxUndoHistory + 2 {
			if i > 0 {
				rawOps += ","
			}
			ts := time.Date(2026, 12, 30, 8, 0, i, 0, time.UTC).Format(time.RFC3339)
			rawOps += fmt.Sprintf(`{"id":"add-old-%d","timestamp":%q,"operation":"add","description":"old %d","can_undo":true}`, i, ts, i)
		}
		Expect(os.MkdirAll(stateDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stateDir, undo.UndoHistoryFile), []byte(`{"operations":[`+rawOps+`]}`), 0o600)).To(Succeed())

		var calls atomic.Int32
		firstInWrite := make(chan struct{})
		secondDone := make(chan struct{})
		DeferCleanup(undo.OnHistoryWrite(func(file *os.File, data []byte) error {
			if calls.Add(1) == 1 {
				close(firstInWrite)
				select {
				case <-secondDone:
				case <-time.After(150 * time.Millisecond):
				}
			}
			_, err := file.Write(data)
			return err
		}))

		var (
			cleanupErr error
			recOp      *undo.UndoOperation
			recErr     error
			wg         sync.WaitGroup
		)
		wg.Go(func() {
			cleanupErr = undo.NewUndoManager(baseDir).CleanupOldOperations()
		})
		Eventually(firstInWrite, time.Second).Should(BeClosed())
		go func() {
			defer close(secondDone)
			recOp, recErr = undo.NewUndoManager(baseDir).RecordOperation("config-change", "concurrent new", "n", nil)
		}()
		wg.Wait()
		<-secondDone

		Expect(cleanupErr).NotTo(HaveOccurred())
		Expect(recErr).NotTo(HaveOccurred())
		got, err := manager.GetOperationDetails(recOp.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(got.Description).To(Equal("concurrent new"))
	})
})
