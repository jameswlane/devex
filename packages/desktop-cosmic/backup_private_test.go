//go:build unix

package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Cosmic backup and restore", func() {
	BeforeEach(func() {
		sdktest.NewRecorder(GinkgoT(), cosmicFakes...)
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
})
