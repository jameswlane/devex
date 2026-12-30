//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

var (
	lxqtHostTar, lxqtHostTarErr   = exec.LookPath("tar")
	lxqtHostGzip, lxqtHostGzipErr = exec.LookPath("gzip")
)

var _ = Describe("LXQt backup permissions", func() {
	var (
		plugin     *LXQtPlugin
		lxqtDir    string
		openboxDir string
	)

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		Expect(lxqtHostTarErr).NotTo(HaveOccurred(), "host tar is required")
		Expect(lxqtHostGzipErr).NotTo(HaveOccurred(), "host gzip is required")

		sdktest.NewRecorder(GinkgoT(), "lxqt-config", "pcmanfm-qt")
		tools := GinkgoT().TempDir()
		testhost.Symlink(GinkgoT(), lxqtHostTar, filepath.Join(tools, "tar"))
		testhost.Symlink(GinkgoT(), lxqtHostGzip, filepath.Join(tools, "gzip"))
		GinkgoT().Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+tools)
		GinkgoT().Setenv("TAR_OPTIONS", "")
		GinkgoT().Setenv("GZIP", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")

		configRoot := filepath.Join(os.Getenv("HOME"), ".config")
		lxqtDir = filepath.Join(configRoot, "lxqt")
		openboxDir = filepath.Join(configRoot, "openbox")
		Expect(os.MkdirAll(lxqtDir, 0o700)).To(Succeed())
		Expect(os.MkdirAll(openboxDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(lxqtDir, "panel.conf"), []byte("[General]\npanels=panel1\n"), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(openboxDir, "lxqt-rc.xml"), []byte("<openbox_config/>\n"), 0o600)).To(Succeed())
		plugin = NewLXQtPlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	makeEarlierArchive := func(archivePath, panelContent string) []byte {
		stage := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(stage, "lxqt"), 0o700)).To(Succeed())
		Expect(os.MkdirAll(filepath.Join(stage, "openbox"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stage, "lxqt", "panel.conf"), []byte(panelContent), 0o600)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stage, "openbox", "lxqt-rc.xml"), []byte("<openbox_config/>\n"), 0o600)).To(Succeed())
		cmd := exec.Command(lxqtHostTar, "-czf", archivePath, "-C", stage, "lxqt", "openbox")
		Expect(cmd.Run()).To(Succeed())
		Expect(os.Chmod(archivePath, 0o644)).To(Succeed())
		raw, err := os.ReadFile(archivePath)
		Expect(err).NotTo(HaveOccurred())
		return raw
	}

	DescribeTable("sets backup archive and directory permissions with real tar",
		func(setup func() (settings *LXQtSettings, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runLXQt(plugin, "backup", settings)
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
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (*LXQtSettings, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "lxqt"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (*LXQtSettings, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "lxqt")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (*LXQtSettings, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return &LXQtSettings{BackupDir: dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			earlier := filepath.Join(dir, earlierName)
			original := makeEarlierArchive(earlier, "[General]\npanels=old\n")

			similar := filepath.Join(dir, "lxqt-settings-2024-01-15.tar.gz.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.tar.gz")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "lxqt-settings-2024-01-16.tar.gz"))

			_, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(Equal(original))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "lxqt-settings-2024-01-15.tar.gz"),
		Entry("timestamped name", "lxqt-settings-2024-01-15-150405.tar.gz"),
		Entry("collision-numbered name", "lxqt-settings-2024-01-15-150405-2.tar.gz"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		earlier := filepath.Join(dir, "lxqt-settings-2024-01-15.tar.gz")
		makeEarlierArchive(earlier, "[General]\npanels=old\n")

		_, err := runLXQt(plugin, "backup", &LXQtSettings{BackupDir: dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		Expect(os.RemoveAll(lxqtDir)).To(Succeed())
		Expect(os.RemoveAll(openboxDir)).To(Succeed())
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(filepath.Join(lxqtDir, "panel.conf"))).To(BeEquivalentTo("[General]\npanels=old\n"))
		Expect(os.ReadFile(filepath.Join(openboxDir, "lxqt-rc.xml"))).To(BeEquivalentTo("<openbox_config/>\n"))
	})
})
