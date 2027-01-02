package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Provider package queries", func() {
	It("returns cancellation without item results during a dry run", func() {
		sdktest.NewRecorder(GinkgoT(), "apt-get")
		GinkgoT().Setenv("DEVEX_PRE_INSTALL_HOOKS", "")
		plugin := NewAPTPlugin()
		lists := GinkgoT().TempDir()
		plugin.SetListsDir(lists)
		Expect(os.WriteFile(filepath.Join(lists, "main_Packages"), []byte("Package: git\n"), 0600)).To(Succeed())
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		original := sdk.NewCommandContext
		DeferCleanup(func() { sdk.NewCommandContext = original })
		sdk.NewCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			cancel()
			return original(ctx, name, args...)
		}
		req := sdktest.NewRequest(sdk.CommandInstall).DryRun(true).Build()
		cc := &sdk.CommandContext{Request: req, Options: req.Options}
		items := []APTItem{{PackagesItem: sdk.PackagesItem{ID: "git"}}}
		results, err := plugin.handleInstall(ctx, cc, items, APTSettings{})
		Expect(err).To(MatchError(context.Canceled))
		Expect(results).To(BeNil())
	})
	It("rejects option-like package IDs before invoking a native tool", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		plugin := NewAPTPlugin()
		for _, command := range []string{sdk.CommandRepositoryStatus, sdk.CommandSecurityUpdates, sdk.CommandPackageInfo, sdk.CommandDependents, sdk.CommandAutoremove} {
			Expect(plugin.Info().HasCommand(command)).To(BeTrue())
			req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "--help", Packages: []string{"--help"}}).Build()
			_, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).To(HaveOccurred())
		}
	})
	It("returns native findings without elevation", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt-cache")
		args := []string{"rdepends", "--installed", "--no-recommends", "--no-suggests", "--no-breaks", "--no-conflicts", "--no-replaces", "--no-enhances", "git"}
		recorder.Script("apt-cache", args, sdktest.Response{Stdout: "git\nReverse Depends:\n  tool\n |git-lfs"})
		req := sdktest.NewRequest(sdk.CommandDependents).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(string(result.Data)).To(MatchJSON(`["tool","git-lfs"]`))
		Expect(recorder.Calls("apt-cache")).To(Equal([]sdktest.Call{{Args: args}}))
	})
	DescribeTable("reports native package details", func(command, binary string, args []string, output, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache", "dpkg")
		recorder.Script(binary, args, sdktest.Response{Stdout: output})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git", Packages: []string{"git"}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		result, ok := resp.ResultFor("git")
		Expect(ok).To(BeTrue())
		Expect(result.Status).To(Equal(sdk.StatusPlanned))
		Expect(string(result.Data)).To(ContainSubstring(expected))
	},
		Entry("apt-cache policy git", sdk.CommandRepositoryStatus, "apt-cache", []string{"policy", "git"}, "*** ppa.launchpad.net", "PPA"),
		Entry("apt list --upgradable git", sdk.CommandSecurityUpdates, "apt", []string{"list", "--upgradable", "git"}, "Listing...\ngit/noble-updates,noble-security 1:2.43.0-1ubuntu7.3 amd64 [upgradable from: 1:2.43.0-1ubuntu7.2]\n", "Security update available"),
		Entry("dpkg -l git", sdk.CommandPackageInfo, "dpkg", []string{"-l", "git"}, "git 2.45", "git 2.45"),
	)
	It("keeps orphan cleanup explicit and elevated", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt")
		plugin := NewAPTPlugin()
		req := sdk.NewRequest(sdk.CommandAutoremove)
		req.Options.DryRun = true
		_, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt")).To(BeEmpty())

		req.Options.DryRun = false
		_, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("apt")).To(ContainElement(sdktest.Call{Args: []string{"autoremove", "-y"}, ElevationRequested: true}))
	})
})

