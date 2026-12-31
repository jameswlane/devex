package settingsfile

import (
	"io/fs"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = It("puts both originals back when the second staged folder is missing", func() {
	dir := GinkgoT().TempDir()
	for _, name := range []string{"one/old", "two/old", "stage/one/new"} {
		Expect(os.MkdirAll(filepath.Join(dir, name), 0o700)).To(Succeed())
	}
	Expect(replaceFolders(dir, filepath.Join(dir, "stage"), []string{"one", "two"}, os.Rename)).To(HaveOccurred())
	Expect(filepath.Join(dir, "one/old")).To(BeADirectory())
	Expect(filepath.Join(dir, "two/old")).To(BeADirectory())
})

var _ = DescribeTable("cleans up staging only when originals are safe", func(failUndo bool) {
	home := GinkgoT().TempDir()
	for _, key := range []string{"HOME", "USERPROFILE", "XDG_DATA_HOME", "LOCALAPPDATA", "APPDATA"} {
		GinkgoT().Setenv(key, home)
	}
	dir := GinkgoT().TempDir()
	f := Folders{ConfigDir: dir, Desktop: "example", Names: []string{"one"}}
	target := filepath.Join(dir, "one")
	Expect(os.Mkdir(target, 0o700)).To(Succeed())
	archive, err := f.Backup(GinkgoT().TempDir())
	Expect(err).NotTo(HaveOccurred())
	Expect(os.WriteFile(filepath.Join(target, "prefs"), []byte("current"), 0o600)).To(Succeed())
	// Fail installation after the old folder has moved out of the way.
	var stage string
	_, err = f.restore(archive, func(from, to string) error {
		if to == target && (filepath.Base(from) == "one" || failUndo) {
			stage = filepath.Dir(from)
			return fs.ErrPermission
		}
		return os.Rename(from, to)
	})
	Expect(err).To(MatchError(fs.ErrPermission))
	Expect(stage).NotTo(BeEmpty())
	if failUndo {
		Expect(err.Error()).To(And(ContainSubstring("rollback failed"), ContainSubstring(stage)))
		target = filepath.Join(stage, ".old-0")
	} else {
		Expect(stage).NotTo(BeADirectory())
	}
	data, err := fs.ReadFile(os.DirFS(target), "prefs")
	Expect(err).NotTo(HaveOccurred())
	Expect(string(data)).To(Equal("current"))
}, Entry("failed rollback keeps the original and reports its location", true), Entry("successful rollback removes the staging folder", false))
