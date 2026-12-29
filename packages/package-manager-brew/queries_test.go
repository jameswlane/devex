package main

import (
	"context"
	"os"
	"path/filepath"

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
	// The info-*.json fixtures are real Homebrew output, reformatted by Biome.
	DescribeTable("reports only packages from other taps (#1460)", func(name, fixture string, want string) {
		output, err := os.ReadFile(filepath.Join("testdata", fixture)) //nolint:gosec // fixture named by the spec
		Expect(err).NotTo(HaveOccurred())
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		args := []string{"info", "--json=v2", name}
		recorder.Script("brew", args, sdktest.Response{Stdout: string(output)})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: name, Packages: []string{name}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor(name)
		Expect(ok).To(BeTrue())
		Expect(result.Data).To(MatchJSON(want))
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: args}}))
	},
		Entry("a homebrew-core formula", "git", "info-formula.json", `[]`),
		Entry("a homebrew-cask Cask", "firefox", "info-cask.json", `[]`),
		Entry("a formula from another tap", "charmbracelet/tap/freeze", "info-third-party-tap.json",
			`["Package charmbracelet/tap/freeze installed from third-party tap"]`),
	)

	DescribeTable("says so when Homebrew cannot tell where a package comes from", func(response sdktest.Response) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", []string{"info", "--json=v2", "git"}, response)
		Expect(repositoryStatus(context.Background(), "", "git")).To(Equal([]string{"Failed to check Homebrew repository status for git"}))
	},
		Entry("a failed command", sdktest.Response{ExitCode: 1}),
		Entry("output that is not JSON", sdktest.Response{Stdout: "==> git"}),
		Entry("no package", sdktest.Response{Stdout: `{"formulae":[],"casks":[]}`}),
	)

	DescribeTable("asks about the package kind the item selects (#893)", func(req sdk.Request, args []string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: args}}))
	},
		Entry("a Cask", brewTypedReq(sdk.CommandRepositoryStatus, true, false, "docker"), []string{"info", "--cask", "--json=v2", "docker"}),
		Entry("a formula", brewTypedReq(sdk.CommandRepositoryStatus, false, true, "docker"), []string{"info", "--formula", "--json=v2", "docker"}),
	)

	It("rejects an item that selects both a Cask and a formula", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), brewTypedReq(sdk.CommandRepositoryStatus, true, true, "docker"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})
})