var _ = Describe("Operand and offline regressions", func() {
	DescribeTable("rejects names before running a system-wide command", func(ctx SpecContext, command, message string, dryRun bool) {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache")
		plugin := NewAPTPlugin()
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git"}).Build()
		req.Options.DryRun = dryRun
		_, err := sdktest.RunProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring(message)))
		Expect(recorder.Calls("apt")).To(BeEmpty())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("apt-cache")).To(BeEmpty())
	},
		Entry("update", "update", "update takes no arguments; it refreshes APT package lists, use upgrade to update packages", false),
		Entry("update dry run", "update", "update takes no arguments; it refreshes APT package lists, use upgrade to update packages", true),
		Entry("validate-repository", "validate-repository", "validate-repository requires sources for git", false),
		Entry("validate-repository dry run", "validate-repository", "validate-repository requires sources for git", true),
	)

	It("rejects names when describing update", func(ctx SpecContext) {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "apt-cache")
		plugin := NewAPTPlugin()
		req := sdktest.NewRequest("update").Item(sdk.PackagesItem{ID: "git"}).Build()
		_, err := sdktest.DescribeProvider(ctx, plugin, req)
		Expect(err).To(MatchError(ContainSubstring("update takes no arguments; it refreshes APT package lists, use upgrade to update packages")))
		Expect(recorder.Calls("apt")).To(BeEmpty())
		Expect(recorder.Calls("apt-get")).To(BeEmpty())
		Expect(recorder.Calls("apt-cache")).To(BeEmpty())
	})

	It("describes update without names", func(ctx SpecContext) {
		desc, err := sdktest.DescribeProvider(ctx, NewAPTPlugin(), sdktest.NewRequest("update").Build())
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(ConsistOf(HaveField("Kind", sdk.ActionRepository)))
	})

	DescribeTable("returns both request IDs", func(command string) {
		sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		req := sdktest.NewRequest(command).Items(sdk.PackagesItem{ID: "web"}, sdk.PackagesItem{ID: "server"}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(ConsistOf(HaveField("Item", "web"), HaveField("Item", "server")))
	}, Entry("search", "search"), Entry("list", "list"))

	// Every query must return the error of a command that fails, with what APT
	// said about it (#1666).
	DescribeTable("fails when its command does", func(command, tool, reason string) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache", "dpkg")
		rec.Fallback(tool, sdktest.Response{ExitCode: 100, Stderr: "E: The list of sources\nis malformed\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(And(
			HaveField("Status", sdk.StatusFailed),
			HaveField("Error", reason+": exit status 100: E: The list of sources is malformed"),
		)))
	},
		Entry("the source of a package", sdk.CommandRepositoryStatus, "apt-cache", "apt-cache policy git"),
		Entry("its updates", sdk.CommandRepositoryStatus, "apt", "apt list --upgradable git"),
		Entry("its security updates", sdk.CommandSecurityUpdates, "apt", "apt list --upgradable git"),
		Entry("its details", sdk.CommandPackageInfo, "dpkg", "dpkg -l git"),
		Entry("its dependents", sdk.CommandDependents, "apt-cache", "apt-cache rdepends --installed --no-recommends --no-suggests --no-breaks --no-conflicts --no-replaces --no-enhances git"),
	)

	DescribeTable("keeps what one check found when the other fails", func(failing, finding string) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache")
		rec.Script("apt-cache", []string{"policy", "git"}, sdktest.Response{Stdout: "git:\n *** 2.60 500\n        500 https://ppa.launchpadcontent.net/x\n"})
		rec.Script("apt", []string{"list", "--upgradable", "git"}, sdktest.Response{Stdout: "git/stable 2.61 amd64 [upgradable from: 2.60]\n"})
		args := map[string][]string{"apt-cache": {"policy", "git"}, "apt": {"list", "--upgradable", "git"}}[failing]
		rec.Script(failing, args, sdktest.Response{ExitCode: 100, Stderr: "E: broken\n"})
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(sdk.PackagesItem{ID: "git"}).Build())
		Expect(err).To(MatchError(ContainSubstring("E: broken")))
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusFailed))
		Expect(resp.Results[0].Data).To(MatchJSON(finding))
	},
		Entry("a failed source check", "apt-cache", `["Package git has available updates"]`),
		Entry("a failed update check", "apt", `["Package git installed from PPA (third-party repository)"]`),
	)
	It("reports whether the packages info shows are installed (#1551)", func() {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "dpkg-query")
		dpkg := func(name string) []string { return []string{"-W", "-f=${Status}\t${Version}\n", name} }
		rec.Fallback("dpkg-query", sdktest.Response{ExitCode: 1, Stderr: "dpkg-query: no packages found matching it"})
		for _, name := range []string{"git", "broken"} {
			rec.Script("dpkg-query", dpkg(name), sdktest.Response{Stdout: "install ok installed\t1.0\n"})
		}
		for _, name := range []string{"missing", "broken"} {
			rec.Script("apt", []string{"show", name}, sdktest.Response{ExitCode: 100})
		}
		info := func(items ...any) (sdk.Response, error) {
			return sdktest.RunProvider(context.Background(), NewAPTPlugin(), sdktest.NewRequest("info").Items(items...).Build())
		}

		resp, err := info(sdk.PackagesItem{ID: "git"}, sdk.PackagesItem{ID: "tools", Packages: []string{"git", "tree"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Item", "git"), HaveField("Status", sdk.StatusInstalled)),
			And(HaveField("Item", "tools"), HaveField("Status", sdk.StatusNotInstalled), HaveField("Error", "")),
		))

		resp, err = info(sdk.PackagesItem{ID: "missing"}, sdk.PackagesItem{ID: "broken"}, sdk.PackagesItem{ID: "git"})
		Expect(err).To(MatchError(ContainSubstring("failed to get info for broken")))
		Expect(resp.Results).To(HaveExactElements(
			And(HaveField("Status", sdk.StatusNotInstalled), HaveField("Error", ContainSubstring("missing"))),
			HaveField("Status", sdk.StatusFailed),
			HaveField("Status", sdk.StatusInstalled),
		))

		var stdout, stderr bytes.Buffer
		req := sdktest.NewRequest("info").Item(sdk.PackagesItem{ID: "missing"}).Build()
		_, code, err := sdktest.RunProviderWithIO(context.Background(), NewAPTPlugin(), req, &stdout, &stderr)
		Expect(err).NotTo(HaveOccurred())
		Expect(code).To(Equal(100))
	})

	DescribeTable("reads where the installed version came from", func(policy string, expected ...string) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache")
		rec.Script("apt-cache", []string{"policy", "git"}, sdktest.Response{Stdout: policy})
		issues, err := repositoryStatus(context.Background(), "git")
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).To(HaveExactElements(expected))
	},
		Entry("Ubuntu, while a vendor offers a newer one", `git:
  Installed: 1:2.43.0-1ubuntu7
  Candidate: 2.60
  Version table:
     2.60 500
        500 https://git.example.com/apt stable/main amd64 Packages
 *** 1:2.43.0-1ubuntu7 500
        500 http://archive.ubuntu.com/ubuntu noble/main amd64 Packages
        100 /var/lib/dpkg/status
`),
		// apt-cache policy git on Ubuntu 24.04 with ppa:git-core/ppa.
		Entry("a PPA, while Ubuntu has an older one", `git:
  Installed: 1:2.56.1-0ppa1~ubuntu24.04.1
  Candidate: 1:2.56.1-0ppa1~ubuntu24.04.1
  Version table:
 *** 1:2.56.1-0ppa1~ubuntu24.04.1 500
        500 https://ppa.launchpadcontent.net/git-core/ppa/ubuntu noble/main amd64 Packages
        100 /var/lib/dpkg/status
     1:2.43.0-1ubuntu7.5 500
        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages
`, "Package git installed from PPA (third-party repository)"),
		Entry("a pinned vendor, while Ubuntu has an older one", `git:
  Installed: 2.60
  Candidate: 2.60
  Version table:
 *** 2.60 1001
       1001 https://git.example.com/apt stable/main amd64 Packages
        100 /var/lib/dpkg/status
     1:2.43.0-1ubuntu7 500
        500 http://archive.ubuntu.com/ubuntu noble/main amd64 Packages
`, "Package git may be from non-official repository"),
		Entry("a version that Ubuntu has replaced", `git:
  Installed: 1:2.43.0-1ubuntu7.4
  Candidate: 1:2.43.0-1ubuntu7.5
  Version table:
     1:2.43.0-1ubuntu7.5 500
        500 http://security.ubuntu.com/ubuntu noble-security/main amd64 Packages
 *** 1:2.43.0-1ubuntu7.4 100
        100 /var/lib/dpkg/status
`),
		Entry("a look-alike Ubuntu host", `git:
  Installed: 2.60
  Candidate: 2.60
  Version table:
 *** 2.60 500
        500 https://ubuntu.com.evil.example/ubuntu noble/main amd64 Packages
        100 /var/lib/dpkg/status
`, "Package git may be from non-official repository"),
	)

	DescribeTable("compares installed sources against declared repositories (#1714)", func(pkg, policy string, itemSources, settingsSources []APTSource, expected ...string) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache")
		rec.Script("apt-cache", []string{"policy", pkg}, sdktest.Response{Stdout: policy})
		item := APTItem{
			PackagesItem: sdk.PackagesItem{ID: pkg, Packages: []string{pkg}},
			Sources:      itemSources,
		}
		builder := sdktest.NewRequest(sdk.CommandRepositoryStatus).Item(item)
		if len(settingsSources) > 0 {
			builder = builder.Settings(APTSettings{Sources: settingsSources})
		}
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), builder.Build())
		Expect(err).NotTo(HaveOccurred())
		res, ok := resp.ResultFor(pkg)
		Expect(ok).To(BeTrue())
		Expect(res.Status).To(Equal(sdk.StatusPlanned))
		Expect(res.Data).NotTo(BeEmpty())
		if len(expected) == 0 {
			Expect(string(res.Data)).To(MatchJSON(`[]`))
		} else {
			Expect(string(res.Data)).To(ContainSubstring(expected[0]))
		}
	},
		Entry("declared vendor source with trailing slash, http vs https, multiple suites and architectures",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 http://dl.google.com/linux/chrome/deb stable/main amd64 Packages
        500 http://dl.google.com/linux/chrome/deb stable/main i386 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "google-chrome", URI: "https://dl.google.com/linux/chrome/deb/"}},
			nil,
		),
		Entry("declared vendor source with signed-by option token and several suites",
			"docker-ce",
			`docker-ce:
  Installed: 5:28.1.1-1~ubuntu.24.04~noble
  Candidate: 5:28.1.1-1~ubuntu.24.04~noble
  Version table:
 *** 5:28.1.1-1~ubuntu.24.04~noble 500
        500 [arch=amd64 signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/ubuntu noble/stable amd64 Packages
        500 https://download.docker.com/linux/ubuntu jammy/stable amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "docker", URI: "https://download.docker.com/linux/ubuntu"}},
			nil,
		),
		Entry("declared vendor source from provider settings",
			"slack-desktop",
			`slack-desktop:
  Installed: 4.41.97
  Candidate: 4.41.97
  Version table:
 *** 4.41.97 500
        500 https://packagecloud.io/slacktechnologies/slack/debian jessie/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			nil,
			[]APTSource{{
				Name:           "slack",
				URI:            "https://packagecloud.io/slacktechnologies/slack/debian/",
				Suites:         []string{"jessie"},
				KeyFingerprint: strings.Repeat("a", 40),
			}},
		),
		Entry("declared PPA matches launchpadcontent mirror host",
			"ulauncher",
			`ulauncher:
  Installed: 5.15.7-0ubuntu1~jammy1
  Candidate: 5.15.7-0ubuntu1~jammy1
  Version table:
 *** 5.15.7-0ubuntu1~jammy1 500
        500 https://ppa.launchpadcontent.net/agornostal/ulauncher/ubuntu jammy/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "ulauncher-jammy", URI: "http://ppa.launchpad.net/agornostal/ulauncher/ubuntu"}},
			nil,
		),
		Entry("undeclared third-party repository warns",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 https://packages.other.example/apt stable/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "google-chrome", URI: "https://dl.google.com/linux/chrome/deb/"}},
			nil,
			"Package google-chrome-stable may be from non-official repository",
		),
		Entry("undeclared path on same shared host warns",
			"task",
			`task:
  Installed: 3.41.0
  Candidate: 3.41.0
  Version table:
 *** 3.41.0 500
        500 https://dl.cloudsmith.io/public/other-org/task/deb/ubuntu noble/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "task", URI: "https://dl.cloudsmith.io/public/task/task/deb/ubuntu"}},
			nil,
			"Package task may be from non-official repository",
		),
		Entry("undeclared PPA warns even when another source is declared",
			"ulauncher",
			`ulauncher:
  Installed: 5.15.7
  Candidate: 5.15.7
  Version table:
 *** 5.15.7 500
        500 https://ppa.launchpadcontent.net/someone-else/ulauncher/ubuntu noble/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "ulauncher-jammy", URI: "http://ppa.launchpad.net/agornostal/ulauncher/ubuntu"}},
			nil,
			"Package ulauncher installed from PPA (third-party repository)",
		),
		Entry("look-alike host with vendor hostname as subdomain prefix warns",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 https://dl.google.com.evil.example/linux/chrome/deb stable/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "google-chrome", URI: "https://dl.google.com/linux/chrome/deb/"}},
			nil,
			"Package google-chrome-stable may be from non-official repository",
		),
		Entry("look-alike URL with vendor hostname in path warns",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 https://evil.example/dl.google.com/linux/chrome/deb stable/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "google-chrome", URI: "https://dl.google.com/linux/chrome/deb/"}},
			nil,
			"Package google-chrome-stable may be from non-official repository",
		),
		Entry("look-alike URL with vendor hostname as userinfo warns",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 https://dl.google.com@evil.example/linux/chrome/deb stable/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			[]APTSource{{Name: "google-chrome", URI: "https://dl.google.com/linux/chrome/deb/"}},
			nil,
			"Package google-chrome-stable may be from non-official repository",
		),
		Entry("released CLI request without declared sources keeps existing warning",
			"google-chrome-stable",
			`google-chrome-stable:
  Installed: 134.0.6998.88-1
  Candidate: 134.0.6998.88-1
  Version table:
 *** 134.0.6998.88-1 500
        500 https://dl.google.com/linux/chrome/deb stable/main amd64 Packages
        100 /var/lib/dpkg/status
`,
			nil,
			nil,
			"Package google-chrome-stable may be from non-official repository",
		),
	)

	DescribeTable("refuses an explicit offline refresh", func(command string) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get")
		req := sdk.NewRequest(command)
		req.Options.Offline = true
		_, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
		Expect(err).To(MatchError(ContainSubstring(command + " needs the network; run it without --offline")))
		Expect(rec.Calls("apt-get")).To(BeEmpty())
		if command == "update" {
			req.Options.DryRun = true
			resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		}
	}, Entry("update", "update"), Entry("validate", "validate-repository"))
	DescribeTable("skips automatic offline refresh", func(command string, targeted bool) {
		rec := sdktest.NewRecorder(GinkgoT(), "apt", "apt-get", "dpkg-query")
		rec.Script("dpkg-query", []string{"-W", "-f=${Status}\t${Version}\n", "git"}, sdktest.Response{Stdout: "install ok installed\t2\n"})
		b := sdktest.NewRequest(command).Unattended(true)
		if targeted {
			b.Item(sdk.PackagesItem{ID: "git"})
		}
		req := b.Build()
		req.Options.Offline = true
		plugin := NewAPTPlugin()
		plugin.SetListsDir(GinkgoT().TempDir())
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(rec.Calls("apt-get")).To(HaveLen(1))
		Expect(rec.Calls("apt-get")[0].Args).NotTo(ContainElement("update"))
	}, Entry("install", "install", true), Entry("selected", "upgrade", true), Entry("all", "upgrade", false))
})

var _ = Describe("Available updates", func() {
	const libc6 = "Listing...\nlibc6/noble-updates,noble-security 2.39-0ubuntu8.14 amd64 [upgradable from: 2.39-0ubuntu8.13]\n"

	DescribeTable("matches the whole package name", func(command, request, name, listed, expected string) {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache")
		recorder.Script("apt", []string{"list", "--upgradable", name}, sdktest.Response{Stdout: listed})
		req := sdktest.NewRequest(command).Item(sdk.PackagesItem{ID: request, Packages: []string{request}}).Build()
		resp, err := sdktest.RunProvider(context.Background(), NewAPTPlugin(), req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(string(resp.Results[0].Data)).To(MatchJSON(expected))
	},
		Entry("bc is not libc6 or libc-bin", sdk.CommandSecurityUpdates, "bc", "bc", "Listing...\n", `[]`),
		Entry("a version in the request", sdk.CommandSecurityUpdates, "bc=1.07.1-3ubuntu4", "bc", "Listing...\n", `[]`),
		Entry("a release in the request", sdk.CommandSecurityUpdates, "bc/noble", "bc", "Listing...\n", `[]`),
		Entry("the package itself", sdk.CommandSecurityUpdates, "libc6", "libc6", libc6,
			`["Security update available for libc6","Updates available for libc6 (check if security-related)"]`),
		Entry("the package with its architecture", sdk.CommandSecurityUpdates, "libc6:amd64", "libc6", libc6,
			`["Security update available for libc6:amd64","Updates available for libc6:amd64 (check if security-related)"]`),
		Entry("another architecture", sdk.CommandSecurityUpdates, "libc6:i386", "libc6", libc6, `[]`),
	)

	It("does not report another package's update in the repository status", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "apt", "apt-cache")
		recorder.Script("apt", []string{"list", "--upgradable", "bc"}, sdktest.Response{Stdout: libc6})
		issues, err := repositoryStatus(context.Background(), "bc")
		Expect(err).NotTo(HaveOccurred())
		Expect(issues).NotTo(ContainElement(ContainSubstring("available updates")))
	})
})
