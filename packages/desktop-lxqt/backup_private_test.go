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

var _ = Describe("LXQt backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		sdktest.NewRecorder(GinkgoT(), "lxqt-config", "pcmanfm-qt")
		settingsfiletest.UseHostTar(GinkgoT())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		config := filepath.Join(os.Getenv("HOME"), ".config")
		files := map[string]string{
			filepath.Join(config, "lxqt/panel.conf"):     "[General]\npanels=panel1\n",
			filepath.Join(config, "openbox/lxqt-rc.xml"): "<openbox_config/>\n",
		}
		for path, content := range files {
			Expect(os.MkdirAll(filepath.Dir(path), 0o700)).To(Succeed())
			Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		}
		plugin := NewLXQtPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "lxqt", ".tar.gz", func(dir string) (sdk.Response, error) {
			return runLXQt(plugin, "backup", &LXQtSettings{BackupDir: dir})
		})

		for path := range files {
			Expect(os.Remove(path)).To(Succeed())
		}
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runLXQt(plugin, "restore", &LXQtSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		for path, content := range files {
			Expect(settingsfiletest.Read(path)).To(Equal(content))
		}
	})
})
