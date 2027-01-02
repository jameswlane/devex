package main_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"

	"path/filepath"
	"slices"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-rpm"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/rpmtest"
)

func rpmRecorder() *sdktest.Recorder {
	GinkgoHelper()
	recorder := sdktest.NewRecorder(GinkgoT(), "rpm", "rpmkeys")
	recorder.Fallback("rpmkeys", sdktest.Response{Stdout: "./package.rpm:\n    Header V4 RSA/SHA256 Signature, key ID e6420c42: OK\n"})
	GinkgoT().Chdir(GinkgoT().TempDir())
	Expect(os.Mkdir("testdata", 0o700)).To(Succeed())
	Expect(os.WriteFile("testdata/git.rpm", []byte("\xed\xab\xee\xdbfixture"), 0o600)).To(Succeed())
	return recorder
}

func rpmReq(command string, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
	}
	return b.Build()
}

// operationContract pins the exact native argv and elevation of one advertised
// command that runs rpm.
type operationContract struct {
	command    string
	args       []string
	nativeArgv []string
	elevated   bool
	env        []string
}

func (c operationContract) expected(checkedPath func() string) []string {
	if c.command != sdk.CommandInstall && c.command != sdk.CommandUpgrade {
		return c.nativeArgv
	}
	path := checkedPath()
	Expect(path).NotTo(Equal(c.args[0]))
	Expect(path).NotTo(BeAnExistingFile())
	return append(slices.Clone(c.nativeArgv), path)
}

var contracts = []operationContract{
	{command: sdk.CommandInstall, args: []string{"testdata/git.rpm"}, nativeArgv: []string{"--install", "--nomanifest"}, elevated: true},
	{command: sdk.CommandUpgrade, args: []string{"testdata/git.rpm"}, nativeArgv: []string{"--upgrade", "--nomanifest"}, elevated: true},
	{command: sdk.CommandUninstall, args: []string{"git", "vim"}, nativeArgv: []string{"--erase", "git", "vim"}, elevated: true},
	{command: sdk.CommandList, nativeArgv: []string{"--query", "--all"}},
	{command: sdk.CommandIsInstalled, args: []string{"git"}, nativeArgv: []string{"--query", "git"}, env: []string{"LC_ALL=C"}},
}

// unsupported maps advertised commands that never run rpm to the
// guidance their error must contain.
var unsupported = map[string]string{
	"update": "use the dnf or zypper plugin to update repositories",
	"search": "use the dnf or zypper plugin to search",
}

