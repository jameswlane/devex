package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const flathubRepoURL = "https://dl.flathub.org/repo/flathub.flatpakrepo"

func flatpakPkgReq(cmd string, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(cmd)
	for _, p := range pkgs {
		b.Item(sdk.PackagesItem{ID: p, Packages: []string{p}})
	}
	return b.Build()
}

var _ = Describe("Flathub repository setup", func() {
	It("adds Flathub to the system installation with elevation by default", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		plugin := main.NewFlatpakPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-flathub").Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--system", "flathub", flathubRepoURL}, ElevationRequested: true},
		}))
	})

	It("adds Flathub to the user installation without elevation when --user is passed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		plugin := main.NewFlatpakPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-flathub").Settings(map[string]any{"user": true}).Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--user", "flathub", flathubRepoURL}},
		}))
	})

	It("skips remote-add when flathub is already configured in the system installation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{
			Stdout: "flathub\thttps://dl.flathub.org/repo/\tsystem\n",
		})
		plugin := main.NewFlatpakPlugin()

		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-flathub").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
		}))
	})

	It("does not treat a similarly named remote like flathub-beta as flathub", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{
			Stdout: "flathub-beta\thttps://dl.flathub.org/beta-repo/\tsystem\n",
		})
		plugin := main.NewFlatpakPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("add-flathub").Build())
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--system", "flathub", flathubRepoURL}, ElevationRequested: true},
		}))
	})
})

var _ = Describe("Flatpak install scope", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
	})

	It("installs into the system installation with elevation when it has Flathub", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq(sdk.CommandInstall, "org.example.App"))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"list", "--app", "--system", "--columns=application,version"}},
			{Args: []string{"list", "--app", "--user", "--columns=application,version"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"install", "--system", "-y", "org.example.App"}, ElevationRequested: true},
		}))
	})

	It("installs into the user installation without elevation when only it has Flathub", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "fedora\n"})
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})
		recorder.Script("flatpak", []string{"remote-ls", "--user", "--all", "--columns=application", "flathub"}, sdktest.Response{Stdout: "org.example.App\n"})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq(sdk.CommandInstall, "org.example.App"))
		Expect(err).NotTo(HaveOccurred())

		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"list", "--app", "--user", "--columns=application,version"}},
			{Args: []string{"list", "--app", "--system", "--columns=application,version"}},
			{Args: []string{"remote-ls", "--user", "--all", "--columns=application", "flathub"}},
			{Args: []string{"install", "--user", "-y", "org.example.App"}},
		}))
	})
})

