package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type operationContract struct {
	name           string
	command        string
	req            sdk.Request
	argv           []string
	preCalls       [][]string
	noninteractive bool
}

var brewContracts = []operationContract{
	{name: "install batch", command: sdk.CommandInstall, req: brewTypedReq(sdk.CommandInstall, false, false, "git", "wget"), argv: []string{"install", "git", "wget"}, noninteractive: true},
	{name: "install cask", command: sdk.CommandInstall, req: brewTypedReq(sdk.CommandInstall, true, false, "firefox"), argv: []string{"install", "--cask", "firefox"}, noninteractive: true},
	{name: "install formula", command: sdk.CommandInstall, req: brewTypedReq(sdk.CommandInstall, false, true, "docker"), argv: []string{"install", "--formula", "docker"}, noninteractive: true},
	{name: "ensure-installed present", command: sdk.CommandEnsureInstalled, req: brewTypedReq(sdk.CommandEnsureInstalled, false, false, "git"), argv: []string{"list", "--versions", "--formula", "git"}},
	{name: "uninstall batch", command: sdk.CommandUninstall, req: brewTypedReq(sdk.CommandUninstall, false, false, "git", "wget"), preCalls: [][]string{{"list", "--versions", "--formula", "git"}, {"list", "--versions", "--formula", "wget"}}, argv: []string{"uninstall", "git", "wget"}, noninteractive: true},
	{name: "uninstall cask", command: sdk.CommandUninstall, req: brewTypedReq(sdk.CommandUninstall, true, false, "firefox"), preCalls: [][]string{{"list", "--versions", "--cask", "firefox"}}, argv: []string{"uninstall", "--cask", "firefox"}, noninteractive: true},
	{name: "is-installed cask", command: sdk.CommandIsInstalled, req: brewTypedReq(sdk.CommandIsInstalled, true, false, "firefox"), argv: []string{"list", "--versions", "--cask", "firefox"}},
	{name: "is-installed formula", command: sdk.CommandIsInstalled, req: brewTypedReq(sdk.CommandIsInstalled, false, false, "git"), argv: []string{"list", "--versions", "--formula", "git"}},
	{name: "update", command: "update", req: sdktest.NewRequest("update").Build(), argv: []string{"update"}, noninteractive: true},
	{name: "upgrade all", command: sdk.CommandUpgrade, req: sdktest.NewRequest(sdk.CommandUpgrade).Build(), argv: []string{"upgrade"}, noninteractive: true},
	{name: "upgrade cask", command: sdk.CommandUpgrade, req: brewTypedReq(sdk.CommandUpgrade, true, false, "firefox"), argv: []string{"upgrade", "--cask", "firefox"}, noninteractive: true},
	{name: "search", command: "search", req: brewTypedReq("search", false, false, "json", "parser"), argv: []string{"search", "json parser"}},
	{name: "list", command: sdk.CommandList, req: sdktest.NewRequest(sdk.CommandList).Build(), argv: []string{"list"}},
}

var _ = Describe("Brew command contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *BrewPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "brew")
		plugin = NewBrewPlugin()
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {

		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("brew")).To(BeEmpty())

	}, Entry("execute", false), Entry("dry run", true))

	It("has a contract for every advertised command", func() {
		// Conversion has no native argv and is tested separately below.
		covered := []string{sdk.CommandRepositoryStatus, sdk.CommandItemFromOperand}
		for _, contract := range brewContracts {
			if !slices.Contains(covered, contract.command) {
				covered = append(covered, contract.command)
			}
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	DescribeTable("returns provider fields without running the package manager", func(ctx SpecContext, operand, want string) {
		Expect(plugin.Info().HasCommand(sdk.CommandItemFromOperand)).To(BeTrue())
		// A pure conversion needs no privilege: a user-scope operation is refused in an elevated Windows shell.
		Expect(sdk.PluginOperationPrivilege(plugin.Info(), sdk.NewRequest(sdk.CommandItemFromOperand))).To(BeNil())
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{operand})
		Expect(err).NotTo(HaveOccurred())
		resp, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Item).To(Equal(operand))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[0].Data).To(MatchJSON(want))
	},
		Entry("acme/tools/cli", "acme/tools/cli", `{"packages":["acme/tools/cli"],"tap":{"name":"acme/tools"}}`),
		Entry("python@3.12", "python@3.12", `{"packages":["python@3.12"]}`),
	)
	DescribeTable("rejects invalid taps during conversion", func(ctx SpecContext, operand string) {
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{operand})
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("invalid Homebrew tap name")))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	}, Entry("plus", "a+b/repo/name"), Entry("at sign", "user/re@po/pkg"))

	It("rejects an invalid operand", func(ctx SpecContext) {
		req, err := sdk.RequestFromArgs(sdk.CommandItemFromOperand, []string{"bad/name"})
		Expect(err).NotTo(HaveOccurred())
		_, err = sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(HaveOccurred())
	})

	for _, contract := range brewContracts {
		contract := contract
		It(fmt.Sprintf("runs %s as the current user with exact argv", contract.name), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, contract.req)
			Expect(err).NotTo(HaveOccurred())
			expectedCalls := make([]sdktest.Call, 0, len(contract.preCalls)+1)
			expectedEnv := make([]string, 0, len(contract.preCalls)+1)
			for _, pre := range contract.preCalls {
				expectedCalls = append(expectedCalls, sdktest.Call{Args: pre, ElevationRequested: false})
				expectedEnv = append(expectedEnv, "")
			}
			expectedCalls = append(expectedCalls, sdktest.Call{Args: contract.argv, ElevationRequested: false})
			expected := ""
			if contract.noninteractive {
				expected = "1"
			}
			expectedEnv = append(expectedEnv, expected)
			Expect(recorder.Calls("brew")).To(Equal(expectedCalls))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
			Expect(recorder.Environment("brew", "NONINTERACTIVE")).To(Equal(expectedEnv))
		})

		It(fmt.Sprintf("propagates native errors from %s", contract.name), func() {
			recorder.Script("brew", contract.argv, sdktest.Response{ExitCode: 42, Stderr: "brew failed\n"})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, contract.req, &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	}

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, brewTypedReq("search", false, false, "json", "parser"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "json", Status: sdk.StatusInstalled},
			{Item: "parser", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: []string{"search", "json parser"}}}))
	})

	It("rejects offline update without invoking Homebrew, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "brew", Status: sdk.StatusPlanned}}))
		Expect(recorder.Calls("brew")).To(BeEmpty())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build())
		Expect(err).To(MatchError("update needs the network; run it without --offline"))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("rejects an unknown command without invoking Homebrew", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("services").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandIsInstalled, "search"} {
		command := command
		It(fmt.Sprintf("rejects missing arguments for %s without invoking Homebrew", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("brew")).To(BeEmpty())
		})
	}
})
