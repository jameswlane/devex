package version_test

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Version rollback", func() {
	var vm *version.VersionManager
	var bm *backup.BackupManager
	var base, dir string
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		bm = backup.NewBackupManager(base)
		vm = version.NewVersionManager(base)
		dir = bm.ConfigDir()
		writeFile(dir, "a.yaml", "old")
	})
	It("protects templates and migrations and removes only known extras", func() {
		writeFile(dir, "templates/custom/a.yaml", "before")
		writeFile(dir, "migrations/a.json", "{}")
		first := update(vm)
		writeFile(dir, "known.yaml", "known")
		update(vm)
		Expect(os.Remove(filepath.Join(dir, "known.yaml"))).To(Succeed())
		newest := update(vm)
		Expect(bm.DeleteBackup(newest.BackupID)).To(Succeed())
		writeFile(dir, "known.yaml", "edited")
		writeFile(dir, "templates/custom/a.yaml", "after")
		writeFile(dir, "migrations/a.json", "new")
		writeFile(dir, "fresh.yaml", "fresh")
		writeFile(dir, "touched.yaml", "edited")
		writeFile(dir, config.ShippedManifestFile, fmt.Sprintf(`{"files":{"fresh.yaml":"%x","touched.yaml":"%x"}}`, sha256.Sum256([]byte("fresh")), sha256.Sum256([]byte("original"))))
		result, err := vm.RollbackToVersion("v" + first.Version)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Removed).To(ConsistOf(HaveField("Path", "known.yaml"), HaveField("Path", "fresh.yaml")))
		Expect(result.Kept).To(ConsistOf(HaveField("Path", "touched.yaml"), HaveField("Path", config.ShippedManifestFile)))
		Expect(result.Restored).To(BeEmpty())
		Expect(fs.ReadFile(os.DirFS(dir), "templates/custom/a.yaml")).To(Equal([]byte("after")))
		Expect(fs.ReadFile(os.DirFS(dir), "migrations/a.json")).To(Equal([]byte("new")))
	})
	DescribeTable("handles a case-only change of name", func(fail bool) {
		lower := filepath.Join(dir, "a.yaml")
		_, err := os.Stat(filepath.Join(dir, "A.yaml"))
		if err != nil {
			Expect(os.IsNotExist(err)).To(BeTrue())
		}
		insensitive := err == nil
		first := update(vm)
		Expect(os.Remove(lower)).To(Succeed())
		writeFile(dir, "A.yaml", "new")
		second := update(vm)
		if fail {
			failStateWrite(version.HistoryFile)
		}
		result, err := vm.RollbackToVersion(first.Version)
		files := os.DirFS(dir)
		if fail {
			Expect(err).To(MatchError(ContainSubstring("put back")))
			Expect(fs.ReadFile(files, "A.yaml")).To(Equal([]byte("new")))
			Expect(vm.GetCurrentVersion()).To(HaveField("Version", second.Version))
			if !insensitive {
				Expect(lower).NotTo(BeAnExistingFile())
			}
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(fs.ReadFile(files, "a.yaml")).To(Equal([]byte("old")))
		Expect(result.Kept).To(BeEmpty())
		if insensitive {
			Expect(result.Removed).To(BeEmpty())
		} else {
			Expect(result.Removed).To(ConsistOf(HaveField("Path", "A.yaml")))
			Expect(filepath.Join(dir, "A.yaml")).NotTo(BeAnExistingFile())
		}
	}, Entry("restores the older content", false), Entry("puts the newer content back if history fails", true))
	It("makes no safety backup when files match", func() {
		info := update(vm)
		result, err := vm.RollbackToVersion(info.Version)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.BackupID).To(BeEmpty())
		Expect(bm.ListBackups("", 0)).To(HaveLen(1))
	})
	DescribeTable("leaves files and history intact on failure", func(fault, reason string) {
		first := update(vm)
		writeFile(dir, "a.yaml", "edited")
		second := update(vm)
		switch fault {
		case "history":
			failStateWrite(version.HistoryFile)
		case "safety":
			path := filepath.Join(base, "backups", backup.LockFile)
			if err := os.Remove(path); err != nil {
				Expect(os.IsNotExist(err)).To(BeTrue())
			}
			Expect(os.Mkdir(path, 0750)).To(Succeed())
		case "deleted":
			Expect(bm.DeleteBackup(first.BackupID)).To(Succeed())
		case "damaged":
			path, err := bm.BackupDir(first.BackupID)
			Expect(err).NotTo(HaveOccurred())
			writeFile(path, "config.tar.gz", "broken")
		}
		_, err := vm.RollbackToVersion(first.Version)
		Expect(err).To(MatchError(ContainSubstring(reason)))
		Expect(fs.ReadFile(os.DirFS(dir), "a.yaml")).To(Equal([]byte("edited")))
		Expect(vm.ListVersions()).To(HaveLen(2))
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", second.Version))
	}, Entry("history write", "history", "put back"), Entry("safety backup", "safety", "pre-rollback"), Entry("deleted backup", "deleted", "nothing was rolled back"), Entry("damaged backup", "damaged", "nothing was rolled back"))
	It("puts back overwritten files when another path cannot be restored", func() {
		writeFile(dir, "z.yaml", "another")
		first := update(vm)
		writeFile(dir, "a.yaml", "edited")
		Expect(os.Remove(filepath.Join(dir, "z.yaml"))).To(Succeed())
		writeFile(dir, "z.yaml/kept", "mine")
		_, err := vm.RollbackToVersion(first.Version)
		Expect(err).To(HaveOccurred())
		Expect(bm.ListBackups("", 0)).To(ContainElement(HaveField("Type", "pre-rollback")))
		Expect(fs.ReadFile(os.DirFS(dir), "a.yaml")).To(Equal([]byte("edited")))
		Expect(fs.ReadFile(os.DirFS(dir), "z.yaml/kept")).To(Equal([]byte("mine")))
	})
	It("refuses a history entry with no backup", func() {
		writeFile(version.StateDir(base), version.HistoryFile, `{"current":{"version":"1.0.0"}}`)
		_, err := vm.RollbackToVersion("1.0.0")
		Expect(err).To(MatchError(ContainSubstring("has no backup")))
	})

	It("previews a rollback without changing anything", func() {
		first := update(vm)
		writeFile(dir, "a.yaml", "new")
		second := update(vm)
		next, err := vm.NextVersion()
		Expect(err).NotTo(HaveOccurred())
		backups, err := bm.ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())

		plan, err := vm.PreviewRollback(first.Version)
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Restored).To(ConsistOf(HaveField("Path", "a.yaml")))
		Expect(fs.ReadFile(os.DirFS(dir), "a.yaml")).To(Equal([]byte("new")))
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", second.Version))
		Expect(bm.ListBackups("", 0)).To(HaveLen(len(backups)))
		_, err = vm.PreviewRollback("9.9.9")
		Expect(err).To(MatchError(ContainSubstring("not found in history")))

		result, err := vm.RollbackToVersion(first.Version)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Restored).To(Equal(plan.Restored))
		Expect(next).To(Equal("0.0.3"))
	})
})
