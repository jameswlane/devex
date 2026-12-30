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
	cosmicHostTar, cosmicHostTarErr   = exec.LookPath("tar")
	cosmicHostGzip, cosmicHostGzipErr = exec.LookPath("gzip")
)

var _ = Describe("COSMIC backup permissions", func() {
	var (
		plugin    *CosmicPlugin
		configDir string
	)

	BeforeEach(func() {
		oldUmask := syscall.Umask(0o022)
		DeferCleanup(func() { syscall.Umask(oldUmask) })
		Expect(cosmicHostTarErr).NotTo(HaveOccurred(), "host tar is required")
		Expect(cosmicHostGzipErr).NotTo(HaveOccurred(), "host gzip is required")

		sdktest.NewRecorder(GinkgoT(), "cosmic-settings", "cosmic-comp")
		tools := GinkgoT().TempDir()
		testhost.Symlink(GinkgoT(), cosmicHostTar, filepath.Join(tools, "tar"))
		testhost.Symlink(GinkgoT(), cosmicHostGzip, filepath.Join(tools, "gzip"))
		GinkgoT().Setenv("PATH", os.Getenv("PATH")+string(os.PathListSeparator)+tools)
		GinkgoT().Setenv("TAR_OPTIONS", "")
		GinkgoT().Setenv("GZIP", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")

		configDir = filepath.Join(os.Getenv("HOME"), ".config", "cosmic")
		Expect(os.MkdirAll(configDir, 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "com.system76.CosmicPanel.ron"), []byte("(height: 32)\n"), 0o600)).To(Succeed())
		plugin = NewCosmicPlugin()
	})

	filePerm := func(path string) os.FileMode {
		info, err := os.Stat(path)
		Expect(err).NotTo(HaveOccurred())
		return info.Mode().Perm()
	}

	makeEarlierArchive := func(archivePath, content string) []byte {
		stage := GinkgoT().TempDir()
		Expect(os.MkdirAll(filepath.Join(stage, "cosmic"), 0o700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(stage, "cosmic", "com.system76.CosmicPanel.ron"), []byte(content), 0o600)).To(Succeed())
		cmd := exec.Command(cosmicHostTar, "-czf", archivePath, "-C", stage, "cosmic")
		Expect(cmd.Run()).To(Succeed())
		Expect(os.Chmod(archivePath, 0o644)).To(Succeed())
		raw, err := os.ReadFile(archivePath)
		Expect(err).NotTo(HaveOccurred())
		return raw
	}

	DescribeTable("sets backup archive and directory permissions with real tar",
		func(setup func() (settings *CosmicSettings, dir string, checkBackupsRoot bool), wantDirPerm os.FileMode) {
			settings, dir, checkRoot := setup()
			resp, err := runCosmic(plugin, "backup", settings)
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
		Entry("no folder given creates 0700 folders and a 0600 backup", func() (*CosmicSettings, string, bool) {
			return nil, filepath.Join(sdk.PathsForHome("").Backups(), "cosmic"), true
		}, os.FileMode(0o700)),
		Entry("no folder given tightens an existing 0755 default folder to 0700", func() (*CosmicSettings, string, bool) {
			dir := filepath.Join(sdk.PathsForHome("").Backups(), "cosmic")
			Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return nil, dir, false
		}, os.FileMode(0o700)),
		Entry("a chosen existing 0755 folder keeps 0755 while the new backup is 0600", func() (*CosmicSettings, string, bool) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())
			return &CosmicSettings{BackupDir: dir}, dir, false
		}, os.FileMode(0o755)),
	)

	DescribeTable("tightens earlier DevEx backups while leaving other files and symlinks alone",
		func(earlierName string) {
			dir := GinkgoT().TempDir()
			Expect(os.Chmod(dir, 0o755)).To(Succeed())

			earlier := filepath.Join(dir, earlierName)
			original := makeEarlierArchive(earlier, "(height: 24)\n")

			similar := filepath.Join(dir, "cosmic-settings-2024-01-15.tar.gz.bak")
			Expect(os.WriteFile(similar, []byte("keep"), 0o644)).To(Succeed())
			Expect(os.Chmod(similar, 0o644)).To(Succeed())

			targetDir := GinkgoT().TempDir()
			target := filepath.Join(targetDir, "target.tar.gz")
			Expect(os.WriteFile(target, []byte("target"), 0o644)).To(Succeed())
			Expect(os.Chmod(target, 0o644)).To(Succeed())
			testhost.Symlink(GinkgoT(), target, filepath.Join(dir, "cosmic-settings-2024-01-16.tar.gz"))

			_, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: dir})
			Expect(err).NotTo(HaveOccurred())

			Expect(filePerm(dir)).To(Equal(os.FileMode(0o755)))
			Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))
			Expect(os.ReadFile(earlier)).To(Equal(original))
			Expect(filePerm(similar)).To(Equal(os.FileMode(0o644)))
			Expect(filePerm(target)).To(Equal(os.FileMode(0o644)))
		},
		Entry("date-only release name", "cosmic-settings-2024-01-15.tar.gz"),
		Entry("timestamped name", "cosmic-settings-2024-01-15-150405.tar.gz"),
		Entry("collision-numbered name", "cosmic-settings-2024-01-15-150405-2.tar.gz"),
	)

	It("restores an earlier backup after tightening it", func() {
		dir := GinkgoT().TempDir()
		Expect(os.Chmod(dir, 0o755)).To(Succeed())

		earlier := filepath.Join(dir, "cosmic-settings-2024-01-15.tar.gz")
		makeEarlierArchive(earlier, "(height: 24)\n")

		_, err := runCosmic(plugin, "backup", &CosmicSettings{BackupDir: dir})
		Expect(err).NotTo(HaveOccurred())
		Expect(filePerm(earlier)).To(Equal(os.FileMode(0o600)))

		Expect(os.RemoveAll(configDir)).To(Succeed())
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(os.ReadFile(filepath.Join(configDir, "com.system76.CosmicPanel.ron"))).To(BeEquivalentTo("(height: 24)\n"))
	})
})
