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
		args := []string{"info", "--show-origin", "--system", "git"}
		recorder.Script("flatpak", args, sdktest.Response{Stdout: "unknown\n"})
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(ContainSubstring("not from official Flathub"))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: args}))
	})
	DescribeTable("finds another remote in any language", func(remote string, official bool, declared ...string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		name, _, _ := strings.Cut(remote, "\t")
		recorder.Script("flatpak", []string{"list", "--all", "--user", "--columns=application,version"}, sdktest.Response{Stdout: "org.example.App\t1.0\n"})
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: remote + "\tuser\n"})
		// What flatpak 1.16 prints in German.
		recorder.Script("flatpak", []string{"info", "--user", "org.example.App"}, sdktest.Response{Stdout: "     Kennung: org.example.App\n    Ursprung: " + name + "\nInstallation: user\n"})
		recorder.Script("flatpak", []string{"info", "--show-origin", "--user", "org.example.App"}, sdktest.Response{Stdout: name + "\n"})

		item := FlatpakItem{PackagesItem: sdk.PackagesItem{ID: "org.example.App"}}
		if len(declared) > 0 {
			item.Remote = declared[0]
		}
		req := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(item).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		found := ContainSubstring("org.example.App not from official Flathub")
		if official {
			found = Equal("[]")
		}
		Expect(string(resp.Results[0].Data)).To(found)
	},
		Entry("a declared remote (#1778)", "company\thttps://company.example/repo/", true, "company"),
		Entry("a look-alike remote (#1778)", "company-test\thttps://company.example/repo/", false, "company"),
		Entry("a look-alike host (#1778)", "flathub\thttps://dl.flathub.org.example/repo/", false, "flathub"),
		Entry("another repository", "company\thttps://company.example/repo/", false),
		Entry("another repository with Flathub in its name", "my-flathub\thttps://company.example/repo/", false),
		Entry("another repository with Flathub's address in its path", "flathub\thttps://company.example/https://dl.flathub.org/repo/", false),
		Entry("Flathub", "flathub\thttps://dl.flathub.org/repo/", true),
		Entry("Flathub's beta repository", "beta\thttps://dl.flathub.org/beta-repo/", true),
		Entry("the remote of a .flatpakref file from Flathub", "app-origin\thttps://dl.flathub.org/repo", true),
	)
	It("reads the remotes of the installation that has the app, for a name with a branch", func() {
		const ref = "org.example.App//stable"
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		missing := sdktest.Response{ExitCode: 1, Stderr: "error: " + ref + " not installed\n"}
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "apps\thttps://dl.flathub.org/repo/\tsystem\n"})
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "apps\thttps://company.example/repo/\tuser\n"})
		recorder.Script("flatpak", []string{"info", "--show-origin", "--system", ref}, missing)
		recorder.Script("flatpak", []string{"info", "--show-origin", "--user", ref}, sdktest.Response{Stdout: "apps\n"})
		recorder.Script("flatpak", []string{"info", "--show-origin", ref}, sdktest.Response{Stdout: "apps\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: ref}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(string(resp.Results[0].Data)).To(ContainSubstring("not from official Flathub"))
	})
	It("fails when its command does (#1666)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		for _, scope := range []string{"--system", "--user"} {
			recorder.Script("flatpak", []string{"info", "--show-origin", scope, "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: git/*unspecified* not installed\n"})
		}
		recorder.Script("flatpak", []string{"info", "--show-origin", "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: git/*unspecified* not installed\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", "flatpak info --show-origin git: exit status 1: error: git/*unspecified* not installed"),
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
