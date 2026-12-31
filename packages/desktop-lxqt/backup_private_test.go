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
		settingsfiletest.Write(files)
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

	It("round trips a linked LXQt folder and only the LXQt file manager profile without Openbox", func() {
		sdktest.NewRecorder(GinkgoT(), "lxqt-config", "pcmanfm-qt")
		settingsfiletest.UseHostTar(GinkgoT())
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "LXQt")
		dir := os.Getenv("XDG_CONFIG_HOME")
		Expect(os.Symlink(GinkgoT().TempDir(), filepath.Join(dir, "lxqt"))).To(Succeed())
		theme := filepath.Join(dir, "lxqt/lxqt.conf")
		profile := filepath.Join(dir, "pcmanfm-qt/lxqt/settings.conf")
		other := filepath.Join(dir, "pcmanfm-qt/default/settings.conf")
		settingsfiletest.Write(map[string]string{theme: "theme=dark", profile: "original", other: "before"})
		plugin := NewLXQtPlugin()
		response, err := runLXQt(plugin, "backup", nil)
		Expect(err).NotTo(HaveOccurred())
		archive := response.Results[0].Changes[0].Name
		settingsfiletest.Write(map[string]string{theme: "theme=light", profile: "changed", other: "after"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		response, err = runLXQt(plugin, "restore", &LXQtSettings{BackupFile: archive})
		Expect(err).NotTo(HaveOccurred())
		Expect(response.Results[0].Changes[0].Detail["backup"]).To(BeARegularFile())
		Expect(settingsfiletest.Read(theme)).To(Equal("theme=dark"))
		Expect(settingsfiletest.Read(profile)).To(Equal("original"))
		Expect(settingsfiletest.Read(other)).To(Equal("after"))
	})
})
