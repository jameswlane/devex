//go:build !windows

// Recorder fakes are /bin/sh scripts, so these contracts run on Linux and
// macOS. smoke_windows_test.go drives the real winget on Windows.

package main_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-winget"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var fakeHResults = map[int]uint32{
	0x10: 0x8A150010, // NO_APPLICABLE_INSTALLER
	0x14: 0x8A150014, // NO_APPLICATIONS_FOUND
	0x19: 0x8A150019, // COMMAND_REQUIRES_ADMIN
	0x2B: 0x8A15002B, // UPDATE_NOT_APPLICABLE
	0x5E: 0x8A15005E, // source certificate mismatch
	0x56: 0x8A150056, // INSTALLER_PROHIBITS_ELEVATION
	0x61: 0x8A150061, // PACKAGE_ALREADY_INSTALLED
	0x0C: 0x8A15010C, // INSTALL_CANCELLED_BY_USER
	0x0D: 0x8A15010D, // INSTALL_ALREADY_INSTALLED
	0xC7: 0x800704C7, // HRESULT_FROM_WIN32(ERROR_CANCELLED)
}

const (
	exitNotFound         = 0x14
	exitNoUpdate         = 0x2B
	exitAlreadyInstalled = 0x61
	exitUACDeclined      = 0xC7
)

var (
	agree   = []string{"--accept-source-agreements", "--disable-interactivity"}
	change  = []string{"--silent", "--accept-package-agreements", "--accept-source-agreements", "--disable-interactivity"}
	removal = []string{"--silent", "--accept-source-agreements", "--disable-interactivity"}
)

func argv(parts ...[]string) []string {
	var out []string
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func pkgItems(ids ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, sdk.PackagesItem{ID: id, Packages: []string{id}})
	}
	return items
}

func buildReq(command, scope string, items ...sdk.PackagesItem) sdk.Request {
	b := sdktest.NewRequest(command)
	if scope != "" {
		b.Scope(scope)
	}
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

type operationContract struct {
	name       string
	command    string
	scope      string
	items      []sdk.PackagesItem
	nativeArgv [][]string
	elevated   bool
}

var contracts = []operationContract{
	{name: "install", command: sdk.CommandInstall, items: pkgItems("Git.Git"), nativeArgv: [][]string{
		argv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--no-upgrade"}),
	}},
	{name: "install of several packages", command: sdk.CommandInstall, items: pkgItems("Git.Git", "sharkdp.bat"), nativeArgv: [][]string{
		argv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--no-upgrade"}),
		argv([]string{"install", "--id", "sharkdp.bat", "--exact", "--source", "winget"}, change, []string{"--no-upgrade"}),
	}},
	{name: "user-scope install", command: sdk.CommandInstall, scope: "user", items: pkgItems("Git.Git"), nativeArgv: [][]string{
		argv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--no-upgrade", "--scope", "user"}),
	}},
	{name: "machine-scope install", command: sdk.CommandInstall, scope: "machine", items: pkgItems("Docker.DockerDesktop"), elevated: true, nativeArgv: [][]string{
		argv([]string{"install", "--id", "Docker.DockerDesktop", "--exact", "--source", "winget"}, desktopFlags("install --quiet --backend=wsl-2 --no-windows-containers"), []string{"--no-upgrade", "--scope", "machine"}),
	}},
	{name: "Store install", command: sdk.CommandInstall, items: pkgItems("9NBLGGH4NNS1"), nativeArgv: [][]string{
		argv([]string{"install", "--id", "9NBLGGH4NNS1", "--exact", "--source", "msstore"}, change, []string{"--no-upgrade"}),
	}},
	{name: "uninstall", command: sdk.CommandUninstall, items: pkgItems("Git.Git"), nativeArgv: [][]string{
		argv([]string{"uninstall", "--id", "Git.Git", "--exact"}, removal),
	}},
	{name: "machine-scope uninstall", command: sdk.CommandUninstall, scope: "machine", items: pkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		argv([]string{"uninstall", "--id", "Git.Git", "--exact"}, removal, []string{"--scope", "machine"}),
	}},
	{name: "upgrade", command: sdk.CommandUpgrade, items: pkgItems("Git.Git"), nativeArgv: [][]string{
		argv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, change),
	}},
	{name: "machine-scope upgrade", command: sdk.CommandUpgrade, scope: "machine", items: pkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		argv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--scope", "machine"}),
	}},
	{name: "update", command: "update", nativeArgv: [][]string{{"source", "update", "--disable-interactivity"}}},
	{name: "search", command: "search", items: pkgItems("visual", "studio"), nativeArgv: [][]string{
		argv([]string{"search", "--query", "visual studio"}, agree),
	}},
	{name: "list", command: sdk.CommandList, nativeArgv: [][]string{argv([]string{"list"}, agree)}},
	{name: "is-installed", command: sdk.CommandIsInstalled, items: pkgItems("Git.Git"), nativeArgv: [][]string{
		argv([]string{"list", "--id", "Git.Git", "--exact"}, agree),
	}},
	{name: "machine-scope is-installed", command: sdk.CommandIsInstalled, scope: "machine", items: pkgItems("Git.Git"), elevated: true, nativeArgv: [][]string{
		argv([]string{"list", "--id", "Git.Git", "--exact", "--scope", "machine"}, agree),
	}},
}

