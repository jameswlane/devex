package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-zypper"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended zypper execution", func() {
	It("completes mutating operations with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := main.NewZypperPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "devel_basis", Packages: []string{"devel_basis"}, Options: map[string]any{"type": "pattern"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "devel_basis", Packages: []string{"devel_basis"}, Options: map[string]any{"type": "pattern"}}).Unattended(true).Build())
		Expect(err).To(Succeed())
		calls := recorder.Calls("zypper")
		Expect(calls).To(HaveLen(6))
		for _, call := range calls {
			// zypper's global --non-interactive must precede the subcommand.
			Expect(call.Args[0]).To(Equal("--non-interactive"))
		}
	})
})
