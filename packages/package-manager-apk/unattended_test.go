package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-apk"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended apk execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apk")
		recorder.Script("apk", []string{"info", "-e", "-v", "example"}, sdktest.Response{Stdout: "example-1.0-r0\n"})
		recorder.Script("apk", []string{"version", "-l", "<", "example"}, sdktest.Response{Stdout: "Installed:    Available:\n"})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewAPKPlugin()
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, "update", sdk.CommandUpgrade} {
			req := sdktest.NewRequest(command).Unattended(true)
			if command != "update" {
				req.Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}})
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, req.Build())
			Expect(err).To(Succeed())
		}
	})
})
