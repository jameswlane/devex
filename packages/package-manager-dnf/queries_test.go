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
		plugin := NewDnfPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		args := []string{"repoquery", "--installed", "--whatrequires", "git", "--queryformat", `%{name}\n`}
		recorder.Script("dnf", args, sdktest.Response{Stdout: "tool\ntool\nother\n"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(MatchJSON(`["tool","other"]`))
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("asks rpm for unversioned names when the native query fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		recorder.Fallback("dnf", sdktest.Response{ExitCode: 1})
		args := []string{"-q", "--whatrequires", "git", "--qf", `%{NAME}\n`}
		recorder.Script("rpm", args, sdktest.Response{Stdout: "tool\n"})
		names, err := getDnfDependents(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"tool"}))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), binary)
		if command == sdk.CommandSecurityUpdates {
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "4.19.2\n"})
		}
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("dnf --cacheonly info git", sdk.CommandRepositoryStatus, "dnf", []string{"--cacheonly", "info", "git"}, "From repo : epel", "EPEL"),
		Entry("dnf --cacheonly updateinfo list security git", sdk.CommandSecurityUpdates, "dnf", []string{"--cacheonly", "updateinfo", "list", "security", "git"}, "git security", "Security updates available"),
		Entry("rpm -qi git", sdk.CommandPackageInfo, "rpm", []string{"-qi", "git"}, "git 2.45", "git 2.45"),
	)
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
		plugin := NewDnfPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(BeEmpty())

		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(ContainElement(sdktest.Call{Args: []string{"autoremove", "-y"}, ElevationRequested: true}))
	})

	Describe("security-updates", func() {
		It("uses advisory list --security --contains-pkgs on DNF 5 and reports empty stdout as no updates", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.12.0\n"})
			recorder.Script("dnf", []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}, sdktest.Response{
				Stdout: "Name               Type     Severity Package\nFEDORA-2026-12345  security Moderate git-2.49.0-1.fc44.x86_64\n",
				Stderr: "Updating and loading repositories:\nRepositories loaded.\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Security updates available for git"]`))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
				{Args: []string{"--version"}},
				{Args: []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}},
			}))

			recorder = sdktest.NewRecorder(GinkgoT(), "dnf")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.12.0\n"})
			recorder.Script("dnf", []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}, sdktest.Response{
				Stdout: "",
				Stderr: "Updating and loading repositories:\nRepositories loaded.\n",
			})
			resp, err = sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok = resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`[]`))
		})

		It("reports a failure issue when DNF version detection fails", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{ExitCode: 1, Stderr: "dnf broken\n"})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Failed to check DNF security updates for git"]`))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}}))
		})

		It("reports a failure issue when the security query exits nonzero", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "dnf")
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.12.0\n"})
			recorder.Script("dnf", []string{"--cacheonly", "advisory", "list", "--security", "--contains-pkgs=git"}, sdktest.Response{
				ExitCode: 1,
				Stderr:   "Cache-only enabled but no cache for repository \"fedora\"\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewDnfPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Failed to check DNF security updates for git"]`))
		})
	})
})
