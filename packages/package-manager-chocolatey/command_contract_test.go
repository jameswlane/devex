package main_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	plugin "github.com/jameswlane/devex/packages/package-manager-chocolatey"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

const (
	feed        = "https://community.chocolatey.org/api/v2/"
	mirror      = "https://packages.example.org/api/v2/"
	flags       = " --yes --no-progress"
	changeFlags = flags + " --use-package-exit-codes"
	lookup      = "list which --exact --limit-output" + flags
	stop        = " --stop-on-first-failure"
	strict      = stop + " --fail-on-not-installed --fail-on-unfound"
	install     = "install which" + changeFlags + " --source " + feed + stop
	upgrade     = "upgrade which" + changeFlags + " --source " + feed + strict
	remove      = "uninstall which" + changeFlags + " --fail-on-autouninstaller"
)

func lookupOf(id string) string { return "list " + id + " --exact --limit-output" + flags }

func request(cmd string, ids ...string) sdk.Request {
	b := sdktest.NewRequest(cmd)
	for _, id := range ids {
		b.Item(sdk.PackagesItem{ID: id})
	}
	return b.Build()
}

type nativeError int

func (c nativeError) Error() string { return fmt.Sprintf("exit status %d", c) }
func (c nativeError) ExitCode() int { return int(c) }

// The recorder supports only exit codes 0..255 and a single reply per argv.
// Adapt its reserved test code and let a change update the inventory: after
// replaces what Chocolatey lists for a changed package.
type terminal struct {
	sdk.PrivilegeAdapter
	rec   *sdktest.Recorder
	code  int
	after *sdktest.Response
}

func (t *terminal) Run(ctx context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
	Expect(plan.Unattended).To(BeTrue())
	Expect(plan.Elevate || plan.SwitchUser).To(BeFalse())
	err := t.PrivilegeAdapter.Run(ctx, plan, streams)
	if verb := plan.Args[0]; slices.Contains([]string{"install", "upgrade", "uninstall"}, verb) {
		id := plan.Args[1]
		after := sdktest.Response{Stdout: id + "|1.11"}
		if verb == "uninstall" {
			after.Stdout = ""
		}
		if t.after != nil {
			after = *t.after
		}
		t.rec.Script("choco", strings.Fields(lookupOf(id)), after)
	}
	if sdk.ExitStatus(err) == 99 {
		return nativeError(t.code)
	}
	return err
}

func (t *terminal) script(args, stdout string, code int) {
	if code > 255 {
		t.code, code = code, 99
	}
	t.rec.Script("choco", strings.Fields(args), sdktest.Response{Stdout: stdout, ExitCode: code})
}

func (t *terminal) expectCalls(args ...string) {
	GinkgoHelper()
	calls := t.rec.Calls("choco")
	Expect(calls).To(HaveLen(len(args)))
	for i, arg := range args {
		Expect(calls[i].Args).To(Equal(strings.Fields(arg)))
	}
}

func (t *terminal) pin(admin bool) {
	resolver := sdk.NewPrivilegeResolver()
	resolver.Elevated = admin
	sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver { return resolver }
	t.PrivilegeAdapter = sdk.NewWindowsPrivilegeAdapter(func() (bool, error) { return admin, nil })
}

func run(req sdk.Request) ([]sdk.Result, error) {
	return plugin.NewPlugin().ExecuteRequest(context.Background(), req, nil)
}

func success(req sdk.Request) sdk.Result {
	GinkgoHelper()
	results, err := run(req)
	Expect(err).NotTo(HaveOccurred())
	Expect(results).To(HaveLen(1))
	return results[0]
}

