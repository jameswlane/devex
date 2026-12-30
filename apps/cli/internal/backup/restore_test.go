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

	It("stops with one pre-restore backup and restores folder permissions when rollback also fails", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs a root-owned file this user can read but not write")
		}
		// /etc/hosts is readable by every user and owned by root on Linux and macOS.
		if _, err := os.Stat("/etc/hosts"); err != nil {
			Skip("requires /etc/hosts: " + err.Error())
		}
		subDir := filepath.Join(configDir, "sub")
		Expect(os.MkdirAll(subDir, 0o700)).To(Succeed())
		Expect(os.Chmod(subDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(subDir, "item.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		Expect(os.Symlink("/etc/hosts", filepath.Join(configDir, "hosts"))).To(Succeed())

		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())

		// Widen sub to 0755 so the pre-restore backup records 0755 while the
		// target backup records 0700; prepareFolders narrows it to 0700 and
		// setFolderPermissions must put 0755 back even when rollback unpacking fails.
		Expect(os.Chmod(subDir, readable)).To(Succeed())

		err = manager.RestoreBackup(saved.ID, "")
		Expect(err).To(HaveOccurred())
		preRestore := preRestoreBackups()
		Expect(preRestore).To(HaveLen(1))
		Expect(err).To(MatchError(And(
			ContainSubstring("failed to extract backup"),
			ContainSubstring("failed to restore files"),
			ContainSubstring("the configuration from before the restore is kept in backup "+preRestore[0].ID),
		)))
		Expect(err).To(MatchError(os.ErrPermission))

		info, statErr := os.Stat(subDir)
		Expect(statErr).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(readable))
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
