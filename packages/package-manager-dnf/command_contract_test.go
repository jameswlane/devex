package main_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-dnf"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

func dnfReq(command string, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return b.Build()
}

type operationContract struct {
	command    string
	args       []string
	currentArg []string
	nativeArgv []string
	elevated   bool
	pending    string
	queries    []string
}

func installedQuery(spec string) []string {
	return []string{"repoquery", "--installed", "--quiet", "--cacheonly", spec}
}

func installedQueryCall(spec string) sdktest.Call {
	return sdktest.Call{Args: installedQuery(spec)}
}

func providesQuery(spec string) []string {
	return []string{"repoquery", "--installed", "--quiet", "--cacheonly", "--whatprovides", spec}
}

func unmatchedCalls(spec string) []sdktest.Call {
	return []sdktest.Call{installedQueryCall(spec), {Args: providesQuery(spec)}}
}

func scriptInstalled(recorder *sdktest.Recorder, specs ...string) {
	for _, spec := range specs {
		recorder.Script("dnf", installedQuery(spec), sdktest.Response{Stdout: spec + "-0:1.0-1.fc42.x86_64\n"})
	}
}

func expectedCalls(contract operationContract, native []string) []sdktest.Call {
	calls := make([]sdktest.Call, 0, len(contract.queries)+1)
	for _, spec := range contract.queries {
		calls = append(calls, installedQueryCall(spec))
	}
	return append(calls, sdktest.Call{Args: native, ElevationRequested: contract.elevated})
}

var dnfContracts = []operationContract{
	{command: sdk.CommandUpgrade, currentArg: []string{"upgrade", "--assumeyes"}, nativeArgv: []string{"upgrade", "--assumeyes"}, elevated: true},
	{
		command:    sdk.CommandInstall,
		args:       []string{"git", "vim"},
		currentArg: []string{"install", "--assumeyes", "git", "vim"},
		nativeArgv: []string{"install", "--assumeyes", "git", "vim"},
		elevated:   true,
	},
	{
		command:    sdk.CommandUninstall,
		args:       []string{"git", "vim"},
		currentArg: []string{"remove", "--assumeyes", "git", "vim"},
		nativeArgv: []string{"remove", "--assumeyes", "git", "vim"},
		elevated:   true,
		queries:    []string{"git", "vim"},
	},
	{
		command:    "update",
		currentArg: []string{"makecache", "--assumeyes"},
		nativeArgv: []string{"makecache", "--assumeyes"},
		elevated:   true,
	},
	{
		command:    "search",
		args:       []string{"web", "server"},
		currentArg: []string{"search", "web", "server"},
		nativeArgv: []string{"search", "web", "server"},
	},
	{
		command:    sdk.CommandList,
		currentArg: []string{"list", "--installed"},
		nativeArgv: []string{"list", "--installed"},
	},
}

