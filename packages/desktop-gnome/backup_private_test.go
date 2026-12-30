//go:build unix

package main

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("GNOME backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), gnomeFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "ubuntu:GNOME")
		settings := "[org/gnome/desktop/interface]\ncolor-scheme='prefer-dark'\n"
		recorder.Script("dconf", []string{"dump", "/"}, sdktest.Response{Stdout: settings})
		plugin := NewGNOMEPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "gnome", ".conf", func(dir string) (sdk.Response, error) {
			return runGNOME(plugin, "backup", map[string]any{"backup_dir": dir})
		})

		recorder.CaptureStdin("dconf", []string{"load", "/"})
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runGNOME(plugin, "restore", map[string]any{"backup_file": earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Stdin("dconf", []string{"load", "/"})).To(Equal([]string{settings}))
	})
})
