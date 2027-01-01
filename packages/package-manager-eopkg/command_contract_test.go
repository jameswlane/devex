package main_test

import (
	"bytes"
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-eopkg"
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
	{command: sdk.CommandUpgrade, nativeArgv: []string{"upgrade", "--yes-all"}, elevated: true},
	{command: sdk.CommandInstall, items: pkgItems("git", "vim"), nativeArgv: []string{"install", "--yes-all", "git", "vim"}, elevated: true},
	{command: sdk.CommandUninstall, items: pkgItems("git", "vim"), nativeArgv: []string{"remove", "--yes-all", "git", "vim"}, elevated: true},
	{command: "update", nativeArgv: []string{"update-repo"}, elevated: true},
	{command: "search", items: pkgItems("media", "player"), nativeArgv: []string{"search", "media player"}},
	{command: sdk.CommandList, nativeArgv: []string{"list-installed"}},
}

var _ = Describe("EOPKG command contracts", func() {
	var (
		plugin   *main.EopkgPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "eopkg")
		plugin = main.NewEopkgPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("eopkg")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-eopkg"))
		Expect(info.Provides).To(Equal([]string{"eopkg"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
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
			Expect(recorder.Calls("eopkg")).To(Equal([]sdktest.Call{{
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
			recorder.Script("eopkg", contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: "eopkg failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls("eopkg")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	It("batches multiple items into one eopkg install call and supports targeted upgrade", func() {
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
		Expect(recorder.Calls("eopkg")).To(Equal([]sdktest.Call{
			{Args: []string{"install", "--yes-all", "git", "curl", "jq"}, ElevationRequested: true},
			{Args: []string{"upgrade", "--yes-all", "git", "vim"}, ElevationRequested: true},
		}))
	})

	It("honors dry_run without executing eopkg", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes install and upgrade without executing eopkg", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		expectNoNativeCalls()
	})

	DescribeTable("rejects invalid input without invoking eopkg",
		func(command string, items []sdk.PackagesItem, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without packages", sdk.CommandInstall, nil, "no packages specified"),
		Entry("uninstall without packages", sdk.CommandUninstall, nil, "no packages specified"),
		Entry("install with an option-like package", sdk.CommandInstall, pkgItems("--reinstall"), "invalid package name"),
		Entry("uninstall with a blank package", sdk.CommandUninstall, pkgItems(""), "invalid package name"),
		Entry("search without a term", "search", nil, "no search term specified"),
		Entry("search with an option-like term", "search", pkgItems("--name"), "must not start with '-'"),
		Entry("update with arguments", "update", pkgItems("Solus"), "update takes no arguments"),
		Entry("list with arguments", sdk.CommandList, pkgItems("git"), "list takes no arguments"),
	)

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("media", "player")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "media", Status: sdk.StatusInstalled},
			{Item: "player", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("eopkg")).To(Equal([]sdktest.Call{{Args: []string{"search", "media player"}}}))
	})

	It("rejects offline update without invoking eopkg, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).To(Succeed())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "eopkg", Status: sdk.StatusPlanned}}))
		expectNoNativeCalls()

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
		Expect(recorder.Calls("eopkg")).To(Equal([]sdktest.Call{{Args: []string{"upgrade", "--yes-all"}, ElevationRequested: true}}))
	})
})