var _ = Describe("winget command contracts", func() {
	var (
		plugin   *main.WingetPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "winget")
		DeferCleanup(main.UseFakeExitCodes(fakeHResults))
		plugin = main.NewWingetPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("winget")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-winget"))
		Expect(info.Provides).To(Equal([]string{"winget"}))
		Expect(info.Roles).To(Equal([]string{"system-packages", "desktop-apps"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := map[string]bool{sdk.CommandEnsureInstalled: true}
		for _, contract := range contracts {
			covered[contract.command] = true
		}
		names := make([]string, 0, len(covered))
		for name := range covered {
			names = append(names, name)
		}
		Expect(names).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	It("advertises user scope by default and system scope for options.scope=machine via ScopePrivileges", func() {
		info := plugin.Info()
		scoped := map[string]bool{
			sdk.CommandEnsureInstalled: true,
			sdk.CommandInstall:         true,
			sdk.CommandIsInstalled:     true,
			sdk.CommandUninstall:       true,
			sdk.CommandUpgrade:         true,
		}
		for _, command := range info.Commands {
			Expect(command.Privilege).NotTo(BeNil(), command.Name)
			Expect(command.Privilege.Scope).To(Equal(sdk.ScopeUser), command.Name)
			if scoped[command.Name] {
				Expect(sdk.PluginOperationPrivilege(info, buildReq(command.Name, "", pkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeUser), command.Name)
				Expect(sdk.PluginOperationPrivilege(info, buildReq(command.Name, "user", pkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeUser), command.Name)
				Expect(sdk.PluginOperationPrivilege(info, buildReq(command.Name, "machine", pkgItems("Git.Git")...)).Scope).To(Equal(sdk.ScopeSystem), command.Name)
			}
		}
	})

	for _, contract := range contracts {
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.name), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.scope, contract.items...))
			Expect(err).To(Succeed())
			calls := make([]sdktest.Call, 0, len(contract.nativeArgv))
			for _, args := range contract.nativeArgv {
				calls = append(calls, sdktest.Call{Args: args, ElevationRequested: contract.elevated})
			}
			Expect(recorder.Calls("winget")).To(Equal(calls))
			if len(contract.items) > 0 && contract.command != "search" {
				Expect(resp.Results).To(HaveLen(len(contract.items)))
			}
		})

		It(fmt.Sprintf("propagates the native exit status from %s", contract.name), func() {
			recorder.Script("winget", contract.nativeArgv[0], sdktest.Response{ExitCode: 42, Stderr: "winget failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.scope, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls("winget")).To(HaveLen(1), "stops at the first failure")
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.name), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.scope, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	It("batches multiple items into one request returning one result per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Scope("user").
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"Git.Git"}, Options: map[string]any{"scope": "user"}},
				sdk.PackagesItem{ID: "bat", Packages: []string{"sharkdp.bat"}, Options: map[string]any{"scope": "user"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("git"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Item).To(Equal("bat"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
	})

	It("honors dry_run without calling winget", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Scope("machine").
			Items(sdk.PackagesItem{ID: "Docker.DockerDesktop", Packages: []string{"Docker.DockerDesktop"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes scoped install with matching privilege scope without calling winget", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, "machine", pkgItems("Docker.DockerDesktop")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
		expectNoNativeCalls()
	})

	DescribeTable("rejects invalid input without invoking winget",
		func(req sdk.Request, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without identifiers", buildReq(sdk.CommandInstall, ""), "no package identifiers specified"),
		Entry("install with only a scope", buildReq(sdk.CommandInstall, "user"), "no package identifiers specified"),
		Entry("uninstall without identifiers", buildReq(sdk.CommandUninstall, ""), "no package identifiers specified"),
		Entry("upgrade without identifiers (never upgrades everything)", buildReq(sdk.CommandUpgrade, ""), "no package identifiers specified"),
		Entry("is-installed without identifiers", buildReq(sdk.CommandIsInstalled, ""), "no package identifiers specified"),
		Entry("install by display name", buildReq(sdk.CommandInstall, "", pkgItems("git")...), `invalid winget package identifier "git"`),
		Entry("install with a space", buildReq(sdk.CommandInstall, "", pkgItems("Git Git")...), "invalid winget package identifier"),
		Entry("install with a path", buildReq(sdk.CommandInstall, "", pkgItems(`C:\tools\git.exe`)...), "invalid winget package identifier"),
		Entry("install with an empty segment", buildReq(sdk.CommandInstall, "", pkgItems("Git..Git")...), "invalid winget package identifier"),
		Entry("install with a trailing dot", buildReq(sdk.CommandInstall, "", pkgItems("Git.Git.")...), "invalid winget package identifier"),
		Entry("install with a blank identifier", buildReq(sdk.CommandInstall, "", pkgItems("")...), "invalid winget package identifier"),
		Entry("install with a lowercase Store ID", buildReq(sdk.CommandInstall, "", pkgItems("9nblggh4nns1")...), "invalid winget package identifier"),
		Entry("install with one bad identifier among good ones", buildReq(sdk.CommandInstall, "", pkgItems("Git.Git", "vim")...), `invalid winget package identifier "vim"`),
		Entry("install with a native flag option", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"force": true}}).Build(), `unsupported option "force"`),
		Entry("install with an invalid scope", buildReq(sdk.CommandInstall, "global", pkgItems("Git.Git")...), `--scope must be user or machine, not "global"`),
		Entry("install with an empty option scope", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"scope": ""}}).Build(), "--scope requires user or machine"),
		Entry("install with conflicting scopes", sdktest.NewRequest(sdk.CommandInstall).Scope("user").Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"scope": "machine"}}).Build(), "conflicting --scope values"),
		Entry("uninstall with unsupported option", sdktest.NewRequest(sdk.CommandUninstall).Item(sdk.PackagesItem{ID: "Git.Git", Packages: []string{"Git.Git"}, Options: map[string]any{"all": true}}).Build(), "unsupported option"),
		Entry("is-installed with a name", buildReq(sdk.CommandIsInstalled, "", pkgItems("git")...), "invalid winget package identifier"),
		Entry("search without a term", buildReq("search", ""), "no search term specified"),
		Entry("search with an option", buildReq("search", "", pkgItems("--id")...), "invalid search term"),
		Entry("search with a blank term", buildReq("search", "", pkgItems(" ")...), "invalid search term"),
		Entry("update with arguments", buildReq("update", "", pkgItems("Git.Git")...), "update takes no arguments"),
		Entry("list with arguments", buildReq(sdk.CommandList, "", pkgItems("Git.Git")...), "list takes no arguments"),
	)

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("unknown", ""))
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		expectNoNativeCalls()
	})

	Context("when winget reports a result code", func() {
		install := argv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--no-upgrade"})
		upgrade := argv([]string{"upgrade", "--id", "Git.Git", "--exact", "--source", "winget"}, change)
		remove := argv([]string{"uninstall", "--id", "Git.Git", "--exact"}, removal)

		It("treats an already installed package as already_installed and keeps going", func() {
			recorder.Script("winget", install, sdktest.Response{ExitCode: exitAlreadyInstalled})
			var resp sdk.Response
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				var err error
				resp, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, "", pkgItems("Git.Git", "sharkdp.bat")...))
				Expect(err).To(Succeed())
			})
			Expect(output).To(ContainSubstring("Git.Git: already installed; use upgrade to update it"))
			Expect(recorder.Calls("winget")).To(HaveLen(2))
			Expect(resp.Results).To(HaveLen(2))
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
			Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		})

		It("treats an installer's already-installed result as already_installed", func() {
			recorder.Script("winget", install, sdktest.Response{ExitCode: 0x0D})
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, "", pkgItems("Git.Git")...))
			Expect(err).To(Succeed())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusAlreadyInstalled))
		})

		It("treats an upgrade with no newer version as current", func() {
			recorder.Script("winget", upgrade, sdktest.Response{ExitCode: exitNoUpdate})
			output := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade, "", pkgItems("Git.Git")...))
				Expect(err).To(Succeed())
			})
			Expect(output).To(ContainSubstring("Git.Git: already up to date"))
		})

		It("does not treat no-update as success for install", func() {
			recorder.Script("winget", install, sdktest.Response{ExitCode: exitNoUpdate})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, "", pkgItems("Git.Git")...))
			Expect(err).To(MatchError(ContainSubstring("failed with 0x8A15002B")))
		})

		It("reports a declined UAC prompt as an authorization denial with the native status", func() {
			recorder.Script("winget", install, sdktest.Response{ExitCode: exitUACDeclined})
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(sdk.CommandInstall, "", pkgItems("Git.Git")...), nil)
			var auth *sdk.AuthorizationError
			Expect(errors.As(err, &auth)).To(BeTrue(), "expected an authorization error, got %v", err)
			Expect(auth.Kind).To(Equal(sdk.AuthorizationDenied))
			Expect(err).To(MatchError(And(ContainSubstring("elevation was declined for Git.Git"), ContainSubstring("--scope=machine"))))
			Expect(sdk.ExitStatus(err)).To(Equal(exitUACDeclined))
		})

		DescribeTable("adds guidance and keeps winget's exit status",
			func(command string, native []string, exit int, message string) {
				recorder.Script("winget", native, sdktest.Response{ExitCode: exit})
				_, err := plugin.ExecuteRequest(context.Background(), buildReq(command, "", pkgItems("Git.Git")...), nil)
				Expect(err).To(MatchError(ContainSubstring(message)))
				Expect(sdk.ExitStatus(err)).To(Equal(exit))
				var auth *sdk.AuthorizationError
				Expect(errors.As(err, &auth)).To(BeFalse())
			},
			Entry("unknown identifier on install", sdk.CommandInstall, install, exitNotFound, "no winget package has the identifier Git.Git"),
			Entry("absent package on uninstall", sdk.CommandUninstall, remove, exitNotFound, "Git.Git is not installed"),
			Entry("absent package on upgrade", sdk.CommandUpgrade, upgrade, exitNotFound, "Git.Git is not installed"),
			Entry("a cancelled installer", sdk.CommandInstall, install, 0x0C, "possibly by a declined UAC prompt"),
			Entry("a command that needs administrator rights", sdk.CommandUninstall, remove, 0x19, "requires administrator rights"),
			Entry("source certificate mismatch", sdk.CommandInstall, install, 0x5E, "update App Installer"),
			Entry("an installer that refuses elevation", sdk.CommandInstall, install, 0x56, "cannot run from an elevated terminal"),
			Entry("no installer for the system", sdk.CommandInstall, install, 0x10, "has no installer for this system"),
		)

		It("names the requested scope when no installer matches it", func() {
			native := argv([]string{"install", "--id", "Git.Git", "--exact", "--source", "winget"}, change, []string{"--no-upgrade", "--scope", "user"})
			recorder.Script("winget", native, sdktest.Response{ExitCode: 0x10})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, "user", pkgItems("Git.Git")...))
			Expect(err).To(MatchError(ContainSubstring("has no installer for user scope")))
		})

		It("says when a search finds nothing", func() {
			recorder.Script("winget", argv([]string{"search", "--query", "nothing"}, agree), sdktest.Response{ExitCode: exitNotFound})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", "", pkgItems("nothing")...))
			Expect(err).To(MatchError(ContainSubstring(`no winget package matches "nothing"`)))
		})

		It("returns one result per item for search with multiple operands without changing native argv", func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", "", pkgItems("visual", "studio")...))
			Expect(err).To(Succeed())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "visual", Status: sdk.StatusInstalled},
				{Item: "studio", Status: sdk.StatusInstalled},
			}))
			Expect(recorder.Calls("winget")).To(Equal([]sdktest.Call{{Args: argv([]string{"search", "--query", "visual studio"}, agree)}}))
		})

		It("rejects offline update without invoking winget, while dry-run still plans", func() {
			dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
			Expect(err).To(Succeed())
			Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "winget", Status: sdk.StatusPlanned}}))
			Expect(recorder.Calls("winget")).To(BeEmpty())

			_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build())
			Expect(err).To(MatchError("update needs the network; run it without --offline"))
			Expect(recorder.Calls("winget")).To(BeEmpty())
		})
	})
})
