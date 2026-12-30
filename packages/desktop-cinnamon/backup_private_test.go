//go:build unix

package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Cinnamon backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), cinnamonFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "X-Cinnamon")
		settings := "[/]\npanel-height=32\n"
		recorder.Script("dconf", []string{"dump", "/org/cinnamon/"}, sdktest.Response{Stdout: settings})
		plugin := NewCinnamonPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "cinnamon", ".conf", func(dir string) (sdk.Response, error) {
			return runCinnamon(plugin, "backup", &CinnamonSettings{BackupDir: dir})
		})

		recorder.CaptureStdin("dconf", []string{"load", "/org/cinnamon/"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runCinnamon(plugin, "restore", &CinnamonSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/org/cinnamon/"})).To(Equal([]string{settings}))
	})
})
