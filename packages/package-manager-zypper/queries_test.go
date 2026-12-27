package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewZypperPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		args := []string{"search", "--installed-only", "--match-exact", "--requires", "git"}
		recorder.Script("zypper", args, sdktest.Response{Stdout: "S | Name | Type\n--+------+-----\ni | tool | package"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(MatchJSON(`["tool"]`))
		Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("asks rpm for unversioned names when the native query fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper", "rpm")
		recorder.Fallback("zypper", sdktest.Response{ExitCode: 1})
		args := []string{"-q", "--whatrequires", "git", "--qf", `%{NAME}\n`}
		recorder.Script("rpm", args, sdktest.Response{Stdout: "tool\n"})
		names, err := getZypperDependents(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"tool"}))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), binary)
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("zypper info git", sdk.CommandRepositoryStatus, "zypper", []string{"info", "git"}, "Repository : testing", "non-official"),
		Entry("zypper list-patches --category security", sdk.CommandSecurityUpdates, "zypper", []string{"list-patches", "--category", "security"}, "git security", "Security patches available"),
		Entry("rpm -qi git", sdk.CommandPackageInfo, "rpm", []string{"-qi", "git"}, "git 2.45", "git 2.45"),
	)
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
		plugin := NewZypperPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("zypper")).To(BeEmpty())

		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("zypper")).To(ContainElement(sdktest.Call{Args: []string{"remove", "--clean-deps", "-y"}, ElevationRequested: true}))
	})

	Describe("security-updates", func() {
		It("reports a failure issue when zypper exits nonzero", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{
				ExitCode: 4,
				Stderr:   "Repository metadata expired\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Failed to check Zypper security updates for git"]`))
		})

		It("reports a failure issue when zypper exits 0 with a repository load error and does not find the package", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{
				ExitCode: 0,
				Stdout:   "No updates found.\n",
				Stderr:   "Problem loading data from 'repo-oss'\nResolvables from 'repo-oss' not loaded because of error.\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Failed to check Zypper security updates for git"]`))
		})

		It("recognises the repository load error on a translated system", func() {
			if runtime.GOOS == "windows" {
				Skip("uses a shell script as zypper")
			}
			dir := GinkgoT().TempDir()
			script := "#!/bin/sh\n[ \"$LC_ALL\" = C ] && echo \"Problem loading data from 'oss'\" >&2 || echo \"Problem beim Laden der Daten von 'oss'\" >&2\n"
			Expect(os.WriteFile(filepath.Join(dir, "zypper"), []byte(script), 0o755)).To(Succeed())
			GinkgoT().Setenv("LC_ALL", "de_DE.UTF-8")
			GinkgoT().Setenv("PATH", dir)
			Expect(securityUpdates(context.Background(), "git")).To(Equal([]string{"Failed to check Zypper security updates for git"}))
		})

		It("reports available patches when zypper exits 0 with a repository load error but still finds the package", func() {
			recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
			recorder.Script("zypper", []string{"list-patches", "--category", "security"}, sdktest.Response{
				ExitCode: 0,
				Stdout:   "repo-update | openSUSE-2026-10 | security | important | git security\n",
				Stderr:   "Problem loading data from 'repo-non-oss'\n",
			})
			req := sdktest.NewRequest(sdk.CommandSecurityUpdates).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
			resp, err := sdktest.RunProvider(context.Background(), NewZypperPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			result, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(string(result.Data)).To(Equal(`["Security patches available for git"]`))
		})
	})
})