var _ = Describe("RPM command contracts", func() {
	var (
		checkedPath func() string
		plugin      *main.RpmPlugin
		recorder    *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = rpmRecorder()
		checkedPath = rpmtest.TrackCheckedPath()
		plugin = main.NewRpmPlugin()
	})

	expectNoNativeCalls := func() {
		GinkgoHelper()
		Expect(recorder.Calls("rpm")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	}

	It("exposes protocol v2 manifest fields and has a contract for every advertised command", func() {
		info := plugin.Info()
		Expect(info.APIVersion).To(Equal(sdk.APIVersion))
		Expect(info.Provides).To(Equal([]string{"rpm"}))
		Expect(info.Roles).To(Equal([]string{"system-packages"}))
		Expect(info.SupportsDescribe).To(BeTrue())

		covered := []string{sdk.CommandEnsureInstalled}
		covered = slices.Grow(covered, len(contracts)+len(unsupported))
		for _, contract := range contracts {
			covered = append(covered, contract.command)
		}
		for command := range unsupported {
			covered = append(covered, command)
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

	It("supports dry_run and describe without invoking rpm", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Item(sdk.PackagesItem{ID: "testdata/git.rpm", Packages: []string{"testdata/git.rpm"}}).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))

		desc, err := sdktest.DescribeProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(1))
		expectNoNativeCalls()
	})

	It("previews the resolved name without erasing an RPM", func() {
		args := []string{"--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}", "testdata/git.rpm"}
		recorder.Script("rpm", args, sdktest.Response{Stdout: "git"})
		req := rpmReq(sdk.CommandUninstall, "testdata/git.rpm")
		req.Options.DryRun = true
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results[0].Changes[0].Name).To(Equal("git"))
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	It("resolves file identity without elevation before querying or erasing by name", func() {
		recorder.Script("rpm", []string{"--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}", "testdata/git.rpm"}, sdktest.Response{Stdout: "git"})
		for _, command := range []string{sdk.CommandIsInstalled, sdk.CommandUninstall} {
			_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(command, "testdata/git.rpm"))
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(recorder.Calls("rpm")).To(ContainElements(sdktest.Call{Args: []string{"--query", "git"}}, sdktest.Call{Args: []string{"--erase", "git"}, ElevationRequested: true}))
	})
	It("refuses to query remote or missing RPM files", func() {
		for _, file := range []string{"https://example.invalid/tool.rpm", "missing.rpm"} {
			_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandUninstall, file))
			Expect(err).To(MatchError(ContainSubstring("set uninstall_command")))
		}
		expectNoNativeCalls()
	})
	It("reports already_installed and installs only missing items in ensure-installed", func() {
		recorder.Fallback("rpm", sdktest.Response{Stdout: "git\n"})
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{Stdout: "git-2.51.0-1.fc44.x86_64\n"})
		resp, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandEnsureInstalled, "testdata/git.rpm"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(Equal([]sdk.Result{{Item: "testdata/git.rpm", Status: sdk.StatusAlreadyInstalled}}))

		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n"})
		resp, err = sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandEnsureInstalled, "testdata/git.rpm"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("rpm")).To(ContainElement(sdktest.Call{Args: []string{"--install", "--nomanifest", checkedPath()}, ElevationRequested: true}))
	})

	for _, contract := range contracts {
		contract := contract
		It(fmt.Sprintf("honors the exact native argv and elevation for %s", contract.command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(contract.command, contract.args...))
			Expect(err).NotTo(HaveOccurred())
			Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{{
				Args:               contract.expected(checkedPath),
				ElevationRequested: contract.elevated,
			}}))
		})

		It(fmt.Sprintf("advertises the execution privilege used by %s", contract.command), func() {
			privilege := sdk.PluginOperationPrivilege(plugin.Info(), sdk.Request{Command: contract.command})
			Expect(privilege).NotTo(BeNil())
			scope := sdk.ScopeUser
			if contract.elevated {
				scope = sdk.ScopeSystem
			}
			Expect(privilege.Scope).To(Equal(scope))
		})

		It(fmt.Sprintf("propagates the native exit status from %s", contract.command), func() {
			recorder.Fallback("rpm", sdktest.Response{ExitCode: 42, Stderr: "rpm failed\n"})
			var stdout, stderr bytes.Buffer
			resp, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, rpmReq(contract.command, contract.args...), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
			Expect(resp.Err()).To(MatchError(ContainSubstring("exit status 42")))
			Expect(recorder.Calls("rpm")).To(HaveLen(1))
		})

		It(fmt.Sprintf("does not launch %s after cancellation", contract.command), func() {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := sdktest.RunProvider(ctx, plugin, rpmReq(contract.command, contract.args...))
			Expect(err).To(MatchError(ContainSubstring("context canceled")))
			expectNoNativeCalls()
		})
	}

	for command, guidance := range unsupported {
		command, guidance := command, guidance
		It(fmt.Sprintf("rejects unsupported %s with guidance and no native call", command), func() {
			_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(command).Build())
			Expect(err).To(MatchError(ContainSubstring(guidance)))
			Expect(err.Error()).NotTo(ContainSubstring("unknown command"))
			expectNoNativeCalls()
		})
	}

	DescribeTable("rejects invalid input without invoking rpm",
		func(command string, args []string, message string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(command, args...))
			Expect(err).To(MatchError(ContainSubstring(message)))
			expectNoNativeCalls()
		},
		Entry("install without packages", sdk.CommandInstall, nil, "no packages specified"),
		Entry("uninstall without packages", sdk.CommandUninstall, nil, "no packages specified"),
		Entry("is-installed without packages", sdk.CommandIsInstalled, nil, "no packages specified"),
		Entry("install by repository name", sdk.CommandInstall, []string{"git"}, "is not an .rpm file"),
		Entry("install with an option-like file", sdk.CommandInstall, []string{"--nodeps.rpm"}, "invalid package name"),
		Entry("install with a blank file", sdk.CommandInstall, []string{""}, "invalid package name"),
		Entry("install with a missing file", sdk.CommandInstall, []string{"testdata/missing.rpm"}, "does not exist"),
		Entry("uninstall with an option-like package", sdk.CommandUninstall, []string{"--nodeps"}, "invalid package name"),
		Entry("uninstall with a blank package", sdk.CommandUninstall, []string{""}, "invalid package name"),
		Entry("is-installed with an option-like package", sdk.CommandIsInstalled, []string{"--query"}, "invalid package name"),
		Entry("is-installed with a blank package", sdk.CommandIsInstalled, []string{""}, "invalid package name"),
		Entry("list with arguments", sdk.CommandList, []string{"git"}, "list takes no arguments"),
	)

	It("rejects a directory even when its name ends in .rpm", func() {
		directory := filepath.Join(GinkgoT().TempDir(), "directory.rpm")
		Expect(os.Mkdir(directory, 0o700)).To(Succeed())
		_, err := sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandInstall, directory))
		Expect(err).To(MatchError(ContainSubstring("not a regular file")))
		expectNoNativeCalls()
	})

	It("rejects insecure RPM URLs without exposing credentials", func() {
		file := "http://example.test/pkg.RPM?token=signed#download"
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandInstall).Item(sdk.PackagesItem{ID: "tool", Packages: []string{file}}).Build())
		Expect(err).To(MatchError(And(ContainSubstring("HTTPS"), Not(ContainSubstring("token")))))
		expectNoNativeCalls()
	})

	It("explains dependency failures while preserving native stderr", func() {
		nativeStderr := "error: Failed dependencies:\n\tlibexample.so()(64bit) is needed by git-1.0-1.x86_64\n"
		recorder.Fallback("rpm", sdktest.Response{ExitCode: 1, Stderr: nativeStderr})
		var err error
		stderr := captureStderr(func() {
			_, err = sdktest.RunProvider(context.Background(), plugin, rpmReq(sdk.CommandInstall, "testdata/git.rpm"))
		})
		Expect(err).To(MatchError(And(
			ContainSubstring("rpm does not resolve dependencies"),
			ContainSubstring("dnf or zypper"),
			ContainSubstring("dnf install ./file.rpm"),
			ContainSubstring("exit status 1"),
		)))
		Expect(stderr).To(Equal(nativeStderr))
	})

	It("rejects an unknown command", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest("unknown").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
		expectNoNativeCalls()
	})
})

