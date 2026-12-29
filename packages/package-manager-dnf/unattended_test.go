package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-dnf"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended dnf execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Script("dnf", []string{"repoquery", "--installed", "--quiet", "--cacheonly", "example"}, sdktest.Response{
			Stdout: "example-0:1.0-1.fc42.x86_64\n",
		})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewDnfPlugin()
		for _, req := range []sdk.Request{
			dnfReq(sdk.CommandInstall, "example"),
			dnfReq(sdk.CommandUninstall, "example"),
			dnfReq("update"),
			dnfReq(sdk.CommandUpgrade, "example"),
		} {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
		}
	})
})
