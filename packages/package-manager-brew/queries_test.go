package main

import (
	"context"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewBrewPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		args := []string{"info", "git"}
		recorder.Script("brew", args, sdktest.Response{Stdout: "From: other/tap"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("third-party tap"))
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: args}}))
	})

	DescribeTable("asks about the package kind the item selects (#893)", func(req sdk.Request, args []string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: args}}))
	},
		Entry("a Cask", brewTypedReq(sdk.CommandRepositoryStatus, true, false, "docker"), []string{"info", "--cask", "docker"}),
		Entry("a formula", brewTypedReq(sdk.CommandRepositoryStatus, false, true, "docker"), []string{"info", "--formula", "docker"}),
	)

	It("rejects an item that selects both a Cask and a formula", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), brewTypedReq(sdk.CommandRepositoryStatus, true, true, "docker"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})
})
