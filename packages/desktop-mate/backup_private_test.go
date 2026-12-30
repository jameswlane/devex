//go:build unix

package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("MATE backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), mateFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "MATE")
		settings := "[/]\ngtk-theme='Menta'\n"
		recorder.Script("dconf", []string{"dump", "/org/mate/"}, sdktest.Response{Stdout: settings})
		plugin := NewMATEPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "mate", ".conf", func(dir string) (sdk.Response, error) {
			return runMATE(plugin, "backup", &MATESettings{BackupDir: dir})
		})

		recorder.CaptureStdin("dconf", []string{"load", "/org/mate/"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runMATE(plugin, "restore", &MATESettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/org/mate/"})).To(Equal([]string{settings}))
	})
})
