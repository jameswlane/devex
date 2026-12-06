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
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, "update", sdk.CommandUpgrade} {
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(command, "example"))
			Expect(err).NotTo(HaveOccurred())
		}
	})
})
