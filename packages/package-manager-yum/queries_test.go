package main

import (
	"context"
	"strings"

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
	It("reads the repository ID, not the whole text (#1573)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		issuesOf := func(info string) string {
			recorder.Script("yum", []string{"info", "tree"}, sdktest.Response{Stdout: info})
			issues, err := repositoryStatus(context.Background(), "tree")
			Expect(err).NotTo(HaveOccurred())
			return strings.Join(issues, "; ")
		}
		// CentOS Stream 9, Fedora, CentOS 7, the CentOS 7 vault and Amazon Linux 2.
		for _, official := range []string{"appstream", "extras-common", "updates-archive", "base", "C7.9.2009-updates", "amzn2-core"} {
			Expect(issuesOf("Repo        : installed\nFrom repo   : "+official+"\n")).To(BeEmpty(), official)
		}
		Expect(issuesOf("From repo   : epel\nSummary     : Files on a centos base\n")).To(ContainSubstring("EPEL"))
		Expect(issuesOf("From repo   : docker-ce-stable\nSummary     : Files on a centos base\n")).To(ContainSubstring("non-official"))
	})
	It("lets DevEx skip a repeated install", func() {
		Expect(NewYumPlugin().Info().Catalog.ProbeTracked).To(BeTrue())
	})
})