func captureStderr(fn func()) string {
	GinkgoHelper()
	reader, writer, err := os.Pipe()
	Expect(err).NotTo(HaveOccurred())
	output := make(chan []byte, 1)
	go func() {
		data, _ := io.ReadAll(reader)
		_ = reader.Close()
		output <- data
	}()
	original := os.Stderr
	os.Stderr = writer
	defer func() { os.Stderr = original }()
	fn()
	Expect(writer.Close()).To(Succeed())
	return string(<-output)
}

var _ = DescribeTable("Structured RPM package queries", func(source string, urlOnly bool) {
	recorder := sdktest.NewRecorder(GinkgoT(), "rpm")
	item := map[string]any{"id": "catalog-id", "options": map[string]any{"uninstall_command": "mytool"}}
	if urlOnly {
		item["url"] = source
	} else {
		item["packages"] = []string{source}
	}
	request := func(command string) sdk.Request { return sdktest.NewRequest(command).Item(item).Build() }
	plugin := main.NewRpmPlugin()
	ctx := context.Background()
	_, err := sdktest.RunProvider(ctx, plugin, request(sdk.CommandIsInstalled))
	Expect(err).NotTo(HaveOccurred())
	desc, err := sdktest.DescribeProvider(ctx, plugin, request(sdk.CommandUninstall))
	Expect(err).NotTo(HaveOccurred())
	Expect(desc.Actions).To(HaveExactElements(HaveField("Target", "mytool")))
	_, err = sdktest.RunProvider(ctx, plugin, request(sdk.CommandUninstall))
	Expect(err).NotTo(HaveOccurred())
	Expect(recorder.Calls("rpm")).To(HaveExactElements(
		HaveField("Args", []string{"--query", "mytool"}), HaveField("Args", []string{"--erase", "mytool"})))
}, Entry("removed local file", "gone.rpm", false), Entry("package URL", "https://vendor.test/tool.rpm", false), Entry("URL only", "https://vendor.test/tool.rpm", true))
var _ = Describe("RPM downloads", func() { rpmtest.ResultIDs(func() sdk.RequestHandler { return main.NewRpmPlugin() }) })

