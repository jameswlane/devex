//go:build unix

package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("Budgie backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), budgieFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "Budgie:GNOME")
		settings := "[/]\ndark-theme=true\n"
		recorder.Script("dconf", []string{"dump", "/com/solus-project/budgie-panel/"}, sdktest.Response{Stdout: settings})
		plugin := NewBudgiePlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "budgie", ".conf", func(dir string) (sdk.Response, error) {
			return runBudgie(plugin, "backup", &BudgieSettings{BackupDir: dir})
		})

		recorder.CaptureStdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runBudgie(plugin, "restore", &BudgieSettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/com/solus-project/budgie-panel/"})).To(Equal([]string{settings}))
	})
})
