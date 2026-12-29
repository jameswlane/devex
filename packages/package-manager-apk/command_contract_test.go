package main_test

import (
	"bytes"
	"context"
	"fmt"

	main "github.com/jameswlane/devex/packages/package-manager-apk"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type operationContract struct {
	command string
	items   []sdk.PackagesItem
	calls   []sdktest.Call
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
	{sdk.CommandInstall, pkgItems("git", "vim"), []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}, {Args: []string{"--no-interactive", "add", "--no-cache", "git", "vim"}, ElevationRequested: true}}},
	{sdk.CommandUninstall, pkgItems("git", "vim"), []sdktest.Call{{Args: []string{"--no-interactive", "del", "git", "vim"}, ElevationRequested: true}}},
	{"update", nil, []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}}},
	{sdk.CommandUpgrade, nil, []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}, {Args: []string{"--no-interactive", "upgrade"}, ElevationRequested: true}}},
	{"search", pkgItems("web", "server"), []sdktest.Call{{Args: []string{"search", "web server"}}}},
	{sdk.CommandList, nil, []sdktest.Call{{Args: []string{"list", "--installed"}}}},
	{"info", pkgItems("git", "vim"), []sdktest.Call{{Args: []string{"info", "git"}}, {Args: []string{"info", "vim"}}}},
}

