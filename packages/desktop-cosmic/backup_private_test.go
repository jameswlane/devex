//go:build unix

package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"syscall"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Cosmic backup and restore", func() {
	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
		GinkgoT().Setenv("CI", "")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		GinkgoT().Setenv("XDG_CONFIG_HOME", "")
		GinkgoT().Setenv("XDG_DATA_HOME", GinkgoT().TempDir())
		GinkgoT().Setenv("XDG_DATA_DIRS", GinkgoT().TempDir())
	})

	It("is private, tightens earlier backups, and saves current settings before restoring", func() {
		config := filepath.Join(os.Getenv("HOME"), ".config")
		modeFile := filepath.Join(config, "cosmic", testThemeMode, "v1", "is_dark")
		files := map[string]string{modeFile: "true\n"}
		settingsfiletest.Write(files)
		plugin := NewCosmicPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "cosmic", ".tar.gz", func(dir string) (sdk.Response, error) {
			return runCosmic(plugin, "backup", &CosmicSettings{BackupDir: dir})
		})

		settingsfiletest.Write(map[string]string{modeFile: "false\n"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		var resp sdk.Response
		var err error
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			resp, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: earlier})
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(modeFile)).To(Equal("true\n"))
		Expect(output).To(ContainSubstring("Log out and back in"))
		saved, ok := resp.Results[0].Changes[0].Detail["backup"].(string)
		Expect(ok).To(BeTrue())
		Expect(output).To(ContainSubstring(saved))
		Expect(saved).To(BeAnExistingFile())

		// Restoring the pre-restore safety backup brings back the overwritten setting.
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runCosmic(plugin, "restore", &CosmicSettings{BackupFile: saved})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(modeFile)).To(Equal("false\n"))
	})

	It("still restores an archive produced by an earlier DevEx release", func() {
		archivePath := filepath.Join(GinkgoT().TempDir(), "cosmic-settings-2026-01-01.tar.gz")
		file, err := os.OpenFile(archivePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		Expect(err).NotTo(HaveOccurred())
		gz := gzip.NewWriter(file)
		tw := tar.NewWriter(gz)
		body := []byte("true\n")
		Expect(tw.WriteHeader(&tar.Header{
			Name:     "cosmic/",
			Typeflag: tar.TypeDir,
			Mode:     0o755,
		})).To(Succeed())
		Expect(tw.WriteHeader(&tar.Header{
			Name:     "cosmic/com.system76.CosmicTheme.Mode/v1/is_dark",
			Typeflag: tar.TypeReg,
			Mode:     0o644,
			Size:     int64(len(body)),
		})).To(Succeed())
		_, err = tw.Write(body)
		Expect(err).NotTo(HaveOccurred())
		Expect(tw.Close()).To(Succeed())
		Expect(gz.Close()).To(Succeed())
		Expect(file.Close()).To(Succeed())

		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err = runCosmic(NewCosmicPlugin(), "restore", &CosmicSettings{BackupFile: archivePath})
		Expect(err).NotTo(HaveOccurred())
		Expect(settingsfiletest.Read(filepath.Join(os.Getenv("HOME"), ".config", "cosmic", testThemeMode, "v1", "is_dark"))).To(Equal("true\n"))
	})

	It("rejects a FIFO in user settings without blocking dry-run or describe", func() {
		wingsPath := filepath.Join(os.Getenv("HOME"), ".config", "cosmic", testPanel, "v1", "plugins_wings")
		Expect(os.MkdirAll(filepath.Dir(wingsPath), 0o700)).To(Succeed())
		Expect(syscall.Mkfifo(wingsPath, 0o600)).To(Succeed())

		plugin := NewCosmicPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("configure-panel").DryRun(true).Build())
		Expect(err).To(MatchError(And(
			ContainSubstring(wingsPath),
			ContainSubstring("not a regular file"),
		)))

		_, err = sdktest.DescribeProvider(context.Background(), plugin,
			sdktest.NewRequest(sdk.CommandDescribe).TargetCommand("configure-panel").Build())
		Expect(err).To(MatchError(And(
			ContainSubstring(wingsPath),
			ContainSubstring("not a regular file"),
		)))
	})

	It("fails instead of falling back to packaged defaults when a user setting is unreadable", func() {
		if os.Geteuid() == 0 {
			Skip("root can read chmod 0000 files")
		}
		dataDir := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_DATA_DIRS", dataDir)
		settingsfiletest.Write(map[string]string{
			filepath.Join(dataDir, "cosmic", testPanel, "v1", "plugins_center"): `Some(["com.system76.CosmicAppletTime"])` + "\n",
		})
		centerPath := filepath.Join(os.Getenv("HOME"), ".config", "cosmic", testPanel, "v1", "plugins_center")
		settingsfiletest.Write(map[string]string{centerPath: "None\n"})
		Expect(os.Chmod(centerPath, 0o000)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(centerPath, 0o600) })

		plugin := NewCosmicPlugin()
		_, err := runCosmic(plugin, "configure-panel", nil)
		Expect(err).To(MatchError(ContainSubstring(centerPath)))
		_, err = sdktest.RunProvider(context.Background(), plugin,
			sdktest.NewRequest("configure-panel").DryRun(true).Build())
		Expect(err).To(MatchError(ContainSubstring(centerPath)))
	})
})
