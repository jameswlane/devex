package main_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-yum"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func yumReq(command string, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return b.Build()
}

type operationContract struct {
	command    string
	args       []string
	nativeArgv []string
	elevated   bool
	probes     [][]string
}

var contracts = []operationContract{
	{command: sdk.CommandUpgrade, nativeArgv: []string{"upgrade", "--assumeyes"}, elevated: true},
	{command: sdk.CommandInstall, args: []string{"git", "vim"}, nativeArgv: []string{"install", "--assumeyes", "git", "vim"}, elevated: true},
	{command: sdk.CommandUninstall, args: []string{"git", "vim"}, nativeArgv: []string{"remove", "--assumeyes", "git", "vim"}, elevated: true},
	{command: "update", nativeArgv: []string{"makecache", "--assumeyes"}, elevated: true},
	{command: "search", args: []string{"web", "server"}, nativeArgv: []string{"search", "web", "server"}},
	{command: sdk.CommandList, nativeArgv: []string{"list", "--installed"}, probes: [][]string{{"--version"}}},
}

var _ = Describe("YUM command contracts", func() {
	var (
		plugin   *main.YumPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "yum", "dnf", "rpm", "yum-config-manager")
		plugin = main.NewYumPlugin()
	})

	removeFake := func(command string) {
		GinkgoHelper()
		path, err := exec.LookPath(command)
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(path)).To(Succeed())
	}

	expectOnlyBackend := func(backend string, contract operationContract) {
		GinkgoHelper()
		other := "dnf"
		if backend == "dnf" {
			other = "yum"
		}
		expected := make([]sdktest.Call, 0, len(contract.probes)+1)
		for _, probe := range contract.probes {
			expected = append(expected, sdktest.Call{Args: probe})
		}
		expected = append(expected, sdktest.Call{Args: contract.nativeArgv, ElevationRequested: contract.elevated})
		Expect(recorder.Calls(backend)).To(Equal(expected))
		Expect(recorder.Calls(other)).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields and has a contract for every advertised command", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"yum"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		covered := []string{sdk.CommandRepositoryStatus, sdk.CommandEnsureInstalled, sdk.CommandIsInstalled, "add-repository"}
		covered = slices.Grow(covered, len(contracts))
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(info)))
	})

	It("refuses requests with a mismatched api_version", func() {
		req := sdktest.NewRequest(sdk.CommandIsInstalled).
			APIVersion(sdk.APIVersion + 1).
			Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).
			Build()
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("API version"))
	})

	It("returns a schema response for the built-in schema command", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandSchema).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).NotTo(BeEmpty())
	})

	DescribeTable("rejects names before running a system-wide command", func(ctx SpecContext, command, message string, dryRun bool) {
		req := yumReq(command, "git")
		req.Options.DryRun = dryRun
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(recorder.Calls("yum")).To(BeEmpty())
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	},
		Entry("update", "update", "update takes no arguments; it refreshes repository metadata, use upgrade to update packages", false),
		Entry("update dry run", "update", "update takes no arguments; it refreshes repository metadata, use upgrade to update packages", true),
		Entry("list", sdk.CommandList, "list takes no arguments", false),
		Entry("list dry run", sdk.CommandList, "list takes no arguments", true),
	)

	It("rejects names when describing update", func(ctx SpecContext) {
		req := yumReq("update", "git")
		_, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("update takes no arguments; it refreshes repository metadata, use upgrade to update packages")))
		Expect(recorder.Calls("yum")).To(BeEmpty())
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	})

	It("describes update without names", func(ctx SpecContext) {
		desc, err := sdktest.DescribeProvider(ctx, plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(ConsistOf(HaveField("Kind", sdk.ActionRepository)))
	})

	It("supports dry_run and describe without invoking yum", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}},
			).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	It("reports already_installed and installs only missing items in ensure-installed", func() {
		recorder.Script("rpm", []string{"-q", "--", "ripgrep"}, sdktest.Response{ExitCode: 1})
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Items(
				sdk.PackagesItem{ID: "git", Packages: []string{"git"}},
				sdk.PackagesItem{ID: "ripgrep", Packages: []string{"ripgrep"}},
			).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resRG, ok := resp.ResultFor("ripgrep")
		Expect(ok).To(BeTrue())
		Expect(resRG.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"install", "--assumeyes", "ripgrep"}, ElevationRequested: true}}))
	})

	for _, contract := range contracts {
		contract := contract
		It(fmt.Sprintf("uses real yum with exact argv and elevation for %s", contract.command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(contract.command, contract.args...))
			Expect(err).NotTo(HaveOccurred())
			expectOnlyBackend("yum", contract)
		})

		It(fmt.Sprintf("uses dnf as the yum-compatible alias for %s when yum is absent", contract.command), func() {
			removeFake("yum")
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(contract.command, contract.args...))
			Expect(err).NotTo(HaveOccurred())
			expectOnlyBackend("dnf", contract)
		})

		It(fmt.Sprintf("propagates native stderr and exit status from %s", contract.command), func() {
			recorder.Script("yum", contract.nativeArgv, sdktest.Response{ExitCode: 42, Stderr: "yum failed\n"})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, yumReq(contract.command, contract.args...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	}

	It("preserves native errors from the dnf alias", func() {
		removeFake("yum")
		recorder.Script("dnf", []string{"install", "--assumeyes", "git"}, sdktest.Response{ExitCode: 23, Stderr: "dnf failed\n"})
		var stdout, stderr bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, yumReq(sdk.CommandInstall, "git"), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(23))
	})

	It("returns a precise support error when neither backend exists", func() {
		removeFake("yum")
		removeFake("dnf")
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandInstall, "git"))
		Expect(err).To(MatchError(ContainSubstring("no yum or dnf executable found on PATH; package-manager-yum supports RHEL/CentOS 7 with yum and RHEL 8+, Rocky Linux, and AlmaLinux with yum or the dnf-compatible alias")))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("resolves the backend again for each execution", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		removeFake("yum")
		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"makecache", "--assumeyes"}, ElevationRequested: true}}))
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: []string{"list", "--installed"}}}))
	})

	It("uses the YUM 3 list syntax on legacy yum", func() {
		recorder.Script("yum", []string{"--version"}, sdktest.Response{Stdout: "3.4.3\n  Installed: rpm-4.11.3\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: []string{"list", "installed"}}}))
	})

	It("uses the DNF list syntax when yum is the DNF5 alias", func() {
		recorder.Script("yum", []string{"--version"}, sdktest.Response{Stdout: "dnf5 version 5.2.6.2\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}, {Args: []string{"list", "--installed"}}}))
	})

	It("refuses to remove a package that matches nothing installed", func() {
		recorder.Script("rpm", []string{"-q", "--", "ghost"}, sdktest.Response{ExitCode: 1})
		recorder.Script("rpm", []string{"-q", "--whatprovides", "--", "ghost"}, sdktest.Response{ExitCode: 1})
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandUninstall, "git", "ghost"))
		Expect(err).To(MatchError(ContainSubstring(`cannot remove package "ghost": no installed package matches`)))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	It("reports RPM database failures instead of treating them as missing packages", func() {
		recorder.Script("rpm", []string{"-q", "--", "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: rpmdb: BDB0113 Thread died\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandUninstall, "git"))
		Expect(err).To(MatchError(ContainSubstring(`cannot remove package "git": RPM query failed: error: rpmdb: BDB0113 Thread died`)))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	DescribeTable("removes packages matched by a glob, as YUM does",
		func(spec string) {
			recorder.Script("rpm", []string{"-qa", "--queryformat", "%{EPOCH} %{NAME} %{VERSION} %{RELEASE} %{ARCH}\\n"},
				sdktest.Response{Stdout: "(none) tig 2.5.8 1.el9 x86_64\n2 gitx 2.43.0 1.el9 x86_64\n"})
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandUninstall, spec))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"remove", "--assumeyes", spec}, ElevationRequested: true}}))
		},
		Entry("star", "git*"),
		Entry("question mark", "git?"),
		Entry("bracket", "git[xy]"),
		Entry("name and arch", "gitx.x86_*"),
		Entry("full NEVRA", "gitx-2.43.0-1.el9.*"),
		Entry("negated class", "git[!a]*"),
		Entry("name and version", "gitx-2.43.?"),
		Entry("epoch before the name", "2:gitx-2.43.0-*"),
		Entry("epoch after the name", "gitx-2:2.43.0-1.el9.x86_*"),
		Entry("zero epoch when none is set", "0:tig-2.5.*"),
	)

	It("refuses a name glob that matches nothing installed", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandUninstall, "ghost*"))
		Expect(err).To(MatchError(ContainSubstring(`cannot remove package "ghost*": no installed package matches`)))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	It("keeps RPM stderr when an is-installed query fails", func() {
		recorder.Script("rpm", []string{"-q", "--", "git"}, sdktest.Response{ExitCode: 1, Stderr: "error: rpmdb open failed\n"})
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandIsInstalled, "git"))
		Expect(err).To(MatchError(ContainSubstring(`RPM query failed for "git": error: rpmdb open failed: exit status 1`)))
	})

	It("removes a package matched by a provided capability", func() {
		recorder.Script("rpm", []string{"-q", "--", "editor"}, sdktest.Response{ExitCode: 1})
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandUninstall, "editor"))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"remove", "--assumeyes", "editor"}, ElevationRequested: true}}))
	})

	It("explains how to get yum-config-manager when it is missing", func() {
		removeFake("yum-config-manager")
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq("add-repository", "https://example.com/x.repo"))
		Expect(err).To(MatchError(ContainSubstring("install yum-utils")))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, yumReq("search", "web", "server"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("yum")).To(Equal([]sdktest.Call{{Args: []string{"search", "web", "server"}}}))
	})

	It("rejects offline update without invoking a backend, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "yum", Status: sdk.StatusPlanned}}))
		Expect(recorder.Calls("yum")).To(BeEmpty())
		Expect(recorder.Calls("dnf")).To(BeEmpty())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build())
		Expect(err).To(MatchError("update needs the network; run it without --offline"))
		Expect(recorder.Calls("yum")).To(BeEmpty())
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	})

	DescribeTable("rejects invalid input without invoking a backend",
		func(command string, args []string, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(command, args...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("yum")).To(BeEmpty())
			Expect(recorder.Calls("dnf")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("install without packages", sdk.CommandInstall, nil, "no packages specified"),
		Entry("uninstall without packages", sdk.CommandUninstall, nil, "no packages specified"),
		Entry("search without a term", "search", nil, "no search term specified"),
		Entry("unknown command", "unknown", nil, "unknown command"),
	)
})
