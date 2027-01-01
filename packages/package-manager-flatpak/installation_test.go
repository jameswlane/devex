package main_test

import (
	"context"
	"slices"
	"strings"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	exampleApp     = "org.example.App"
	exampleRuntime = "org.example.Platform"
	exampleRemote  = "example"
	exampleURL     = "https://example.com/repo.flatpakrepo"
)

// flatpakCall is one expected flatpak command. SCOPE in args stands for the
// flag of the installation under test.
type flatpakCall struct {
	args   string
	change bool // modifies the installation, so the system one needs elevation
}

func (c flatpakCall) argv(scope string) []string {
	return strings.Fields(strings.ReplaceAll(c.args, "SCOPE", "--"+scope))
}

const (
	listApps    = "list --app SCOPE --columns=application,version"
	listRefs    = "list --all SCOPE --columns=application,version"
	listRemotes = "remote-list SCOPE --show-disabled --columns=name,url,options"
)

func flatpakBuilder(command, id string) *sdktest.RequestBuilder {
	return sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: id, Packages: []string{id}})
}

func appRequest(command string) *sdktest.RequestBuilder {
	return flatpakBuilder(command, exampleApp)
}

func remoteRequest(command string) *sdktest.RequestBuilder {
	return sdktest.NewRequest(command).Settings(map[string]any{"name": exampleRemote})
}

