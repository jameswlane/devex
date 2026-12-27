package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-curlpipe"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended curlpipe execution", func() {
	It("downloads and executes a fake installer with stdin closed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "curl", "bash")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("TMPDIR", GinkgoT().TempDir())
		plugin := main.NewCurlpipePlugin()
		const url = "https://get.devex.sh/install"
		req := sdktest.NewRequest(sdk.CommandInstall).
			Settings(main.CurlpipeSettings{Force: true}).
			Item(sdk.PackagesItem{ID: url, Packages: []string{url}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		calls := recorder.Calls("curl")
		Expect(calls).To(HaveLen(1))
		Expect(calls[0].Args).To(ContainElement("--no-location"))
		script := calls[0].Args[2]
		Expect(calls[0].Args).To(ContainElements("-o", "--resolve", "--", url))
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{script}, ElevationRequested: true}}))

		var manual *sdk.ManualRemovalRequiredError
		_, err = plugin.ExecuteRequest(context.Background(), sdktest.NewRequest(sdk.CommandUninstall).
			Item(sdk.PackagesItem{ID: "example", Packages: []string{"example"}}).Build(), nil)
		Expect(err).To(BeAssignableToTypeOf(manual))
	})

	It("runs the downloaded script at user scope without sudo when scope is user", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "curl", "bash")
		recorder.Fallback("curl", sdktest.Response{Stdout: "200 "})
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		GinkgoT().Setenv("TMPDIR", GinkgoT().TempDir())
		plugin := main.NewCurlpipePlugin()
		const url = "https://claude.ai/install.sh"
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Item(sdk.PackagesItem{ID: url, Packages: []string{url}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		calls := recorder.Calls("curl")
		Expect(calls).To(HaveLen(1))
		Expect(calls[0].Args).To(ContainElement("--no-location"))
		script := calls[0].Args[2]
		Expect(calls[0].Args).To(ContainElements("-o", "--resolve", "--", url))
		Expect(recorder.Calls("bash")).To(Equal([]sdktest.Call{{Args: []string{script}, ElevationRequested: false}}))
	})
})
