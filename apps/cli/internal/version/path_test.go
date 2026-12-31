package version_test

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Migration routes", func() {
	var base, dir string
	var vm *version.VersionManager
	BeforeEach(func() {
		base = GinkgoT().TempDir()
		dir = filepath.Join(base, "config", "migrations")
		vm = version.NewVersionManager(base)
	})
	DescribeTable("recognizes the current version", func(target string) {
		if target != "dev" {
			_, err := vm.UpdateVersion("first", nil)
			Expect(err).NotTo(HaveOccurred())
		}
		report, err := vm.CheckCompatibility(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(report.Compatible).To(BeTrue())
		Expect(report.Issues).To(BeEmpty())
		Expect(vm.MigrateTo(target)).To(MatchError(ContainSubstring("already at version")))
	}, Entry("before the first update", "dev"), Entry("after the first update", "v0.0.1"))
	It("takes the shortest route past a cycle and breaks ties by file name", func() {
		writeMigration(base, "a.json", `{"from_version":"dev","to_version":"dev"}`)
		writeMigration(base, "b.json", `{"from_version":"dev","to_version":"1"}`)
		writeMigration(base, "c.json", `{"from_version":"1","to_version":"2"}`)
		writeMigration(base, "d.json", `{"from_version":"dev","to_version":"2","description":"first"}`)
		writeMigration(base, "e.json", `{"from_version":"dev","to_version":"2","description":"second"}`)
		Expect(vm.MigrateTo("2")).To(Succeed())
		Expect(vm.GetCurrentVersion()).To(HaveField("Description", "first"))
	})
	It("matches abbreviated and prefixed numbers and records canonical versions", func() {
		writeMigration(base, "a.json", `{"from_version":"dev","to_version":"1.0"}`)
		writeMigration(base, "b.json", `{"from_version":"v1.0.0","to_version":"v1.0.1"}`)
		Expect(vm.CheckCompatibility("1.0.1")).To(HaveField("Compatible", true))
		Expect(vm.MigrateTo("1.0.1")).To(Succeed())
		Expect(vm.GetCurrentVersion()).To(HaveField("Version", "1.0.1"))
	})
	It("reads a linked json file through a linked config folder", func() {
		other := GinkgoT().TempDir()
		path := writeMigration(other, "a.json", `{"from_version":"dev","to_version":"1.0.0"}`)
		Expect(os.MkdirAll(filepath.Join(other, "root", "migrations"), 0750)).To(Succeed())
		Expect(testhelper.Symlink(filepath.Join(other, "root"), filepath.Dir(dir))).To(Succeed())
		Expect(testhelper.Symlink(path, filepath.Join(dir, "a.json"))).To(Succeed())
		Expect(vm.MigrateTo("1.0.0")).To(Succeed())
	})
	DescribeTable("names unusable migration entries", func(name, kind, why string) {
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		switch kind {
		case "directory":
			Expect(os.Mkdir(path, 0750)).To(Succeed())
		case "broken":
			Expect(testhelper.Symlink(filepath.Join(base, "missing"), path)).To(Succeed())
		default:
			Expect(testhelper.Symlink(GinkgoT().TempDir(), path)).To(Succeed())
		}
		_, err := vm.CheckCompatibility("1.0.0")
		problem := MatchError(And(ContainSubstring(path), ContainSubstring(why)))
		Expect(err).To(problem)
		Expect(vm.MigrateTo("1.0.0")).To(problem)
	}, Entry("directory with a json extension", "a.json", "directory", "regular file"),
		Entry("broken link", "b.json", "broken", "can't follow the link"), Entry("linked migrations folder", "", "link", "link the files"), Entry("nested folder link", "nested", "link", "link the files"), Entry("json link to folder", "c.json", "link", "link the files"))
})