var _ = Describe("APK command contracts", func() {
	var plugin *main.APKPlugin
	var recorder *sdktest.Recorder
	BeforeEach(func() { recorder = sdktest.NewRecorder(GinkgoT(), "apk"); plugin = main.NewAPKPlugin() })

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-apk"))
		Expect(info.Provides).To(Equal([]string{"apk"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a handler contract for every advertised command", func() {
		covered := []string{sdk.CommandDependents, sdk.CommandEnsureInstalled, sdk.CommandIsInstalled}
		for _, c := range contracts {
			covered = append(covered, c.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, c := range contracts {
		It(fmt.Sprintf("routes %s with exact argv and privilege scope", c.command), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(c.command, c.items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("apk")).To(Equal(c.calls))
			if len(c.items) > 0 && c.command != "search" {
				Expect(resp.Results).To(HaveLen(len(c.items)))
			}
		})
		It(fmt.Sprintf("records native failure behavior for %s", c.command), func() {
			recorder.Script("apk", c.calls[len(c.calls)-1].Args, sdktest.Response{ExitCode: 42, Stderr: "apk failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(c.command, c.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			if c.command == "info" {
				Expect(resp.Err()).To(MatchError(ContainSubstring("failed to get info for vim: exit status 42")))
			} else {
				Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			}
			Expect(recorder.Calls("apk")).To(Equal(c.calls))
		})
	}

	It("batches multiple items into a single apk add call with one result per item", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "tools", Packages: []string{"curl", "jq"}},
			).Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Item).To(Equal("git"))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Item).To(Equal("tools"))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusInstalled))
		Expect(resp.Results[1].Changes).To(HaveLen(2))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{
			{Args: []string{"update"}, ElevationRequested: true},
			{Args: []string{"--no-interactive", "add", "--no-cache", "git", "curl", "jq"}, ElevationRequested: true},
		}))
	})

	It("reports installed and not_installed per item with exit 0 for is-installed", func() {
		recorder.Script("apk", []string{"info", "-e", "git"}, sdktest.Response{ExitCode: 0})
		recorder.Script("apk", []string{"info", "-e", "missing"}, sdktest.Response{ExitCode: 1})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "missing")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "git", Status: sdk.StatusInstalled},
			{Item: "missing", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"missing"}))
	})

	It("preserves query failures in is-installed rather than reporting absence", func() {
		recorder.Script("apk", []string{"info", "-e", "git"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.MissingItems()).To(BeEmpty())
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("apk", []string{"info", "-e", "git"}, sdktest.Response{ExitCode: 0})
		recorder.Script("apk", []string{"info", "-e", "ripgrep"}, sdktest.Response{ExitCode: 1})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("git", "ripgrep")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resRG, ok := resp.ResultFor("ripgrep")
		Expect(ok).To(BeTrue())
		Expect(resRG.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("apk")).To(ContainElement(sdktest.Call{Args: []string{"--no-interactive", "add", "--no-cache", "ripgrep"}, ElevationRequested: true}))
	})

	It("honors dry_run without mutating the system", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	})

	It("describes install and uninstall without calling apk", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Target).To(Equal("git"))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	})

	It("propagates info failures with the native exit status", func() {
		recorder.Script("apk", []string{"info", "git"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to get info for git: exit status 42")))
	})
	It("propagates a later info failure after earlier packages succeed", func() {
		recorder.Script("apk", []string{"info", "vim"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("git", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to get info for vim: exit status 42")))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"info", "git"}}, {Args: []string{"info", "vim"}}}))
	})
	It("still queries later packages after an earlier info failure and reports it", func() {
		recorder.Script("apk", []string{"info", "git"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("git", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to get info for git: exit status 42")))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"info", "git"}}, {Args: []string{"info", "vim"}}}))
	})
	It("reports every failed package when multiple info queries fail", func() {
		recorder.Script("apk", []string{"info", "git"}, sdktest.Response{ExitCode: 42})
		recorder.Script("apk", []string{"info", "vim"}, sdktest.Response{ExitCode: 7})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("git", "curl", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.Err()).To(MatchError(And(
			ContainSubstring("failed to get info for git: exit status 42"),
			ContainSubstring("failed to get info for vim: exit status 7"),
		)))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"info", "git"}}, {Args: []string{"info", "curl"}}, {Args: []string{"info", "vim"}}}))
	})

	It("stops upgrade when repository refresh fails", func() {
		recorder.Script("apk", []string{"update"}, sdktest.Response{ExitCode: 42})
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade))
		Expect(err).To(MatchError(ContainSubstring("failed to update repositories: exit status 42")))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}}))
	})
	It("recovers from a failed refresh when apk add --no-cache succeeds (documented warning-only policy)", func() {
		recorder.Script("apk", []string{"update"}, sdktest.Response{ExitCode: 42})
		recorder.Script("apk", contracts[0].calls[1].Args, sdktest.Response{Stdout: "OK: git vim installed\n"})
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git", "vim")...))
			Expect(err).To(Succeed())
		})
		Expect(output).To(ContainSubstring("Warning: failed to update repositories (continuing; apk add --no-cache refreshes indexes itself): exit status 42\n"))
		Expect(output).To(ContainSubstring("OK: git vim installed\n"))
		Expect(recorder.Calls("apk")).To(Equal(contracts[0].calls))
	})
	It("returns the unrecovered add failure after a failed refresh", func() {
		recorder.Script("apk", []string{"update"}, sdktest.Response{ExitCode: 42})
		recorder.Script("apk", contracts[0].calls[1].Args, sdktest.Response{ExitCode: 7})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(7))
		Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 7")))
		Expect(recorder.Calls("apk")).To(Equal(contracts[0].calls))
	})
	It("forwards explicit installed and available list filters", func() {
		req := sdktest.NewRequest(sdk.CommandList).Settings(main.APKSettings{Available: true}).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(Succeed())
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"list", "--available"}}}))
	})
	It("rejects unknown commands without native calls", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("unknown"))
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	})
	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("web", "server")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"search", "web server"}}}))
	})

	It("returns one result per item for list with operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandList, pkgItems("git", "vim")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "git", Status: sdk.StatusInstalled},
			{Item: "vim", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{{Args: []string{"list", "git", "vim"}}}))
	})

	It("skips apk update and uses --no-network without --no-cache for offline install", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			Settings(main.APKSettings{Virtual: "dev-tools"}).
			Options(sdk.RequestOptions{Offline: true}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(Succeed())
		Expect(resp.Results).To(HaveLen(2))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{
			{Args: []string{"--no-interactive", "--no-network", "add", "--virtual", "dev-tools", "git", "vim"}, ElevationRequested: true},
		}))
	})

	It("skips apk update and uses --no-network for offline upgrade", func() {
		req := sdktest.NewRequest(sdk.CommandUpgrade).
			Settings(main.APKSettings{Available: true}).
			Options(sdk.RequestOptions{Offline: true}).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "apk", Status: sdk.StatusUpgraded}}))
		Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{
			{Args: []string{"--no-interactive", "--no-network", "upgrade", "--available"}, ElevationRequested: true},
		}))
	})

	const updateArgsError = "update takes no arguments; it refreshes every repository index, use upgrade to upgrade packages"
	DescribeTable("rejects package names on update", func(dryRun bool) {
		req := sdktest.NewRequest("update").Item(sdk.PackagesItem{ID: "git"}).DryRun(dryRun).Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError(HaveSuffix(updateArgsError)))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	},
		Entry("during execution", false),
		Entry("during a dry run", true),
	)

	It("rejects package names on update in describe", func() {
		_, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq("update", pkgItems("git")...))
		Expect(err).To(MatchError(HaveSuffix(updateArgsError)))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	})

	It("rejects offline update without running apk, while dry-run still plans", func() {
		dryReq := sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build()
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, dryReq)
		Expect(err).To(Succeed())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "apk", Status: sdk.StatusPlanned}}))
		Expect(recorder.Calls("apk")).To(BeEmpty())

		req := sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build()
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(MatchError("update needs the network; run it without --offline"))
		Expect(recorder.Calls("apk")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandIsInstalled, "search", "info"} {
		It("rejects missing arguments for "+command, func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("apk")).To(BeEmpty())
		})
	}
})
