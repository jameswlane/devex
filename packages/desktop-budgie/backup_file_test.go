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

var _ = Describe("Budgie backup permissions", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *BudgiePlugin
	)

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		recorder = sdktest.NewRecorder(GinkgoT(), budgieFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "Budgie:GNOME")
		recorder.Script("dconf", []string{"dump", "/com/solus-project/budgie-panel/"}, sdktest.Response{Stdout: "[/]\ndark-theme=true\n"})
		plugin = NewBudgiePlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	DescribeTable("sets backup file and directory permissions",
		func(setup func() (settings *BudgieSettings, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runBudgie(plugin, "backup", settings)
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
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (*BudgieSettings, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "budgie"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (*BudgieSettings, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "budgie")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (*BudgieSettings, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return &BudgieSettings{BackupDir: dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			content := "[/]\ndark-theme=false\n"
			earlier := filepath.Join(dir, earlierName)
			Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
			Expect(os.Chmod(earlier, 0o644)).To(Succeed())

			similar := filepath.Join(dir, "budgie-settings-2024-01-15.conf.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.conf")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "budgie-settings-2024-01-16.conf"))

			_, err := runBudgie(plugin, "backup", &BudgieSettings{BackupDir: dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(BeEquivalentTo(content))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "budgie-settings-2024-01-15.conf"),
		Entry("timestamped name", "budgie-settings-2024-01-15-150405.conf"),
		Entry("collision-numbered name", "budgie-settings-2024-01-15-150405-2.conf"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		content := "[/]\ndark-theme=false\n"
		earlier := filepath.Join(dir, "budgie-settings-2024-01-15.conf")
		Expect(os.WriteFile(earlier, []byte(content), 0o644)).To(Succeed())
		Expect(os.Chmod(earlier, 0o644)).To(Succeed())

		_, err := runBudgie(plugin, "backup", &BudgieSettings{BackupDir: dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		sdktest.ProvideStdin(GinkgoT(), "y\n")
		recorder.CaptureStdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})
		_, err = runBudgie(plugin, "restore", &BudgieSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})).To(Equal([]string{content}))
	})

	It("does not chmod a symlinked default backup directory", func() {
		target := GinkgoT().TempDir()
		Expect(os.Chmod(target, 0o755)).To(Succeed())
		defaultDir := filepath.Join(sdk.PathsForHome("").Backups(), "budgie")
		Expect(os.MkdirAll(filepath.Dir(defaultDir), 0o700)).To(Succeed())
		testhost.Symlink(GinkgoT(), target, defaultDir)

		resp, err := runBudgie(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(resp.Results[0].Changes[0].Name)).To(Equal(os.FileMode(0o600)))
		Expect(filePerm(target)).To(Equal(os.FileMode(0o755)))
	})

	It("warns and succeeds when tightening cannot read the backup directory", func() {
		if os.Geteuid() == 0 {
			Skip("root ignores directory read permissions")
		}
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o300)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(dir, 0o700) })

		var (
			resp sdk.Response
			err  error
		)
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp, err = runBudgie(plugin, "backup", &BudgieSettings{BackupDir: dir})
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(output).To(ContainSubstring("Warning:"))
		Expect(output).To(ContainSubstring(dir))
		Expect(filePerm(resp.Results[0].Changes[0].Name)).To(Equal(os.FileMode(0o600)))
	})
})
