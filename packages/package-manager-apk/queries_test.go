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
		plugin := NewAPKPlugin()
		for _, command := range []string{sdk.CommandDependents} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apk")
		args := []string{"info", "--rdepends", "git"}
		recorder.Script("apk", args, sdktest.Response{Stdout: "git is required by:\ntool"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewAPKPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("tool"))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("keeps dependents whose name starts with the package name", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apk")
		// Alpine with apk 3.0.12.
		recorder.Script("apk", []string{"info", "--rdepends", "bash"}, sdktest.Response{Stdout: "bash-5.3.9-r2 is required by:\nbash-completion-2.18.0-r0\n"})
		Expect(getApkDependents(context.Background(), "bash")).To(Equal([]string{"bash-completion-2.18.0-r0"}))
	})
	It("lets DevEx skip a repeated install", func() {
		Expect(NewAPKPlugin().Info().Catalog.ProbeTracked).To(BeTrue())
	})
})
