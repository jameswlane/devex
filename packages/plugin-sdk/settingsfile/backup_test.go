package settingsfile_test

import (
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

var _ = Describe("NewBackup", func() {
	It("never reuses a file, also within one second", func() {
		dir := GinkgoT().TempDir()
		seen := map[string]bool{}
		for range 3 {
			path, err := settingsfile.NewBackup(dir, "app-", ".conf")
			Expect(err).NotTo(HaveOccurred())
			Expect(filepath.Base(path)).To(MatchRegexp(`^app-\d{4}-\d{2}-\d{2}-\d{6}(-\d)?\.conf$`))
			seen[path] = true
		}
		Expect(seen).To(HaveLen(3))
	})
})

var _ = Describe("private backups", func() {
	var dir string

	BeforeEach(func() {
		if runtime.GOOS == "windows" {
			Skip("needs Unix permissions")
		}
		dir = filepath.Join(GinkgoT().TempDir(), "open")
		Expect(os.Mkdir(dir, 0o700)).To(Succeed())
		settingsfiletest.LeaveOpen(dir)
	})

	mode := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}
	openFile := func(name string) string {
		path := filepath.Join(dir, name)
		settingsfiletest.Write(map[string]string{path: ""})
		settingsfiletest.LeaveOpen(path)
		return path
	}

	It("closes DevEx's own folder", func() {
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_DATA_HOME", "")
		own := filepath.Join(sdk.PathsForHome("").Backups(), "app")
		Expect(settingsfile.MakeBackupDir(own, "app")).To(Succeed())
		Expect(mode(own)).To(Equal(os.FileMode(0o700)))
		Expect(mode(filepath.Dir(own))).To(Equal(os.FileMode(0o700)))
		settingsfiletest.LeaveOpen(own)
		Expect(settingsfile.MakeBackupDir(own, "app")).To(Succeed())
		Expect(mode(own)).To(Equal(os.FileMode(0o700)))
	})

	It("doesn't change a folder that the user chose, but creates private ones", func() {
		created := filepath.Join(dir, "a", "b")
		Expect(settingsfile.MakeBackupDir(dir, "app")).To(Succeed())
		Expect(settingsfile.MakeBackupDir(created, "app")).To(Succeed())
		Expect(mode(dir)).To(Equal(os.FileMode(0o755)))
		Expect(mode(filepath.Dir(created))).To(Equal(os.FileMode(0o700)))
		Expect(mode(created)).To(Equal(os.FileMode(0o700)))
	})

	It("doesn't change the folder that DevEx's own folder links to", func() {
		link := filepath.Join(GinkgoT().TempDir(), "link")
		Expect(os.Symlink(dir, link)).To(Succeed())
		Expect(settingsfile.MakePrivateDir(link)).To(Succeed())
		Expect(mode(dir)).To(Equal(os.FileMode(0o755)))
	})

	DescribeTable("closes earlier backups and no other files",
		func(name string, want os.FileMode) {
			path := openFile(name)
			_, err := settingsfile.NewBackup(dir, "app-", ".conf")
			Expect(err).NotTo(HaveOccurred())
			Expect(mode(path)).To(Equal(want))
		},
		Entry(nil, "app-2024-01-15.conf", os.FileMode(0o600)),
		Entry(nil, "app-2024-01-15-150405.conf", os.FileMode(0o600)),
		Entry(nil, "app-2024-01-15-150405-2.conf", os.FileMode(0o600)),
		Entry(nil, "app-2024-01-15.conf.bak", os.FileMode(0o644)),
		Entry(nil, "my-app-2024-01-15.conf", os.FileMode(0o644)),
		Entry(nil, "app-mine.conf", os.FileMode(0o644)),
		Entry(nil, "app-2024-01-15xconf", os.FileMode(0o644)),
	)

	It("doesn't change a file that a backup links to", func() {
		target := openFile("mine.conf")
		Expect(os.Symlink(target, filepath.Join(dir, "app-2024-01-15.conf"))).To(Succeed())
		_, err := settingsfile.NewBackup(dir, "app-", ".conf")
		Expect(err).NotTo(HaveOccurred())
		Expect(mode(target)).To(Equal(os.FileMode(0o644)))
	})

	It("says nothing about a file that is gone", func() {
		output := sdktest.CaptureStdout(GinkgoT(), func() { settingsfile.Tighten(filepath.Join(dir, "gone"), 0o600) })
		Expect(output).To(BeEmpty())
	})
})
