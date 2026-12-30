package backup_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

var _ = Describe("Restore rollback", func() {
	var (
		readable  os.FileMode = 0o755
		private   os.FileMode = 0o700
		manager   *backup.BackupManager
		base      string
		configDir string
	)

	BeforeEach(func() {
		base = GinkgoT().TempDir()
		configDir = filepath.Join(base, "config")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		manager = backup.NewBackupManager(base)
	})

	preRestoreBackups := func() []*backup.BackupMetadata {
		backups, err := manager.ListBackups("pre-restore", 0)
		Expect(err).NotTo(HaveOccurred())
		return backups
	}

	It("puts the previous files back from the pre-restore backup when restoring fails", func() {
		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("old-a\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "b.yaml"), []byte("old-b\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())

		// The archive changes a.yaml before it fails.
		replaceArchive(manager, saved.ID, archiveEntry{"a.yaml", "partial\n"}, archiveEntry{"../escape", "x"})

		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("current-a\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "b.yaml"), []byte("current-b\n"), 0o600)).To(Succeed())

		err = manager.RestoreBackup(saved.ID, "")
		Expect(err).To(HaveOccurred())
		preRestore := preRestoreBackups()
		Expect(preRestore).To(HaveLen(1))
		Expect(err).To(MatchError(And(
			ContainSubstring("failed to extract backup"),
			ContainSubstring("every file from before was put back from backup "+preRestore[0].ID),
		)))

		Expect(fs.ReadFile(os.DirFS(configDir), "a.yaml")).To(BeEquivalentTo("current-a\n"))
		Expect(fs.ReadFile(os.DirFS(configDir), "b.yaml")).To(BeEquivalentTo("current-b\n"))
	})

	It("tries only once to put the previous configuration back and keeps its folder permissions", func() {
		sub := filepath.Join(configDir, "sub")
		Expect(os.Mkdir(sub, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(sub, "item.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "locked.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Chmod(sub, readable)).To(Succeed())
		before, err := os.Stat(sub)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(backup.FailRestoring(configDir, "locked.yaml", os.ErrPermission))

		err = manager.RestoreBackup(saved.ID, "")

		Expect(preRestoreBackups()).To(HaveLen(1))
		Expect(err).To(MatchError(And(
			ContainSubstring("failed to extract backup"),
			ContainSubstring("failed to restore files"),
			ContainSubstring("the configuration from before the restore is kept in backup "+preRestoreBackups()[0].ID),
		)))
		Expect(err).To(MatchError(os.ErrPermission))
		after, err := os.Stat(sub)
		Expect(err).NotTo(HaveOccurred())
		Expect(after.Mode()).To(Equal(before.Mode()))
	})

	It("does not open an empty configuration folder to others when a restore fails", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no such permissions")
		}
		file := filepath.Join(configDir, "a.yaml")
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		Expect(os.Chmod(configDir, readable)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		replaceArchive(manager, saved.ID, archiveEntry{"../escape", "x"})
		Expect(os.Remove(file)).To(Succeed())
		Expect(os.Chmod(configDir, private)).To(Succeed())

		Expect(manager.RestoreBackup(saved.ID, "")).NotTo(Succeed())

		info, err := os.Stat(configDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(private))
	})

	It("restores an uncompressed backup with no files and rolls back over an empty config directory", func() {
		empty, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: false})
		Expect(err).NotTo(HaveOccurred())
		Expect(empty.Files).To(BeEmpty())
		Expect(manager.RestoreBackup(empty.ID, "")).To(Succeed())

		// Also verify rollback when the existing config dir is empty and the
		// restore target archive is corrupt.
		bad, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		dir, err := manager.BackupDir(bad.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "config.tar.gz"), []byte("not gzip"), 0o600)).To(Succeed())

		err = manager.RestoreBackup(bad.ID, "")
		Expect(err).To(HaveOccurred())
		preRestore := preRestoreBackups()
		Expect(preRestore).To(HaveLen(2))
		Expect(err).To(MatchError(ContainSubstring("every file from before was put back from backup ")))
	})

	It("restores an archive when the metadata names no files", func() {
		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("old\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		dir, err := manager.BackupDir(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"id":"`+saved.ID+`"}`), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("new\n"), 0o600)).To(Succeed())

		Expect(manager.RestoreBackup(saved.ID, "")).To(Succeed())

		Expect(fs.ReadFile(os.DirFS(configDir), "a.yaml")).To(BeEquivalentTo("old\n"))
	})
})
