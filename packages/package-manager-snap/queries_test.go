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
		plugin := NewSnapPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "snap")
		args := []string{"info", "--unicode=always", "git"}
		recorder.Script("snap", args, sdktest.Response{Stdout: "publisher: unverified"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewSnapPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("unverified publisher"))
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("accepts a verified publisher", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "snap")
		// Without --unicode=always, snap 2.78 prints "Canonical**" to a pipe.
		recorder.Script("snap", []string{"info", "git"}, sdktest.Response{Stdout: "publisher: Canonical**\n"})
		recorder.Script("snap", []string{"info", "--unicode=always", "git"}, sdktest.Response{Stdout: "publisher: Canonical✓\n"})
		Expect(repositoryStatus(context.Background(), "git")).To(BeEmpty())
	})
	It("fails when its command does (#1666)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "snap")
		recorder.Fallback("snap", sdktest.Response{ExitCode: 1, Stderr: "error: no snap found for \"git\"\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewSnapPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", `snap info --unicode=always git: exit status 1: error: no snap found for "git"`),
		)))
	})
})