var _ = Describe("RPM catalog sources", func() {
	It("rejects a URL that cannot represent several package names", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Item(map[string]any{"url": "https://vendor.test/tool.rpm", "packages": []string{"one", "two"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring("at most one package")))
	})
	It("never treats a URL-only catalog ID as an installed package name", func() {
		recorder := rpmRecorder()
		plugin := main.NewRpmPlugin()
		for _, command := range []string{sdk.CommandUninstall, sdk.CommandIsInstalled} {
			req := sdktest.NewRequest(command).Item(map[string]any{"id": "git", "url": "https://vendor.test/tool.rpm"}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(MatchError(ContainSubstring("set uninstall_command")))
			if command == sdk.CommandUninstall {
				_, err = sdktest.DescribeProvider(context.Background(), plugin, req)
				Expect(err).To(MatchError(ContainSubstring("set uninstall_command")))
			}
		}
		Expect(recorder.Calls("rpm")).To(BeEmpty())
	})
	It("ensures known names offline even when the source file is gone", func() {
		recorder := rpmRecorder()
		const address = "https://offline.invalid/tool.rpm"
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Item(map[string]any{"id": "first", "packages": []string{"gone.rpm"}, "options": map[string]any{"uninstall_command": "one"}}).
			Item(map[string]any{"id": "second", "url": address, "packages": []string{"two"}}).
			Item(map[string]any{"id": "third", "url": address, "options": map[string]any{"uninstall_command": "three"}}).
			Build()
		req.Options.Offline = true
		resp, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(
			sdk.Result{Item: "first", Status: sdk.StatusAlreadyInstalled},
			sdk.Result{Item: "second", Status: sdk.StatusAlreadyInstalled},
			sdk.Result{Item: "third", Status: sdk.StatusAlreadyInstalled}))
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(HaveExactElements(
			HaveField("Args", []string{"--query", "one"}), HaveField("Args", []string{"--query", "two"}), HaveField("Args", []string{"--query", "three"})))
	})
	It("queries each known name once and verifies only missing items", func() {
		recorder := rpmRecorder()
		checked := rpmtest.TrackCheckedPath()
		recorder.Script("rpm", []string{"--query", "git"}, sdktest.Response{ExitCode: 1, Stdout: "package git is not installed\n"})
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).
			Item(sdk.PackagesItem{ID: "first", Packages: []string{"testdata/git.rpm"}, Options: map[string]any{"uninstall_command": "git"}}).
			Item(sdk.PackagesItem{ID: "second", Packages: []string{"gone.rpm"}, Options: map[string]any{"uninstall_command": "other"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(HaveField("Status", sdk.StatusInstalled), HaveField("Status", sdk.StatusAlreadyInstalled)))
		Expect(recorder.Calls("rpm")).To(HaveExactElements(HaveField("Args", []string{"--query", "git"}), HaveField("Args", []string{"--query", "other"}), HaveField("Args", []string{"--install", "--nomanifest", checked()})))
	})
	It("uses the configured name for an installed check during ensure", func() {
		recorder := rpmRecorder()
		req := sdktest.NewRequest(sdk.CommandEnsureInstalled).Item(sdk.PackagesItem{ID: "demo", Packages: []string{"testdata/git.rpm"}, Options: map[string]any{"uninstall_command": "mytool"}}).Build()
		_, err := sdktest.RunProvider(context.Background(), main.NewRpmPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("rpmkeys")).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(HaveExactElements(HaveField("Args", []string{"--query", "mytool"})))
	})
})
