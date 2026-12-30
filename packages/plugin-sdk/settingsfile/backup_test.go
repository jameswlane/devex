package settingsfile_test

import (
	"os"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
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
		Expect(os.Chmod(dir, 0o755)).To(Succeed())
	})

	mode := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}
	openFile := func(name string) string {
		path := filepath.Join(dir, name)
		Expect(os.WriteFile(path, nil, 0o600)).To(Succeed())
		Expect(os.Chmod(path, 0o644)).To(Succeed())
		return path
	}

	DescribeTable("closes only a default folder",
		func(isDefault bool, want os.FileMode) {
			Expect(settingsfile.MakeBackupDir(dir, isDefault)).To(Succeed())
			Expect(mode(dir)).To(Equal(want))
			created := filepath.Join(dir, "a", "b")
			Expect(settingsfile.MakeBackupDir(created, isDefault)).To(Succeed())
			Expect(mode(filepath.Dir(created))).To(Equal(os.FileMode(0o700)))
			Expect(mode(created)).To(Equal(os.FileMode(0o700)))
		},
		Entry("that an earlier DevEx made", true, os.FileMode(0o700)),
		Entry("and not one the user chose", false, os.FileMode(0o755)),
	)

	It("doesn't change the folder that a default folder links to", func() {
		link := filepath.Join(GinkgoT().TempDir(), "link")
		Expect(os.Symlink(dir, link)).To(Succeed())
		Expect(settingsfile.MakeBackupDir(link, true)).To(Succeed())
		Expect(mode(dir)).To(Equal(os.FileMode(0o755)))
	})

	DescribeTable("closes earlier backups and no other files",
		func(name string, want os.FileMode) {
			path := openFile(name)
			settingsfile.TightenBackups(dir, "app-", ".conf")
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
		settingsfile.TightenBackups(dir, "app-", ".conf")
		Expect(mode(target)).To(Equal(os.FileMode(0o644)))
	})

	It("warns when it can't look for earlier backups", func() {
		if os.Geteuid() == 0 {
			Skip("root ignores permissions")
		}
		Expect(os.Chmod(dir, 0o300)).To(Succeed())
		DeferCleanup(os.Chmod, dir, os.FileMode(0o700))
		output := sdktest.CaptureStdout(GinkgoT(), func() { settingsfile.TightenBackups(dir, "app-", ".conf") })
		Expect(output).To(ContainSubstring("Warning: other users may be able to read earlier backups in " + dir))
	})

	It("says nothing about a file that is gone", func() {
		output := sdktest.CaptureStdout(GinkgoT(), func() { settingsfile.Tighten(filepath.Join(dir, "gone"), 0o600) })
		Expect(output).To(BeEmpty())
	})
})
