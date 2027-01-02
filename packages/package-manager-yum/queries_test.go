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
	DescribeTable("checks the exact YUM repository without elevation (#1778)", func(declared, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		args := []string{"--cacheonly", "info", "git"}
		recorder.Script("yum", args, sdktest.Response{Stdout: "From repo : epel"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(map[string]string{"id": "git", "repo_id": declared}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring(expected))
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: args}}))
	},
		Entry("no declaration", "", "EPEL"),
		Entry("the declared repository", "epel", "[]"),
		Entry("a different ID", "epel-next", "EPEL"),
	)
	It("reads the repository ID, not the whole text (#1573)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		issuesOf := func(info string) string {
			recorder.Script("yum", []string{"--cacheonly", "info", "tree"}, sdktest.Response{Stdout: info})
			issues, err := NewYumPlugin().repositoryStatus(context.Background(), nil, "tree", YumItem{}, YumSettings{})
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
	It("reports a missing cache as a failed check without a source warning (#1778)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		recorder.Script("yum", []string{"--cacheonly", "info", "bash"}, sdktest.Response{ExitCode: 1, Stderr: "Error: Cache-only enabled but no cache for 'baseos'"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "bash"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), req)
		Expect(err).To(HaveOccurred())
		Expect(resp.Results[0].Error).To(ContainSubstring("no cache for 'baseos'"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
	})
	It("fails when its command does (#1666)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "yum")
		recorder.Script("yum", []string{"--cacheonly", "info", "git"}, sdktest.Response{ExitCode: 1, Stderr: "Error: Cannot find a valid baseurl for repo\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewYumPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", "yum --cacheonly info git: exit status 1: Error: Cannot find a valid baseurl for repo"),
		)))

		recorder.Script("yum", []string{"--cacheonly", "info", "git"}, sdktest.Response{ExitCode: 1, Stderr: "Error: No matching Packages to list\n"})
		issues, err := NewYumPlugin().repositoryStatus(context.Background(), nil, "git", YumItem{}, YumSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).To(HaveExactElements(ContainSubstring("not in an enabled repository")))
	})
	It("asks DNF on a system without yum", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		recorder.Script("dnf", []string{"--cacheonly", "info", "git"}, sdktest.Response{Stdout: "From repo : epel\n"})
		issues, err := NewYumPlugin().repositoryStatus(context.Background(), nil, "git", YumItem{}, YumSettings{})
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).To(HaveExactElements(ContainSubstring("EPEL")))
	})
	It("lets DevEx skip a repeated install", func() {
		Expect(NewYumPlugin().Info().Catalog.ProbeTracked).To(BeTrue())
	})
})
