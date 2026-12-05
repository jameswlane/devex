package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Unattended snap execution", func() {
	It("completes every command with exact argv, closed stdin and non-interactive sudo", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "snap")
		sdktest.CloseStdin(GinkgoT())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		plugin := NewSnapPlugin()
		_, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandInstall, map[string]any{"classic": true, "channel": "latest/edge"}, "example"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandUninstall, nil, "example"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Build())
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, snapReq("search", nil, "example"))
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "--classic", "--channel=latest/edge", "example"}, ElevationRequested: true},
			{Args: []string{"remove", "example"}, ElevationRequested: true},
			{Args: []string{"refresh"}, ElevationRequested: true},
			{Args: []string{"refresh"}, ElevationRequested: true},
			{Args: []string{"find", "example"}},
			{Args: []string{"list"}},
		}))
		Expect(recorder.Calls("sudo")).To(ContainElements(
			sdktest.Call{Args: []string{"-n", "--", "snap", "install", "--classic", "--channel=latest/edge", "example"}},
			sdktest.Call{Args: []string{"-n", "--", "snap", "remove", "example"}},
			sdktest.Call{Args: []string{"-n", "--", "snap", "refresh"}},
		))
	})
})
