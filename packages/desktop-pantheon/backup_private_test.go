//go:build unix

package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Pantheon backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), pantheonFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "Pantheon")
		settings := map[string]string{
			"/org/gnome/desktop/":   "[interface]\ngtk-theme='elementary'\n",
			"/io/elementary/":       "[files/preferences]\ndefault-viewmode='list'\n",
			"/net/launchpad/plank/": "[docks/dock1]\nicon-size=48\n",
		}
		for path, content := range settings {
			recorder.Script("dconf", []string{"dump", path}, sdktest.Response{Stdout: content})
			recorder.CaptureStdin("dconf", []string{"load", path})
		}
		plugin := NewPantheonPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "pantheon", ".conf", func(dir string) (sdk.Response, error) {
			return runPantheon(plugin, "backup", &PantheonSettings{BackupDir: dir})
		})

		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runPantheon(plugin, "restore", &PantheonSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		for path, content := range settings {
			Expect(recorder.Stdin("dconf", []string{"load", path})).To(Equal([]string{content}))
		}
	})
})