var _ = Describe("Flatpak protocol v2", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
	})

	It("checks remote-add operands before adding and keys results to the request items", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		plugin := main.NewFlatpakPlugin()

		_, err := sdktest.RunProvider(context.Background(), plugin, flatpakPkgReq("remote-add", "example", "https://example.com/repo.flatpakrepo", "extra"))
		Expect(err).To(MatchError(ContainSubstring("exactly <name> <url>")))
		Expect(recorder.Calls("flatpak")).To(BeEmpty())

		both, err := sdk.RequestFromArgs("remote-add", []string{"extra1", "extra2", "--name=example", "--url=https://example.com/repo.flatpakrepo"})
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, both)
		Expect(err).To(MatchError(ContainSubstring("not both")))
		Expect(recorder.Calls("flatpak")).To(BeEmpty())

		remove, err := sdk.RequestFromArgs("remote-remove", []string{"first", "--", "second"})
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(context.Background(), plugin, remove)
		Expect(err).To(MatchError(ContainSubstring("exactly one remote")))
		Expect(recorder.Calls("flatpak")).To(BeEmpty())

		typed := sdktest.NewRequest("remote-add").
			Item(map[string]any{"id": "repo-1", "name": "example", "url": "https://example.com/repo.flatpakrepo"}).
			Settings(map[string]any{"user": true}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, typed)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "repo-1")))
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}},
			{Args: []string{"remote-add", "--user", "example", "https://example.com/repo.flatpakrepo"}},
		}))
	})

	It("exposes v2 manifest metadata and runs as the invoking user", func() {
		info := main.NewFlatpakPlugin().Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(ContainElement("flatpak"))
		Expect(info.Roles).To(Equal([]string{"desktop-apps"}))

		// The plugin elevates only its system-wide flatpak calls, so a --user
		// remote or install stays in the invoking user's installation.
		for _, scope := range []string{"", "user", "system"} {
			req := sdktest.NewRequest("add-flathub").Scope(scope).Build()
			Expect(sdk.PluginOperationPrivilege(info, req)).To(BeNil())
		}
	})

	It("refuses unsupported protocol versions", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			APIVersion(1).
			Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
		Expect(err).To(HaveOccurred())
	})

	It("serves schema for items and settings", func() {
		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
	})

	It("describes install, uninstall, add-flathub, and system ensure-installed", func() {
		sdktest.NewRecorder(GinkgoT())
		p := main.NewFlatpakPlugin()

		desc, err := sdktest.DescribeProvider(context.Background(), p, flatpakPkgReq(sdk.CommandInstall, "org.example.App"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("org.example.App"))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))

		desc, err = sdktest.DescribeProvider(context.Background(), p, sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeFalse())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("flatpak"))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))

		desc, err = sdktest.DescribeProvider(context.Background(), p, sdktest.NewRequest("add-flathub").Settings(map[string]any{"user": true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
	})

	DescribeTable("describes install scope matching handleInstall (#1265)",
		func(setup func(*sdktest.Recorder), req sdk.Request, expectedScope sdk.OperationScope) {
			recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
			if setup != nil {
				setup(recorder)
			}
			desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Validate()).To(Succeed())
			Expect(desc.Actions).To(HaveLen(1))
			Expect(desc.Actions[0].Target).To(Equal("org.example.App"))
			Expect(desc.Actions[0].Scope).To(Equal(expectedScope))
		},
		Entry("request scope user", nil,
			sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
				Scope("user").
				Build(),
			sdk.ScopeUser),
		Entry("item option user", nil,
			sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}, Options: map[string]any{"user": true}}).
				Build(),
			sdk.ScopeUser),
		Entry("settings user", nil,
			sdktest.NewRequest(sdk.CommandInstall).
				Item(sdk.PackagesItem{ID: "org.example.App", Packages: []string{"org.example.App"}}).
				Settings(map[string]any{"user": true}).
				Build(),
			sdk.ScopeUser),
		Entry("user-only Flathub installation",
			func(r *sdktest.Recorder) {
				r.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "fedora\n"})
				r.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})
			},
			flatpakPkgReq(sdk.CommandInstall, "org.example.App"),
			sdk.ScopeUser),
		Entry("system installation by default",
			func(r *sdktest.Recorder) {
				r.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})
			},
			flatpakPkgReq(sdk.CommandInstall, "org.example.App"),
			sdk.ScopeSystem),
	)

	It("describes ensure-installed without items as already satisfied when flatpak is installed (#1265)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"--version"}, sdktest.Response{Stdout: "Flatpak 1.14.6\n"})

		desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(sdk.CommandEnsureInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.AlreadySatisfied).To(BeTrue())
		Expect(desc.Actions).To(BeEmpty())
	})

	It("reports planned results on dry-run without invoking flatpak", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "org.example.One", Packages: []string{"org.example.One"}}).
			Item(sdk.PackagesItem{ID: "org.example.Two", Packages: []string{"org.example.Two"}}).
			DryRun(true).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("flatpak")).To(BeEmpty())
	})

	It("returns per-item installed and not_installed statuses with exit 0 for is-installed", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"list", "--app", "--system", "--columns=application,version"}, sdktest.Response{Stdout: "  org.example.One  \t2.1\norg.example.TwoExtra\t3.0\n"})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq(sdk.CommandIsInstalled, "org.example.One", "org.example.Two"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("org.example.One"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Version).To(Equal("2.1"))
		Expect(resp.Results[1].Item).To(Equal("org.example.Two"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("installs batches with explicit user scope and remote", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "org.example.One", Packages: []string{"org.example.One"}}).
			Item(sdk.PackagesItem{ID: "org.example.Two", Packages: []string{"org.example.Two"}}).
			Scope("user").
			Settings(map[string]any{"remote": "flathub"}).
			Build()

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: []string{"list", "--app", "--user", "--columns=application,version"}},
			{Args: []string{"install", "--user", "-y", "flathub", "org.example.One"}},
			{Args: []string{"list", "--app", "--user", "--columns=application,version"}},
			{Args: []string{"install", "--user", "-y", "flathub", "org.example.Two"}},
		}))
	})
})