var _ = Describe("Flatpak installation", func() {
	// Each entry runs in both scopes, as a regular user and under sudo.
	DescribeTable("runs every handler in the requested installation",
		func(request func() *sdktest.RequestBuilder, stdout map[string]string, expected ...flatpakCall) {
			for _, scope := range []string{"system", "user"} {
				for _, underSudo := range []bool{false, true} {
					By(scope + " scope, under sudo: " + map[bool]string{true: "yes", false: "no"}[underSudo])
					recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
					for args, out := range stdout {
						recorder.Script("flatpak", flatpakCall{args: args}.argv(scope), sdktest.Response{Stdout: out})
					}
					if underSudo {
						elevateUnderSudo("alice")
					}

					_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request().Scope(scope).Build())
					Expect(err).NotTo(HaveOccurred())

					flatpak := make([]sdktest.Call, 0, len(expected))
					var asInvokingUser []sdktest.Call
					for _, call := range expected {
						viaSudo := underSudo && scope == "user"
						if viaSudo {
							asInvokingUser = append(asInvokingUser, sdktest.Call{Args: asAlice(call.argv(scope)...)})
						}
						flatpak = append(flatpak, sdktest.Call{
							Args:               call.argv(scope),
							ElevationRequested: viaSudo || (!underSudo && scope == "system" && call.change),
						})
					}
					Expect(recorder.Calls("flatpak")).To(Equal(flatpak))
					if underSudo {
						// Nothing but these reaches sudo, so no user-scope command runs as root.
						Expect(recorder.Calls("sudo")).To(HaveExactElements(asInvokingUser))
					}
				}
			}
		},
		Entry("install", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandInstall) }, nil,
			flatpakCall{args: listApps},
			flatpakCall{args: "install SCOPE -y org.example.App", change: true}),
		Entry("install when already installed", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandInstall) },
			map[string]string{listApps: exampleApp + "\t1.0\n"},
			flatpakCall{args: listApps}),
		Entry("ensure-installed", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandEnsureInstalled) }, nil,
			flatpakCall{args: listApps},
			flatpakCall{args: "install SCOPE -y org.example.App", change: true}),
		Entry("is-installed", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandIsInstalled) }, nil,
			flatpakCall{args: listApps}),
		Entry("uninstall", func() *sdktest.RequestBuilder {
			return appRequest(sdk.CommandUninstall).Settings(map[string]any{"unused": true})
		}, map[string]string{listApps: exampleApp + "\t1.0\n"},
			flatpakCall{args: listApps},
			flatpakCall{args: "uninstall SCOPE -y org.example.App", change: true},
			flatpakCall{args: "uninstall SCOPE --unused -y", change: true}),
		Entry("upgrade of one app", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandUpgrade) }, nil,
			flatpakCall{args: listRefs},
			flatpakCall{args: "update SCOPE -y org.example.App", change: true}),
		Entry("upgrade of everything", func() *sdktest.RequestBuilder { return sdktest.NewRequest(sdk.CommandUpgrade) }, nil,
			flatpakCall{args: "update SCOPE -y", change: true}),
		Entry("update", func() *sdktest.RequestBuilder { return sdktest.NewRequest("update") }, nil,
			flatpakCall{args: "update SCOPE -y", change: true}),
		Entry("add-flathub", func() *sdktest.RequestBuilder { return sdktest.NewRequest("add-flathub") }, nil,
			flatpakCall{args: listRemotes},
			flatpakCall{args: "remote-add SCOPE flathub " + flathubRepoURL, change: true}),
		Entry("remote-add", func() *sdktest.RequestBuilder {
			return sdktest.NewRequest("remote-add").Settings(map[string]any{"name": exampleRemote, "url": exampleURL})
		}, nil,
			flatpakCall{args: listRemotes},
			flatpakCall{args: "remote-add SCOPE example " + exampleURL, change: true}),
		Entry("remote-remove", func() *sdktest.RequestBuilder { return remoteRequest("remote-remove") },
			map[string]string{listRemotes: exampleRemote + "\n"},
			flatpakCall{args: listRemotes},
			flatpakCall{args: "remote-delete SCOPE example", change: true}),
		Entry("remote-remove of a remote that is not there", func() *sdktest.RequestBuilder { return remoteRequest("remote-remove") },
			map[string]string{listRemotes: "example-beta\n"},
			flatpakCall{args: listRemotes}),
		Entry("list", func() *sdktest.RequestBuilder { return sdktest.NewRequest(sdk.CommandList) }, nil,
			flatpakCall{args: "list SCOPE --app"}),
		Entry("remote-list", func() *sdktest.RequestBuilder { return sdktest.NewRequest("remote-list") }, nil,
			flatpakCall{args: "remote-list SCOPE"}),
		Entry("info", func() *sdktest.RequestBuilder { return appRequest("info") }, nil,
			flatpakCall{args: listRefs},
			flatpakCall{args: "info SCOPE org.example.App"}),
		Entry("repository-status", func() *sdktest.RequestBuilder { return appRequest(sdk.CommandRepositoryStatus) }, nil,
			flatpakCall{args: listRefs},
			flatpakCall{args: "info --show-origin SCOPE org.example.App"},
			flatpakCall{args: listRemotes}),
		Entry("search", func() *sdktest.RequestBuilder { return appRequest("search") }, nil,
			flatpakCall{args: "search SCOPE org.example.App"}),
	)

	// The CLI sends no scope when it checks or uninstalls an app.
	DescribeTable("finds the app or remote when the request has no scope",
		func(request *sdktest.RequestBuilder, change string) {
			for _, scope := range []string{"system", "user"} {
				for _, underSudo := range []bool{false, true} {
					recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
					recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("system"), sdktest.Response{Stdout: "flathub\n"})
					recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv(scope), sdktest.Response{Stdout: "flathub\nexample\n"})
					recorder.Script("flatpak", flatpakCall{args: listApps}.argv(scope), sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
					recorder.Script("flatpak", flatpakCall{args: listRefs}.argv(scope), sdktest.Response{Stdout: exampleApp + "\t1.0\n" + exampleRuntime + "\t1\n"})
					if underSudo {
						elevateUnderSudo("alice")
					}

					_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request.Build())
					Expect(err).NotTo(HaveOccurred())

					args := flatpakCall{args: change}.argv(scope)
					var changes []sdktest.Call
					for _, call := range recorder.Calls("flatpak") {
						if slices.Contains([]string{"uninstall", "update", "remote-delete"}, call.Args[0]) {
							changes = append(changes, call)
						}
					}
					Expect(changes).To(Equal([]sdktest.Call{{Args: args, ElevationRequested: underSudo == (scope == "user")}}))
					if underSudo && scope == "user" {
						Expect(recorder.Calls("sudo")).To(ContainElement(sdktest.Call{Args: asAlice(args...)}))
					}
				}
			}
		},
		Entry("uninstall", appRequest(sdk.CommandUninstall), "uninstall SCOPE -y org.example.App"),
		Entry("upgrade", appRequest(sdk.CommandUpgrade), "update SCOPE -y org.example.App"),
		Entry("upgrade of a runtime", flatpakBuilder(sdk.CommandUpgrade, exampleRuntime), "update SCOPE -y "+exampleRuntime),
		Entry("remote-remove", remoteRequest("remote-remove"), "remote-delete SCOPE example"),
	)

	It("reads the same copy it would remove when both installations have the app", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		for _, scope := range []string{"system", "user"} {
			recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv(scope), sdktest.Response{Stdout: "flathub\n"})
			recorder.Script("flatpak", flatpakCall{args: listRefs}.argv(scope), sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
		}
		for command, args := range map[string][]string{
			"info":                      {"info", "--system", exampleApp},
			sdk.CommandRepositoryStatus: {"info", "--show-origin", "--system", exampleApp},
		} {
			recorder.Reset()
			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(command).Build())
			Expect(err).NotTo(HaveOccurred())
			calls := recorder.Calls("flatpak")
			Expect(calls[len(calls)-1]).To(Equal(sdktest.Call{Args: args}))
		}
	})

	It("honors each item's own scope option", func() {
		for _, command := range []string{"info", sdk.CommandRepositoryStatus, sdk.CommandIsInstalled} {
			recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(command).
				Item(sdk.PackagesItem{ID: exampleApp, Packages: []string{exampleApp}, Options: map[string]any{"user": true}}).
				Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("flatpak")).NotTo(BeEmpty())
			for _, call := range recorder.Calls("flatpak") {
				Expect(call.Args).To(ContainElement("--user"), command)
			}
		}
	})

	It("keeps an app where it is instead of installing a second copy", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--system", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})
		recorder.Script("flatpak", []string{"list", "--app", "--user", "--columns=application,version"}, sdktest.Response{Stdout: exampleApp + "\t1.0\n"})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandInstall).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))

		resp, err = sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandIsInstalled).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[0].Version).To(Equal("1.0"))
	})

	It("adds a remote next to a Flathub that only the user installation has", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"remote-list", "--user", "--show-disabled", "--columns=name,url,options"}, sdktest.Response{Stdout: "flathub\n"})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq("remote-add", exampleRemote, exampleURL))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: []string{"remote-add", "--user", exampleRemote, exampleURL}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("installs and describes a new app where its remote is", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("system"), sdktest.Response{Stdout: "flathub\n"})
		recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("user"), sdktest.Response{Stdout: "example\n"})
		request := appRequest(sdk.CommandInstall).Settings(map[string]any{"remote": exampleRemote}).Build()

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: []string{"install", "--user", "-y", exampleRemote, exampleApp}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())

		desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), request)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveExactElements(HaveField("Scope", sdk.ScopeUser)))
	})

	It("searches each installation that has remotes under sudo", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("system"), sdktest.Response{Stdout: "fedora\n"})
		recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("user"), sdktest.Response{Stdout: "flathub\n"})
		// A failed search does not keep the other installation from being searched.
		recorder.Script("flatpak", []string{"search", "--system", exampleApp}, sdktest.Response{ExitCode: 1})
		elevateUnderSudo("alice")

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest("search").Build())
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: []string{"search", "--system", exampleApp}}))
		Expect(recorder.Calls("sudo")).To(ContainElement(sdktest.Call{Args: asAlice("search", "--user", exampleApp)}))
	})

	It("does not report an app removed or absent when it cannot check", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"list", "--app", "--user", "--columns=application,version"}, sdktest.Response{ExitCode: 1})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandUninstall).Build())
		Expect(err).To(MatchError(ContainSubstring("failed to check whether org.example.App is installed")))
	})

	It("reports the apps it updated when the other installation fails", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listRefs}.argv("system"), sdktest.Response{Stdout: "org.example.Broken\t1.0\n"})
		recorder.Script("flatpak", flatpakCall{args: listRefs}.argv("user"), sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
		recorder.Script("flatpak", []string{"update", "--system", "-y", "org.example.Broken"}, sdktest.Response{ExitCode: 1})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq(sdk.CommandUpgrade, "org.example.Broken", exampleApp))
		Expect(err).To(MatchError(ContainSubstring("org.example.Broken: exit status 1")))
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Item", "org.example.Broken"), HaveField("Status", sdk.StatusFailed)),
			And(HaveField("Item", exampleApp), HaveField("Status", sdk.StatusUpgraded)),
		))
	})

	It("updates each installation in use and describes the same scopes", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		system := []string{"list", "--all", "--system", "--columns=application,version"}
		user := []string{"list", "--all", "--user", "--columns=application,version"}
		recorder.Script("flatpak", system, sdktest.Response{Stdout: exampleApp + "\n"})
		recorder.Script("flatpak", user, sdktest.Response{Stdout: exampleApp + "\n"})
		// The user installation still updates when the system one fails.
		recorder.Script("flatpak", []string{"update", "--system", "-y"}, sdktest.Response{ExitCode: 1})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("update").Build())
		Expect(err).To(MatchError(ContainSubstring("failed to update applications")))
		Expect(recorder.Calls("flatpak")).To(Equal([]sdktest.Call{
			{Args: system},
			{Args: user},
			{Args: []string{"update", "--system", "-y"}, ElevationRequested: true},
			{Args: []string{"update", "--user", "-y"}},
		}))

		desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveExactElements(HaveField("Scope", sdk.ScopeSystem), HaveField("Scope", sdk.ScopeUser)))

		recorder.Script("flatpak", system, sdktest.Response{})
		recorder.Script("flatpak", user, sdktest.Response{})
		desc, err = sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.AlreadySatisfied).To(BeTrue())
	})

	It("describes uninstall in the installation that has the app", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"list", "--app", "--system", "--columns=application,version"}, sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
		desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandUninstall).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveExactElements(HaveField("Scope", sdk.ScopeSystem)))
	})

	It("gives Flatpak's reason when it can't read the invoking user's app under sudo", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		missing := sdktest.Response{ExitCode: 1, Stderr: "error: not installed\n"}
		recorder.Script("flatpak", []string{"info", "--show-origin", exampleApp}, missing)
		for _, scope := range []string{"--system", "--user"} {
			recorder.Script("flatpak", []string{"info", "--show-origin", scope, exampleApp}, missing)
		}
		elevateUnderSudo("alice")
		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandRepositoryStatus).Build())
		Expect(err).To(MatchError(ContainSubstring("error: not installed")))
	})

	It("lists the invoking user's apps under sudo, not root's", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", []string{"info", "--show-origin", "--system", exampleApp}, sdktest.Response{ExitCode: 1, Stderr: "error: not installed\n"})
		elevateUnderSudo("alice")

		for _, command := range []string{sdk.CommandList, "remote-list"} {
			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), sdktest.NewRequest(command).Build())
			Expect(err).NotTo(HaveOccurred())
		}
		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest(sdk.CommandRepositoryStatus).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{
			{Args: asAlice("list", "--app")},
			{Args: asAlice("remote-list")},
			{Args: asAlice("remote-list", "--user", "--show-disabled", "--columns=name,url,options")},
			{Args: asAlice("list", "--all", "--user", "--columns=application,version")},
			{Args: asAlice("info", "--show-origin", "--user", exampleApp)},
		}))
	})
})
