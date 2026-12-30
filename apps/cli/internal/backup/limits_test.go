package backup_test

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
)

var _ = Describe("Compressed backup limits", func() {
	var (
		manager   *backup.BackupManager
		base      string
		configDir string
		backups   string
	)

	BeforeEach(func() {
		base = GinkgoT().TempDir()
		configDir = filepath.Join(base, "config")
		backups = filepath.Join(base, "backups")
		Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
		manager = backup.NewBackupManager(base)
	})

	writeConfig := func(name string, size int) {
		path := filepath.Join(configDir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(strings.Repeat("x", size)), 0o600)).To(Succeed())
	}

	// makeArchive writes a compressed backup directly so restore limits can be
	// checked independently of creation limits.
	makeArchive := func(files map[string]int) string {
		writeConfig("seed.yaml", 1)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())
		dir, err := manager.BackupDir(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		file, err := os.Create(filepath.Join(dir, "config.tar.gz"))
		Expect(err).NotTo(HaveOccurred())
		compressed := gzip.NewWriter(file)
		archive := tar.NewWriter(compressed)
		for name, size := range files {
			Expect(archive.WriteHeader(&tar.Header{
				Name:     name,
				Mode:     0o600,
				Size:     int64(size),
				Typeflag: tar.TypeReg,
			})).To(Succeed())
			_, err = archive.Write([]byte(strings.Repeat("a", size)))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(archive.Close()).To(Succeed())
		Expect(compressed.Close()).To(Succeed())
		Expect(file.Close()).To(Succeed())
		return saved.ID
	}

	DescribeTable("allows at the limit and refuses just over it on create",
		func(fileLimit, totalLimit int64, countLimit int, okFiles, overFiles map[string]int, wantErr []string) {
			DeferCleanup(backup.SetArchiveLimits(fileLimit, totalLimit, countLimit))

			for name, size := range okFiles {
				writeConfig(name, size)
			}
			saved, err := manager.CreateBackup(backup.BackupOptions{
				Type:              "manual",
				Compress:          true,
				RequireCompressed: true,
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(saved.Files).To(Equal([]string{"config.tar.gz"}))

			Expect(os.RemoveAll(configDir)).To(Succeed())
			Expect(os.MkdirAll(configDir, 0o750)).To(Succeed())
			for name, size := range overFiles {
				writeConfig(name, size)
			}

			_, err = manager.CreateBackup(backup.BackupOptions{
				Type:              "manual",
				Compress:          true,
				RequireCompressed: true,
			})
			Expect(err).To(HaveOccurred())
			for _, sub := range wantErr {
				Expect(err.Error()).To(ContainSubstring(sub))
			}
			Expect(err.Error()).To(ContainSubstring("--compress=false"))
			Expect(filepath.Glob(filepath.Join(backups, "backup-*"))).To(ConsistOf(filepath.Join(backups, saved.ID)))
			Expect(manager.ListBackups("", 0)).To(ConsistOf(HaveField("ID", saved.ID)))
		},
		Entry("per-file size", int64(10), int64(100), 10,
			map[string]int{"ok.yaml": 10},
			map[string]int{"big.yaml": 11},
			[]string{"big.yaml", "10 bytes"},
		),
		Entry("total size", int64(10), int64(15), 10,
			map[string]int{"a.yaml": 8, "b.yaml": 7},
			map[string]int{"a.yaml": 8, "b.yaml": 8},
			[]string{"15 bytes"},
		),
		Entry("file count", int64(100), int64(1000), 3,
			map[string]int{"1.yaml": 1, "2.yaml": 1, "3.yaml": 1},
			map[string]int{"1.yaml": 1, "2.yaml": 1, "3.yaml": 1, "4.yaml": 1},
			[]string{"limit: 3"},
		),
	)

	DescribeTable("allows at the limit and refuses just over it on restore",
		func(fileLimit, totalLimit int64, countLimit int, okFiles, overFiles map[string]int, wantErr []string) {
			okID := makeArchive(okFiles)
			overID := makeArchive(overFiles)

			DeferCleanup(backup.SetArchiveLimits(fileLimit, totalLimit, countLimit))

			Expect(os.RemoveAll(configDir)).To(Succeed())
			Expect(manager.RestoreBackup(okID, "")).To(Succeed())

			Expect(os.RemoveAll(configDir)).To(Succeed())
			err := manager.RestoreBackup(overID, "")
			Expect(err).To(HaveOccurred())
			for _, sub := range wantErr {
				Expect(err.Error()).To(ContainSubstring(sub))
			}
		},
		Entry("per-file size", int64(10), int64(100), 10,
			map[string]int{"ok.yaml": 10},
			map[string]int{"big.yaml": 11},
			[]string{"big.yaml", "10 bytes"},
		),
		Entry("total size", int64(10), int64(15), 10,
			map[string]int{"a.yaml": 8, "b.yaml": 7},
			map[string]int{"a.yaml": 8, "b.yaml": 8},
			[]string{"15 bytes"},
		),
		Entry("file count", int64(100), int64(1000), 3,
			map[string]int{"1.yaml": 1, "2.yaml": 1, "3.yaml": 1},
			map[string]int{"1.yaml": 1, "2.yaml": 1, "3.yaml": 1, "4.yaml": 1},
			[]string{"limit: 3"},
		),
	)

	It("stores an automatic backup uncompressed when a file exceeds the limit and can restore it", func() {
		DeferCleanup(backup.SetArchiveLimits(10, 100, 10))
		writeConfig("small.yaml", 4)
		writeConfig("large.yaml", 25)

		saved, err := manager.CreateBackup(backup.BackupOptions{
			Type:     "auto",
			Compress: true,
		})
		Expect(err).NotTo(HaveOccurred())
		dir, err := manager.BackupDir(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.Join(dir, "config.tar.gz")).NotTo(BeAnExistingFile())
		Expect(saved.Files).To(ConsistOf(
			filepath.Join("config", "small.yaml"),
			filepath.Join("config", "large.yaml"),
		))

		Expect(os.WriteFile(filepath.Join(configDir, "large.yaml"), []byte("changed"), 0o600)).To(Succeed())
		Expect(manager.RestoreBackup(saved.ID, "")).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(configDir), "large.yaml")).To(BeEquivalentTo(strings.Repeat("x", 25)))
	})

	It("restores a compressed backup next to an existing large file", func() {
		DeferCleanup(backup.SetArchiveLimits(10, 100, 10))
		writeConfig("small.yaml", 4)
		saved, err := manager.CreateBackup(backup.BackupOptions{Type: "manual", Compress: true})
		Expect(err).NotTo(HaveOccurred())

		writeConfig("small.yaml", 6)
		writeConfig("huge.yaml", 30)

		Expect(manager.RestoreBackup(saved.ID, "")).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(configDir), "small.yaml")).To(BeEquivalentTo("xxxx"))

		// The pre-restore backup holds the huge file uncompressed and can also be restored.
		preRestore, err := manager.ListBackups("pre-restore", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(preRestore).To(HaveLen(1))
		Expect(os.Remove(filepath.Join(configDir, "huge.yaml"))).To(Succeed())
		Expect(manager.RestoreBackup(preRestore[0].ID, "")).To(Succeed())
		Expect(fs.ReadFile(os.DirFS(configDir), "huge.yaml")).To(BeEquivalentTo(strings.Repeat("x", 30)))
	})

	It("returns success when only pruning old automatic backups fails", func() {
		writeConfig("config.yaml", 5)
		first, err := manager.CreateBackup(backup.BackupOptions{
			Type:       "auto",
			Compress:   true,
			MaxBackups: 1,
		})
		Expect(err).NotTo(HaveOccurred())

		// Allow registering the new backup, then fail the index write inside pruning.
		writes := 0
		DeferCleanup(backup.OnIndexWrite(func(file *os.File, data []byte) error {
			writes++
			if writes > 1 {
				return errors.New("prune index write failed")
			}
			_, err := file.Write(data)
			return err
		}))

		second, err := manager.CreateBackup(backup.BackupOptions{
			Type:       "auto",
			Compress:   true,
			MaxBackups: 1,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(writes).To(BeNumerically(">=", 2))
		_, err = manager.BackupDir(second.ID)
		Expect(err).NotTo(HaveOccurred())
		listed, err := manager.ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(listed).To(ContainElement(HaveField("ID", second.ID)))
		Expect(first.ID).NotTo(Equal(second.ID))
	})
})
