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

var _ = Describe("GNOME backup permissions", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *GNOMEPlugin
	)

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		recorder = sdktest.NewRecorder(GinkgoT(), gnomeFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
		recorder.Script("dconf", []string{"dump", "/"}, sdktest.Response{Stdout: "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n"})
		plugin = NewGNOMEPlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	DescribeTable("sets backup file and directory permissions",
		func(setup func() (settings map[string]any, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runGNOME(plugin, "backup", settings)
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
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (map[string]any, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "gnome"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (map[string]any, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "gnome")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (map[string]any, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return map[string]any{"backup_dir": dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			content := "[org/gnome/desktop/interface]\ncolor-scheme='default'\n"
			earlier := filepath.Join(dir, earlierName)
			Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
			Expect(os.Chmod(earlier, 0o644)).To(Succeed())

			similar := filepath.Join(dir, "gnome-settings-2024-01-15.conf.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.conf")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "gnome-settings-2024-01-16.conf"))

			_, err := runGNOME(plugin, "backup", map[string]any{"backup_dir": dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(BeEquivalentTo(content))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "gnome-settings-2024-01-15.conf"),
		Entry("timestamped name", "gnome-settings-2024-01-15-150405.conf"),
		Entry("collision-numbered name", "gnome-settings-2024-01-15-150405-2.conf"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		content := "[org/gnome/desktop/interface]\ncolor-scheme='default'\n"
		earlier := filepath.Join(dir, "gnome-settings-2024-01-15.conf")
		Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
		Expect(os.Chmod(earlier, 0o644)).To(Succeed())

		_, err := runGNOME(plugin, "backup", map[string]any{"backup_dir": dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		sdktest.ProvideStdin(GinkgoT(), "y\n")
		recorder.CaptureStdin("dconf", []string{"load", "/"})
		_, err = runGNOME(plugin, "restore", map[string]any{"backup_file": earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/"})).To(Equal([]string{content}))
	})
})
