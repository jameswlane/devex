//go:build unix

package main

import (
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile/settingsfiletest"
)

var _ = Describe("XFCE backup", func() {
	It("is private, and so is an earlier one, which can still be restored", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), xfceFakes...)
		GinkgoT().Setenv("XDG_CURRENT_DESKTOP", "XFCE")
		GinkgoT().Setenv("XDG_CONFIG_DIRS", GinkgoT().TempDir())
		theme := []string{"-c", "xfwm4", "-p", "/general/theme"}
		recorder.Script("xfconf-query", []string{"-l"}, sdktest.Response{Stdout: "Channels:\n  xfwm4\n"})
		recorder.Script("xfconf-query", []string{"-c", "xfwm4", "-l"}, sdktest.Response{Stdout: "/general/theme\n"})
		recorder.Script("xfconf-query", theme, sdktest.Response{Stdout: "Default\n"})
		recorder.Script("xfconf-query", slices.Concat(theme, []string{"-v"}), sdktest.Response{Stdout: "[string] Default\n"})
		plugin := NewXFCEPlugin()
		earlier := settingsfiletest.CheckBackup(GinkgoT(), "xfce", ".xml", func(dir string) (sdk.Response, error) {
			return runXFCE(plugin, "backup", &XFCESettings{BackupDir: dir})
		})

		recorder.Reset()
		sdktest.ProvideStdin(GinkgoT(), "y\n")
		_, err := runXFCE(plugin, "restore", &XFCESettings{BackupFile: earlier})
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("xfconf-query")).To(Equal([]sdktest.Call{{Args: slices.Concat(theme, []string{"-n", "-t", "string", "-s", "Default"})}}))
	})
})
