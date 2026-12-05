package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-apt"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Selected APT upgrades", func() {
	It("advertises upgrade with system privilege", func() {
		info := main.NewAPTPlugin().Info()
		Expect(info.Commands).To(ContainElement(HaveField("Name", sdk.CommandUpgrade)))
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Build()
		privilege := sdk.PluginOperationPrivilege(info, req)
		Expect(privilege).NotTo(BeNil())
		Expect(privilege.Scope).To(Equal(sdk.ScopeSystem))
	})

	DescribeTable("rejects invalid targeted requests before mutation", func(items []sdk.PackagesItem) {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		builder := sdktest.NewRequest(sdk.CommandUpgrade)
		for _, item := range items {
			builder.Item(item)
		}
		_, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), builder.Build())
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("apt")).To(BeEmpty())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	},
		Entry("empty package", []sdk.PackagesItem{{ID: "", Packages: []string{""}}}),
		Entry("option argument", []sdk.PackagesItem{{ID: "git", Packages: []string{"git", "-y"}}}),
	)

	It("uses apt-get for targeted upgrades in interactive mode too", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{{Args: []string{"install", "--only-upgrade", "-y", "git"}, ElevationRequested: true}}))
	})

	It("refreshes metadata then upgrades only named installed packages", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "curl", Packages: []string{"curl"}},
			).
			Unattended(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(recorder.Environment("apt-get", "DEBIAN_FRONTEND")).To(Equal([]string{"noninteractive", "noninteractive"}))
		Expect(recorder.Calls("apt-get")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"install", "--only-upgrade", "-y", "git", "curl"}, ElevationRequested: true},
		}))
	})

	It("does not upgrade packages when metadata refresh fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		recorder.Script("apt-get", []string{"update"}, sdktest.Response{ExitCode: 1})
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Unattended(true).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(HaveLen(1))
	})

	It("propagates upgrade failures", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		recorder.Script("apt-get", []string{"install", "--only-upgrade", "-y", "git"}, sdktest.Response{ExitCode: 1})
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Unattended(true).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).To(HaveOccurred())
	})

	It("rejects option injection before refreshing metadata", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Item(sdk.PackagesItem{ID: "--allow-downgrades", Packages: []string{"--allow-downgrades"}}).
			Unattended(true).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewAPTPlugin(), req)
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
	})
})
