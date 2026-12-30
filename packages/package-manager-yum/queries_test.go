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
		plugin := NewYumPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		args := []string{"info", "git"}
		recorder.Script("yum", args, sdktest.Response{Stdout: "From repo : epel"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("EPEL"))
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reads the repository ID, not the whole text (#1573)", func(id, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		summary := "Version control" // nothing that looks like a repository
		if expected != "" {
			summary = "Base tools from the fedora updates"
		}
		output := "Name         : git\nRepository   : @System\nFrom repo    : " + id + "\nSummary      : " + summary + "\n"
		recorder.Script("yum", []string{"info", "git"}, sdktest.Response{Stdout: output})
		issues, err := repositoryStatus(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		if expected == "" {
			Expect(issues).To(BeEmpty())
			return
		}
		Expect(issues).To(ConsistOf(ContainSubstring(expected)))
	},
		Entry("CentOS Stream 9", "appstream", ""),
		Entry("CentOS Stream 9 extras", "extras-common", ""),
		Entry("CentOS 7", "base", ""),
		Entry("the CentOS 7 vault", "C7.9.2009-updates", ""),
		Entry("Amazon Linux 2", "amzn2-core", ""),
		Entry("EPEL", "epel", "EPEL"),
		Entry("a vendor", "docker-ce-stable", "non-official"),
	)
	It("lets DevEx skip a repeated install", func() {
		Expect(NewYumPlugin().Info().Catalog.ProbeTracked).To(BeTrue())
	})
})
