package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-xbps"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended xbps execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "xbps-install", "xbps-remove")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewXbpsPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("xbps-install")).To(HaveLen(2))
		Expect(recorder.Calls("xbps-remove")).To(HaveLen(1))
	})
})
