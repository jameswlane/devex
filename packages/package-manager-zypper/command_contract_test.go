package main_test

import (
	"bytes"
	"context"
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-zypper"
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

func patternItems(pkgs ...string) []sdk.PackagesItem {
	items := make([]sdk.PackagesItem, 0, len(pkgs))
	for _, pkg := range pkgs {
		items = append(items, sdk.PackagesItem{ID: pkg, Packages: []string{pkg}, Options: map[string]any{"type": "pattern"}})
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
	{command: sdk.CommandUpgrade, nativeArgv: []string{"--non-interactive", "update"}, elevated: true},
	{command: sdk.CommandInstall, items: pkgItems("git", "vim"), nativeArgv: []string{"--non-interactive", "install", "--type", "package", "git", "vim"}, elevated: true},
	{command: sdk.CommandUninstall, items: pkgItems("git", "vim"), nativeArgv: []string{"--non-interactive", "remove", "--type", "package", "git", "vim"}, elevated: true},
	{command: sdk.CommandIsInstalled, items: pkgItems("git"), nativeArgv: isInstalledArgv("package", "git")},
	{command: "update", nativeArgv: []string{"--non-interactive", "refresh"}, elevated: true},
	{command: "search", items: pkgItems("web", "server"), nativeArgv: []string{"search", "--search-descriptions", "web server"}},
	{command: sdk.CommandList, nativeArgv: []string{"search", "--installed-only"}},
}

func isInstalledArgv(kind, name string) []string {
	return []string{"--non-interactive", "--quiet", "--no-refresh", "--disable-repositories",
		"search", "--installed-only", "--match-exact", "--type", kind, "--", name}
}

var _ = Describe("ZYPPER command contracts", func() {
	var (
		plugin   *main.ZypperPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "zypper")
		recorder.Script("zypper", []string{"--non-interactive", "--no-refresh", "info", "--type", "pattern", "devel_basis"}, sdktest.Response{Stdout: "Vendor : openSUSE\n"})
		plugin = main.NewZypperPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("zypper")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-zypper"))
		Expect(info.Provides).To(Equal([]string{"zypper"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := append(make([]string, 0, 6+len(contracts)), sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove, sdk.CommandEnsureInstalled)
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range contracts {
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{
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
			recorder.Script("zypper", contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: "zypper failed\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(contract.command, contract.items...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls("zypper")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			expectNoNativeCalls()
		})
	}

	DescribeTable("rejects invalid input without invoking zypper",
		func(req sdk.Request, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without packages", buildReq(sdk.CommandInstall), "no packages specified"),
		Entry("uninstall without packages", buildReq(sdk.CommandUninstall), "no packages specified"),
		Entry("install with an option-like package", buildReq(sdk.CommandInstall, pkgItems("--force")...), "invalid package name"),
		Entry("install with an unsupported type", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "openSUSE", Packages: []string{"openSUSE"}, Options: map[string]any{"type": "product"}}).Build(), "unsupported zypper type"),
		Entry("install with conflicting types", sdktest.NewRequest(sdk.CommandInstall).Settings(main.ZypperSettings{Type: "pattern"}).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}, Options: map[string]any{"type": "package"}}).Build(), "selects one type"),
		Entry("install with an empty option type", sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}, Options: map[string]any{"type": ""}}).Build(), "requires a value"),
		Entry("install with only a type", sdktest.NewRequest(sdk.CommandInstall).Settings(main.ZypperSettings{Type: "pattern"}).Build(), "no packages specified"),
		Entry("install a pattern with a version relation", buildReq(sdk.CommandInstall, patternItems("devel_basis>=1")...), "invalid pattern name"),
		Entry("install a name with whitespace", buildReq(sdk.CommandInstall, pkgItems("git vim")...), "invalid package name"),
		Entry("is-installed without packages", buildReq(sdk.CommandIsInstalled), "no packages specified"),
		Entry("is-installed with a blank version", buildReq(sdk.CommandIsInstalled, pkgItems("git>=")...), "invalid package name"),
		Entry("is-installed of a pattern with a version relation", buildReq(sdk.CommandIsInstalled, patternItems("devel_basis>=1")...), "invalid pattern name"),
		Entry("is-installed with an option-like package", buildReq(sdk.CommandIsInstalled, pkgItems("--details")...), "invalid package name"),
		Entry("uninstall with a blank package", buildReq(sdk.CommandUninstall, pkgItems("")...), "invalid package name"),
		Entry("upgrade with an option-like package", buildReq(sdk.CommandUpgrade, pkgItems("--no-recommends")...), "invalid package name"),
		Entry("search without a term", buildReq("search"), "no search term specified"),
		Entry("search with an option-like term", buildReq("search", pkgItems("--details")...), "must not start with '-'"),
		Entry("update with arguments", buildReq("update", pkgItems("repo-oss")...), "use upgrade to update packages"),
		Entry("list with arguments", buildReq(sdk.CommandList, pkgItems("git")...), "list takes no arguments"),
	)

	It("batches multiple items into one zypper install call with one result per item", func() {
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
		Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{
			Args:               []string{"--non-interactive", "install", "--type", "package", "git", "curl", "jq"},
			ElevationRequested: true,
		}}))
	})

	// tree 2.2.1 on Leap 16.0. zypper itself compares the version.
	DescribeTable("lets zypper compare a version relation", func(spec string, native sdktest.Response, status, ensured sdk.ResultStatus) {
		recorder.Script("zypper", isInstalledArgv("package", spec), native)
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems(spec)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: spec, Status: status}}))

		resp, err = sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems(spec)...))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(ensured))
	},
		Entry("satisfied", "tree>=1.0", sdktest.Response{Stdout: "S  | Name | Type    | Version          | Arch   | Repository\n---+------+---------+------------------+--------+------------------\ni+ | tree | package | 2.2.1-160000.2.2 | x86_64 | (System Packages)\n"}, sdk.StatusInstalled, sdk.StatusAlreadyInstalled),
		Entry("not satisfied", "tree>=9.0", sdktest.Response{ExitCode: 104, Stdout: "No matching items found.\n"}, sdk.StatusNotInstalled, sdk.StatusInstalled),
	)

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("zypper", isInstalledArgv("package", "git"), sdktest.Response{ExitCode: 0})
		recorder.Script("zypper", isInstalledArgv("package", "vim"), sdktest.Response{ExitCode: 104})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("git", "vim")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resVim, ok := resp.ResultFor("vim")
		Expect(ok).To(BeTrue())
		Expect(resVim.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("zypper")).To(ContainElement(sdktest.Call{
			Args:               []string{"--non-interactive", "install", "--type", "package", "vim"},
			ElevationRequested: true,
		}))
	})

	It("honors dry_run without calling zypper", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		expectNoNativeCalls()
	})

	It("describes install and pattern selection without calling zypper", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, patternItems("devel_basis")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(desc.Actions[0].Detail).To(ContainSubstring("pattern devel_basis"))
		expectNoNativeCalls()
	})

	It("upgrades only the named packages when upgrade receives items", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade, pkgItems("git", "vim")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusUpgraded))
		Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{
			Args:               []string{"--non-interactive", "update", "git", "vim"},
			ElevationRequested: true,
		}}))
	})

	DescribeTable("passes the pattern selection to zypper",
		func(req sdk.Request, nativeArgv []string, elevated bool) {
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
			Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{Args: nativeArgv, ElevationRequested: elevated}}))
		},
		Entry("install pattern via item options", buildReq(sdk.CommandInstall, patternItems("devel_basis", "devel_C_C++")...),
			[]string{"--non-interactive", "install", "--type", "pattern", "devel_basis", "devel_C_C++"}, true),
		Entry("install pattern via settings", sdktest.NewRequest(sdk.CommandInstall).Settings(main.ZypperSettings{Type: "pattern"}).Item(sdk.PackagesItem{ID: "devel_basis", Packages: []string{"devel_basis"}}).Build(),
			[]string{"--non-interactive", "install", "--type", "pattern", "devel_basis"}, true),
		Entry("install a versioned package", sdktest.NewRequest(sdk.CommandInstall).Settings(main.ZypperSettings{Type: "package"}).Item(sdk.PackagesItem{ID: "git>=2.40", Packages: []string{"git>=2.40"}}).Build(),
			[]string{"--non-interactive", "install", "--type", "package", "git>=2.40"}, true),
		Entry("uninstall pattern", buildReq(sdk.CommandUninstall, patternItems("devel_basis")...),
			[]string{"--non-interactive", "remove", "--type", "pattern", "devel_basis"}, true),
		Entry("is-installed pattern", buildReq(sdk.CommandIsInstalled, patternItems("devel_basis")...),
			isInstalledArgv("pattern", "devel_basis"), false),
		Entry("repository-status pattern (#893)", buildReq(sdk.CommandRepositoryStatus, patternItems("devel_basis")...),
			[]string{"--non-interactive", "--no-refresh", "info", "--type", "pattern", "devel_basis"}, false),
	)

	Context("is-installed", func() {
		It("queries every name and reports installed/not_installed with exit 0", func() {
			recorder.Script("zypper", isInstalledArgv("package", "vim"), sdktest.Response{ExitCode: 104, Stdout: "No matching items found.\n"})
			recorder.Script("zypper", isInstalledArgv("package", "nano"), sdktest.Response{ExitCode: 104})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "vim", "nano")...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(0))
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "git", Status: sdk.StatusInstalled},
				{Item: "vim", Status: sdk.StatusNotInstalled},
				{Item: "nano", Status: sdk.StatusNotInstalled},
			}))
			Expect(resp.MissingItems()).To(Equal([]string{"vim", "nano"}))
			Expect(recorder.Calls("zypper")).To(HaveLen(3))
		})

		It("reports an absent pattern with exit 0", func() {
			recorder.Script("zypper", isInstalledArgv("pattern", "devel_basis"), sdktest.Response{ExitCode: 104})
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, patternItems("devel_basis")...))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "devel_basis", Status: sdk.StatusNotInstalled}}))
			Expect(resp.MissingItems()).To(Equal([]string{"devel_basis"}))
		})

		It("treats any other failure as a failed query with zypper's diagnostic", func() {
			recorder.Script("zypper", isInstalledArgv("package", "git"), sdktest.Response{ExitCode: 7, Stderr: "System management is locked\n"})
			var stdout, stderr bytes.Buffer
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "vim")...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(7))
			Expect(resp.MissingItems()).To(BeEmpty())
			Expect(resp.Err()).To(MatchError(ContainSubstring("System management is locked")))
			Expect(recorder.Calls("zypper")).To(HaveLen(1))
		})
	})

	DescribeTable("treats zypper's reboot-needed status as success",
		func(command string, items []sdk.PackagesItem, nativeArgv []string) {
			recorder.Script("zypper", nativeArgv, sdktest.Response{ExitCode: 102})
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, items...))
			Expect(err).To(Succeed())
		},
		Entry("install", sdk.CommandInstall, pkgItems("kernel-default"), []string{"--non-interactive", "install", "--type", "package", "kernel-default"}),
		Entry("uninstall", sdk.CommandUninstall, pkgItems("kernel-default"), []string{"--non-interactive", "remove", "--type", "package", "kernel-default"}),
		Entry("upgrade", sdk.CommandUpgrade, nil, []string{"--non-interactive", "update"}),
	)

	It("keeps a missing package or pattern as zypper's not-found error", func() {
		recorder.Script("zypper", []string{"--non-interactive", "install", "--type", "pattern", "nope"}, sdktest.Response{ExitCode: 104, Stderr: "No provider of 'nope' found.\n"})
		var stdout, stderr bytes.Buffer
		_, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandInstall, patternItems("nope")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(104))
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("web", "server")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("zypper")).To(Equal([]sdktest.Call{{Args: []string{"search", "--search-descriptions", "web server"}}}))
	})

	It("rejects offline update without invoking zypper, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).To(Succeed())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "zypper", Status: sdk.StatusPlanned}}))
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
})

var _ = DescribeTable("Rejecting direct RPMs", func(command, source string) {
	recorder := sdktest.NewRecorder(GinkgoT(), "zypper")
	_, err := sdktest.RunProvider(context.Background(), main.NewZypperPlugin(), buildReq(command, pkgItems(source)...))
	Expect(err).To(MatchError(ContainSubstring("rpm plugin")))
	Expect(recorder.Calls("sudo")).To(BeEmpty())
	Expect(recorder.Calls("zypper")).To(BeEmpty())
}, Entry("install", sdk.CommandInstall, "tool.rpm"), Entry("upgrade", sdk.CommandUpgrade, "https://vendor.test/tool.rpm"))
