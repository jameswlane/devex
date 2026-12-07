package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended brew execution", func() {
	It("completes all mutations with exact argv and closed stdin", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := NewBrewPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, brewReq(sdk.CommandInstall, nil, "example"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, brewReq(sdk.CommandUninstall, nil, "example"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "example"}, ElevationRequested: false},
			{Args: []string{"list", "--versions", "--formula", "example"}, ElevationRequested: false},
			{Args: []string{"uninstall", "example"}, ElevationRequested: false},
			{Args: []string{"update"}, ElevationRequested: false},
		}))
		Expect(recorder.Environment("brew", "NONINTERACTIVE")).To(Equal([]string{"1", "", "1", "1"}))
	})
})
