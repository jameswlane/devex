package main_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-pacman"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

type operationContract struct {
	command    string
	items      []sdk.PackagesItem
	nativeArgv []string
	elevated   bool
	stdout     string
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

var pacmanContracts = []operationContract{
	{
		command:    sdk.CommandInstall,
		items:      pkgItems("git", "vim"),
		nativeArgv: []string{"-S", "--needed", "--noconfirm", "git", "vim"},
		elevated:   true,
	},
	{
		command:    sdk.CommandUninstall,
		items:      pkgItems("git", "vim"),
		nativeArgv: []string{"-R", "--noconfirm", "git", "vim"},
		elevated:   true,
	},
	{
		command:    sdk.CommandUpgrade,
		nativeArgv: []string{"-Syu", "--noconfirm"},
		elevated:   true,
	},
	{
		command:    "update",
		nativeArgv: []string{"-Syu", "--noconfirm"},
		elevated:   true,
	},
	{
		command:    "search",
		items:      pkgItems("web", "server"),
		nativeArgv: []string{"-Ss", "web server"},
	},
	{
		command:    sdk.CommandList,
		nativeArgv: []string{"-Q"},
	},
	{
		command:    sdk.CommandIsInstalled,
		items:      pkgItems("git", "vim"),
		nativeArgv: []string{"-Qq"},
		stdout:     "git\nvim\n",
	},
}

var _ = Describe("Pacman command contracts", func() {
	var (
		plugin   *main.PacmanPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "pacman")
		plugin = main.NewPacmanPlugin()
	})

	It("exposes protocol v2 manifest fields", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Name).To(Equal("package-manager-pacman"))
		Expect(info.Provides).To(Equal([]string{"pacman"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())
	})

	It("has a contract for every advertised command", func() {
		covered := []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove, sdk.CommandEnsureInstalled}
		for _, contract := range pacmanContracts {
			covered = append(covered, contract.command)
		}
		Expect(covered).To(ConsistOf(sdktest.CommandNames(plugin.Info())))
	})

	for _, contract := range pacmanContracts {
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			if contract.stdout != "" {
				recorder.Script("pacman", contract.nativeArgv, sdktest.Response{Stdout: contract.stdout})
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(contract.command, contract.items...))
			Expect(err).To(Succeed())
			Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{
				Args:               contract.nativeArgv,
				ElevationRequested: contract.elevated,
			}}))
			if !contract.elevated {
				Expect(recorder.Calls("sudo")).To(BeEmpty())
			}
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

		It(fmt.Sprintf("preserves native exit status and stderr from %s", contract.command), func() {
			recorder.Script("pacman", contract.nativeArgv, sdktest.Response{
				ExitCode: 42,
				Stderr:   "pacman database failure\n",
			})
			_, err := plugin.ExecuteRequest(context.Background(), buildReq(contract.command, contract.items...), nil)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("pacman database failure"))
			Expect(sdk.ExitStatus(err)).To(Equal(42))
			var native *exec.ExitError
			Expect(errors.As(err, &native)).To(BeTrue())
			Expect(native.ExitCode()).To(Equal(42))
			Expect(recorder.Calls("pacman")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s or authorize it after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.ExecuteRequest(ctx, buildReq(contract.command, contract.items...), nil)
			Expect(err).To(MatchError(context.Canceled))
			Expect(recorder.Calls("pacman")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	}

	It("batches multiple items into a single pacman install call with one result per item", func() {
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
		Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{
			Args:               []string{"-S", "--needed", "--noconfirm", "git", "curl", "jq"},
			ElevationRequested: true,
		}}))
	})

	It("reports installed and not_installed per item with exit 0 from a mixed query", func() {
		recorder.Script("pacman", []string{"-Qq"}, sdktest.Response{Stdout: "git\nvim-runtime\n"})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(0))
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "git", Status: sdk.StatusInstalled},
			{Item: "vim", Status: sdk.StatusNotInstalled},
		}))
		Expect(resp.MissingItems()).To(Equal([]string{"vim"}))
		Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{Args: []string{"-Qq"}}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("installs only missing items in ensure-installed", func() {
		recorder.Script("pacman", []string{"-Qq"}, sdktest.Response{Stdout: "git\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandEnsureInstalled, pkgItems("git", "vim")...))
		Expect(err).NotTo(HaveOccurred())
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusAlreadyInstalled))
		resVim, ok := resp.ResultFor("vim")
		Expect(ok).To(BeTrue())
		Expect(resVim.Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("pacman")).To(ContainElement(sdktest.Call{
			Args:               []string{"-S", "--needed", "--noconfirm", "vim"},
			ElevationRequested: true,
		}))
	})

	It("honors dry_run without running pacman", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).
			Items(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}, sdk.PackagesItem{ID: "vim", Packages: []string{"vim"}}).
			DryRun(true).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("pacman")).To(BeEmpty())
	})

	It("describes install and uninstall without running pacman", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, buildReq(sdk.CommandInstall, pkgItems("git")...))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		Expect(recorder.Calls("pacman")).To(BeEmpty())
	})

	It("treats a local database failure with exit status one as a failed query, not absence", func() {
		recorder.Script("pacman", []string{"-Qq"}, sdktest.Response{
			Stderr:   "error: could not open local database\n",
			ExitCode: 1,
		})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq(sdk.CommandIsInstalled, pkgItems("git")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(1))
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(resp.Err()).To(MatchError(ContainSubstring("could not open local database")))
	})

	It("keeps the stderr tail without retaining unbounded native output", func() {
		recorder.Script("pacman", []string{"-Q"}, sdktest.Response{
			Stderr:   "discarded prefix" + strings.Repeat("x", 8192) + "\nlast diagnostic\n",
			ExitCode: 7,
		})
		_, err := plugin.ExecuteRequest(context.Background(), buildReq(sdk.CommandList), nil)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(HaveSuffix("last diagnostic"))
		Expect(err.Error()).NotTo(ContainSubstring("discarded prefix"))
		Expect(len(err.Error())).To(BeNumerically("<", 4200))
		Expect(sdk.ExitStatus(err)).To(Equal(7))
	})

	It("stops subsequent operations once the context is cancelled", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := plugin.ExecuteRequest(ctx, buildReq(sdk.CommandList), nil)
		Expect(err).To(Succeed())
		cancel()
		_, err = plugin.ExecuteRequest(ctx, buildReq(sdk.CommandInstall, pkgItems("git")...), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{Args: []string{"-Q"}}}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("preserves cancellation at the subprocess boundary without launching a command", func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		newCommand := sdk.NewCommandContext
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cancel()
			return newCommand(ctx, name, args...)
		}
		_, err := plugin.ExecuteRequest(ctx, buildReq(sdk.CommandList), nil)
		Expect(err).To(MatchError(context.Canceled))
		Expect(recorder.Calls("pacman")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("describes update as a full system upgrade", func() {
		for _, command := range plugin.Info().Commands {
			if command.Name == "update" {
				Expect(command.Description).To(ContainSubstring("upgrade the entire system"))
				Expect(command.Usage).To(ContainSubstring("-Syu --noconfirm"))
			}
		}
	})

	It("returns one result per item for search with multiple operands without changing native argv", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("search", pkgItems("web", "server")...))
		Expect(err).To(Succeed())
		Expect(resp.Results).To(Equal([]sdk.Result{
			{Item: "web", Status: sdk.StatusInstalled},
			{Item: "server", Status: sdk.StatusInstalled},
		}))
		Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{{Args: []string{"-Ss", "web server"}}}))
	})

	for _, command := range []string{sdk.CommandUpgrade, "update"} {
		It(fmt.Sprintf("uses -Su without refreshing sync databases when %s runs offline", command), func() {
			req := sdktest.NewRequest(command).Options(sdk.RequestOptions{Offline: true}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(Succeed())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "pacman", Status: sdk.StatusUpgraded}}))
			Expect(recorder.Calls("pacman")).To(Equal([]sdktest.Call{
				{Args: []string{"-Su", "--noconfirm"}, ElevationRequested: true},
			}))
		})
	}

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, buildReq("unknown"))
		Expect(err).To(MatchError(ContainSubstring(`unknown command "unknown"`)))
		Expect(recorder.Calls("pacman")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, "search", sdk.CommandIsInstalled} {
		It(fmt.Sprintf("rejects missing arguments for %s without invoking pacman", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("pacman")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
		It(fmt.Sprintf("rejects option injection for %s without invoking pacman", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, pkgItems("-Sy")...))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("pacman")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	}

	for _, command := range []string{sdk.CommandList, "update", sdk.CommandUpgrade} {
		It(fmt.Sprintf("rejects arguments for %s without invoking pacman", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, pkgItems("-Sy")...))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("pacman")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		})
	}
})
