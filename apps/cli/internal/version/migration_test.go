package version_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

var _ = Describe("Configuration migrations", func() {
	var base, dir string
	var vm *version.VersionManager
	var bm *backup.BackupManager
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		vm = version.NewVersionManager(base)
		bm = backup.NewBackupManager(base)
		dir = bm.ConfigDir()
	})
	step := func(from, to string, changes ...version.MigrationChange) {
		GinkgoHelper()
		data, err := json.Marshal(version.Migration{FromVersion: from, ToVersion: to, Changes: changes})
		Expect(err).NotTo(HaveOccurred())
		writeMigration(base, to+".json", string(data))
	}
	change := func(kind, path string, value any) version.MigrationChange {
		return version.MigrationChange{Type: kind, Path: path, NewValue: value}
	}
	expectFile := func(name string, expected ...string) {
		GinkgoHelper()
		data, err := fs.ReadFile(os.DirFS(dir), name)
		Expect(err).NotTo(HaveOccurred())
		for _, snippet := range expected {
			Expect(string(data)).To(ContainSubstring(snippet))
		}
	}
	It("records and can roll back to each intermediate version", func() {
		writeFile(dir, "x.yaml", "color: red\n")
		step("dev", "1.0", change("modify", "x:color", "blue"))
		step("1.0", "1.1", change("modify", "x:color", "green"))
		Expect(vm.MigrateTo("1.1")).To(Succeed())
		expectFile("x.yaml", "color: green")
		versions, err := vm.ListVersions()
		Expect(err).NotTo(HaveOccurred())
		Expect(versions).To(HaveLen(2))
		for _, v := range versions {
			meta, err := bm.GetBackup(v.BackupID)
			Expect(err).NotTo(HaveOccurred())
			Expect(meta.Type).To(Equal("version"))
			Expect(meta.Holds(backup.PartSettings)).To(BeTrue())
		}
		_, err = vm.RollbackToVersion("1.0")
		Expect(err).NotTo(HaveOccurred())
		expectFile("x.yaml", "color: blue")
	})
	DescribeTable("treats empty mappings as writable", func(content, comment string) {
		writeFile(dir, "x.yaml", content)
		step("dev", "1", change("add", "x:key", 1))
		Expect(vm.MigrateTo("1")).To(Succeed())
		expectFile("x.yaml", "key: 1", comment)
	}, Entry("empty", "", ""), Entry("comments", "# retain\n", "# retain"), Entry("null", "null\n", ""))
	It("preserves comments and key order and renames a null value", func() {
		writeFile(dir, "x.yaml", "# top\nz: 1 # note\nn: null\na: 2\n")
		step("dev", "1", change("modify", "x:z", 3), change("rename", "x:n", "renamed"))
		Expect(vm.MigrateTo("1")).To(Succeed())
		expectFile("x.yaml", "# top\nz: 3 # note\nrenamed: null\na: 2")
	})
	It("creates missing folders for new configuration files", func() {
		step("dev", "1", change("add", "nested/x:field.inner", "ok"))
		Expect(vm.MigrateTo("1")).To(Succeed())
		expectFile("nested/x.yaml", "inner: ok")
	})
	DescribeTable("rejects a lossy second change without writing the first", func(content, kind, key string, value any, why string) {
		writeFile(dir, "x.yaml", content)
		step("dev", "1", change("add", "other:first", true), change(kind, "x:"+key, value))
		err := vm.MigrateTo("1")
		Expect(err).To(MatchError(And(ContainSubstring(why), ContainSubstring("nothing was changed"))))
		Expect(filepath.Join(dir, "other.yaml")).NotTo(BeAnExistingFile())
		Expect(fs.ReadFile(os.DirFS(dir), "x.yaml")).To(Equal([]byte(content)))
		Expect(vm.ListVersions()).To(BeEmpty())
	}, Entry("multiple documents", "a: 1\n---\nb: 2\n", "modify", "a", 2, "x.yaml"),
		Entry("sequence root", "- item\n", "add", "a", 2, "x.yaml"),
		Entry("scalar intermediate", "a: 1\n", "add", "a.b", 3, "not a mapping"),
		Entry("rename to number", "a: 1\n", "rename", "a", 3, "non-empty"),
		Entry("rename to empty key", "a: 1\n", "rename", "a", "", "non-empty"),
		Entry("rename collision", "a: 1\nb: 2\n", "rename", "a", "b", "already exists"))
	It("rejects an escape before writing outside the configuration", func() {
		step("dev", "1", change("add", "../out:k", 1))
		Expect(vm.MigrateTo("1")).To(MatchError(ContainSubstring("invalid change path")))
		Expect(filepath.Join(base, "out.yaml")).NotTo(BeAnExistingFile())
	})
	It("reports a read error instead of treating a folder as an empty file", func() {
		first := update(vm)
		Expect(os.MkdirAll(filepath.Join(dir, "x.yaml"), 0750)).To(Succeed())
		step(first.Version, "1", change("add", "x:k", 1))
		Expect(vm.MigrateTo("1")).To(MatchError(And(ContainSubstring("x.yaml"), ContainSubstring("nothing was changed"))))
	})
	It("keeps unrelated edits when a failed write rolls back multiple files", func() {
		writeFile(dir, "Mixed.yaml", "k: before\n")
		writeFile(dir, "other.yaml", "o: before\n")
		step("dev", "1", change("modify", "mixed:k", "after"), change("add", "new:value", "created"))
		DeferCleanup(version.ObserveState(func(name string, writing bool) error {
			if !writing || name != version.HistoryFile {
				return nil
			}
			writeFile(dir, "other.yaml", "o: later\n")
			return errors.New("failed to write history")
		}))
		Expect(vm.MigrateTo("1")).To(MatchError(ContainSubstring("nothing was changed")))
		expectFile("Mixed.yaml", "k: before")
		expectFile("other.yaml", "o: later")
		Expect(filepath.Join(dir, "new.yaml")).NotTo(BeAnExistingFile())
	})
	It("keeps an edit to a file whose name differs only in case", func() {
		writeFile(dir, "x.yaml", "k: before\n")
		if _, err := os.Stat(filepath.Join(dir, "X.yaml")); err == nil {
			Skip("this disk ignores the case of names")
		}
		writeFile(dir, "X.yaml", "k: before\n")
		step("dev", "1", change("modify", "x:k", "after"))
		DeferCleanup(version.ObserveState(func(_ string, writing bool) error {
			if !writing {
				return nil
			}
			writeFile(dir, "X.yaml", "k: later\n")
			return errors.New("disk full")
		}))
		Expect(vm.MigrateTo("1")).NotTo(Succeed())
		expectFile("x.yaml", "k: before")
		expectFile("X.yaml", "k: later")
	})
	DescribeTable("migrates a linked configuration file", func(outcome string) {
		first := update(vm)
		dotfiles := GinkgoT().TempDir()
		target := filepath.Join(dotfiles, "real.yaml")
		link := filepath.Join(dir, "x.yaml")
		const original = "a: before\n"
		if outcome != "broken" {
			writeFile(dotfiles, "real.yaml", original)
		}
		Expect(testhelper.Symlink(target, link)).To(Succeed())
		step(first.Version, "1", change("modify", "x:a", "after"))
		switch outcome {
		case "broken":
			Expect(vm.MigrateTo("1")).To(MatchError(And(ContainSubstring("x.yaml"), ContainSubstring("nothing was changed"))))
			Expect(target).NotTo(BeAnExistingFile())
		case "later failure":
			step("1", "2", change("unknown", "x:b", nil))
			Expect(vm.MigrateTo("2")).To(MatchError(ContainSubstring("unknown change type")))
			Expect(fs.ReadFile(os.DirFS(dotfiles), "real.yaml")).To(Equal([]byte(original)))
		default:
			Expect(vm.MigrateTo("1")).To(Succeed())
			Expect(fs.ReadFile(os.DirFS(dotfiles), "real.yaml")).To(Equal([]byte("a: after\n")))
		}
		info, err := os.Lstat(link)
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Mode() & os.ModeSymlink).NotTo(BeZero())
	}, Entry("updates the target", "success"), Entry("restores the target after a later failure", "later failure"), Entry("refuses a broken link", "broken"))
	It("refuses scripts throughout the path before making any backup", func() {
		step("dev", "1")
		writeMigration(base, "b.json", `{"from_version":"1","to_version":"2","script":"echo ignored"}`)
		report, err := vm.CheckCompatibility("2")
		Expect(err).NotTo(HaveOccurred())
		Expect(report.Compatible).To(BeFalse())
		Expect(report.Issues).To(ContainElement(ContainSubstring("doesn't run scripts")))
		Expect(vm.MigrateTo("2")).To(MatchError(ContainSubstring("doesn't run scripts")))
		Expect(vm.ListVersions()).To(BeEmpty())
		Expect(bm.ListBackups("", 0)).To(BeEmpty())
	})
	DescribeTable("restores the starting state and deletes unrecorded versions", func(failAt string) {
		writeFile(dir, "x.yaml", "a: old\n")
		first := update(vm)
		step(first.Version, "1", change("modify", "x:a", "new"), change("add", "created:key", "new"))
		if failAt == "step" {
			step("1", "2", change("unknown", "x:b", false))
		} else {
			step("1", "2", change("modify", "x:a", "again"))
			failStateWrite(failAt)
		}
		Expect(vm.MigrateTo("2")).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(fs.ReadFile(os.DirFS(dir), "x.yaml")).To(Equal([]byte("a: old\n")))
		Expect(filepath.Join(dir, "created.yaml")).NotTo(BeAnExistingFile())
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", first.Version))
		Expect(vm.ListVersions()).To(HaveLen(1))
		backups, err := bm.ListBackups("", 0)
		Expect(err).NotTo(HaveOccurred())
		Expect(backups).To(ConsistOf(HaveField("ID", first.BackupID), HaveField("Type", "pre-migration")))
	}, Entry("second migration", "step"), Entry("history write", version.HistoryFile), Entry("version write", version.VersionFile))

	It("previews a migration in memory", func() {
		writeFile(dir, "x.yaml", "color: red\n")
		step("dev", "1", change("rename", "x:color", "shade"))
		step("1", "2", change("modify", "x:shade", "blue"))
		path, files, err := vm.PreviewMigration("2")
		Expect(err).NotTo(HaveOccurred())
		Expect(path).To(HaveLen(2))
		Expect(files).To(Equal([]string{filepath.Join(dir, "x.yaml")}))
		expectFile("x.yaml", "color: red")
		Expect(bm.ListBackups("", 0)).To(BeEmpty())
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", "dev"))

		// It fails where the migration would.
		step("2", "3", change("modify", "x:shade:deep", "new"))
		_, _, previewErr := vm.PreviewMigration("3")
		Expect(previewErr).To(MatchError(ContainSubstring("nothing was changed")))
		Expect(vm.MigrateTo("3")).NotTo(Succeed())
	})
})