var _ = Describe("DNF command contracts", func() {
	var (
		plugin   *main.DnfPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		plugin = main.NewDnfPlugin()
	})

	It("exposes protocol v2 manifest fields and has a contract for every advertised command", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"dnf"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		advertised := make([]string, 0, len(info.Commands))
		for _, command := range info.Commands {
			advertised = append(advertised, command.Name)
		}
		covered := []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove, sdk.CommandEnsureInstalled, sdk.CommandIsInstalled, "add-repository", "enable-repository", "enable-copr", "import-key"}
		covered = slices.Grow(covered, len(dnfContracts))
		for _, contract := range dnfContracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(advertised))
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
		req := dnfReq(command, "git")
		req.Options.DryRun = dryRun
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	},
		Entry("update", "update", "update takes no arguments; it refreshes repository metadata, use upgrade to update packages", false),
		Entry("update dry run", "update", "update takes no arguments; it refreshes repository metadata, use upgrade to update packages", true),
		Entry("list", sdk.CommandList, "list takes no arguments", false),
		Entry("list dry run", sdk.CommandList, "list takes no arguments", true),
	)

	It("rejects names when describing update", func(ctx SpecContext) {
		req := dnfReq("update", "git")
		_, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("update takes no arguments; it refreshes repository metadata, use upgrade to update packages")))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	})

	It("describes update without names", func(ctx SpecContext) {
		desc, err := sdktest.DescribeProvider(ctx, plugin, sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(ConsistOf(HaveField("Kind", sdk.ActionRepository)))
	})

	It("supports dry_run and describe without invoking dnf", func() {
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
		Expect(recorder.Calls("dnf")).To(BeEmpty())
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
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"install", "--assumeyes", "ripgrep"}, ElevationRequested: true}}))
	})

	for _, contract := range dnfContracts {
		contract := contract
		It(fmt.Sprintf("routes %s with its current argv and elevation behavior", contract.command), func() {
			scriptInstalled(recorder, contract.queries...)
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(contract.command, contract.args...))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("dnf")).To(Equal(expectedCalls(contract, contract.currentArg)))
		})

		It(fmt.Sprintf("propagates native errors from %s", contract.command), func() {
			scriptInstalled(recorder, contract.queries...)
			recorder.Script("dnf", contract.currentArg, sdktest.Response{
				ExitCode: 42,
				Stderr:   "dnf failed\n",
			})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, dnfReq(contract.command, contract.args...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})

		assertNativeArgv := func() {
			scriptInstalled(recorder, contract.queries...)
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(contract.command, contract.args...))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("dnf")).To(Equal(expectedCalls(contract, contract.nativeArgv)))
		}
		if contract.pending == "" {
			It(fmt.Sprintf("uses the required native argv for %s", contract.command), assertNativeArgv)
		} else {
			PIt(fmt.Sprintf("uses the required native argv for %s: %s", contract.command, contract.pending), assertNativeArgv)
		}
	}

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("unknown").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	})

	Describe("uninstall", func() {
		removal := sdktest.Call{Args: []string{"remove", "--assumeyes", "git", "vim"}, ElevationRequested: true}

		for _, unattendedEnv := range []string{"DEVEX_UNATTENDED", "CI"} {
			It(fmt.Sprintf("uses the exact unattended removal argv with %s", unattendedEnv), func() {
				GinkgoT().Setenv(unattendedEnv, "true")
				sdktest.CloseStdin(GinkgoT())
				scriptInstalled(recorder, "git", "vim")
				_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "git", "vim"))
				Expect(err).NotTo(HaveOccurred())
				Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
					installedQueryCall("git"), installedQueryCall("vim"), removal,
				}))
			})
		}

		It("queries every specification without elevation before the elevated transaction", func() {
			scriptInstalled(recorder, "git", "vim")
			resp, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "git", "vim"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(HaveLen(2))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
				installedQueryCall("git"), installedQueryCall("vim"), removal,
			}))
			Expect(recorder.Calls("rpm")).To(BeEmpty())
		})

		It("accepts a glob that matches installed packages", func() {
			recorder.Script("dnf", installedQuery("kernel*"), sdktest.Response{
				Stdout: "kernel-0:6.11.4-301.fc42.x86_64\nkernel-core-0:6.11.4-301.fc42.x86_64\n",
			})
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "kernel*"))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{
				installedQueryCall("kernel*"),
				{Args: []string{"remove", "--assumeyes", "kernel*"}, ElevationRequested: true},
			}))
		})

		It("accepts a specification that only an installed package provides", func() {
			recorder.Script("dnf", providesQuery("/usr/bin/vim"), sdktest.Response{
				Stdout: "vim-enhanced-2:9.1.0-1.fc42.x86_64\n",
			})
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "/usr/bin/vim"))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("dnf")).To(Equal(append(unmatchedCalls("/usr/bin/vim"),
				sdktest.Call{Args: []string{"remove", "--assumeyes", "/usr/bin/vim"}, ElevationRequested: true},
			)))
		})

		DescribeTable("rejects a specification that matches nothing, stopping at the first miss",
			func(packages []string, queried []string) {
				scriptInstalled(recorder, "git")
				_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, packages...))
				Expect(err).To(MatchError(ContainSubstring(`cannot remove package "missing": no installed package matches`)))
				calls := make([]sdktest.Call, 0, len(queried)+1)
				for _, spec := range queried {
					if spec == "missing" {
						calls = append(calls, unmatchedCalls(spec)...)
					} else {
						calls = append(calls, installedQueryCall(spec))
					}
				}
				Expect(recorder.Calls("dnf")).To(Equal(calls))
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			},
			Entry("only a missing package", []string{"missing"}, []string{"missing"}),
			Entry("missing after an installed package", []string{"git", "missing"}, []string{"git", "missing"}),
			Entry("missing before an installed package", []string{"missing", "git"}, []string{"missing"}),
			Entry("missing between installed packages", []string{"git", "missing", "git"}, []string{"git", "missing"}),
		)

		It("rejects option-like specifications without querying DNF", func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "--all"))
			Expect(err).To(MatchError(ContainSubstring("must not start with '-'")))
			Expect(recorder.Calls("dnf")).To(BeEmpty())
		})

		It("reports query failures with native stderr and keeps the exit status", func() {
			recorder.Script("dnf", installedQuery("git"), sdktest.Response{
				ExitCode: 2, Stderr: "Error: rpmdb open failed\n",
			})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(2))
			Expect(resp.Err()).To(MatchError(ContainSubstring(`cannot remove package "git": installed-package query failed: Error: rpmdb open failed: exit status 2`)))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{installedQueryCall("git")}))
		})

		It("returns a native DNF failure exit code unchanged", func() {
			scriptInstalled(recorder, "git")
			recorder.Script("dnf", []string{"remove", "--assumeyes", "git"}, sdktest.Response{
				ExitCode: 42, Stderr: "transaction failed\n",
			})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, dnfReq(sdk.CommandUninstall, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	})

	DescribeTable("preserves human-readable installed package output",
		func(output string) {
			recorder.Script("dnf", []string{"list", "--installed"}, sdktest.Response{Stdout: output})
			captured := sdktest.CaptureStdout(GinkgoT(), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandList).Build())
				Expect(err).NotTo(HaveOccurred())
			})
			Expect(captured).To(Equal(output))
			Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{
				Args: []string{"list", "--installed"},
			}}))
		},
		Entry("an installed package listing", "Installed Packages\ngit.x86_64 2.49.0-1.fc42 @updates\n"),
		Entry("an empty listing", ""),
	)

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, dnfReq("search", "web", "server"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"search", "web", "server"}}}))
	})

	It("rejects offline update without invoking DNF, while dry-run still plans", func() {
		dryResp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{DryRun: true, Offline: true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(dryResp.Results).To(Equal([]sdk.Result{{Item: "dnf", Status: sdk.StatusPlanned}}))
		Expect(recorder.Calls("dnf")).To(BeEmpty())

		_, err = sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("update").Options(sdk.RequestOptions{Offline: true}).Build())
		Expect(err).To(MatchError("update needs the network; run it without --offline"))
		Expect(recorder.Calls("dnf")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandEnsureInstalled, sdk.CommandInstall, sdk.CommandUninstall, "search"} {
		command := command
		It(fmt.Sprintf("rejects missing arguments for %s without invoking DNF", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("dnf")).To(BeEmpty())
			Expect(recorder.Calls("rpm")).To(BeEmpty())
		})
	}
})
