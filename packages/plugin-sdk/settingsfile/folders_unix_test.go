//go:build unix

package settingsfile_test

import (
	"os"
	"path/filepath"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("desktop folders on Unix", func() {
	It("warns and skips pipes without opening them", func() {
		folder := GinkgoT().TempDir()
		f := settingsfile.Folders{ConfigDir: folder, Desktop: "example", Names: []string{"example"}}
		pipe := filepath.Join(folder, "example", "pipe")
		Expect(os.Mkdir(filepath.Dir(pipe), 0o700)).To(Succeed())
		Expect(syscall.Mkfifo(pipe, 0o600)).To(Succeed())
		var err error
		dest := GinkgoT().TempDir()
		output := sdktest.CaptureStdout(GinkgoT(), func() { _, err = f.Backup(dest) })
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Skipping special file: example/pipe"))
	})
	It("rolls back the first folder if a linked second folder is on another filesystem", func() {
		dir := GinkgoT().TempDir()
		external, err := os.MkdirTemp("/dev/shm", "devex-")
		if err != nil {
			Skip("needs a writable /dev/shm")
		}
		DeferCleanup(os.RemoveAll, external)
		testFile := filepath.Join(dir, "probe")
		Expect(os.WriteFile(testFile, nil, 0o600)).To(Succeed())
		if os.Rename(testFile, filepath.Join(external, "probe")) == nil {
			Skip("needs two filesystems")
		}
		GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
		f := settingsfile.Folders{ConfigDir: dir, Desktop: "example", Names: []string{"first", "second"}}
		first := filepath.Join(dir, "first", "prefs")
		Expect(os.Symlink(external, filepath.Join(dir, "second"))).To(Succeed())
		settingsfiletest.Write(map[string]string{first: "before"})
		file, err := f.Backup(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		settingsfiletest.Write(map[string]string{first: "after"})
		_, err = f.Restore(file)
		Expect(err).To(HaveOccurred())
		Expect(settingsfiletest.Read(first)).To(Equal("after"))
		Expect(os.Readlink(filepath.Join(dir, "second"))).To(Equal(external))
	})
})
