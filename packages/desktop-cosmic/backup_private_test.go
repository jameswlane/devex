//go:build unix

package main

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Cosmic backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		sdktest.NewRecorder(GinkgoT(), "cosmic-settings", "cosmic-comp")
		settingsfiletest.UseHostTar(GinkgoT())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "COSMIC")
		config := filepath.Join(os.Getenv("HOME"), ".config")
		files := map[string]string{
			filepath.Join(config, "cosmic/com.system76.CosmicPanel.ron"): "(height: 32)\n",
		}
		for path, content := range files {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		}
		plugin := NewCosmicPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "cosmic", ".tar.gz", func(dir string) (sdk.Response, error) {
			return runCosmic(plugin, "backup", &CosmicSettings{BackupDir: dir})
		})

		for path := range files {
			Expect(os.Remove(path)).To(Succeed())
		}
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runCosmic(plugin, "restore", &CosmicSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		for path, content := range files {
			Expect(settingsfiletest.Read(path)).To(Equal(content))
		}
	})
})
