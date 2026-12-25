package version_test

import (
	"os"
	"path/filepath"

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
		It("initializes and returns the current version", func() {
			vm := version.NewVersionManager(baseDir)

			info, err := vm.GetCurrentVersion()
			Expect(err).NotTo(HaveOccurred())
			Expect(info).NotTo(BeNil())
			Expect(filepath.Join(baseDir, "state", version.VersionFile)).To(BeAnExistingFile())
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

			Expect(vm.RollbackToVersion("0.0.2")).To(Succeed())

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
})
