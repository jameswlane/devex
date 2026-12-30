//go:build unix

package main

import (
	"os"
	"path/filepath"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var _ = Describe("KDE backup permissions", func() {
	var plugin *KDEPlugin

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		requireHostTar()

		sdktest.NewRecorder(GinkgoT(), "kwriteconfig5")
		tools := GinkgoT().TempDir()
		testhost.Symlink(GinkgoT(), hostTar, filepath.Join(tools, "tar"))
		testhost.Symlink(GinkgoT(), hostGzip, filepath.Join(tools, "gzip"))
		GinkgoT().Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+tools)
		GinkgoT().Setenv("TAR_OPTIONS", "")
		GinkgoT().Setenv("GZIP", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "KDE")

		configDir := filepath.Join(os.Getenv("HOME"), ".config")
		Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "kdeglobals"), []byte("[General]\nColorScheme=Breeze\n"), 0o600)).To(Succeed())
		plugin = NewKDEPlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	DescribeTable("sets backup archive and directory permissions with real tar",
		func(setup func() (settings *KDESettings, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runKDE(plugin, "backup", settings)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(1))
			Expect(resp.Results[0].Changes).To(HaveLen(1))
			backupFile := resp.Results[0].Changes[0].Name

			Expect(filePerm(backupFile)).To(Equal(os.FileMode(0o600)))
			Expect(filePerm(dir)).To(Equal(wantDirPerm))
			if checkRoot {
				Expect(filePerm(sdk.PathsForHome("").Backups())).To(Equal(os.FileMode(0o700)))
			}
		},
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (*KDESettings, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "kde"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (*KDESettings, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "kde")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (*KDESettings, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return &KDESettings{BackupDir: dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			earlier := filepath.Join(dir, earlierName)
			writeTarGz(earlier, map[string]string{".config/kdeglobals": "[General]\nColorScheme=BreezeDark\n"})
			Expect(os.Chmod(earlier, 0o644)).To(Succeed())
			original, err := os.ReadFile(earlier)
			Expect(err).NotTo(HaveOccurred())

			similar := filepath.Join(dir, "kde-settings-2024-01-15.tar.gz.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.tar.gz")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "kde-settings-2024-01-16.tar.gz"))

			_, err = runKDE(plugin, "backup", &KDESettings{BackupDir: dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(Equal(original))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "kde-settings-2024-01-15.tar.gz"),
		Entry("timestamped name", "kde-settings-2024-01-15-150405.tar.gz"),
		Entry("collision-numbered name", "kde-settings-2024-01-15-150405-2.tar.gz"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		earlier := filepath.Join(dir, "kde-settings-2024-01-15.tar.gz")
		writeTarGz(earlier, map[string]string{".config/kdeglobals": "[General]\nColorScheme=BreezeDark\n"})
		Expect(os.Chmod(earlier, 0o644)).To(Succeed())

		_, err := runKDE(plugin, "backup", &KDESettings{BackupDir: dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		Expect(os.Remove(filepath.Join(os.Getenv("HOME"), ".config", "kdeglobals"))).To(Succeed())
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runKDE(plugin, "restore", &KDESettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(filepath.Join(os.Getenv("HOME"), ".config", "kdeglobals"))).To(BeEquivalentTo("[General]\nColorScheme=BreezeDark\n"))
	})
})
