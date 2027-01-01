package main

import (
	"bytes"
	"context"
	"errors"
	"slices"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	vimPython = "  vim @9.1.0_0+huge+python312 (active)\n"
	vimPlain  = "  vim @9.1.0_0+huge (active)\n"
	gitActive = "  git @2.47.0_0+credential_osxkeychain (active)\n"
)

var _ = Describe("MacPorts commands", func() {
	var recorder *sdktest.Recorder

	BeforeEach(func() { recorder = newRecorder("port") })

	Describe("the manifest", func() {
		It("asks for administrator rights only for the commands that change ports", func() {
			info := NewMacPortsPlugin().Info()
			Expect(info.Provides).To(Equal([]string{"macports"}))
			var system []string
			for _, name := range sdktest.CommandNames(info) {
				privilege := sdk.PluginOperationPrivilege(info, sdk.NewRequest(name))
				if privilege == nil {
					continue
				}
				if privilege.Scope == sdk.ScopeSystem {
					system = append(system, name)
				}
			}
			Expect(system).To(ConsistOf("install", "ensure-installed", "uninstall", "update", "upgrade"))
		})
	})

	DescribeTable("installs a port that is missing, and checks it",
		func(command string) {
			scriptInstalled("", vimPython)
			response, err := run(request(command, "vim+python312").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Results).To(Equal([]sdk.Result{{
				Item: "vim+python312", Status: sdk.StatusInstalled,
				Changes: []sdk.Change{{Kind: "package", Action: "installed", Name: "vim+python312"}},
			}}))
			Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{
				query("-q installed vim"),
				query("-q info --line --name --variants vim"),
				change("-N install vim +python312"),
				query("-q installed vim"),
			}))
		},
		Entry("with install", sdk.CommandInstall),
		Entry("with ensure-installed", sdk.CommandEnsureInstalled),
	)

	It("installs several items in one call and leaves those already active", func() {
		scriptInstalled(gitActive, gitActive+vimPython+"  tree @2.1.3_0 (active)\n")
		response, err := run(request(sdk.CommandInstall, "git", "vim+python312 tree").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{
			"git": sdk.StatusAlreadyInstalled, "vim+python312 tree": sdk.StatusInstalled,
		}))
		Expect(recorder.Calls("port")).To(ContainElement(change("-N install vim +python312 tree")))
	})

	It("installs one build with the variants of every item that names the port", func() {
		scriptInstalled("", "  vim @9.1.0_0+huge+python312+ruby (active)\n")
		_, err := run(request(sdk.CommandInstall, "vim+ruby", "vim+python312", "vim").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("port")).To(ContainElement(change("-N install vim +python312+ruby")))
	})

	DescribeTable("fails an install that port reports as done",
		func(after string) {
			scriptInstalled("", after)
			_, err := run(request(sdk.CommandInstall, "vim+python312").Build())
			Expect(err).To(MatchError(And(
				ContainSubstring("vim+python312 is not active"),
				ContainSubstring("port info vim"),
			)))
		},
		Entry("because the build lacks the variant", vimPlain),
		Entry("because the build is not active", "  vim @9.1.0_0+huge+python312\n"),
		Entry("because another port replaced it", ""),
	)

	DescribeTable("refuses a variant that the port does not have, before it changes a build",
		func(variants, message string) {
			scriptInstalled("  vim @9.1.0_0+huge (active)\n")
			recorder.Script("port", []string{"-q", "info", "--line", "--name", "--variants", "vim"}, sdktest.Response{Stdout: "vim\t" + variants + "\n"})
			_, err := run(request(sdk.CommandInstall, "tree", "vim+pyton312").Build())
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("with others", "huge,python312", "vim has no variant pyton312; its variants are: huge, python312"),
		Entry("with none", "", "vim has no variant pyton312; its variants are: none"),
	)

	It("fails before an install when MacPorts does not know the port", func() {
		recorder.Script("port", []string{"-q", "info", "--line", "--name", "--variants", "nope"}, sdktest.Response{ExitCode: 1, Stderr: "Error: Port nope not found\n"})
		_, err := run(request(sdk.CommandInstall, "nope+x11").Build())
		Expect(err).To(MatchError(ContainSubstring("Port nope not found")))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	// The same builds and name must get the same answer from every command.
	DescribeTable("agrees on what is installed",
		func(installed, name string, want bool) {
			scriptInstalled(installed)
			response, err := run(request(sdk.CommandIsInstalled, name).Build())
			Expect(err).NotTo(HaveOccurred())
			status := sdk.StatusNotInstalled
			if want {
				status = sdk.StatusInstalled
			}
			Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{name: status}))

			changes := func(command string) bool {
				recorder.Reset()
				_, _ = run(request(command, name).Build())
				return slices.ContainsFunc(recorder.Calls("port"), func(call sdktest.Call) bool { return call.ElevationRequested })
			}
			Expect(changes(sdk.CommandInstall)).To(Equal(!want))
			Expect(changes(sdk.CommandUninstall)).To(Equal(want))
			Expect(changes(sdk.CommandUpgrade)).To(Equal(want))
		},
		Entry("nothing", "", "vim", false),
		Entry("the exact variant", vimPython, "vim+python312", true),
		Entry("more variants than asked for", vimPython, "vim", true),
		Entry("the variants in another order", vimPython, "vim+python312+huge", true),
		Entry("the port without the variant", vimPlain, "vim+python312", false),
		Entry("the variant only in an inactive build", "  vim @9.1.0_0+huge+python312\n"+vimPlain, "vim+python312", false),
		Entry("no active build", "  vim @9.1.0_0+huge\n", "vim", false),
		Entry("a name in another case", "  ImageMagick @6.9.13_0 (active)\n", "imagemagick", true),
	)

	It("needs every port of an item", func() {
		scriptInstalled(gitActive)
		response, err := run(request(sdk.CommandIsInstalled, "git vim", "git").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{
			"git vim": sdk.StatusNotInstalled, "git": sdk.StatusInstalled,
		}))
	})

	It("reads a version with underscores and plus signs", func() {
		scriptInstalled("  tool @2.0_beta1+git.5_3+x11 (active)\n")
		response, err := run(request(sdk.CommandIsInstalled, "tool+x11", "tool+git").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{
			"tool+x11": sdk.StatusInstalled, "tool+git": sdk.StatusNotInstalled,
		}))
	})

	It("does not take an answer it cannot read for an absent port", func() {
		scriptInstalled("  vim @9.1.0 (new state)\n")
		_, err := run(request(sdk.CommandIsInstalled, "vim").Build())
		Expect(err).To(MatchError(ContainSubstring("cannot read the installed port")))
	})

	It("does not take the macOS upgrade error for an absent port", func() {
		recorder.Fallback("port", sdktest.Response{ExitCode: 1, Stderr: "Error: Current platform \"darwin 25\" does not match expected platform \"darwin 24\"\nPlease run 'sudo port migrate'\n"})
		_, err := run(request(sdk.CommandIsInstalled, "vim").Build())
		Expect(err).To(MatchError(ContainSubstring("sudo port migrate")))
		_, err = run(request(sdk.CommandUninstall, "vim").Build())
		Expect(err).To(MatchError(ContainSubstring("sudo port migrate")))
	})

	Describe("uninstall", func() {
		It("names the exact builds and keeps those with other variants", func() {
			other := "  vim @9.1.0_0+huge+ruby\n"
			scriptInstalled("  vim @9.0.0_0+huge+python312\n"+other+vimPython, other)
			response, err := run(request(sdk.CommandUninstall, "vim+python312").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{"vim+python312": sdk.StatusRemoved}))
			Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{
				query("-q installed vim"),
				change("-N uninstall vim @9.0.0_0+huge+python312 vim @9.1.0_0+huge+python312"),
				query("-q installed vim"),
			}))
		})

		It("says which ports of an item were not there", func() {
			scriptInstalled(gitActive, "")
			response, err := run(request(sdk.CommandUninstall, "git vim").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Results).To(HaveLen(1))
			Expect(response.Results[0].Status).To(Equal(sdk.StatusRemoved))
			Expect(response.Results[0].Changes[1]).To(Equal(sdk.Change{
				Kind: "package", Action: "skipped", Name: "vim", Detail: map[string]any{"reason": "not installed"},
			}))
		})

		It("fails when the port is still there", func() {
			scriptInstalled(gitActive)
			_, err := run(request(sdk.CommandUninstall, "git").Build())
			Expect(err).To(MatchError(ContainSubstring("git @2.47.0_0+credential_osxkeychain is still installed")))
		})
	})

	Describe("update and upgrade", func() {
		It("refreshes the ports tree without upgrading a port", func() {
			_, err := run(request("update").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{change("-N selfupdate")}))
		})

		It("upgrades all outdated ports without refreshing the tree", func() {
			_, err := run(request(sdk.CommandUpgrade).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{change("-N upgrade outdated")}))
		})

		It("upgrades the named ports that are installed and reports what changed", func() {
			scriptInstalled(vimPython+gitActive, "  vim @9.1.0_0+huge+python312\n  vim @9.2.0_0+huge+python312 (active)\n"+gitActive)
			response, err := run(request(sdk.CommandUpgrade, "vim+python312", "git", "tree").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{
				"vim+python312": sdk.StatusUpgraded, "git": sdk.StatusAlreadyInstalled, "tree": sdk.StatusNotInstalled,
			}))
			Expect(response.Results[0].Changes[0].Detail).To(Equal(map[string]any{"from": "9.1.0_0", "to": "9.2.0_0"}))
			Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{
				query("-q installed vim git tree"),
				change("-N upgrade vim git"),
				query("-q installed vim git tree"),
			}))
		})

		It("upgrades the installed ports of an item that lacks another", func() {
			scriptInstalled(gitActive, "  git @2.48.0_0+credential_osxkeychain (active)\n")
			response, err := run(request(sdk.CommandUpgrade, "git vim", "vim").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{
				"git vim": sdk.StatusUpgraded, "vim": sdk.StatusNotInstalled,
			}))
			Expect(response.Results[0].Changes).To(HaveLen(2))
			Expect(response.Results[0].Changes[1].Action).To(Equal("skipped"))
			Expect(recorder.Calls("port")[1]).To(Equal(change("-N upgrade git")))
		})

		It("fails when a variant is gone after the upgrade", func() {
			scriptInstalled(vimPython, vimPlain)
			response, err := run(request(sdk.CommandUpgrade, "vim+python312").Build())
			Expect(errors.Join(err, response.Err())).To(MatchError(ContainSubstring("vim+python312 is no longer installed")))
		})
	})

	DescribeTable("refuses to download offline",
		func(command string, items ...string) {
			scriptInstalled(gitActive)
			_, err := run(request(command, items...).Options(sdk.RequestOptions{Offline: true}).Build())
			Expect(err).To(MatchError(ContainSubstring("without --offline")))
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("for an install", sdk.CommandInstall, "vim"),
		Entry("for an upgrade of one port", sdk.CommandUpgrade, "git"),
		Entry("for an upgrade of all ports", sdk.CommandUpgrade),
		Entry("for an update", "update"),
	)

	It("accepts an install offline when the ports are there", func() {
		scriptInstalled(gitActive)
		response, err := run(request(sdk.CommandInstall, "git").Options(sdk.RequestOptions{Offline: true}).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{"git": sdk.StatusAlreadyInstalled}))
	})

	It("searches and lists without administrator rights", func() {
		recorder.Script("port", []string{"search", "vim", "emacs"}, sdktest.Response{Stdout: "vim @9.1.0 (editors)\n"})
		recorder.Script("port", []string{"installed"}, sdktest.Response{Stdout: vimPython})
		output := sdktest.CaptureStdout(GinkgoT(), func() {
			_, err := run(request("search", "vim", "emacs").Build())
			Expect(err).NotTo(HaveOccurred())
			_, err = run(request(sdk.CommandList).Build())
			Expect(err).NotTo(HaveOccurred())
		})
		Expect(output).To(Equal("vim @9.1.0 (editors)\n" + vimPython))
		Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{query("search vim emacs"), query("installed")}))
	})

	DescribeTable("plans a dry run and describes it without running port",
		func(command, action string) {
			response, err := run(request(command, "vim+python312").DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(response.Results).To(Equal([]sdk.Result{{
				Item: "vim+python312", Status: sdk.StatusPlanned,
				Changes: []sdk.Change{{Kind: "package", Action: action, Name: "vim+python312"}},
			}}))
			description, err := sdktest.DescribeProvider(context.Background(), NewMacPortsPlugin(), request(command, "vim+python312").Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(description.Validate()).To(Succeed())
			Expect(description.Actions).To(HaveLen(1))
			Expect(description.Actions[0].Target).To(Equal("vim+python312"))
			Expect(description.Actions[0].Scope).To(Equal(sdk.ScopeSystem))
			Expect(recorder.Calls("port")).To(BeEmpty())
		},
		Entry("install", sdk.CommandInstall, "install"),
		Entry("ensure-installed", sdk.CommandEnsureInstalled, "install"),
		Entry("uninstall", sdk.CommandUninstall, "remove"),
		Entry("upgrade", sdk.CommandUpgrade, "upgrade"),
	)

	It("plans update and upgrade without items, and describes the upgrade", func() {
		for _, command := range []string{"update", sdk.CommandUpgrade} {
			response, err := run(request(command).DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(statuses(response)).To(Equal(map[string]sdk.ResultStatus{"macports": sdk.StatusPlanned}))
		}
		description, err := sdktest.DescribeProvider(context.Background(), NewMacPortsPlugin(), request(sdk.CommandUpgrade).Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(description.Actions[0].Detail).To(Equal("Upgrade all outdated ports"))
		Expect(recorder.Calls("port")).To(BeEmpty())
	})

	DescribeTable("rejects a request without running port",
		func(req *sdktest.RequestBuilder, message string) {
			_, err := run(req.Build())
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(recorder.Calls("port")).To(BeEmpty())
		},
		Entry("install without ports", request(sdk.CommandInstall), "no ports specified"),
		Entry("an item without a name", request(sdk.CommandInstall).Item(MacPortsItem{}), "no ports specified"),
		Entry("uninstall of every port", request(sdk.CommandUninstall, "installed"), "as a set of ports"),
		Entry("is-installed with a version", request(sdk.CommandIsInstalled, "vim@9"), "invalid MacPorts port"),
		Entry("upgrade of a set", request(sdk.CommandUpgrade, "outdated"), "as a set of ports"),
		Entry("an option", request(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "vim", Options: map[string]any{"variants": "+python312"}}), "attach variants to the port name"),
		Entry("update with a port", request("update", "vim"), "use upgrade"),
		Entry("list with a port", request(sdk.CommandList, "vim"), "use is-installed"),
		Entry("search without a term", request("search"), "no search term"),
		Entry("search with an option", request("search").Item(MacPortsItem{Query: "--regex"}), "invalid search term"),
	)

	It("keeps port's exit status and message", func() {
		recorder.Script("port", []string{"-N", "upgrade", "outdated"}, sdktest.Response{ExitCode: 42, Stderr: "Error: build failed\n"})
		var stdout, stderr bytes.Buffer
		_, code, err := sdktest.RunProviderWithIO(context.Background(), NewMacPortsPlugin(), request(sdk.CommandUpgrade).Build(), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(42))
	})

	It("reports a refused administrator request as such", func() {
		port, err := findPort()
		Expect(err).NotTo(HaveOccurred())
		recorder.Script("sudo", []string{"-n", "--", port, "-N", "selfupdate"}, sdktest.Response{ExitCode: 1, Stderr: "sudo: a password is required\n"})
		_, err = NewMacPortsPlugin().ExecuteRequest(context.Background(), request("update").Build(), nil)
		var authorization *sdk.AuthorizationError
		Expect(errors.As(err, &authorization)).To(BeTrue(), "got %v", err)
		Expect(recorder.Calls("port")).To(BeEmpty())
	})

	It("runs port directly when the plugin is already root", func() {
		scriptInstalled("", gitActive)
		sdktest.UnderSudo(GinkgoT(), sdk.UnixSudoAdapter{})
		GinkgoT().Setenv("SUDO_USER", "") // as after a macOS administrator prompt
		_, err := run(request(sdk.CommandInstall, "git").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("port")).To(Equal([]sdktest.Call{
			query("-q installed git"), query("-N install git"), query("-q installed git"),
		}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("completes its changes unattended with closed stdin", func() {
		sdktest.CloseStdin(GinkgoT())
		scriptInstalled("", gitActive, gitActive, "")
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall} {
			_, err := run(request(command, "git").Unattended(true).Build())
			Expect(err).NotTo(HaveOccurred())
		}
	})

	It("starts nothing after a cancellation", func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		for _, req := range []*sdktest.RequestBuilder{
			request(sdk.CommandInstall, "vim"), request(sdk.CommandUninstall, "vim"), request(sdk.CommandIsInstalled, "vim"),
			request("update"), request(sdk.CommandUpgrade), request("search", "vim"), request(sdk.CommandList),
		} {
			_, err := NewMacPortsPlugin().ExecuteRequest(ctx, req.Build(), nil)
			Expect(err).To(MatchError(context.Canceled))
		}
		Expect(recorder.Calls("port")).To(BeEmpty())
	})
})

var _ = Describe("Without MacPorts", func() {
	It("says how to get it and what a macOS upgrade needs, and installs nothing", func() {
		recorder := newRecorder("brew")
		for _, req := range []*sdktest.RequestBuilder{
			request(sdk.CommandInstall, "vim"), request(sdk.CommandEnsureInstalled, "vim"), request(sdk.CommandUninstall, "vim"),
			request(sdk.CommandIsInstalled, "vim"), request(sdk.CommandUpgrade, "vim"), request(sdk.CommandUpgrade),
			request("update"), request("search", "vim"), request(sdk.CommandList),
		} {
			_, err := run(req.Build())
			Expect(err).To(MatchError(And(
				ContainSubstring("MacPorts is not installed"),
				ContainSubstring("https://www.macports.org/install.php"),
				ContainSubstring("After a macOS upgrade, MacPorts needs the version for the new macOS"),
			)))
		}
		Expect(recorder.Calls("sudo")).To(BeEmpty())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})
})
