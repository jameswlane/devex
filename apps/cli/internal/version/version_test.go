package version_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("VersionManager", func() {
	var baseDir string

	BeforeEach(func() {
		baseDir = GinkgoT().TempDir()
	})

	Context("on a fresh base directory with no config subdir", func() {
		It("returns dev without writing state", func() {
			vm := version.NewVersionManager(baseDir)

			info, err := vm.GetCurrentVersion()
			Expect(err).NotTo(HaveOccurred())
			Expect(info).NotTo(BeNil())
			Expect(info.Hash).To(Equal("initial"))
			Expect(info.Version).To(Equal("dev"))
			Expect(filepath.Join(baseDir, "state")).NotTo(BeADirectory())
		})

		It("creates a version and backup via UpdateVersion", func() {
			vm := version.NewVersionManager(baseDir)

			info, err := vm.UpdateVersion("init", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(info).NotTo(BeNil())
			Expect(info.Version).To(Equal("0.0.1"))
			Expect(info.BackupID).NotTo(BeEmpty())
			Expect(filepath.Join(baseDir, "state", version.VersionFile)).To(BeAnExistingFile())

			next, err := vm.UpdateVersion("second", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(next).NotTo(BeNil())
			Expect(next.Version).To(Equal("0.0.2"))
			Expect(next.BackupID).NotTo(BeEmpty())
			Expect(next.BackupID).NotTo(Equal(info.BackupID))
		})
	})

	Context("when baseDir is the resolved config directory", func() {
		var (
			home string
			dirs devexpaths.Dirs
		)

		BeforeEach(func() {
			home = GinkgoT().TempDir()
			testhelper.SetProfileEnv(GinkgoT(), home)
			dirs = devexpaths.ForHome(home)
		})

		It("writes version files to state and ignores legacy garbage in config", func() {
			legacyDir := filepath.Join(dirs.Config, "config")
			Expect(os.MkdirAll(legacyDir, 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(legacyDir, version.VersionFile), []byte("{not json"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(legacyDir, version.HistoryFile), []byte("{not json"), 0o600)).To(Succeed())

			vm := version.NewVersionManager(dirs.Config)
			info, err := vm.UpdateVersion("first", []string{"initial"})
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Version).To(Equal("0.0.1"))

			Expect(filepath.Join(dirs.State, version.VersionFile)).To(BeAnExistingFile())
			Expect(filepath.Join(dirs.State, version.HistoryFile)).To(BeAnExistingFile())

			current, err := vm.GetCurrentVersion()
			Expect(err).NotTo(HaveOccurred())
			Expect(current.Version).To(Equal("0.0.1"))

			history, err := vm.GetHistory()
			Expect(err).NotTo(HaveOccurred())
			Expect(history.Current).NotTo(BeNil())
			Expect(history.Current.Version).To(Equal("0.0.1"))
		})

		It("updates versions after the config directory is deleted while state remains", func() {
			vm := version.NewVersionManager(dirs.Config)
			first, err := vm.UpdateVersion("first", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(first.Version).To(Equal("0.0.1"))

			Expect(os.RemoveAll(dirs.Config)).To(Succeed())

			second, err := vm.UpdateVersion("after config delete", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(second.Version).To(Equal("0.0.2"))
			Expect(second.BackupID).NotTo(BeEmpty())
			Expect(filepath.Join(dirs.Config, "config")).To(BeADirectory())
		})

		It("trims history on rollback so listing and the next update stay consistent", func() {
			vm := version.NewVersionManager(dirs.Config)
			v1, err := vm.UpdateVersion("first", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(v1.Version).To(Equal("0.0.1"))

			v2, err := vm.UpdateVersion("second", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(v2.Version).To(Equal("0.0.2"))

			v3, err := vm.UpdateVersion("third", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(v3.Version).To(Equal("0.0.3"))

			_, err = vm.RollbackToVersion("0.0.2")
			Expect(err).NotTo(HaveOccurred())

			versions, err := vm.ListVersions()
			Expect(err).NotTo(HaveOccurred())
			Expect(versions).To(HaveLen(2))
			Expect(versions[0].Version).To(Equal("0.0.2"))
			Expect(versions[1].Version).To(Equal("0.0.1"))

			next, err := vm.UpdateVersion("after rollback", nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(next.Version).To(Equal("0.0.3"))
		})
	})

	Describe("a configuration without a version", func() {
		var vm *version.VersionManager

		BeforeEach(func() {
			vm = version.NewVersionManager(baseDir)
		})

		It("gets a compatibility report that says how to create the first version", func() {
			report, err := vm.CheckCompatibility("1.5.0")
			Expect(err).NotTo(HaveOccurred())
			Expect(report.CurrentVersion).To(Equal(version.CurrentVersion))
			Expect(report.Compatible).To(BeFalse())
			Expect(report.Issues).To(ConsistOf(And(
				ContainSubstring("no version yet"),
				ContainSubstring("devex config version update"),
			)))

			Expect(vm.MigrateTo("1.5.0")).To(MatchError(And(
				ContainSubstring("no migration path from dev to 1.5.0"),
				ContainSubstring("devex config version update"),
			)))
		})

		It("still reports an invalid target version", func() {
			_, err := vm.CheckCompatibility("not-a-version")
			Expect(err).To(MatchError(ContainSubstring("invalid target version")))
		})

		It("can use a migration that starts there", func() {
			writeMigration(baseDir, "first.json", `{"from_version": "dev", "to_version": "1.5.0"}`)

			report, err := vm.CheckCompatibility("1.5.0")
			Expect(err).NotTo(HaveOccurred())
			Expect(report.Compatible).To(BeTrue())
			Expect(report.Issues).To(BeEmpty())
			Expect(report.Warnings).To(ConsistOf("Migration from dev to 1.5.0 is not reversible"))

			Expect(vm.MigrateTo("1.5.0")).To(Succeed())
			current, err := vm.GetCurrentVersion()
			Expect(err).NotTo(HaveOccurred())
			Expect(current.Version).To(Equal("1.5.0"))
		})

		It("gets an answer when migrations lead in a circle", func() {
			writeMigration(baseDir, "a.json", `{"from_version": "dev", "to_version": "0.0.1"}`)
			writeMigration(baseDir, "b.json", `{"from_version": "0.0.1", "to_version": "0.0.2"}`)
			writeMigration(baseDir, "c.json", `{"from_version": "0.0.2", "to_version": "0.0.1"}`)

			compatible := make(chan bool, 1)
			go func() {
				defer GinkgoRecover()
				report, err := vm.CheckCompatibility("1.5.0")
				Expect(err).NotTo(HaveOccurred())
				compatible <- report.Compatible
			}()
			Eventually(compatible, "2s").Should(Receive(BeFalse()))

			Expect(vm.MigrateTo("0.0.2")).To(Succeed(), "a path that doesn't go round is still found")
		})

		It("is pointed to an existing command when it has nothing to roll back to", func() {
			_, err := vm.RollbackToVersion("1.0.0")
			Expect(err).To(MatchError(ContainSubstring("'devex config version list'")))
		})
	})

	Describe("files that can't be used", func() {
		var vm *version.VersionManager

		BeforeEach(func() {
			vm = version.NewVersionManager(baseDir)
			_, err := vm.UpdateVersion("first", nil)
			Expect(err).NotTo(HaveOccurred())
		})

		It("reports a missing migration as such", func() {
			report, err := vm.CheckCompatibility("0.0.9")
			Expect(err).NotTo(HaveOccurred())
			Expect(report.Compatible).To(BeFalse())
			Expect(report.Issues).To(ConsistOf("No migration path available"))
		})

		DescribeTable("names a damaged migration file and what is wrong with it", func(content, problem string) {
			path := writeMigration(baseDir, "damaged.json", content)

			_, err := vm.CheckCompatibility("0.0.9")
			Expect(err).To(MatchError(And(ContainSubstring(path), ContainSubstring(problem))))
			Expect(vm.MigrateTo("0.0.9")).To(MatchError(And(ContainSubstring(path), ContainSubstring(problem))))
		},
			Entry("cut off", `{"from_version": "0.0.1",`, "unexpected end of JSON input"),
			Entry("empty", "", "unexpected end of JSON input"),
			Entry("without a target", `{"from_version": "0.0.1"}`, "needs both from_version and to_version"),
			Entry("without a start", `{"from": "0.0.1", "to_version": "0.0.9"}`, "needs both from_version and to_version"),
		)

		It("doesn't replace a damaged version history", func() {
			path := filepath.Join(baseDir, "state", version.HistoryFile)
			damaged := []byte(`{"current": {"version": "0.0.1"`)
			Expect(os.WriteFile(path, damaged, 0o600)).To(Succeed())

			_, err := vm.UpdateVersion("second", nil)
			Expect(err).To(MatchError(ContainSubstring(path)))
			Expect(fs.ReadFile(os.DirFS(filepath.Dir(path)), version.HistoryFile)).To(Equal(damaged))
			current, err := vm.GetCurrentVersion()
			Expect(err).NotTo(HaveOccurred())
			Expect(current.Version).To(Equal("0.0.1"))
		})

		It("names a damaged version file", func() {
			path := filepath.Join(baseDir, "state", version.VersionFile)
			Expect(os.WriteFile(path, []byte("{"), 0o600)).To(Succeed())

			_, err := vm.GetCurrentVersion()
			Expect(err).To(MatchError(ContainSubstring(path)))
		})
	})

	It("doesn't record an unreadable configuration as a new one", func() {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			Skip("needs POSIX file permissions enforced for a non-root user")
		}
		path := filepath.Join(baseDir, "config", "secret.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("a: 1\n"), 0o000)).To(Succeed())

		_, err := version.NewVersionManager(baseDir).GetCurrentVersion()
		Expect(err).To(MatchError(ContainSubstring(path)))
		Expect(filepath.Join(baseDir, "state", version.VersionFile)).NotTo(BeAnExistingFile())
	})
})

func writeMigration(baseDir, name, content string) string {
	GinkgoHelper()
	path := filepath.Join(baseDir, "config", version.MigrationsDir, name)
	Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
	return path
}
