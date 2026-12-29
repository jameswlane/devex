package main_test

import (
	"context"

	main "github.com/jameswlane/devex/packages/package-manager-flatpak"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const exampleRepository = "https://example.com/repo/"

// scriptRemotes sets what flatpak lists for an installation, as name, URL and
// options separated by tabs.
func scriptRemotes(recorder *sdktest.Recorder, scope, remotes string) {
	recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv(scope), sdktest.Response{Stdout: remotes})
}

// scriptOffers sets the apps a remote has.
func scriptOffers(recorder *sdktest.Recorder, scope, remote string, response sdktest.Response) {
	recorder.Script("flatpak", flatpakCall{args: "remote-ls SCOPE --all --columns=application " + remote}.argv(scope), response)
}

// changes returns the calls that modify an installation. Adding exampleURL to
// the throwaway installation that resolves its repository is not one.
func changes(recorder *sdktest.Recorder) []sdktest.Call {
	probe := []string{"remote-add", "--user", exampleRemote, exampleURL}
	var calls []sdktest.Call
	for _, call := range recorder.Calls("flatpak") {
		switch call.Args[0] {
		case "install", "uninstall", "remote-add", "remote-delete", "remote-modify":
			if equal, _ := Equal(probe).Match(call.Args); !equal {
				calls = append(calls, call)
			}
		}
	}
	return calls
}

var _ = Describe("Flatpak info results", func() {
	It("reports a missing app as not installed and an installed one as installed (#1433)", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listRefs}.argv("system"), sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
		recorder.Script("flatpak", []string{"info", "org.example.Missing"}, sdktest.Response{ExitCode: 1})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), flatpakPkgReq("info", "org.example.Missing", exampleApp))
		Expect(err).To(MatchError(ContainSubstring("failed to get info for org.example.Missing")))
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Item", "org.example.Missing"), HaveField("Status", sdk.StatusNotInstalled)),
			And(HaveField("Item", exampleApp), HaveField("Status", sdk.StatusInstalled)),
		))
		// The app after the missing one is still shown.
		Expect(recorder.Calls("flatpak")).To(ContainElement(sdktest.Call{Args: []string{"info", "--system", exampleApp}}))
	})

	DescribeTable("reports an app it cannot read as failed (#1433)", func(list, info sdktest.Response) {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listRefs}.argv("user"), list)
		recorder.Script("flatpak", []string{"info", "--user", exampleApp}, info)

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), appRequest("info").Scope("user").Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusFailed)))
	},
		Entry("when it is installed", sdktest.Response{Stdout: exampleApp + "\t1.0\n"}, sdktest.Response{ExitCode: 1}),
		Entry("when the installed apps can't be listed", sdktest.Response{ExitCode: 1}, sdktest.Response{ExitCode: 1}),
	)

	It("fails when --unused could not remove the unused runtimes", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		recorder.Script("flatpak", flatpakCall{args: listApps}.argv("user"), sdktest.Response{Stdout: exampleApp + "\t1.0\n"})
		recorder.Script("flatpak", []string{"uninstall", "--user", "--unused", "-y"}, sdktest.Response{ExitCode: 1})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(),
			appRequest(sdk.CommandUninstall).Scope("user").Settings(map[string]any{"unused": true}).Build())
		Expect(err).To(MatchError(ContainSubstring("failed to remove unused runtimes from the user installation")))
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusRemoved)))
	})
})

var _ = Describe("Adding a remote whose name is taken", func() {
	addExample := func() sdk.Request {
		return sdktest.NewRequest("remote-add").Settings(map[string]any{"name": exampleRemote, "url": exampleURL}).Build()
	}
	addFlathub := func() sdk.Request { return sdktest.NewRequest("add-flathub").Build() }

	DescribeTable("accepts the same URL without changing anything (#1434)", func(request func() sdk.Request, remote string) {
		for _, scope := range []string{"system", "user"} {
			recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
			scriptRemotes(recorder, scope, remote)
			recorder.Script("flatpak", []string{"remote-list", "--user", "--columns=url"}, sdktest.Response{Stdout: exampleRepository + "\n"})
			req := request()
			req.Options.Scope = scope

			resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusAlreadyInstalled)))
			Expect(changes(recorder)).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		}
	},
		Entry("remote-add", addExample, "example\thttps://example.com/repo\tsystem\n"),
		Entry("add-flathub", addFlathub, "flathub\thttps://dl.flathub.org/repo/\tsystem\n"),
	)

	DescribeTable("fails for another URL and keeps the remote (#1434)", func(request func() sdk.Request, remote, message string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		scriptRemotes(recorder, "system", remote)
		recorder.Script("flatpak", []string{"remote-list", "--user", "--columns=url"}, sdktest.Response{Stdout: exampleRepository + "\n"})

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request())
		Expect(err).To(MatchError(And(ContainSubstring("in the system installation"), ContainSubstring(message))))
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusFailed)))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	},
		Entry("remote-add", addExample, "example\tfile:///srv/fxrepo\tsystem\n", "it uses file:///srv/fxrepo, not "+exampleRepository),
		Entry("add-flathub", addFlathub, "flathub\tfile:///srv/fxrepo\tsystem\n", "it uses file:///srv/fxrepo, not "),
		Entry("a disabled remote", addFlathub, "flathub\thttps://dl.flathub.org/repo/\tsystem,disabled\n", "flatpak remote-modify --system --enable flathub"),
	)

	It("fails when it cannot tell which repository the URL is for", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		scriptRemotes(recorder, "system", "example\t"+exampleRepository+"\tsystem\n")
		recorder.Script("flatpak", []string{"remote-add", "--user", exampleRemote, exampleURL}, sdktest.Response{ExitCode: 1, Stderr: "error: offline"})

		_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), addExample())
		Expect(err).To(MatchError(And(ContainSubstring("could not be compared"), ContainSubstring("error: offline"))))
	})

	It("does not add a remote when it cannot list the existing ones", func() {
		for _, request := range []func() sdk.Request{addExample, addFlathub} {
			recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
			recorder.Script("flatpak", flatpakCall{args: listRemotes}.argv("system"), sdktest.Response{ExitCode: 1})
			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request())
			Expect(err).To(MatchError(ContainSubstring("failed to list system remotes")))
			Expect(changes(recorder)).To(BeEmpty())
		}
	})

	It("lifts the filter of a Flathub that hides apps", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		scriptRemotes(recorder, "system", "flathub\thttps://dl.flathub.org/repo/\tsystem,filtered\n")

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), addFlathub())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusInstalled)))
		Expect(changes(recorder)).To(Equal([]sdktest.Call{
			{Args: []string{"remote-add", "--if-not-exists", "--system", "flathub", flathubRepoURL}, ElevationRequested: true},
		}))
	})

	It("removes a disabled remote", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
		scriptRemotes(recorder, "system", "example\t"+exampleRepository+"\tsystem,disabled\n")

		resp, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), remoteRequest("remote-remove").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusRemoved)))
	})
})

