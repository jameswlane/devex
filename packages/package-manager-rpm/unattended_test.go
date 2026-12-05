package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-rpm"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended rpm execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "rpm")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewRpmPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandInstall, "testdata/git.rpm"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandUninstall, "example"))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("rpm")).To(HaveLen(2))
	})
})
