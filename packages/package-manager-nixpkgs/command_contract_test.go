package main_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-nixpkgs"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type operationContract struct {
	command    string
	items      []sdk.PackagesItem
	nativeArgv []string
	elevated   bool
	executable string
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
	{command: sdk.CommandUpgrade, nativeArgv: []string{"--upgrade"}, elevated: false},
	{command: sdk.CommandInstall, items: pkgItems("git", "vim"), nativeArgv: []string{"--install", "git", "vim"}},
	{command: sdk.CommandUninstall, items: pkgItems("git", "vim"), nativeArgv: []string{"--uninstall", "git", "vim"}},
	{command: "update", nativeArgv: []string{"--update"}, executable: "nix-channel"},
	{command: "update", items: pkgItems("nixpkgs", "unstable"), nativeArgv: []string{"--update", "nixpkgs", "unstable"}, executable: "nix-channel"},
	{command: "search", items: pkgItems("firefox", "vim"), nativeArgv: []string{"--query", "--available", "firefox", "vim"}},
	{command: sdk.CommandList, nativeArgv: []string{"--query", "--installed"}},
}

var _ = Describe("NIXPKGS command contracts", func() {
	var (
		plugin   *main.NixpkgsPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "nix-env", "nix-channel")
		plugin = main.NewNixpkgsPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("nix-env")).To(BeEmpty())
		Expect(recorder.Calls("nix-channel")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-nixpkgs"))
		Expect(info.Provides).To(Equal([]string{"nixpkgs"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := []string{sdk.CommandEnsureInstalled, sdk.CommandIsInstalled}
		for _, contract := range contracts {
			if !slices.Contains(covered, contract.command) {
				covered = append(covered, contract.command)
			}
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range contracts {
		contract := contract
		executable := executableFor(contract)
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls(executable)).To(Equal([]sdktest.Call{{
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
			recorder.Script(executable, contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: executable + " failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls(executable)).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	It("batches multiple items into one nix-env install call and supports targeted upgrade", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "tools", Packages: []string{"curl", "jq"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Changes).To(HaveLen(2))

		upgradeResp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade, pkgItems("git", "vim")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(upgradeResp.Results).To(HaveLen(2))
		Expect(upgradeResp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(recorder.Calls("nix-env")).To(Equal([]sdktest.Call{
			{Args: []string{"--install", "git", "curl", "jq"}},
			{Args: []string{"--upgrade", "git", "vim"}},
		}))
	})

	It("honors dry_run without calling nix-env or nix-channel", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes install and upgrade without calling nix-env", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))
		expectNoNativeCalls()
	})

	DescribeTable("rejects invalid input without invoking nix-env",
		func(command string, items []sdk.PackagesItem, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without packages", sdk.CommandInstall, nil, "no packages specified"),
		Entry("uninstall without packages", sdk.CommandUninstall, nil, "no packages specified"),
		Entry("install with an option-like package", sdk.CommandInstall, pkgItems("--attr"), "invalid package name"),
		Entry("uninstall with a blank package", sdk.CommandUninstall, pkgItems(""), "invalid package name"),
		Entry("search without a term", "search", nil, "no search term specified"),
		Entry("search with an option-like term", "search", pkgItems("git", "--json"), "invalid search term"),
		Entry("list with arguments", sdk.CommandList, pkgItems("git"), "list takes no arguments"),
		Entry("update with an option-like channel", "update", pkgItems("--list"), "invalid channel name"),
		Entry("update with a blank channel", "update", pkgItems(" "), "invalid channel name"),
	)

	It("never requests elevation for user-profile operations, even when unattended", func() {
		GinkgoT().Setenv("DEVEX_UNATTENDED", "1")
		for _, contract := range contracts {
			req := buildReq(contract.command, contract.items...)
			req.Options.Unattended = true
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
		}
		calls := append(recorder.Calls("nix-env"), recorder.Calls("nix-channel")...)
		for _, call := range calls {
			Expect(call.ElevationRequested).To(BeFalse(), call.Args[0])
		}
		Expect(calls).To(HaveLen(len(contracts)))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("firefox", "vim")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "firefox", Status: sdk.StatusInstalled},
			{Item: "vim", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("nix-env")).To(Equal([]sdktest.Call{{Args: []string{"--query", "--available", "firefox", "vim"}}}))
	})

	It("rejects offline update without running nix-channel, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).To(Succeed())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "nixpkgs", Status: sdk.StatusPlanned}}))

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build())
		Expect(err).To(MatchError("update needs the network; run it without --offline"))
		expectNoNativeCalls()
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
		Expect(recorder.Calls("nix-env")).To(Equal([]sdktest.Call{{Args: []string{"--upgrade"}, ElevationRequested: false}}))
	})
})
