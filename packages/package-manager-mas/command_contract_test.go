package main_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-mas"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type operationContract struct {
	command    string
	items      []sdk.PackagesItem
	nativeArgv []string
	elevated   bool
	env        []string
}

func appItems(ids ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(ids))
	for _, id := range ids {
		items = append(items, sdk.PackagesItem{ID: id, Packages: []string{id}})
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
	{command: sdk.CommandInstall, items: appItems("497799835", "409183694"), nativeArgv: []string{"install", "497799835", "409183694"}, elevated: true},
	{command: sdk.CommandUninstall, items: appItems("497799835"), nativeArgv: []string{"uninstall", "497799835"}, elevated: true},
	{command: sdk.CommandUpgrade, items: appItems("497799835"), nativeArgv: []string{"upgrade", "497799835"}, elevated: true},
	{command: "search", items: appItems("xcode", "tools"), nativeArgv: []string{"search", "xcode", "tools"}},
	{command: sdk.CommandList, nativeArgv: []string{"list"}},
	{command: sdk.CommandIsInstalled, items: appItems("497799835"), nativeArgv: []string{"list", "497799835"}},
}

var unsupported = map[string]string{
	"update": "use upgrade <app-id>",
}

var _ = Describe("Mac App Store command contracts", func() {
	var (
		plugin   *main.MasPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "mas")
		plugin = main.NewMasPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("mas")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-mas"))
		Expect(info.Provides).To(Equal([]string{"mas"}))
		Expect(info.Roles).To(Equal([]string{"desktop-apps"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := []string{sdk.CommandEnsureInstalled}
		covered = slices.Grow(covered, len(contracts)+len(unsupported))
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		for command := range unsupported {
			covered = append(covered, command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range contracts {
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("mas")).To(Equal([]sdktest.Call{{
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
			recorder.Script("mas", contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: "mas failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls("mas")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	for command, guidance := range unsupported {
		It(fmt.Sprintf("rejects unsupported %s with guidance and no native call", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command))
			Expect(err).To(MatchError(ContainSubstring(guidance)))
			Expect(err.Error()).NotTo(ContainSubstring("unknown command"))
			expectNoNativeCalls()
		})
	}

	It("batches multiple items into one mas install call with one result per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "xcode", Packages: []string{"497799835"}},
				sdk.PackagesItem{ID: "iwork", Packages: []string{"409183694", "409201541"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("xcode"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Item).To(Equal("iwork"))
		Expect(resp.Results[1].Changes).To(HaveLen(2))
		Expect(recorder.Calls("mas")).To(Equal([]sdktest.Call{{
			Args:               []string{"install", "497799835", "409183694", "409201541"},
			ElevationRequested: true,
		}}))
	})

	It("honors dry_run without running mas", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "497799835", Packages: []string{"497799835"}}, sdk.PackagesItem{ID: "409183694", Packages: []string{"409183694"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes install, uninstall, and upgrade without running mas", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, appItems("497799835")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("497799835"))
		expectNoNativeCalls()
	})

	DescribeTable("rejects invalid input without invoking mas",
		func(command string, items []sdk.PackagesItem, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without app IDs", sdk.CommandInstall, nil, "no app IDs specified"),
		Entry("uninstall without app IDs", sdk.CommandUninstall, nil, "no app IDs specified"),
		Entry("upgrade without app IDs", sdk.CommandUpgrade, nil, "no app IDs specified"),
		Entry("is-installed without app IDs", sdk.CommandIsInstalled, nil, "no app IDs specified"),
		Entry("install by app name", sdk.CommandInstall, appItems("xcode"), `invalid App Store app ID "xcode"`),
		Entry("install by bundle ID", sdk.CommandInstall, appItems("com.apple.dt.Xcode"), "use the numeric ID"),
		Entry("install with an option", sdk.CommandInstall, appItems("--force"), "invalid App Store app ID"),
		Entry("install with a blank ID", sdk.CommandInstall, appItems(""), "invalid App Store app ID"),
		Entry("install with a signed ID", sdk.CommandInstall, appItems("-497799835"), "invalid App Store app ID"),
		Entry("install with a leading zero", sdk.CommandInstall, appItems("0497799835"), "invalid App Store app ID"),
		Entry("install with an oversized ID", sdk.CommandInstall, appItems("12345678901234567890"), "invalid App Store app ID"),
		Entry("install with one bad ID among good ones", sdk.CommandInstall, appItems("497799835", "Xcode"), `invalid App Store app ID "Xcode"`),
		Entry("uninstall with --all", sdk.CommandUninstall, appItems("--all"), "invalid App Store app ID"),
		Entry("upgrade with a name", sdk.CommandUpgrade, appItems("xcode"), "invalid App Store app ID"),
		Entry("is-installed with a bundle ID", sdk.CommandIsInstalled, appItems("com.apple.dt.Xcode"), "invalid App Store app ID"),
		Entry("search without a term", "search", nil, "no search term specified"),
		Entry("search with an option", "search", appItems("--json"), "invalid search term"),
		Entry("search with a blank term", "search", appItems(" "), "invalid search term"),
		Entry("list with arguments", sdk.CommandList, appItems("497799835"), "list takes no arguments"),
	)

	DescribeTable("adds the App Store sign-in prerequisite to failed downloads",
		func(command string, nativeArgv []string) {
			recorder.Script("mas", nativeArgv, sdktest.Response{ExitCode: 1, Stderr: "Error: The operation couldn't be completed.\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(command, appItems(nativeArgv[1:]...)...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(1))
			Expect(resp.Err()).To(MatchError(And(
				ContainSubstring("signed in to the App Store app"),
				ContainSubstring("mas cannot sign in for you"),
				ContainSubstring("exit status 1"),
			)))
		},
		Entry("install", sdk.CommandInstall, []string{"install", "497799835"}),
		Entry("upgrade", sdk.CommandUpgrade, []string{"upgrade", "497799835"}),
	)

	It("keeps a sudo denial an authorization error without the sign-in hint", func() {
		recorder.Script("sudo", []string{"-n", "--", "mas", "install", "497799835"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		_, err := plugin.ExecuteRequest(context.Background(), buildReq(sdk.CommandInstall, appItems("497799835")...), nil)
		var auth *sdk.AuthorizationError
		Expect(errors.As(err, &auth)).To(BeTrue(), "expected an authorization error, got %v", err)
		Expect(err.Error()).NotTo(ContainSubstring("signed in"))
		Expect(recorder.Calls("mas")).To(BeEmpty())
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", appItems("xcode", "tools")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "xcode", Status: sdk.StatusInstalled},
			{Item: "tools", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("mas")).To(Equal([]sdktest.Call{{Args: []string{"search", "xcode", "tools"}}}))
	})

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("unknown"))
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		expectNoNativeCalls()
	})
})
