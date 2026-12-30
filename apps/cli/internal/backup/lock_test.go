package backup_test

import (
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
)

var _ = Describe("Backup concurrency and locking", func() {
	var (
		base    string
		backups string
		manager *backup.BackupManager
	)

	BeforeEach(func() {
		base = GinkgoT().TempDir()
		backups = filepath.Join(base, "backups")
		configDir := filepath.Join(base, "config")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("git: {}\n"), 0o600)).To(Succeed())
		manager = backup.NewBackupManager(base)
	})

	listedIDs := func() []string {
		list, err := manager.ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())
		ids := make([]string, len(list))
		for i, entry := range list {
			ids[i] = entry.ID
		}
		return ids
	}

	onDiskIDs := func() []string {
		entries, err := os.ReadDir(backups)
		Expect(err).NotTo(HaveOccurred())
		var ids []string
		for _, entry := range entries {
			if entry.IsDir() && backup.ValidateID(entry.Name()) == nil {
				ids = append(ids, entry.Name())
			}
		}
		return ids
	}

	It("keeps parallel creates, deletes, and imports consistent in the backup list", func() {
		toDelete, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		keep, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())

		// Prepare a backup to import concurrently.
		staging, err := os.MkdirTemp(backups, ".devex-pull-*")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(staging, "metadata.json"), []byte(`{"id":"imported-race","type":"manual"}`), 0o600)).To(Succeed())

		// Pause the first index writer long enough for concurrent writers to
		// race against it if the index is not locked.
		var calls atomic.Int32
		firstInWrite := make(chan struct{})
		othersDone := make(chan struct{})
		DeferCleanup(backup.OnIndexWrite(func(file *os.File, data []byte) error {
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
			firstID  string
			secondID string
			firstErr error
			otherErr [3]error
			wg       sync.WaitGroup
		)

		wg.Go(func() {
			m := backup.NewBackupManager(base)
			var meta *backup.BackupMetadata
			meta, firstErr = m.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
			if meta != nil {
				firstID = meta.ID
			}
		})

		Eventually(firstInWrite, time.Second).Should(BeClosed())

		var othersWG sync.WaitGroup
		othersWG.Go(func() {
			m := backup.NewBackupManager(base)
			var meta *backup.BackupMetadata
			meta, otherErr[0] = m.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
			if meta != nil {
				secondID = meta.ID
			}
		})
		othersWG.Go(func() {
			m := backup.NewBackupManager(base)
			otherErr[1] = m.DeleteBackup(toDelete.ID)
		})
		othersWG.Go(func() {
			m := backup.NewBackupManager(base)
			_, otherErr[2] = m.ImportBackup("imported-race", staging)
		})
		go func() {
			othersWG.Wait()
			close(othersDone)
		}()

		wg.Wait()
		<-othersDone

		Expect(firstErr).NotTo(HaveOccurred())
		for _, err := range otherErr {
			Expect(err).NotTo(HaveOccurred())
		}
		expected := []string{keep.ID, firstID, secondID, "imported-race"}
		Expect(listedIDs()).To(ConsistOf(expected))
		Expect(onDiskIDs()).To(ConsistOf(expected))
		Expect(filepath.Join(backups, backup.LockFile)).NotTo(BeAnExistingFile())
	})

	It("prunes cleanly when parallel creates push automatic backups past MaxBackups", func() {
		// Seed MaxBackups automatic backups first so every parallel create below
		// triggers pruning concurrently.
		for range backup.MaxBackups {
			_, err := manager.CreateBackup(backup.BackupOptions{
				Type:       "auto",
				Compress:   false,
				MaxBackups: backup.MaxBackups,
			})
			Expect(err).NotTo(HaveOccurred())
		}

		// Every write, the ones that prune included, must hold the lock.
		var unlocked atomic.Int32
		DeferCleanup(backup.OnIndexWrite(func(file *os.File, data []byte) error {
			if release, err := filelock.Try(filepath.Join(backups, backup.LockFile)); err == nil {
				release()
				unlocked.Add(1)
			}
			_, err := file.Write(data)
			return err
		}))

		const workers = 6
		errs := make([]error, workers)
		var wg sync.WaitGroup
		for i := range workers {
			wg.Go(func() {
				m := backup.NewBackupManager(base)
				_, errs[i] = m.CreateBackup(backup.BackupOptions{
					Description: fmt.Sprintf("parallel-%d", i),
					Type:        "auto",
					Compress:    false,
					MaxBackups:  backup.MaxBackups,
				})
			})
		}
		wg.Wait()

		for _, err := range errs {
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(unlocked.Load()).To(BeZero())
		listed := listedIDs()
		Expect(listed).To(HaveLen(backup.MaxBackups))
		Expect(onDiskIDs()).To(ConsistOf(listed))
	})

	It("fails when another command deletes the backup before it is in the list", func() {
		DeferCleanup(backup.SetLockTimeout(5 * time.Second))
		Expect(os.MkdirAll(backups, 0o750)).To(Succeed())
		release, err := filelock.Try(filepath.Join(backups, backup.LockFile))
		Expect(err).NotTo(HaveOccurred())
		done := make(chan error, 1)
		go func() {
			_, err := manager.CreateBackup(backup.BackupOptions{Type: "manual"})
			done <- err
		}()
		var written []string
		Eventually(func() []string {
			written, _ = filepath.Glob(filepath.Join(backups, "backup-*", "metadata.json"))
			return written
		}).Should(HaveLen(1))
		// On Windows the file can still be open for a moment.
		Eventually(func() error { return os.RemoveAll(filepath.Dir(written[0])) }).Should(Succeed())
		release()

		Eventually(done, 5*time.Second).Should(Receive(MatchError(ContainSubstring("another command deleted its files"))))
		Expect(listedIDs()).To(BeEmpty())
	})

	It("waits for a command that is replacing the list instead of listing nothing", func() {
		created, err := manager.CreateBackup(backup.BackupOptions{Type: "manual"})
		Expect(err).NotTo(HaveOccurred())
		index := filepath.Join(backups, backup.MetadataFile)
		release, err := filelock.Try(filepath.Join(backups, backup.LockFile))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Rename(index, index+".moved")).To(Succeed())
		listed := make(chan []*backup.BackupMetadata, 1)
		go func() {
			list, _ := manager.ListBackups("", 0)
			listed <- list
		}()
		Consistently(listed, 100*time.Millisecond).ShouldNot(Receive())
		Expect(os.Rename(index+".moved", index)).To(Succeed())
		release()

		Eventually(listed, 5*time.Second).Should(Receive(ConsistOf(HaveField("ID", created.ID))))
	})

	It("fails instead of listing nothing when the command replacing the list takes too long", func() {
		DeferCleanup(backup.SetLockTimeout(20 * time.Millisecond))
		Expect(os.MkdirAll(backups, 0o750)).To(Succeed())
		release, err := filelock.Try(filepath.Join(backups, backup.LockFile))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(release)

		_, err = manager.ListBackups("", 0)

		Expect(err).To(MatchError(filelock.ErrHeld))
	})

	It("never prunes by an ID in the list that is a path", func() {
		outside := filepath.Join(base, "keep.txt")
		Expect(os.WriteFile(outside, nil, 0o600)).To(Succeed())
		Expect(os.MkdirAll(backups, 0o750)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(backups, backup.MetadataFile), []byte(`[{"id":"..","type":"auto"}]`), 0o600)).To(Succeed())

		created, err := manager.CreateBackup(backup.BackupOptions{Type: "auto", MaxBackups: 1})

		Expect(err).NotTo(HaveOccurred())
		Expect(outside).To(BeAnExistingFile())
		Expect(onDiskIDs()).To(ConsistOf(created.ID))
	})

	It("fails create and delete without changing anything when another command holds the lock", func() {
		existing, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		indexBefore, err := fs.ReadFile(os.DirFS(backups), backup.MetadataFile)
		Expect(err).NotTo(HaveOccurred())

		DeferCleanup(backup.SetLockTimeout(120 * time.Millisecond))
		release, err := filelock.Try(filepath.Join(backups, backup.LockFile))
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(release)

		// Reading the list takes no lock and still succeeds.
		Expect(listedIDs()).To(ConsistOf(existing.ID))

		_, err = manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).To(MatchError(And(
			ContainSubstring("another devex command is still updating the backup list"),
			ContainSubstring("nothing was changed"),
		)))

		err = manager.DeleteBackup(existing.ID)
		Expect(err).To(MatchError(And(
			ContainSubstring("another devex command is still updating the backup list"),
			ContainSubstring("nothing was changed"),
		)))

		Expect(onDiskIDs()).To(ConsistOf(existing.ID))
		Expect(fs.ReadFile(os.DirFS(backups), backup.MetadataFile)).To(Equal(indexBefore))
	})

	It("does not create the backups directory when DeleteBackup runs on a missing directory", func() {
		emptyBase := GinkgoT().TempDir()
		emptyBackups := filepath.Join(emptyBase, "backups")
		m := backup.NewBackupManager(emptyBase)

		err := m.DeleteBackup("backup-20261230-120000")
		Expect(err).To(MatchError(ContainSubstring("not found")))
		Expect(emptyBackups).NotTo(BeADirectory())
	})
})
