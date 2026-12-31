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
	It("refuses nested backup paths before creating a directory", func() {
		save()
		dir := filepath.Join(filepath.Dir(config), "missing", "new")
		_, err := f.Backup(dir)
		Expect(err).To(MatchError(ContainSubstring("outside")))
		Expect(filepath.Dir(dir)).NotTo(BeADirectory())
	})
	DescribeTable("keeps safety copies outside absent folders being restored", func(linked bool) {
		if linked && runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		settingsfiletest.Write(map[string]string{other: "archived"})
		file := save()
		target := filepath.Dir(other)
		Expect(os.RemoveAll(target)).To(Succeed())
		if linked {
			target = filepath.Join(dest, "elsewhere", "missing")
			Expect(os.Symlink(target, filepath.Dir(other))).To(Succeed())
		}
		settingsfiletest.Write(map[string]string{config: "later"})
		for _, key := range []string{"XDG_DATA_HOME", "LOCALAPPDATA", "APPDATA", "HOME", "USERPROFILE"} {
			GinkgoT().Setenv(key, filepath.Join(target, "data"))
		}
		_, err := f.Restore(file)
		Expect(err).To(MatchError(ContainSubstring("outside")))
		Expect(target).NotTo(BeADirectory())
		Expect(settingsfiletest.Read(config)).To(Equal("later"))
	}, Entry("missing folder", false), Entry("dangling settings link", true))
	It("refuses a link loop before making a backup directory", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		folder := filepath.Dir(config)
		Expect(os.Symlink(folder, folder)).To(Succeed())
		dir := filepath.Join(dest, "new")
		_, err := f.Backup(dir)
		Expect(err).To(HaveOccurred())
		Expect(dir).NotTo(BeADirectory())
	})
	It("detects a missing backup directory under a symlink to settings", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		save()
		alias := filepath.Join(dest, "alias")
		Expect(os.Symlink(filepath.Dir(config), alias)).To(Succeed())
		_, err := f.Backup(filepath.Join(alias, "data", "copy"))
		Expect(err).To(MatchError(ContainSubstring("outside")))
		Expect(filepath.Join(alias, "data")).NotTo(BeADirectory())
	})
	It("restores the profile through a user-linked parent", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		parent := filepath.Join(f.ConfigDir, "profiles")
		dotfiles := GinkgoT().TempDir()
		Expect(os.Symlink(dotfiles, parent)).To(Succeed())
		settingsfiletest.Write(map[string]string{other: "original"})
		file := save()
		settingsfiletest.Write(map[string]string{other: "changed"})
		_, err := f.Restore(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Readlink(parent)).To(Equal(dotfiles))
		Expect(settingsfiletest.Read(other)).To(Equal("original"))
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
	It("keeps a top-level link and replaces its target directory", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		folder := GinkgoT().TempDir()
		Expect(os.Symlink(folder, filepath.Dir(config))).To(Succeed())
		file := save()
		settingsfiletest.Write(map[string]string{config: "changed", filepath.Join(folder, "later"): "extra"})
		_, err := f.Restore(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Readlink(filepath.Dir(config))).To(Equal(folder))
		Expect(settingsfiletest.Read(filepath.Join(folder, "prefs"))).To(Equal("original"))
		Expect(filepath.Join(folder, "later")).NotTo(BeAnExistingFile())
	})

	It("backs up nested links without changing their targets", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		target := filepath.Join(dest, "original")
		settingsfiletest.Write(map[string]string{target: "before"})
		Expect(os.Mkdir(filepath.Dir(config), 0o700)).To(Succeed())
		Expect(os.Symlink(target, config)).To(Succeed())
		var file string
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { file, err = f.Backup(dest) })
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(And(ContainSubstring("example/prefs"), ContainSubstring("without the target's contents")))
		settingsfiletest.Write(map[string]string{target: "after"})
		output = sdktest.CaptureStdout(GinkgoT(), func() { _, err = f.Restore(file) })
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("linked file was not changed"))
		Expect(os.Readlink(config)).To(Equal(target))
		Expect(settingsfiletest.Read(target)).To(Equal("after"))
	})

	archive := func(headers ...tar.Header) string {
		file, err := os.CreateTemp(dest, "test")
		Expect(err).NotTo(HaveOccurred())
		gz := gzip.NewWriter(file)
		writer := tar.NewWriter(gz)
		for _, header := range headers {
			Expect(writer.WriteHeader(&header)).To(Succeed())
		}
		Expect(writer.Close()).To(Succeed())
		Expect(gz.Close()).To(Succeed())
		Expect(file.Close()).To(Succeed())
		return file.Name()
	}
	It("reports links only after all folders have been replaced, in name order", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		file := archive(tar.Header{Name: "example/z", Typeflag: tar.TypeSymlink, Linkname: "dest"}, tar.Header{Name: "example/a", Typeflag: tar.TypeSymlink, Linkname: "dest"})
		settingsfiletest.Write(map[string]string{config: "before", backupDir: "blocked"})
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = f.Restore(file) })
		Expect(err).To(HaveOccurred())
		Expect(output).NotTo(ContainSubstring("Restored link"))
		Expect(os.Remove(backupDir)).To(Succeed())
		output = sdktest.CaptureStdout(GinkgoT(), func() { _, err = f.Restore(file) })
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(MatchRegexp("(?s)Previous settings saved.*Restored link example/a.*Restored link example/z"))
	})
	It("restores a legacy top-level link and a hard link to an archived file", func() {
		if runtime.GOOS == "windows" {
			Skip("requires symlinks")
		}
		file := archive(tar.Header{Name: "example", Typeflag: tar.TypeSymlink, Linkname: dest},
			tar.Header{Name: "profiles/mine/prefs", Typeflag: tar.TypeReg},
			tar.Header{Name: "profiles/mine/second", Typeflag: tar.TypeLink, Linkname: "profiles/mine/prefs"})
		_, err := f.Restore(file)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Readlink(filepath.Dir(config))).To(Equal(dest))
		first, err := os.Stat(other)
		Expect(err).NotTo(HaveOccurred())
		second, err := os.Stat(filepath.Join(filepath.Dir(other), "second"))
		Expect(err).NotTo(HaveOccurred())
		Expect(os.SameFile(first, second)).To(BeTrue())
	})
	DescribeTable("never writes through an archived link", func(target string) {
		file := archive(tar.Header{Name: "example/sub", Typeflag: tar.TypeDir},
			tar.Header{Name: "example/link", Typeflag: tar.TypeSymlink, Linkname: target},
			tar.Header{Name: "example/link/prefs", Typeflag: tar.TypeReg})
		_, err := f.Restore(file)
		Expect(err).To(HaveOccurred())
		Expect(filepath.Dir(config)).NotTo(BeADirectory())
	}, Entry("inside", "sub"), Entry("outside", "../../outside"))
	DescribeTable("rejects an unsafe or unrelated archive before saving or replacing settings", func(name string, kind byte) {
		settingsfiletest.Write(map[string]string{config: "current"})
		var entries []tar.Header
		if name != "" {
			entries = []tar.Header{{Name: "example/", Typeflag: tar.TypeDir}, {Name: name, Typeflag: kind, Linkname: "../../outside"}}
		}
		_, err := f.Restore(archive(entries...))
		Expect(err).To(HaveOccurred())
		Expect(settingsfiletest.Read(config)).To(Equal("current"))
		Expect(backupDir).NotTo(BeADirectory())
	},
		Entry("empty", "", byte(tar.TypeReg)),
		Entry("mixed folders", "other/", byte(tar.TypeDir)),
		Entry("absolute", "/example/access", byte(tar.TypeReg)),
		Entry("parent", "example/../outside", byte(tar.TypeReg)),

		Entry("hard link", "example/link", byte(tar.TypeLink)))
})
