package settingsfile_test

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("desktop settings folders", func() {
	var f settingsfile.Folders
	var dest, config, other, backupDir string
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		for _, key := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "LOCALAPPDATA", "APPDATA"} {
			GinkgoT().Setenv(key, home)
		}
		f = settingsfile.Folders{ConfigDir: GinkgoT().TempDir(), Desktop: "example", Names: []string{"example", filepath.Join("profiles", "mine")}}
		dest = GinkgoT().TempDir()
		config = filepath.Join(f.ConfigDir, "example", "prefs")
		other = filepath.Join(f.ConfigDir, "profiles", "mine", "prefs")
		backupDir = filepath.Join(sdk.PathsForHome("").Backups(), f.Desktop)
	})
	save := func() string {
		settingsfiletest.Write(map[string]string{config: "original"})
		file, err := f.Backup(dest)
		Expect(err).NotTo(HaveOccurred())
		return file
	}
	It("does not leave an archive if nothing exists or a folder cannot be read", func() {
		_, err := f.Backup(dest)
		Expect(err).To(MatchError(ContainSubstring("no settings folders")))
		settingsfiletest.Write(map[string]string{filepath.Dir(config): "not a directory"})
		_, err = f.Backup(dest)
		Expect(err).To(HaveOccurred())
		entries, err := os.ReadDir(dest)
		Expect(err).NotTo(HaveOccurred())
		Expect(entries).To(BeEmpty())
	})
	It("replaces only saved folders and can undo the removal of a later setting", func() {
		file := save()
		extra := filepath.Join(filepath.Dir(config), "new")
		settingsfiletest.Write(map[string]string{config: "changed", extra: "later", other: "untouched"})
		var changes []sdk.Change
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { changes, err = f.Restore(file) })
		Expect(err).NotTo(HaveOccurred())
		Expect(changes).To(HaveLen(1))
		saved := changes[0].Detail["backup"].(string)
		Expect(filepath.Dir(saved)).To(Equal(backupDir))
		Expect(output).To(And(ContainSubstring(saved), ContainSubstring(f.Names[1])))
		Expect(settingsfiletest.Read(config)).To(Equal("original"))
		Expect(settingsfiletest.Read(other)).To(Equal("untouched"))
		Expect(extra).NotTo(BeAnExistingFile())
		_, err = f.Restore(saved)
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(config)).To(Equal("changed"))
		Expect(settingsfiletest.Read(extra)).To(Equal("later"))
	})
	It("saves a linked folder's content and restores into an empty config directory", func() {
		if runtime.GOOS == "windows" {
			Skip("needs permission to create a symlink")
		}
		folder := GinkgoT().TempDir()
		Expect(os.Symlink(folder, filepath.Dir(config))).To(Succeed())
		file := save()
		Expect(os.Remove(filepath.Dir(config))).To(Succeed())
		Expect(os.Remove(filepath.Join(folder, "prefs"))).To(Succeed())
		changes, err := f.Restore(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(changes[0].Detail).To(BeEmpty())
		Expect(settingsfiletest.Read(config)).To(Equal("original"))
	})
	It("stops before replacing anything if the safety copy fails", func() {
		file := save()
		settingsfiletest.Write(map[string]string{config: "current", backupDir: "blocked"})
		_, err := f.Restore(file)
		Expect(err).To(MatchError(ContainSubstring("save current settings")))
		Expect(settingsfiletest.Read(config)).To(Equal("current"))
	})
	It("checks the gzip trailer before changing anything", func() {
		file := save()
		stat, err := os.Stat(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Truncate(file, stat.Size()-1)).To(Succeed())
		settingsfiletest.Write(map[string]string{config: "current"})
		_, err = f.Restore(file)
		Expect(err).To(HaveOccurred())
		Expect(settingsfiletest.Read(config)).To(Equal("current"))
		Expect(backupDir).NotTo(BeADirectory())
	})
	DescribeTable("rejects an unsafe or unrelated archive before saving or replacing settings", func(name string, kind byte) {
		settingsfiletest.Write(map[string]string{config: "current"})
		file, err := os.CreateTemp(dest, "test")
		Expect(err).NotTo(HaveOccurred())
		gz := gzip.NewWriter(file)
		writer := tar.NewWriter(gz)
		if name != "" {
			// A valid first folder must not hide a later invalid entry.
			Expect(writer.WriteHeader(&tar.Header{Name: "example/", Typeflag: tar.TypeDir})).To(Succeed())
			Expect(writer.WriteHeader(&tar.Header{Name: name, Typeflag: kind, Linkname: "../../outside"})).To(Succeed())
		}
		Expect(writer.Close()).To(Succeed())
		Expect(gz.Close()).To(Succeed())
		Expect(file.Close()).To(Succeed())
		_, err = f.Restore(file.Name())
		Expect(err).To(HaveOccurred())
		Expect(settingsfiletest.Read(config)).To(Equal("current"))
		Expect(backupDir).NotTo(BeADirectory())
	},
		Entry("empty", "", byte(tar.TypeReg)),
		Entry("mixed folders", "other/", byte(tar.TypeDir)),
		Entry("absolute", "/example/access", byte(tar.TypeReg)),
		Entry("parent", "example/../outside", byte(tar.TypeReg)),
		Entry("symlink", "example/link", byte(tar.TypeSymlink)),
		Entry("hard link", "example/link", byte(tar.TypeLink)))
})
