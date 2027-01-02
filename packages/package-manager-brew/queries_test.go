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
	DescribeTable("compares the full Homebrew tap name (#1778)", func(tap, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", []string{"info", "--json=v2", "tool"}, sdktest.Response{Stdout: `{"casks":[{"tap":"team/tools"}]}`})
		item := BrewItem{PackagesItem: sdk.PackagesItem{ID: "tool"}, Tap: &BrewTap{Name: tap}}
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(item).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(ContainSubstring(expected))
	},
		Entry("a declared tap", "Team/Tools", "[]"),
		Entry("a look-alike tap", "team/tool", "third-party"),
	)
	DescribeTable("checks the installed Homebrew package with updates disabled (#1778)", func(info, remote, want string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", []string{"info", "--json=v2", "tool"}, sdktest.Response{Stdout: info})
		item := BrewItem{PackagesItem: sdk.PackagesItem{ID: "tool"}}
		if remote != "" {
			item.Tap = &BrewTap{Name: "team/tools", URL: "https://example.org/team/tools.git"}
			recorder.Script("brew", []string{"tap-info", "--json", "team/tools"}, sdktest.Response{Stdout: `[{"remote":"` + remote + `"}]`})
		}
		analytics := false
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Settings(BrewSettings{Analytics: &analytics}).Item(item).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(ContainSubstring(want))
		for _, key := range []string{"HOMEBREW_NO_AUTO_UPDATE", "HOMEBREW_NO_ANALYTICS"} {
			Expect(recorder.Environment("brew", key)).To(HaveEach("1"))
		}
	},
		Entry("only the formula is installed", `{"formulae":[{"tap":"homebrew/core","installed":[{}]}],"casks":[{"tap":"other/tools","installed":null}]}`, "", "[]"),
		Entry("only the cask is installed", `{"formulae":[{"tap":"other/tools","installed":[]}],"casks":[{"tap":"homebrew/cask","installed":"1.0"}]}`, "", "[]"),
		Entry("a local formula", `{"formulae":[{"tap":null,"installed":[{}]}]}`, "", "not in an installed tap"),
		Entry("the declared remote", `{"formulae":[{"tap":"team/tools","installed":[{}]}]}`, "https://example.org/team/tools", "[]"),
		Entry("a different remote", `{"formulae":[{"tap":"team/tools","installed":[{}]}]}`, "https://example.org.evil/team/tools.git", "third-party"),
	)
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

	DescribeTable("fails when Homebrew cannot tell where a package comes from (#1666)", func(response sdktest.Response, reason string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", []string{"info", "--json=v2", "git"}, response)
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(HaveField("Status", sdk.StatusFailed), HaveField("Error", ContainSubstring(reason)))))
	},
		Entry("a failed command", sdktest.Response{ExitCode: 1, Stderr: "curl: (6) Could not resolve host: formulae.brew.sh\n"}, "exit status 1: curl: (6) Could not resolve host"),
		Entry("output that is not JSON", sdktest.Response{Stdout: "==> git"}, "invalid character"),
		Entry("no package", sdktest.Response{Stdout: `{"formulae":[],"casks":[]}`}, "no formula or cask"),
	)

	DescribeTable("counts a package that is in no tap as an answer", func(message string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", []string{"info", "--json=v2", "git"}, sdktest.Response{ExitCode: 1, Stderr: message + "\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Data).To(MatchJSON(`["Package git is not in an installed tap"]`))
	},
		Entry("a formula", `Error: No available formula with the name "git".`),
		Entry("either kind", "Error: No available formula or cask with the name \"git\".\nPlease tap it and then try again: brew tap x/y"),
		Entry("a Cask", "Error: Cask 'git' is unavailable: No Cask with this name exists."),
	)

	DescribeTable("asks about the package kind the item selects (#893)", func(req sdk.Request, args []string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		recorder.Script("brew", args, sdktest.Response{Stdout: `{"formulae":[{"tap":"homebrew/core"}]}`})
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
