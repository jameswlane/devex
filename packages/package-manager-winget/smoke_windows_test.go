//go:build windows

package main_test

import (
	"context"
	"os"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

// The smoke test installs and removes a real package with the real winget.
// Run it from a regular (non-elevated) terminal:
//
//	$env:DEVEX_WINGET_SMOKE = "1"; go test ./...
//
// DEVEX_WINGET_SMOKE_ID picks the package (default jqlang.jq, a small
// portable tool). The test skips when that package is already installed, so
// it never removes software it did not install.
var _ = Describe("winget smoke test", Ordered, func() {
	var (
		plugin *main.WingetPlugin
		id     string
	)

	expectAbsent := func() {
		GinkgoHelper()
		resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "", winPkgItems(id)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{id}))
	}

	BeforeAll(func() {
		if os.Getenv("DEVEX_WINGET_SMOKE") != "1" {
			Skip("set DEVEX_WINGET_SMOKE=1 to install and remove a real winget package")
		}
		id = os.Getenv("DEVEX_WINGET_SMOKE_ID")
		if id == "" {
			id = "jqlang.jq"
		}
		plugin = main.NewWingetPlugin()
		Expect(plugin.IsAvailable()).To(BeTrue(), "winget must be on PATH")
		resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "", winPkgItems(id)...))
		Expect(err).NotTo(HaveOccurred(), "is-installed failed")
		if len(resp.MissingItems()) == 0 {
			Skip(id + " is already installed; pick an absent package with DEVEX_WINGET_SMOKE_ID")
		}
		DeferCleanup(func() {
			if checkResp, checkErr := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "", winPkgItems(id)...)); checkErr == nil && len(checkResp.MissingItems()) == 0 {
				_, _ = sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandUninstall, "", winPkgItems(id)...))
			}
		})
	})

	It("refreshes sources", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq("update", ""))
		Expect(err).To(Succeed())
	})

	It("finds the package", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq("search", "", winPkgItems(id)...))
		Expect(err).To(Succeed())
	})

	It("rejects an invalid option before winget runs", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: id, Packages: []string{id}, Options: map[string]any{"force": true}}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(ContainSubstring("unsupported option")))
	})

	It("installs at user scope", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandInstall, "user", winPkgItems(id)...))
		Expect(err).To(Succeed())
		resp, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandIsInstalled, "", winPkgItems(id)...))
		Expect(err).To(Succeed())
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("leaves an installed package alone on a second install", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandInstall, "", winPkgItems(id)...))
		Expect(err).To(Succeed())
	})

	It("upgrades without error when already current", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandUpgrade, "", winPkgItems(id)...))
		Expect(err).To(Succeed())
	})

	It("lists installed packages", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandList, ""))
		Expect(err).To(Succeed())
	})

	It("removes the package", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, winBuildReq(sdk.CommandUninstall, "", winPkgItems(id)...))
		Expect(err).To(Succeed())
		expectAbsent()
	})

	It("reports removing an absent package with winget's status", func() {
		_, err := plugin.ExecuteRequest(context.Background(), winBuildReq(sdk.CommandUninstall, "", winPkgItems(id)...), nil)
		Expect(err).To(MatchError(ContainSubstring(id + " is not installed")))
		Expect(uint32(sdk.ExitStatus(err))).To(Equal(uint32(0x8A150014)))
	})
})
