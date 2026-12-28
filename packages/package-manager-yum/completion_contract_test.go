package main_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	main "github.com/jameswlane/devex/packages/package-manager-yum"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
)

var _ = Describe("YUM completion contracts", func() {
	var (
		plugin   *main.YumPlugin
		recorder *sdktest.Recorder
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "yum", "dnf", "rpm", "yum-config-manager")
		plugin = main.NewYumPlugin()
	})

	It("queries every requested package with rpm without elevation", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandIsInstalled, "git", "vim.x86_64"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{
			{Args: []string{"-q", "--", "git"}},
			{Args: []string{"-q", "--", "vim.x86_64"}},
		}))
		Expect(recorder.Calls("yum")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("aggregates missing packages with not_installed results and exit 0", func() {
		for _, pkg := range []string{"missing", "absent"} {
			recorder.Script("rpm", []string{"-q", "--", pkg}, sdktest.Response{ExitCode: 1, Stdout: "package is not installed\n"})
		}
		resp, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandIsInstalled, "missing", "git", "absent"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"missing", "absent"}))
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("preserves RPM query failures rather than reporting absence",
		func(code int, stderr string) {
			recorder.Script("rpm", []string{"-q", "--", "git"}, sdktest.Response{ExitCode: code, Stderr: stderr})
			var out, errBuf bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, yumReq(sdk.CommandIsInstalled, "git"), &out, &errBuf)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(code))
		},
		Entry("database failure", 1, "cannot open RPM database"),
		Entry("other failure", 2, "query failed"),
	)

	DescribeTable("rejects malformed RPM queries before execution",
		func(args []string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandIsInstalled, args...))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("rpm")).To(BeEmpty())
		},
		Entry("empty query", nil),
		Entry("query options", []string{"--all"}),
		Entry("valid then invalid query", []string{"git", "x;id"}),
	)

	It("adds an HTTPS repository through yum-config-manager with elevation", func() {
		repository := "https://example.org/repo.repo"
		_, err := sdktest.RunProvider(context.Background(), plugin, yumReq("add-repository", repository))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("yum-config-manager")).To(Equal([]sdktest.Call{{
			Args:               []string{"--add-repo", repository},
			ElevationRequested: true,
		}}))
		Expect(recorder.Calls("yum")).To(BeEmpty())
	})

	It("propagates yum-config-manager failures", func() {
		repository := "https://example.org/repo.repo"
		recorder.Script("yum-config-manager", []string{"--add-repo", repository}, sdktest.Response{ExitCode: 42, Stderr: "repository failed\n"})
		var stdout, stderr bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, yumReq("add-repository", repository), &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(42))
	})

	DescribeTable("rejects unsafe repository arguments before execution",
		func(args []string) {
			_, err := sdktest.RunProvider(context.Background(), plugin, yumReq("add-repository", args...))
			Expect(err).To(HaveOccurred())
			Expect(recorder.Calls("yum-config-manager")).To(BeEmpty())
			Expect(recorder.Calls("sudo")).To(BeEmpty())
		},
		Entry("missing repository", nil),
		Entry("extra repository", []string{"a", "b"}),
		Entry("HTTP repository", []string{"http://example.org/repo.repo"}),
		Entry("base URL rather than repo file", []string{"https://example.org/packages"}),
		Entry("repository credentials", []string{"https://user:pass@example.org/repo.repo"}),
	)

	for _, mode := range []string{"setting", "DEVEX_UNATTENDED", "CI"} {
		mode := mode
		for _, contract := range contracts {
			contract := contract
			if contract.command == "search" || contract.command == sdk.CommandList {
				continue
			}
			It(fmt.Sprintf("preserves noninteractive %s execution with %s", contract.command, mode), func() {
				b := sdktest.NewRequest(contract.command)
				for _, pkg := range contract.args {
					b.Item(sdk.PackagesItem{ID: pkg, Packages: []string{pkg}})
				}
				switch mode {
				case "setting":
					b.Settings(main.YumSettings{NonInteractive: true})
				case "DEVEX_UNATTENDED":
					GinkgoT().Setenv(mode, "1")
				default:
					GinkgoT().Setenv(mode, "true")
				}
				sdktest.CloseStdin(GinkgoT())
				_, err := sdktest.RunProvider(context.Background(), plugin, b.Build())
				Expect(err).NotTo(HaveOccurred())
				calls := recorder.Calls("yum")
				Expect(calls).To(Equal([]sdktest.Call{{Args: contract.nativeArgv, ElevationRequested: contract.elevated}}))
				Expect(calls[0].Args).NotTo(ContainElement("--non-interactive"))
			})
		}
	}

	It("uses the dnf alias in unattended mode with stdin closed", func() {
		yum, err := exec.LookPath("yum")
		Expect(err).NotTo(HaveOccurred())
		Expect(os.Remove(yum)).To(Succeed())
		GinkgoT().Setenv("CI", "true")
		sdktest.CloseStdin(GinkgoT())
		_, err = sdktest.RunProvider(context.Background(), plugin, yumReq(sdk.CommandInstall, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"install", "--assumeyes", "git"}, ElevationRequested: true}}))
	})
})
