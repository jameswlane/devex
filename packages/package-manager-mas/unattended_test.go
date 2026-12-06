package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-mas"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended mas execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "mas")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewMasPlugin()
		item := sdk.PackagesItem{ID: "497799835", Packages: []string{"497799835"}}
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(item).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Item(item).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(item).Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(recorder.Calls("mas")).To(HaveLen(3))
	})
})
