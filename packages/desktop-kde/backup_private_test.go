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

var _ = Describe("KDE backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		sdktest.NewRecorder(GinkgoT(), "kwriteconfig5")
		settingsfiletest.UseHostTar(GinkgoT())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "KDE")
		config := filepath.Join(os.Getenv("HOME"), ".config")
		files := map[string]string{
			filepath.Join(config, "kdeglobals"): "[General]\nColorScheme=Breeze\n",
		}
		for path, content := range files {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		}
		plugin := NewKDEPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "kde", ".tar.gz", func(dir string) (sdk.Response, error) {
			return runKDE(plugin, "backup", &KDESettings{BackupDir: dir})
		})

		for path := range files {
			Expect(os.Remove(path)).To(Succeed())
		}
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runKDE(plugin, "restore", &KDESettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		for path, content := range files {
			Expect(settingsfiletest.Read(path)).To(Equal(content))
		}
	})
})
