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
		plugin := NewFlatpakPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		args := []string{"info", "git"}
		recorder.Script("flatpak", args, sdktest.Response{Stdout: "Origin: unknown"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("not from official Flathub"))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: args}))
	})
	It("fails when its command does (#1666)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"info", "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: git/*unspecified* not installed\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", "flatpak info git: exit status 1: error: git/*unspecified* not installed"),
		)))
	})
})

var _ = Describe("Operand and offline regressions", func() {
	It("returns both search request IDs", func() {
		sdktest.NewRecorder(GinkgoT(), "flatpak")
		req := sdktest.NewRequest("search").Items(sdk.PackagesItem{ID: "web"}, sdk.PackagesItem{ID: "server"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "web"), HaveField("Item", "server")))
	})

	It("installs flatpak without refreshing offline", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "flatpak", "apt-get")
		rec.Fallback("flatpak", sdktest.Response{ExitCode: 1})
		req := sdk.NewRequest(sdk.CommandEnsureInstalled)
		req.Options.Offline = true
		_, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(rec.Calls("apt-get")).NotTo(ContainElement(HaveField("Args", Equal([]string{"update"}))))
		Expect(rec.Calls("apt-get")).To(ContainElement(HaveField("Args", Equal([]string{"install", "-y", "flatpak"}))))
	})
	DescribeTable("blocks private remote literals", func(host string) {
		Expect(NewFlatpakPlugin().validateRemoteURL("https://" + host + "/test.flatpakrepo")).To(HaveOccurred())
	}, Entry("private", "172.31.0.2"), Entry("mapped", "[::ffff:127.0.0.1]"), Entry("link-local", "169.254.1.1"))
})

var _ = Describe("A run that stops while flatpak answers", func() {
	It("fails instead of planning to install Flatpak", func() {
		sdktest.NewRecorder(GinkgoT(), "flatpak")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		plugin := NewFlatpakPlugin()

		_, err := plugin.handleDescribe(ctx, nil, sdk.CommandEnsureInstalled, nil, FlatpakSettings{})

		Expect(err).To(MatchError(context.Canceled))
	})
})