var _ = Describe("Chocolatey protocol v2", func() {
	var t *terminal
	BeforeEach(func() {
		adapter, resolver := sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver
		DeferCleanup(func() { sdk.DefaultPrivilegeAdapter, sdk.NewPrivilegeResolver = adapter, resolver })
		t = &terminal{rec: sdktest.NewRecorder(GinkgoT(), "choco")}
		t.pin(true)
		sdk.DefaultPrivilegeAdapter = t
		t.script("--version", "2.5.1\r\n", 0)
	})

	for _, cmd := range []string{"install", "ensure-installed", "uninstall", "upgrade", "list", "search", "is-installed", "update"} {
		It("rejects ALL before "+cmd, func() {
			_, err := run(request(cmd, "which", "aLl"))
			Expect(err).To(HaveOccurred())
			t.expectCalls()
		})
		It("cancels "+cmd+" before launch", func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := plugin.NewPlugin().ExecuteRequest(ctx, request(cmd, "which"), nil)
			Expect(err).To(Equal(context.Canceled))
			t.expectCalls()
		})
	}
	for _, cmd := range []string{"install", "ensure-installed", "uninstall", "upgrade"} {
		It("requires an administrator for "+cmd, func() {
			t.pin(false)
			req := request(cmd, "which")
			Expect(sdk.PluginOperationPrivilege(plugin.NewPlugin().Info(), req).Scope).To(Equal(sdk.ScopeSystem))
			_, err := run(req)
			Expect(err).To(MatchError(ContainSubstring("Run as administrator")))
			req.Options.Scope = "user"
			_, err = run(req)
			Expect(err).To(MatchError(ContainSubstring("UAC")))
			t.expectCalls()
		})
		It("plans "+cmd+" without elevation or Chocolatey", func() {
			t.pin(false)
			GinkgoT().Setenv("PATH", GinkgoT().TempDir())
			req := sdktest.NewRequest(cmd).Item(map[string]any{"packages": []string{"which", "other"}, "source": mirror}).DryRun(true).Build()
			result := success(req)
			Expect(result.Status).To(Equal(sdk.StatusPlanned))
			Expect(result.Changes).To(HaveLen(2))
			desc, err := sdktest.DescribeProvider(context.Background(), plugin.NewPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			if cmd == "uninstall" {
				Expect(desc.Downloads).To(BeEmpty())
				Expect(desc.Actions).To(HaveLen(2))
				Expect(result.Changes[0].Detail).To(BeEmpty())
			} else {
				Expect(desc.Downloads[0].URL).To(Equal(mirror))
				Expect(desc.Actions).To(HaveLen(4))
				for i, id := range []string{"which", "other"} {
					Expect(result.Changes[i].Detail).To(HaveKeyWithValue("source", mirror))
					Expect(desc.Actions[2*i]).To(Equal(sdk.PlannedAction{Kind: sdk.ActionRepository, Scope: sdk.ScopeSystem, Target: mirror, Detail: "package source for " + id}))
					Expect(desc.Actions[2*i+1].Target).To(Equal(id))
				}
			}
			t.expectCalls()
		})
	}

	It("rejects unsafe operands throughout a batch", func() {
		for _, id := range []string{"", " ", "-a", "../x", `C:\pkg`, "https://host", "p;q", "*", "a..b", "a--b", "a-", "a.-b", "x.Config", "x.NUPKG", strings.Repeat("a", 101)} {
			_, err := run(request("install", "which", id))
			Expect(err).To(MatchError(ContainSubstring("package ID")), id)
		}
		for _, cmd := range []string{"install", "upgrade", "uninstall", "is-installed", "search"} {
			_, err := run(request(cmd))
			Expect(err).To(HaveOccurred())
		}
		_, err := run(sdktest.NewRequest("install").Item(sdk.PackagesItem{ID: "which", Options: map[string]any{"force": true}}).Build())
		Expect(err).To(HaveOccurred())
		t.expectCalls()
	})

	It("never refreshes metadata", func() {
		_, err := run(request("update"))
		Expect(err).To(MatchError(And(ContainSubstring("no local index"), ContainSubstring("upgrade <id>"))))
		t.expectCalls()
	})

	It("explains a missing executable", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := run(request("install", "which"))
		Expect(err).To(MatchError(And(ContainSubstring("https://chocolatey.org/install"), ContainSubstring("administrator"), ContainSubstring("new terminal"))))
		t.expectCalls()
	})

	DescribeTable("requires a parseable local-only list version", func(v string) {
		t.script("--version", v, 0)
		_, err := run(request("install", "which"))
		Expect(err).To(MatchError(ContainSubstring("2 or later")))
		t.expectCalls("--version")
	}, Entry("remote list", "1.4.0"), Entry("garbage", "2.bad"), Entry("blank", ""))

	for _, admin := range []bool{true, false} {
		It(fmt.Sprintf("queries with the current token (admin=%t)", admin), func() {
			t.pin(admin)
			t.script(lookup, "WHICH|1.11\r\n", 0)
			t.script("list other --exact --limit-output"+flags, "", 2)
			for _, cmd := range []string{"list", "search", "is-installed"} {
				req := request(cmd, "which", "other")
				req.Options.Scope = "machine"
				scope := sdk.PluginOperationPrivilege(plugin.NewPlugin().Info(), req).Scope
				Expect(scope == sdk.ScopeSystem).To(Equal(admin))
				results, err := run(req)
				Expect(err).NotTo(HaveOccurred())
				if cmd == "is-installed" {
					Expect(results[0].Status).To(Equal(sdk.StatusInstalled))
					Expect(results[1].Status).To(Equal(sdk.StatusNotInstalled))
				}
			}
			t.expectCalls("--version", "list which"+flags, "list other"+flags, "--version", "search which"+flags+" --source "+feed, "search other"+flags+" --source "+feed, "--version", lookup, "list other --exact --limit-output"+flags)
		})
	}

	It("lists all local packages without a feed", func() {
		_, err := run(request("list"))
		Expect(err).NotTo(HaveOccurred())
		t.expectCalls("--version", "list"+flags)
	})

	It("does not leak credentials or accept alternate or multiple sources", func() {
		for _, value := range []string{"local", `D:\packages`, "windowsfeatures", "ruby", "python", "cygwin", "http://host", "https://:123", "https://user:private@host", mirror + "?private", mirror + "#private", mirror + ";other", mirror + ",other", mirror + "%3Bother", mirror + "%2cother"} {
			_, err := run(sdktest.NewRequest("install").Item(map[string]string{"id": "which", "source": value}).Build())
			Expect(err).To(MatchError(And(ContainSubstring("credentials"), Not(ContainSubstring("private")))))
		}
		t.expectCalls()
	})

	It("uses the item before settings and a flag for search", func() {
		req := sdktest.NewRequest("install").Settings(map[string]string{"source": feed}).Item(map[string]string{"id": "which", "source": mirror}).Build()
		Expect(success(req).Status).To(Equal(sdk.StatusInstalled))
		req, err := sdk.RequestFromArgs("search", []string{"which", "--source=" + mirror})
		Expect(err).NotTo(HaveOccurred())
		_, err = run(req)
		Expect(err).NotTo(HaveOccurred())
		t.expectCalls("--version", lookup, "install which"+changeFlags+" --source "+mirror+stop, lookup, "--version", "search which"+flags+" --source "+mirror)
	})

	for _, cmd := range []string{"install", "ensure-installed"} {
		It("checks every ID for "+cmd+" and changes only missing packages", func() {
			t.script(lookup, "which|1.11", 0)
			req := request(cmd, "which")
			Expect(success(req).Status).To(Equal(sdk.StatusAlreadyInstalled))
			id := strings.Repeat("a", 100)
			req = sdktest.NewRequest(cmd).Scope("machine").Unattended(true).Item(sdk.PackagesItem{ID: "app", Packages: []string{"which", id}}).Build()
			result := success(req)
			Expect(result.Status).To(Equal(sdk.StatusInstalled))
			Expect(result.Changes).To(ConsistOf(HaveField("Name", id)))
			t.expectCalls("--version", lookup, "--version", lookup, "list "+id+" --exact --limit-output"+flags, "install "+id+changeFlags+" --source "+feed+stop, lookupOf(id))
		})
	}
	It("upgrades only the IDs in a structured app through its own feed", func() {
		t.script(lookup, "which|1.10", 0)
		req := sdktest.NewRequest("upgrade").Scope("system").Item(map[string]any{
			"id": "native-which", "packages": []string{"which"}, "source": mirror,
		}).Build()
		result := success(req)
		Expect(result.Item).To(Equal("native-which"))
		Expect(result.Status).To(Equal(sdk.StatusUpgraded))
		t.expectCalls("--version", lookup, "upgrade which"+changeFlags+" --source "+mirror+strict, lookup)
	})

	It("accepts the source flag carried in catalog options", func() {
		req := sdktest.NewRequest("install").Item(sdk.PackagesItem{ID: "which", Options: map[string]any{"source": mirror, "scope": "system"}}).Build()
		Expect(success(req).Status).To(Equal(sdk.StatusInstalled))
		t.expectCalls("--version", lookup, "install which"+changeFlags+" --source "+mirror+stop, lookup)
	})

	It("omits a repository action for the default feed", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin.NewPlugin(), request("install", "which"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(ConsistOf(HaveField("Kind", sdk.ActionPackage)))
		Expect(desc.Downloads).To(ConsistOf(HaveField("URL", feed)))
		t.expectCalls()
	})

	It("stops when cancelled after a native call", func() {
		_, err := plugin.NewPlugin().ExecuteRequest(t.rec.CancelAfter("choco", 2), request("install", "which"), nil)
		Expect(err).To(Equal(context.Canceled))
		t.expectCalls("--version", lookup)
	})

	for _, cmd := range []string{"upgrade", "uninstall"} {
		It("refuses to "+cmd+" missing packages", func() {
			_, err := run(request(cmd, "which"))
			Expect(err).To(MatchError(ContainSubstring("which is not installed")))
			t.expectCalls("--version", lookup)
		})
	}

	DescribeTable("verifies the installed version after upgrading", func(after string, code int, status sdk.ResultStatus) {
		t.script(lookup, "which|1.10", 0)
		t.script(upgrade, "Chocolatey upgraded 0/1 packages. \r\n See the log for details.", code)
		t.after = &sdktest.Response{Stdout: "which|" + after}
		output := sdktest.CaptureStdout(GinkgoT(), func() { Expect(success(request("upgrade", "which")).Status).To(Equal(status)) })
		if status == sdk.StatusAlreadyInstalled {
			Expect(output).To(ContainSubstring("already up to date (it may be pinned)"))
		}
		t.expectCalls("--version", lookup, upgrade, lookup)
	}, Entry("changed", "1.11", 0, sdk.StatusUpgraded), Entry("unchanged", "1.10", 0, sdk.StatusAlreadyInstalled), Entry("enhanced no-op", "1.10", 2, sdk.StatusAlreadyInstalled))

	It("retains a failed post-upgrade check", func() {
		t.script(lookup, "which|1.10", 0)
		t.after = &sdktest.Response{ExitCode: 44}
		_, err := run(request("upgrade", "which"))
		Expect(sdk.ExitStatus(err)).To(Equal(44))
	})

	DescribeTable("never treats a failure as success", func(cmd, argv string, code int) {
		if cmd == "upgrade" {
			t.script(lookup, "which|1.10", 0)
		}
		t.script(argv, "", code)
		_, err := run(request(cmd, "which", "other"))
		Expect(err).To(HaveOccurred())
		Expect(sdk.ExitStatus(err)).To(Equal(code))
		if code == 350 || code == 1604 {
			Expect(err.Error()).To(ContainSubstring("restart Windows first"))
		}
		Expect(t.rec.Calls("choco")).ToNot(ContainElement(HaveField("Args", ContainElement("other"))))
	}, Entry("version", "list", "--version", 12), Entry("list", "install", lookup, 42), Entry("search", "search", "search which"+flags+" --source "+feed, 35), Entry("pending", "install", install, 350), Entry("incomplete", "upgrade", upgrade, 1604), Entry("installer 2", "upgrade", upgrade, 2), Entry("installer 1605", "install", install, 1605), Entry("installer 1614", "install", install, 1614))

	It("refuses ambiguous inventory", func() {
		t.script(lookup, "different|1.0", 0)
		_, err := run(request("install", "which"))
		Expect(err).To(HaveOccurred())
		t.expectCalls("--version", lookup)
	})

	for _, code := range []int{0, 1605, 1614} {
		It(fmt.Sprintf("accepts uninstall status %d without removing dependencies", code), func() {
			t.script(lookup, "which|1.11", 0)
			t.script(remove, "", code)
			Expect(success(request("uninstall", "which")).Status).To(Equal(sdk.StatusRemoved))
			t.expectCalls("--version", lookup, remove, lookup)
		})
	}

	DescribeTable("keeps a completed change and its restart through the batch", func(cmd, argv string, code int, status sdk.ResultStatus) {
		if cmd != "install" {
			t.script(lookup, "which|1.10", 0)
			t.script("list other --exact --limit-output"+flags, "other|1.0", 0)
		}
		t.script(argv, "", code)
		req := sdktest.NewRequest(cmd).Scope("system").Item(sdk.PackagesItem{ID: "app", Packages: []string{"which", "other"}}).Build()
		notice := captureNotice(func() {
			result := success(req)
			Expect(result.Status).To(Equal(status))
			Expect(result.Data).To(MatchJSON(fmt.Sprintf(`{"restart_required":true,"exit_code":%d}`, code)))
		})
		Expect(notice).To(Equal("Notice: Restart Windows to finish changes to which.\n"))
	}, Entry("install", "install", install, 3010, sdk.StatusInstalled), Entry("upgrade", "upgrade", upgrade, 1641, sdk.StatusUpgraded), Entry("uninstall", "uninstall", remove, 3010, sdk.StatusRemoved))

	DescribeTable("checks the package after every accepted exit code", func(cmd, argv string, code int, after, message string) {
		if cmd != "install" {
			t.script(lookup, "which|1.10", 0)
		}
		t.script(argv, "", code)
		t.after = &sdktest.Response{Stdout: after}
		notice := captureNotice(func() {
			_, err := run(request(cmd, "which"))
			Expect(err).To(MatchError(And(ContainSubstring(message), ContainSubstring(fmt.Sprintf("exit code %d", code)))))
		})
		Expect(notice).To(BeEmpty())
		t.expectCalls("--version", lookup, argv, lookup)
	}, Entry("install", "install", install, 0, "", "not installed after choco install"),
		Entry("install after a dependency's restart", "install", install, 3010, "", "not installed after choco install"),
		Entry("upgrade after a dependency's restart", "upgrade", upgrade, 3010, "which|1.10", "still at 1.10"),
		Entry("upgrade that removed it", "upgrade", upgrade, 0, "", "not installed after choco upgrade"),
		Entry("uninstall", "uninstall", remove, 0, "which|1.10", "still installed"),
		Entry("uninstall that found nothing", "uninstall", remove, 1605, "which|1.10", "still installed"),
		Entry("uninstall with a restart", "uninstall", remove, 1641, "which|1.10", "still installed"))

	It("doesn't call a package up to date that the feed doesn't have", func() {
		t.script(lookup, "which|1.10", 0)
		t.script(upgrade, "Chocolatey upgraded 0/0 packages.", 0)
		t.after = &sdktest.Response{Stdout: "which|1.10"}
		_, err := run(request("upgrade", "which"))
		Expect(err).To(MatchError(ContainSubstring("still at 1.10")))
	})

	It("reads a list with headers", func() {
		t.script(lookup, "Id|Version\r\nwhich|1.10\r\n", 0)
		Expect(success(request("is-installed", "which")).Status).To(Equal(sdk.StatusInstalled))
		t.script(lookup, "Id|Version\r\n", 0)
		Expect(success(request("is-installed", "which")).Status).To(Equal(sdk.StatusNotInstalled))
	})

	It("finishes an uninstall that failed halfway", func() {
		t.script(lookupOf("other"), "other|1.0", 0)
		result := success(sdktest.NewRequest("uninstall").Item(sdk.PackagesItem{ID: "app", Packages: []string{"which", "other"}}).Build())
		Expect(result.Status).To(Equal(sdk.StatusRemoved))
		Expect(result.Changes).To(ConsistOf(HaveField("Name", "other")))
	})

	It("reports an application that Chocolatey left installed", func() {
		t.script(lookup, "which|1.10", 0)
		t.script(remove, " Skipping auto uninstaller - Installer type was not detected and no silent uninstall key exists.\r\nChocolatey uninstalled 1/1 packages.", 0)
		_, err := run(request("uninstall", "which"))
		Expect(err).To(MatchError(ContainSubstring("application is still installed")))
	})

	It("answers queries during a dry run", func() {
		t.script(lookup, "which|1.10", 0)
		req := sdktest.NewRequest("is-installed").Item(sdk.PackagesItem{ID: "which"}).DryRun(true).Build()
		Expect(success(req).Status).To(Equal(sdk.StatusInstalled))
		for _, cmd := range []string{"list", "search"} {
			_, err := run(sdktest.NewRequest(cmd).Item(sdk.PackagesItem{ID: "which"}).DryRun(true).Build())
			Expect(err).NotTo(HaveOccurred())
		}
		t.expectCalls("--version", lookup, "--version", "list which"+flags, "--version", "search which"+flags+" --source "+feed)
	})

	It("removes a package although the configured source is not usable", func() {
		t.script(lookup, "which|1.10", 0)
		req := sdktest.NewRequest("uninstall").Settings(map[string]string{"source": "local"}).Item(sdk.PackagesItem{ID: "which"}).Build()
		Expect(success(req).Status).To(Equal(sdk.StatusRemoved))
		req.Command = "install"
		_, err := run(req)
		Expect(err).To(MatchError(ContainSubstring("HTTPS")))
	})

	It("keeps a failure after a restart", func() {
		t.script(install, "", 3010)
		t.script("install other"+changeFlags+" --source "+feed+stop, "", 57)
		_, err := run(sdktest.NewRequest("install").Item(sdk.PackagesItem{Packages: []string{"which", "other"}}).Build())
		Expect(sdk.ExitStatus(err)).To(Equal(57))
	})
})

func captureNotice(fn func()) string {
	GinkgoHelper()
	r, w, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	defer r.Close()
	prev := os.Stderr
	defer func() { os.Stderr = prev; w.Close() }()
	os.Stderr = w
	fn()
	Expect(w.Close()).To(Succeed())
	var out bytes.Buffer
	_, err = io.Copy(&out, r)
	Expect(err).NotTo(HaveOccurred())
	return out.String()
}
