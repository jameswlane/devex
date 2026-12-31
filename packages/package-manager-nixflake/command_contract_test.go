package main_test

import (
	"bytes"
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-nixflake"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type operationContract struct {
	command    string
	items      []sdk.PackagesItem
	nativeArgv []string
	elevated   bool
}

func pkgItems(pkgs ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(pkgs))
	for _, pkg := range pkgs {
		items = append(items, sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return items
}

func buildReq(command string, items ...sdk.PackagesItem) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, item := range items {
		b.Item(item)
	}
	return b.Build()
}

var contracts = []operationContract{
	{command: sdk.CommandUpgrade, nativeArgv: []string{"profile", "upgrade", "--all"}, elevated: false},
	{command: sdk.CommandInstall, items: pkgItems("git", "nixpkgs#vim", "github:owner/repo#tool", "./local"), nativeArgv: []string{"profile", "install", "nixpkgs#git", "nixpkgs#vim", "github:owner/repo#tool", "./local"}},
	{command: sdk.CommandUninstall, items: pkgItems("git", "vim"), nativeArgv: []string{"profile", "remove", "git", "vim"}},
	{command: "update", nativeArgv: []string{"flake", "update"}},
	{command: "search", items: pkgItems("web", "server"), nativeArgv: []string{"search", "nixpkgs", "web server"}},
	{command: sdk.CommandList, nativeArgv: []string{"profile", "list"}},
}

var _ = Describe("NIXFLAKE command contracts", func() {
	var (
		plugin   *main.NixflakePlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "nix")
		recorder.Script("nix", []string{"profile", "list", "--json"}, sdktest.Response{Stdout: `{"version":3,"elements":{}}`})
		plugin = main.NewNixflakePlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(operationCalls(recorder, "nix")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-nixflake"))
		Expect(info.Provides).To(Equal([]string{"nixflake"}))
		Expect(info.Roles).To(BeEmpty())
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := append(make([]string, 0, 2+len(contracts)), sdk.CommandEnsureInstalled, sdk.CommandIsInstalled)
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range contracts {
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.items...))
			Expect(err).To(Succeed())
			Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{
				Args:               contract.nativeArgv,
				ElevationRequested: contract.elevated,
			}}))
			if len(contract.items) > 0 && contract.command != "search" {
				Expect(resp.Results).To(HaveLen(len(contract.items)))
			}
		})

		It(fmt.Sprintf("advertises the execution privilege used by %s", contract.command), func() {
			privilege := sdk.PluginOperationPrivilege(plugin.Info(), buildReq(contract.command, contract.items...))
			Expect(privilege).NotTo(BeNil())
			scope := sdk.ScopeUser
			if contract.elevated {
				scope = sdk.ScopeSystem
			}
			Expect(privilege.Scope).To(Equal(scope))
		})

		It(fmt.Sprintf("propagates the native exit status from %s", contract.command), func() {
			recorder.Script("nix", contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: "nix failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(operationCalls(recorder, "nix")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	It("batches multiple items into one nix profile install call with one result per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "tools", Packages: []string{"nixpkgs#curl", "jq"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Changes).To(HaveLen(2))
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{
			Args: []string{"profile", "install", "nixpkgs#git", "nixpkgs#curl", "nixpkgs#jq"},
		}}))
	})

	It("honors dry_run without calling nix", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes install and uninstall without calling nix", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("nixpkgs#git"))
		expectNoNativeCalls()
	})

	DescribeTable("rejects invalid input without invoking nix",
		func(command string, items []sdk.PackagesItem, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without packages", sdk.CommandInstall, nil, "no packages specified"),
		Entry("uninstall without packages", sdk.CommandUninstall, nil, "no packages specified"),
		Entry("install with an option-like package", sdk.CommandInstall, pkgItems("--impure"), "invalid package name"),
		Entry("uninstall with a blank package", sdk.CommandUninstall, pkgItems(" "), "invalid package name"),
		Entry("search without a term", "search", nil, "no search term specified"),
		Entry("search with an option-like term", "search", pkgItems("--json"), "must not start with '-'"),
		Entry("update with arguments", "update", pkgItems("nixpkgs"), "update takes no arguments"),
		Entry("list with arguments", sdk.CommandList, pkgItems("git"), "list takes no arguments"),
		Entry("upgrade with arguments", sdk.CommandUpgrade, pkgItems("git"), "upgrade takes no arguments"),
	)

	It("never requests elevation for user-profile operations, even when unattended", func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		for _, contract := range contracts {
			req := buildReq(contract.command, contract.items...)
			req.Options.Unattended = true
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
		}
		for _, call := range operationCalls(recorder, "nix") {
			Expect(call.ElevationRequested).To(BeFalse(), call.Args[0])
		}
		Expect(operationCalls(recorder, "nix")).To(HaveLen(len(contracts)))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("web", "server")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{Args: []string{"search", "nixpkgs", "web server"}}}))
	})

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("unknown"))
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		expectNoNativeCalls()
	})

	It("upgrades unattended with exact argv and closed stdin", func() {
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Unattended(true).Build())
		Expect(err).To(Succeed())
		Expect(operationCalls(recorder, "nix")).To(Equal([]sdktest.Call{{Args: []string{"profile", "upgrade", "--all"}, ElevationRequested: false}}))
	})
})

func operationCalls(recorder *sdktest.Recorder, name string) []sdktest.Call {
	calls := recorder.Calls(name)
	var result []sdktest.Call
	for _, call := range calls {
		n := len(call.Args)
		if n >= 3 && call.Args[n-3] == "profile" && call.Args[n-2] == "list" && call.Args[n-1] == "--json" {
			continue
		}
		result = append(result, call)
	}
	return result
}
