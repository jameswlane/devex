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
		denied                = func() error { return os.ErrPermission }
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

	setMode := func(path string, mode os.FileMode) {
		GinkgoHelper()
		Expect(os.Chmod(path, mode)).To(Succeed())
	}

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
		setMode(sub, readable)
		before, err := os.Stat(sub)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(backup.BeforeRestoring(configDir, "locked.yaml", denied))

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
		Expect(fs.ReadFile(os.DirFS(configDir), "locked.yaml")).To(BeEquivalentTo("v1\n"))
	})

	It("removes the files and folders a failed restore added", func() {
		kept := filepath.Join(configDir, "kept.yaml")
		Expect(os.WriteFile(kept, []byte("v1\n"), 0o600)).To(Succeed())
		added := filepath.Join(configDir, "added")
		Expect(os.Mkdir(added, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(added, "a.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "z.yaml"), []byte("v1\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.RemoveAll(added)).To(Succeed())
		Expect(os.WriteFile(kept, []byte("v2\n"), 0o600)).To(Succeed())
		DeferCleanup(backup.BeforeRestoring(configDir, "z.yaml", denied))
		Expect(os.Remove(filepath.Join(configDir, "z.yaml"))).To(Succeed())

		Expect(manager.RestoreBackup(saved.ID, "")).To(MatchError(ContainSubstring("every file from before was put back")))

		entries, err := os.ReadDir(configDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(HaveExactElements(HaveField("Name()", "kept.yaml")))
		content, err := fs.ReadFile(os.DirFS(configDir), "kept.yaml")
		Expect(err).NotTo(HaveOccurred())
		Expect(string(content)).To(Equal("v2\n"))
	})

	DescribeTable("puts folder permissions back when setting the final ones fails", func(emptied bool) {
		if runtime.GOOS == "windows" {
			Skip("Windows has no such permissions")
		}
		sub := filepath.Join(configDir, "sub")
		Expect(os.Mkdir(sub, private)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(sub, "a.yaml"), nil, 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "z.yaml"), nil, 0o600)).To(Succeed())
		setMode(configDir, private)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		if emptied {
			Expect(os.RemoveAll(sub)).To(Succeed())
			Expect(os.Remove(filepath.Join(configDir, "z.yaml"))).To(Succeed())
		}
		setMode(configDir, readable)
		DeferCleanup(backup.BeforeRestoring(configDir, "z.yaml", func() error { return os.RemoveAll(sub) }))

		Expect(manager.RestoreBackup(saved.ID, "")).To(MatchError(ContainSubstring("failed to restore folder permissions")))

		info, err := os.Stat(configDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode().Perm()).To(Equal(readable))
	},
		Entry("with files from before", false),
		Entry("without files from before", true),
	)

	It("removes added files from a folder that is already read-only again", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no such permissions")
		}
		// Final permissions are set in reverse order: first readonly, then gone.
		gone, readonly := filepath.Join(configDir, "gone"), filepath.Join(configDir, "readonly")
		for _, dir := range []string{gone, readonly} {
			Expect(os.Mkdir(dir, private)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(dir, "a.yaml"), nil, 0o600)).To(Succeed())
		}
		Expect(os.WriteFile(filepath.Join(configDir, "z.yaml"), nil, 0o600)).To(Succeed())
		setMode(readonly, 0o500)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		setMode(readonly, private)
		Expect(os.RemoveAll(gone)).To(Succeed())
		Expect(os.RemoveAll(readonly)).To(Succeed())
		DeferCleanup(backup.BeforeRestoring(configDir, "z.yaml", func() error { return os.RemoveAll(gone) }))

		Expect(manager.RestoreBackup(saved.ID, "")).To(MatchError(ContainSubstring("failed to restore folder permissions")))

		Expect(readonly).NotTo(BeAnExistingFile())
	})

	It("does not open an empty configuration folder to others when a restore fails", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows has no such permissions")
		}
		file := filepath.Join(configDir, "a.yaml")
		Expect(os.WriteFile(file, nil, 0o600)).To(Succeed())
		setMode(configDir, readable)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		replaceArchive(manager, saved.ID, archiveEntry{"../escape", "x"})
		Expect(os.Remove(file)).To(Succeed())
		setMode(configDir, private)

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

	DescribeTable("restores a backup when the metadata names no files", func(compress bool) {
		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("old\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: compress})
		Expect(err).NotTo(HaveOccurred())
		dir, err := manager.BackupDir(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(filepath.Join(dir, "metadata.json"), []byte(`{"id":"`+saved.ID+`"}`), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "a.yaml"), []byte("new\n"), 0o600)).To(Succeed())

		Expect(manager.RestoreBackup(saved.ID, "")).To(Succeed())

		Expect(fs.ReadFile(os.DirFS(configDir), "a.yaml")).To(BeEquivalentTo("old\n"))
	},
		Entry("compressed", true),
		Entry("uncompressed", false),
	)

	It("previews a restore and a deletion without changing anything (#1695)", func() {
		same, edited := filepath.Join(configDir, "same.yaml"), filepath.Join(configDir, "edited.yaml")
		Expect(os.WriteFile(same, []byte("same\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(edited, []byte("old\n"), 0o600)).To(Succeed())
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.WriteFile(edited, []byte("new\n"), 0o600)).To(Succeed())

		Expect(manager.PreviewRestore(saved.ID)).To(Equal([]string{edited}))
		Expect(os.ReadFile(edited)).To(BeEquivalentTo("new\n"))
		Expect(preRestoreBackups()).To(BeEmpty())
		folder, err := manager.PreviewDelete(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(folder).To(BeADirectory())

		_, err = manager.PreviewRestore("backup-missing")
		Expect(err).To(HaveOccurred())
		_, err = manager.PreviewDelete("backup-missing")
		Expect(err).To(MatchError(ContainSubstring("not found")))
		_, err = manager.PreviewDelete("../escape")
		Expect(err).To(HaveOccurred())
	})
})