var _ = Describe("Flatpak install source", func() {
	BeforeEach(func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "")
		GinkgoT().Setenv("CI", "")
	})

	apps := func(ids string) sdktest.Response { return sdktest.Response{Stdout: ids + "\n"} }

	DescribeTable("installs and describes a new app in the installation whose remote has it (#638)",
		func(setup func(*sdktest.Recorder), remote string, expected sdk.OperationScope) {
			recorder := sdktest.NewRecorder(GinkgoT(), "flatpak")
			setup(recorder)
			request := appRequest(sdk.CommandInstall)
			args := []string{"install", "--" + string(expected), "-y", exampleApp}
			if remote != "" {
				request.Settings(map[string]any{"remote": remote})
				args = []string{"install", "--" + string(expected), "-y", remote, exampleApp}
			}

			_, err := sdktest.RunProvider(context.Background(), main.NewFlatpakPlugin(), request.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(changes(recorder)).To(Equal([]sdktest.Call{{Args: args, ElevationRequested: expected == sdk.ScopeSystem}}))

			desc, err := sdktest.DescribeProvider(context.Background(), main.NewFlatpakPlugin(), request.Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(HaveExactElements(HaveField("Scope", expected)))
		},
		Entry("only a system remote has it and Flathub is a user remote", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "company\thttps://company.example/\tsystem\n")
			scriptRemotes(r, "user", "flathub\thttps://dl.flathub.org/repo/\tuser\n")
			scriptOffers(r, "user", "flathub", apps("org.example.Other"))
			scriptOffers(r, "system", "company", apps(exampleApp))
		}, "", sdk.ScopeSystem),
		Entry("only a user remote has it and Flathub is a system remote", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "flathub\thttps://dl.flathub.org/repo/\tsystem\n")
			scriptRemotes(r, "user", "company\thttps://company.example/\tuser\n")
			scriptOffers(r, "user", "company", apps(exampleApp))
		}, "", sdk.ScopeUser),
		Entry("a remote that can't be read is next to the one that has it", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "broken\thttps://broken.example/\tsystem\ncompany\thttps://company.example/\tsystem\n")
			scriptRemotes(r, "user", "flathub\thttps://dl.flathub.org/repo/\tuser\n")
			scriptOffers(r, "system", "broken", sdktest.Response{ExitCode: 1})
			scriptOffers(r, "system", "company", apps(exampleApp))
		}, "", sdk.ScopeSystem),
		Entry("both have it", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "company\thttps://company.example/\tsystem\n")
			scriptRemotes(r, "user", "flathub\thttps://dl.flathub.org/repo/\tuser\n")
			scriptOffers(r, "user", "flathub", apps(exampleApp))
			scriptOffers(r, "system", "company", apps(exampleApp))
		}, "", sdk.ScopeUser),
		Entry("the preferred installation can't be read", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "company\thttps://company.example/\tsystem\n")
			scriptRemotes(r, "user", "flathub\thttps://dl.flathub.org/repo/\tuser\n")
			scriptOffers(r, "user", "flathub", sdktest.Response{ExitCode: 1})
			scriptOffers(r, "system", "company", apps(exampleApp))
		}, "", sdk.ScopeUser),
		Entry("only the user installation has remotes", func(r *sdktest.Recorder) {
			scriptRemotes(r, "user", "company\thttps://company.example/\tuser\n")
		}, "", sdk.ScopeUser),
		Entry("the other remote is disabled or not searched by flatpak", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "off\thttps://off.example/\tsystem,disabled\napp-origin\thttps://dl.flathub.org/repo/\tsystem,no-enumerate\n")
			scriptRemotes(r, "user", "flathub\thttps://dl.flathub.org/repo/\tuser\n")
			scriptOffers(r, "system", "off", apps(exampleApp))
			scriptOffers(r, "system", "app-origin", apps(exampleApp))
		}, "", sdk.ScopeUser),
		Entry("both installations have the named remote", func(r *sdktest.Recorder) {
			scriptRemotes(r, "system", "company\thttps://a.example/\tsystem\n")
			scriptRemotes(r, "user", "company\thttps://b.example/\tuser\n")
			scriptOffers(r, "user", "company", apps(exampleApp))
		}, "company", sdk.ScopeUser),
	)
})
