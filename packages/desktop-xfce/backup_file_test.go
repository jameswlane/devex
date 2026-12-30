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

var _ = Describe("XFCE backup permissions", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *XFCEPlugin
	)

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		recorder = sdktest.NewRecorder(GinkgoT(), xfceFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "XFCE")
		GinkgoT().Setenv("XDG_CONFIG_DIRS", GinkgoT().TempDir())
		recorder.Script("xfconf-query", []string{"-l"}, sdktest.Response{Stdout: "Channels:\n  xfwm4\n"})
		recorder.Script("xfconf-query", []string{"-c", "xfwm4", "-l"}, sdktest.Response{Stdout: "/general/theme\n"})
		recorder.Script("xfconf-query", []string{"-c", "xfwm4", "-p", "/general/theme"}, sdktest.Response{Stdout: "Default\n"})
		recorder.Script("xfconf-query", []string{"-c", "xfwm4", "-p", "/general/theme", "-v"}, sdktest.Response{Stdout: "[string] Default\n"})
		plugin = NewXFCEPlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	DescribeTable("sets backup file and directory permissions",
		func(setup func() (settings *XFCESettings, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runXFCE(plugin, "backup", settings)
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
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (*XFCESettings, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "xfce"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (*XFCESettings, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "xfce")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (*XFCESettings, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return &XFCESettings{BackupDir: dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			content := `<xfce-config format="devex-xfce-backup" version="2"><channel name="xfwm4"><property name="/general/theme" type="string" value="Greybird"/></channel></xfce-config>` + "\n"
			earlier := filepath.Join(dir, earlierName)
			Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
			Expect(os.Chmod(earlier, 0o644)).To(Succeed())

			similar := filepath.Join(dir, "xfce-settings-2024-01-15.xml.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.xml")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "xfce-settings-2024-01-16.xml"))

			_, err := runXFCE(plugin, "backup", &XFCESettings{BackupDir: dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(BeEquivalentTo(content))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "xfce-settings-2024-01-15.xml"),
		Entry("timestamped name", "xfce-settings-2024-01-15-150405.xml"),
		Entry("collision-numbered name", "xfce-settings-2024-01-15-150405-2.xml"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		content := `<xfce-config format="devex-xfce-backup" version="2"><channel name="xfwm4"><property name="/general/theme" type="string" value="Greybird"/></channel></xfce-config>` + "\n"
		earlier := filepath.Join(dir, "xfce-settings-2024-01-15.xml")
		Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
		Expect(os.Chmod(earlier, 0o644)).To(Succeed())

		_, err := runXFCE(plugin, "backup", &XFCESettings{BackupDir: dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		recorder.Reset()
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runXFCE(plugin, "restore", &XFCESettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("xfconf-query")).To(Equal([]sdktest.Call{{Args: []string{"-c", "xfwm4", "-p", "/general/theme", "-n", "-t", "string", "-s", "Greybird"}}}))
	})
})
