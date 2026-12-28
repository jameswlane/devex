package main

import (
	"context"
	"os"
	"path/filepath"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("AppImage result ids", func() {
	It("answers is-installed and uninstall with the catalog item id, not the AppImage file name", func() {
		testhost.SkipOnWindows(GinkgoT(), "AppImages are recognized by their POSIX executable bit")
		home := GinkgoT().TempDir()
		testhost.SetHome(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		apps := filepath.Join(home, "Applications")
		Expect(os.MkdirAll(apps, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(apps, "LM-Studio.AppImage"), []byte("x"), 0o755)).To(Succeed())
		item := AppimageItem{PackagesItem: sdk.PackagesItem{ID: "LM Studio"}, InstalledBinary: "LM-Studio.AppImage"}
		plugin := NewAppimagePlugin()

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("LM Studio"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))

		resp, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUninstall).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("LM Studio"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusRemoved))
	})

	It("does not install an absent AppImage on upgrade, even when its URL is unpinned", func() {
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		item := AppimageItem{PackagesItem: sdk.PackagesItem{ID: "LM Studio"}, URL: "https://example.test/latest/LM-Studio.AppImage", InstalledBinary: "LM-Studio.AppImage"}
		resp, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), sdktest.NewRequest(sdk.CommandUpgrade).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal("LM Studio"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("reports an invalid upgrade item instead of calling it not installed", func() {
		testhost.SetHome(GinkgoT(), GinkgoT().TempDir())
		item := AppimageItem{PackagesItem: sdk.PackagesItem{ID: "Tool"}, URL: "http://example.test/tool.AppImage", InstalledBinary: "tool"}
		_, err := sdktest.RunProvider(context.Background(), NewAppimagePlugin(), sdktest.NewRequest(sdk.CommandUpgrade).Item(item).Build())
		Expect(err).To(MatchError(ContainSubstring("parameter validation failed")))
	})
})
