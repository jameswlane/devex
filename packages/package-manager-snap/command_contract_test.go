package main

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type operationContract struct {
	name     string
	command  string
	req      sdk.Request
	argv     []string
	elevated bool
}

var snapContracts = []operationContract{
	{name: "upgrade all", command: sdk.CommandUpgrade, req: sdktest.NewRequest(sdk.CommandUpgrade).Build(), argv: []string{"refresh"}, elevated: true},
	{name: "install batch", command: sdk.CommandInstall, req: snapReq(sdk.CommandInstall, nil, "core", "vlc"), argv: []string{"install", "core", "vlc"}, elevated: true},
	{name: "uninstall batch", command: sdk.CommandUninstall, req: snapReq(sdk.CommandUninstall, nil, "core", "vlc"), argv: []string{"remove", "core", "vlc"}, elevated: true},
	{name: "update channel", command: "update", req: snapReq("update", map[string]any{"channel": "candidate"}, "vlc"), argv: []string{"refresh", "--channel=candidate", "vlc"}, elevated: true},
	{name: "search", command: "search", req: snapReq("search", nil, "media", "player"), argv: []string{"find", "media player"}},
	{name: "list", command: sdk.CommandList, req: sdktest.NewRequest(sdk.CommandList).Build(), argv: []string{"list"}},
}

var _ = Describe("Snap command contracts", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *SnapPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "snap")
		plugin = NewSnapPlugin()
	})

	DescribeTable("rejects names before listing", func(ctx SpecContext, dryRun bool) {
		req := sdktest.NewRequest(sdk.CommandList).Item(sdk.PackagesItem{ID: "tool"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("list takes no arguments")))
		Expect(recorder.Calls("snap")).To(BeEmpty())
	}, Entry("execute", false), Entry("dry run", true))

	It("has a contract for every advertised command", func() {
		covered := []string{sdk.CommandRepositoryStatus, sdk.CommandIsInstalled, sdk.CommandEnsureInstalled}
		covered = slices.Grow(covered, len(snapContracts))
		for _, contract := range snapContracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range snapContracts {
		contract := contract
		It(fmt.Sprintf("runs %s with exact argv and privilege", contract.name), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, contract.req)
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: contract.argv, ElevationRequested: contract.elevated}}))
			if contract.elevated {
				Expect(recorder.Calls("sudo")).To(ContainElement(sdktest.Call{Args: append([]string{"-n", "--", "snap"}, contract.argv...)}))
			} else {
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			}
		})

		It(fmt.Sprintf("propagates native errors from %s", contract.name), func() {
			recorder.Script("snap", contract.argv, sdktest.Response{ExitCode: 42, Stderr: "snap failed\n"})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, contract.req, &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	}

	It("refreshes every installed snap when update has no arguments", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: []string{"refresh"}, ElevationRequested: true}}))
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq("search", nil, "media", "player"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "media", Status: sdk.StatusInstalled},
			{Item: "player", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: []string{"find", "media player"}}}))
	})

	It("rejects an unknown command without invoking snap", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("unknown").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		Expect(recorder.Calls("snap")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, "search"} {
		command := command
		It(fmt.Sprintf("rejects missing arguments for %s without invoking snap", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("snap")).To(BeEmpty())
		})
	}

	It("forwards explicit Snap install options unchanged", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, snapReq(sdk.CommandInstall, map[string]any{"classic": true, "channel": "beta"}, "code"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: []string{"install", "--classic", "--channel=beta", "code"}, ElevationRequested: true}}))
	})

	It("supports dry_run without mutating the system", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "nvim", Packages: []string{"nvim"}, Options: map[string]any{"classic": true}},
				sdk.PackagesItem{ID: "vlc", Packages: []string{"vlc"}},
			).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("snap")).To(BeEmpty())
	})

	It("describes install, uninstall, and upgrade without running snap", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, snapReq(sdk.CommandInstall, map[string]any{"classic": true}, "nvim", "ghostty"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
		Expect(recorder.Calls("snap")).To(BeEmpty())
	})

	It("reports already_installed and installs only missing items in ensure-installed", func() {
		recorder.Script("snap", []string{"list"}, sdktest.Response{Stdout: "Name Version Rev Tracking Publisher Notes\ncore 1 1 latest/stable test -\n"})
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Items(
				sdk.PackagesItem{ID: "core", Packages: []string{"core"}},
				sdk.PackagesItem{ID: "nvim", Packages: []string{"nvim"}, Options: map[string]any{"classic": true}},
			).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		resCore, ok := resp.ResultFor("core")
		Expect(ok).To(BeTrue())
		Expect(resCore.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resNvim, ok := resp.ResultFor("nvim")
		Expect(ok).To(BeTrue())
		Expect(resNvim.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("snap")).To(ContainElement(sdktest.Call{Args: []string{"install", "--classic", "nvim"}, ElevationRequested: true}))
	})

	It("advertises the scope used for every command", func() {
		for _, command := range plugin.Info().Commands {
			privilege := sdk.PluginOperationPrivilege(plugin.Info(), sdk.Request{Command: command.Name})
			Expect(privilege).NotTo(BeNil())
			scope := sdk.ScopeUser
			if command.Name == sdk.CommandEnsureInstalled || command.Name == sdk.CommandInstall || command.Name == sdk.CommandUninstall || command.Name == "update" || command.Name == sdk.CommandUpgrade {
				scope = sdk.ScopeSystem
			}
			Expect(privilege.Scope).To(Equal(scope))
		}
	})

	It("upgrades unattended with exact argv and closed stdin", func() {
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandUpgrade).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("snap")).To(Equal([]sdktest.Call{{Args: []string{"refresh"}, ElevationRequested: true}}))
	})
})
