package main_test

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"os/user"
	"slices"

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

// infoCalls shows each package and then checks whether it is installed.
func infoCalls(pkgs ...string) []sdktest.Call {
	calls := make([]sdktest.Call, 0, 2*len(pkgs))
	for _, pkg := range pkgs {
		calls = append(calls, sdktest.Call{Args: []string{"info", pkg}}, sdktest.Call{Args: []string{"info", "-e", pkg}})
	}
	return calls
}

var contracts = []operationContract{
	{sdk.CommandInstall, pkgItems("git", "vim"), []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}, {Args: []string{"--no-interactive", "add", "--no-cache", "git", "vim"}, ElevationRequested: true}}},
	{sdk.CommandUninstall, pkgItems("git", "vim"), []sdktest.Call{{Args: []string{"--no-interactive", "del", "git", "vim"}, ElevationRequested: true}}},
	{"update", nil, []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}}},
	{sdk.CommandUpgrade, nil, []sdktest.Call{{Args: []string{"update"}, ElevationRequested: true}, {Args: []string{"--no-interactive", "upgrade"}, ElevationRequested: true}}},
	{"search", pkgItems("web", "server"), []sdktest.Call{{Args: []string{"search", "web server"}}}},
	{sdk.CommandList, nil, []sdktest.Call{{Args: []string{"list", "--installed"}}}},
	{"info", pkgItems("git", "vim"), infoCalls("git", "vim")},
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
		covered = slices.Grow(covered, len(contracts))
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
			failing := c.calls[len(c.calls)-1]
			if c.command == "info" {
				failing = c.calls[len(c.calls)-2]
			}
			recorder.Script("apk", failing.Args, sdktest.Response{ExitCode: 42, Stderr: "apk failed\n"})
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

	It("reports whether the packages it shows are installed (#1551)", func() {
		recorder.Script("apk", []string{"info", "-e", "tree"}, sdktest.Response{ExitCode: 1})
		recorder.Script("apk", []string{"info", "-e", "missing"}, sdktest.Response{ExitCode: 1})
		recorder.Script("apk", []string{"info", "-e", "broken"}, sdktest.Response{ExitCode: 42})
		item := func(id string, pkgs ...string) sdk.PackagesItem { return sdk.PackagesItem{ID: id, Packages: pkgs} }

		resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq("info", item("git", "git"), item("tools", "git", "tree")))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Item", "git"), HaveField("Status", sdk.StatusInstalled)),
			And(HaveField("Item", "tools"), HaveField("Status", sdk.StatusNotInstalled), HaveField("Error", "")),
		))

		recorder.Script("apk", []string{"info", "missing"}, sdktest.Response{ExitCode: 1})
		resp, err = sdktest.RunProvider(context.Background(), plugin, buildReq("info", pkgItems("missing", "broken", "git")...))
		Expect(err).To(MatchError(ContainSubstring("failed to check whether broken is installed")))
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Status", sdk.StatusNotInstalled), HaveField("Error", ContainSubstring("missing"))),
			HaveField("Status", sdk.StatusFailed),
			HaveField("Status", sdk.StatusInstalled),
		))

		var stdout, stderr bytes.Buffer
		_, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("missing")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(1))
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
		Expect(recorder.Calls("apk")).To(Equal(infoCalls("git", "vim")))
	})
	It("still queries later packages after an earlier info failure and reports it", func() {
		recorder.Script("apk", []string{"info", "git"}, sdktest.Response{ExitCode: 42})
		var stdout, stderr bytes.Buffer
		resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, buildReq("info", pkgItems("git", "vim")...), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
		Expect(resp.Err()).To(MatchError(ContainSubstring("failed to get info for git: exit status 42")))
		Expect(recorder.Calls("apk")).To(Equal(infoCalls("git", "vim")))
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
		Expect(recorder.Calls("apk")).To(Equal(infoCalls("git", "curl", "vim")))
	})

	Describe("named upgrade", func() {
		info := func(name string) sdktest.Call {
			return sdktest.Call{Args: []string{"info", "-e", "-v", name}}
		}
		version := func(name string) sdktest.Call {
			return sdktest.Call{Args: []string{"version", "-l", "<", name}}
		}
		refresh := sdktest.Call{Args: []string{"update"}, ElevationRequested: true}
		upgrade := func(names ...string) sdktest.Call {
			return sdktest.Call{Args: append([]string{"--no-interactive", "upgrade"}, names...), ElevationRequested: true}
		}
		change := func(name string) sdk.Change {
			return sdk.Change{Kind: "package", Name: name, Action: "upgraded"}
		}

		const header = "Installed:                                Available:\n"
		const held = "apk kept busybox-binsh at 1.36.1-r28 (available 1.36.1-r31), usually because another package must be upgraded with it"
		const heldTagged = "apk kept tagged at 1.0-r0 (available 1.1-r0), usually because another package must be upgraded with it"
		BeforeEach(func() {
			for name, line := range map[string]string{
				"git": "git-2.45.0-r0", "vim": "vim-9.1-r2", "musl": "musl-1.2.5-r0",
				"busybox-binsh": "busybox-binsh-1.36.1-r28", "cmd:sh": "busybox-binsh-1.36.1-r28",
				"ca-certificates-bundle": "ca-certificates-bundle-20240226-r0", "gtk+3.0": "gtk+3.0-3.24.41-r0",
				".build-deps": ".build-deps-20261229.101500", "tagged": "tagged-1.0-r0",
			} {
				recorder.Script("apk", info(name).Args, sdktest.Response{Stdout: line + "\n"})
			}
			recorder.Script("apk", info("missing").Args, sdktest.Response{ExitCode: 1})
			recorder.Script("apk", version("musl").Args, sdktest.Response{Stdout: header})
			recorder.Script("apk", version(".build-deps").Args, sdktest.Response{Stdout: header})
			recorder.Script("apk", version("tagged").Args, sdktest.Response{Stdout: header + "tagged-1.0-r0                           < 1.1-r0 @edge\n"})
			recorder.Script("apk", version("busybox-binsh").Args, sdktest.Response{Stdout: header + "busybox-binsh-1.36.1-r28                < 1.36.1-r31 \n"})

			// Script replaces an existing response. Switch versions at the upgrade
			// command so the recorder still checks the real argv on every platform.
			command := sdk.NewCommandContext
			GinkgoT().Cleanup(func() { sdk.NewCommandContext = command })
			sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				if slices.Contains(args, "--no-interactive") && slices.Contains(args, "upgrade") {
					for _, pkg := range []string{"git", "vim", "gtk+3.0", "ca-certificates-bundle"} {
						recorder.Script("apk", info(pkg).Args, sdktest.Response{Stdout: pkg + "-99.0-r1\n"})
					}
				}
				return command(ctx, name, args...)
			}
		})

		DescribeTable("upgrades only installed targets in request order",
			func(items []sdk.PackagesItem, calls []sdktest.Call, results []sdk.Result, wantError string) {
				resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(sdk.CommandUpgrade, items...))
				if wantError != "" {
					Expect(err).To(MatchError(ContainSubstring(wantError)))
				} else {
					Expect(err).NotTo(HaveOccurred())
				}
				Expect(recorder.Calls("apk")).To(Equal(calls))
				Expect(resp.Results).To(Equal(results))
			},
			Entry("one package", pkgItems("git"),
				[]sdktest.Call{info("git"), refresh, upgrade("git"), info("git")},
				[]sdk.Result{{Item: "git", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("git")}}}, ""),
			Entry("two items with digits and dashes", pkgItems("gtk+3.0", "ca-certificates-bundle"),
				[]sdktest.Call{info("gtk+3.0"), info("ca-certificates-bundle"), refresh, upgrade("gtk+3.0", "ca-certificates-bundle"), info("gtk+3.0"), info("ca-certificates-bundle")},
				[]sdk.Result{
					{Item: "gtk+3.0", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("gtk+3.0")}},
					{Item: "ca-certificates-bundle", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("ca-certificates-bundle")}},
				}, ""),
			Entry("already current", pkgItems("musl"),
				[]sdktest.Call{info("musl"), refresh, upgrade("musl"), info("musl"), version("musl")},
				[]sdk.Result{{Item: "musl", Status: sdk.StatusAlreadyInstalled}}, ""),
			Entry("virtual group without a revision", pkgItems(".build-deps"),
				[]sdktest.Call{info(".build-deps"), refresh, upgrade(".build-deps"), info(".build-deps"), version(".build-deps")},
				[]sdk.Result{{Item: ".build-deps", Status: sdk.StatusAlreadyInstalled}}, ""),
			Entry("held back in a tagged repository", pkgItems("tagged"),
				[]sdktest.Call{info("tagged"), refresh, upgrade("tagged"), info("tagged"), version("tagged")},
				[]sdk.Result{{Item: "tagged", Status: sdk.StatusFailed, Error: heldTagged}}, heldTagged),
			Entry("not installed", pkgItems("missing"),
				[]sdktest.Call{info("missing")},
				[]sdk.Result{{Item: "missing", Status: sdk.StatusNotInstalled}}, ""),
			Entry("held back virtual package", pkgItems("cmd:sh"),
				[]sdktest.Call{info("cmd:sh"), refresh, upgrade("busybox-binsh"), info("busybox-binsh"), version("busybox-binsh")},
				[]sdk.Result{{Item: "cmd:sh", Status: sdk.StatusFailed, Error: held}}, held),
			Entry("virtual and real names share one target", pkgItems("cmd:sh", "busybox-binsh"),
				[]sdktest.Call{info("cmd:sh"), info("busybox-binsh"), refresh, upgrade("busybox-binsh"), info("busybox-binsh"), version("busybox-binsh")},
				[]sdk.Result{
					{Item: "cmd:sh", Status: sdk.StatusFailed, Error: held},
					{Item: "busybox-binsh", Status: sdk.StatusFailed, Error: held},
				}, held),
			Entry("mixed items and partial changes", []sdk.PackagesItem{
				{ID: "incomplete", Packages: []string{"vim", "missing"}},
				{ID: "tools", Packages: []string{"git", "busybox-binsh"}},
				{ID: "musl"}, {ID: "git"},
			}, []sdktest.Call{
				info("vim"), info("missing"), info("git"), info("busybox-binsh"), info("musl"),
				refresh, upgrade("git", "busybox-binsh", "musl"), info("git"),
				info("busybox-binsh"), version("busybox-binsh"), info("musl"), version("musl"),
			}, []sdk.Result{
				{Item: "incomplete", Status: sdk.StatusNotInstalled},
				{Item: "tools", Status: sdk.StatusFailed, Error: held, Changes: []sdk.Change{change("git")}},
				{Item: "musl", Status: sdk.StatusAlreadyInstalled},
				{Item: "git", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("git")}},
			}, held),
			Entry("duplicate packages and unchanged members", []sdk.PackagesItem{
				{ID: "tools", Packages: []string{"vim", "musl", "vim"}}, {ID: "editor", Packages: []string{"vim"}},
			}, []sdktest.Call{info("vim"), info("musl"), refresh, upgrade("vim", "musl"), info("vim"), info("musl"), version("musl")},
				[]sdk.Result{
					{Item: "tools", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("vim")}},
					{Item: "editor", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("vim")}},
				}, ""),
		)

		It("works as root without an invoking user, as in a container", func() {
			resolver := sdk.NewPrivilegeResolver
			GinkgoT().Cleanup(func() { sdk.NewPrivilegeResolver = resolver })
			sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
				return sdk.PrivilegeResolver{
					Elevated: true,
					CurrentUser: func() (*user.User, error) {
						return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}, nil
					},
					Getenv: func(string) string { return "" },
				}
			}
			for command, status := range map[string]sdk.ResultStatus{
				sdk.CommandIsInstalled:     sdk.StatusInstalled,
				sdk.CommandEnsureInstalled: sdk.StatusAlreadyInstalled,
				sdk.CommandUpgrade:         sdk.StatusUpgraded,
			} {
				resp, err := sdktest.RunProvider(context.Background(), plugin, buildReq(command, pkgItems("git")...))
				Expect(err).NotTo(HaveOccurred(), command)
				Expect(resp.Results).To(ConsistOf(And(HaveField("Item", "git"), HaveField("Status", status))), command)
			}
		})

		It("plans each item without querying or upgrading packages", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).DryRun(true).Items(
				sdk.PackagesItem{ID: "tools", Packages: []string{"git", "vim"}},
				sdk.PackagesItem{ID: "missing"},
			).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "tools", Status: sdk.StatusPlanned, Changes: []sdk.Change{
					{Kind: "package", Action: "upgrade", Name: "git"},
					{Kind: "package", Action: "upgrade", Name: "vim"},
				}},
				{Item: "missing", Status: sdk.StatusPlanned, Changes: []sdk.Change{{Kind: "package", Action: "upgrade", Name: "missing"}}},
			}))
			Expect(recorder.Calls("apk")).To(BeEmpty())
		})

		It("describes each distinct package without running apk", func() {
			req := buildReq(sdk.CommandUpgrade, pkgItems("vim", "git", "vim")...)
			desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(desc.Actions).To(Equal([]sdk.PlannedAction{
				{Kind: sdk.ActionPackage, Target: "vim", Scope: sdk.ScopeSystem, Detail: "Upgrade APK package vim"},
				{Kind: sdk.ActionPackage, Target: "git", Scope: sdk.ScopeSystem, Detail: "Upgrade APK package git"},
			}))
			Expect(recorder.Calls("apk")).To(BeEmpty())
		})

		It("upgrades offline without a refresh", func() {
			req := sdktest.NewRequest(sdk.CommandUpgrade).Item(sdk.PackagesItem{ID: "git"}).
				Options(sdk.RequestOptions{Offline: true}).Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "git", Status: sdk.StatusUpgraded, Changes: []sdk.Change{change("git")}}}))
			Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{
				info("git"), {Args: []string{"--no-interactive", "--no-network", "upgrade", "git"}, ElevationRequested: true}, info("git"),
			}))
		})

		DescribeTable("refuses unsafe requests before any native call", func(mode, name string, available bool, message string) {
			req := sdktest.NewRequest(sdk.CommandUpgrade).Item(sdk.PackagesItem{ID: name}).
				Settings(main.APKSettings{Available: available}).DryRun(mode == "dry-run").Build()
			var err error
			if mode == "describe" {
				_, err = sdktest.DescribeProvider(context.Background(), plugin, req)
			} else {
				_, err = sdktest.RunProvider(context.Background(), plugin, req)
			}
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("apk")).To(BeEmpty())
		},
			Entry("available in execute", "execute", "git", true, "would upgrade every package"),
			Entry("available in dry-run", "dry-run", "git", true, "would upgrade every package"),
			Entry("available in describe", "describe", "git", true, "would upgrade every package"),
			Entry("option in execute", "execute", "--available", false, "invalid package name"),
			Entry("option in dry-run", "dry-run", "--available", false, "invalid package name"),
			Entry("option in describe", "describe", "--available", false, "invalid package name"),
		)

		DescribeTable("preserves native failures", func(calls []sdktest.Call) {
			recorder.Script("apk", calls[len(calls)-1].Args, sdktest.Response{ExitCode: 42})
			req := buildReq(sdk.CommandUpgrade, pkgItems("musl")...)
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, req, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(resp.MissingItems()).To(BeEmpty())
			Expect(recorder.Calls("apk")).To(Equal(calls))
		},
			Entry("info", []sdktest.Call{info("musl")}),
			Entry("refresh", []sdktest.Call{info("musl"), refresh}),
			Entry("upgrade", []sdktest.Call{info("musl"), refresh, upgrade("musl")}),
			Entry("available version", []sdktest.Call{info("musl"), refresh, upgrade("musl"), info("musl"), version("musl")}),
		)

		It("keeps missing items separate when a multi-package upgrade fails", func() {
			recorder.Script("apk", upgrade("git", "vim").Args, sdktest.Response{ExitCode: 42})
			req := buildReq(sdk.CommandUpgrade, sdk.PackagesItem{ID: "missing"}, sdk.PackagesItem{ID: "tools", Packages: []string{"git", "vim"}})
			resp, code, err := sdktest.RunProviderWithIO(context.Background(), plugin, req, nil, nil)
			Expect(err).NotTo(HaveOccurred())
			Expect(code).To(Equal(42))
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "missing", Status: sdk.StatusNotInstalled},
				{Item: "tools", Status: sdk.StatusFailed, Error: "exit status 42"},
			}))
			Expect(recorder.Calls("apk")).To(Equal([]sdktest.Call{info("missing"), info("git"), info("vim"), refresh, upgrade("git", "vim")}))
		})

		DescribeTable("refuses malformed version output", func(call sdktest.Call, output, message string) {
			recorder.Script("apk", call.Args, sdktest.Response{Stdout: output})
			req := buildReq(sdk.CommandUpgrade, pkgItems("musl")...)
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("apk")).NotTo(ContainElement(upgrade()))
		},
			Entry("empty info", info("musl"), "", "unexpected apk info"),
			Entry("multiple packages", info("musl"), "musl-1-r0\nother-1-r0", "unexpected apk info"),
			Entry("invalid available row", version("musl"), header+"some other text", "unexpected apk version"),
		)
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
