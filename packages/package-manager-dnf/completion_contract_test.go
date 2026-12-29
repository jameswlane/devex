package main_test

import (
	"bytes"
	"context"
	"fmt"
	"slices"

	main "github.com/jameswlane/devex/packages/package-manager-dnf"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("DNF completion contracts", func() {
	var recorder *sdktest.Recorder
	var plugin *main.DnfPlugin
	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "dnf", "rpm")
		plugin = main.NewDnfPlugin()
	})

	It("queries every requested package without elevation", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandIsInstalled, "git", "vim.x86_64"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(Equal([]sdktest.Call{
			{Args: []string{"-q", "--", "git"}},
			{Args: []string{"-q", "--", "vim.x86_64"}},
		}))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("aggregates missing packages with not_installed results and exit 0", func() {
		for _, pkg := range []string{"missing", "absent"} {
			recorder.Script("rpm", []string{"-q", "--", pkg}, sdktest.Response{ExitCode: 1, Stdout: "package is not installed\n"})
		}
		resp, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(sdk.CommandIsInstalled, "missing", "git", "absent"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.MissingItems()).To(Equal([]string{"missing", "absent"}))
		resGit, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(resGit.Status).To(Equal(sdk.StatusInstalled))
	})

	DescribeTable("preserves query failures rather than reporting absence", func(code int, stderr string) {
		recorder.Script("rpm", []string{"-q", "--", "git"}, sdktest.Response{ExitCode: code, Stderr: stderr})
		var out, errBuf bytes.Buffer
		_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, dnfReq(sdk.CommandIsInstalled, "git"), &out, &errBuf)
		Expect(err).NotTo(HaveOccurred())
		Expect(exitCode).To(Equal(code))
	}, Entry("database failure", 1, "cannot open RPM database"), Entry("other failure", 2, "query failed"))

	type contract struct {
		command, value, executable string
		argv                       []string
		version                    string
	}
	contracts := []contract{
		{"enable-copr", "owner/project", "dnf", []string{"copr", "enable", "-y", "owner/project"}, ""},
		{"import-key", "https://example.org/key.asc", "rpm", []string{"--import", "https://example.org/key.asc"}, ""},
		{"import-key", "/etc/pki/rpm-gpg/key", "rpm", []string{"--import", "/etc/pki/rpm-gpg/key"}, ""},
		{"enable-repository", "updates", "dnf", []string{"config-manager", "--set-enabled", "updates"}, "4.21.1"},
		{"enable-repository", "updates", "dnf", []string{"config-manager", "setopt", "updates.enabled=1"}, "dnf5 version 5.2.8.1\ndnf5 plugin API version 2.0"},
		{"add-repository", "https://example.org/repo.repo", "dnf", []string{"config-manager", "--add-repo", "https://example.org/repo.repo"}, "4.21.1"},
		{"add-repository", "https://example.org/repo.repo", "dnf", []string{"config-manager", "addrepo", "--from-repofile=https://example.org/repo.repo"}, "5.2.8.1"},
	}
	for _, c := range contracts {
		c := c
		for _, mode := range []string{"interactive", "setting", "DEVEX_UNATTENDED", "CI"} {
			mode := mode
			It(fmt.Sprintf("runs %s %s on %s (%s) with exact argv and elevation", c.command, c.value, c.version, mode), func() {
				if c.version != "" {
					recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: c.version})
				}
				b := sdktest.NewRequest(c.command).Item(sdk.PackagesItem{ID: c.value, Packages: []string{c.value}})
				if mode == "setting" {
					b.Settings(main.DnfSettings{NonInteractive: true})
				} else if mode != "interactive" {
					if mode == "DEVEX_UNATTENDED" {
						GinkgoT().Setenv(mode, "1")
					} else {
						GinkgoT().Setenv(mode, "true")
					}
				}
				if mode != "interactive" {
					sdktest.CloseStdin(GinkgoT())
				}
				_, err := sdktest.RunProvider(context.Background(), plugin, b.Build())
				Expect(err).NotTo(HaveOccurred())
				expected := []sdktest.Call{{Args: c.argv, ElevationRequested: true}}
				if c.version != "" {
					expected = append([]sdktest.Call{{Args: []string{"--version"}}}, expected...)
				}
				Expect(recorder.Calls(c.executable)).To(Equal(expected))
			})
		}
		It(fmt.Sprintf("propagates %s native failure (%s, %s)", c.command, c.value, c.version), func() {
			recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: c.version})
			recorder.Script(c.executable, c.argv, sdktest.Response{ExitCode: 42})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, dnfReq(c.command, c.value), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(42))
		})
	}

	DescribeTable("rejects unsafe or malformed arguments before execution", func(command string, args []string) {
		_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq(command, args...))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(BeEmpty())
		Expect(recorder.Calls("rpm")).To(BeEmpty())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	},
		Entry("empty query", sdk.CommandIsInstalled, nil),
		Entry("query options", sdk.CommandIsInstalled, []string{"--all"}),
		Entry("valid then invalid query", sdk.CommandIsInstalled, []string{"git", "x;id"}),
		Entry("missing repo", "add-repository", nil),
		Entry("extra repo", "add-repository", []string{"a", "b"}),
		Entry("http repo", "add-repository", []string{"http://example.org/r.repo"}),
		Entry("baseurl rather than repofile", "add-repository", []string{"https://example.org/packages"}),
		Entry("repo credentials", "add-repository", []string{"https://user:pass@example.org/r.repo"}),
		Entry("repo glob", "enable-repository", []string{"*"}),
		Entry("repo option injection", "enable-repository", []string{"--nogpgcheck"}),
		Entry("repo setting injection", "enable-repository", []string{"repo.enabled=0"}),
		Entry("copr missing owner", "enable-copr", []string{"project"}),
		Entry("copr option injection", "enable-copr", []string{"-y/project"}),
		Entry("copr shell injection", "enable-copr", []string{"owner/project;id"}),
		Entry("key option injection", "import-key", []string{"--eval"}),
		Entry("relative key", "import-key", []string{"key.asc"}),
		Entry("key traversal", "import-key", []string{"/etc/../key"}),
		Entry("http key", "import-key", []string{"http://example.org/key"}),
	)

	It("does not mutate repositories when version probing fails", func() {
		recorder.Script("dnf", []string{"--version"}, sdktest.Response{ExitCode: 42})
		_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq("enable-repository", "updates"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("dnf")).To(Equal([]sdktest.Call{{Args: []string{"--version"}}}))
	})

	It("rejects unsupported version output", func() {
		recorder.Script("dnf", []string{"--version"}, sdktest.Response{Stdout: "unknown"})
		_, err := sdktest.RunProvider(context.Background(), plugin, dnfReq("enable-repository", "updates"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandUpgrade, "update"} {
		command := command
		It("honors non_interactive setting for "+command, func() {
			sdktest.CloseStdin(GinkgoT())
			installedQuery := []string{"repoquery", "--installed", "--quiet", "--cacheonly", "git"}
			recorder.Script("dnf", installedQuery, sdktest.Response{Stdout: "git-0:2.49.0-1.fc42.x86_64\n"})
			req := sdktest.NewRequest(command).Settings(main.DnfSettings{NonInteractive: true})
			if command != "update" {
				req.Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}})
			}
			_, err := sdktest.RunProvider(context.Background(), plugin, req.Build())
			Expect(err).NotTo(HaveOccurred())
			calls := recorder.Calls("dnf")
			Expect(calls).NotTo(BeEmpty())
			for _, call := range calls {
				Expect(call.Args).NotTo(ContainElement("--non-interactive"))
				Expect(call.ElevationRequested).To(Equal(!slices.Equal(call.Args, installedQuery)))
			}
		})
	}
})
