package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-eopkg"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended eopkg execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "eopkg")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewEopkgPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("eopkg")).To(HaveLen(3))
	})
})
