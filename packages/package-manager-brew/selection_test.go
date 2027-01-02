package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest"
	"github.com/jameswlane/devex/packages/plugin-sdk/sdktest/testhost"
)

func brewReq(command string, opts map[string]any, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(BrewItem{PackagesItem: sdk.PackagesItem{ID: pkg, Packages: []string{pkg}, Options: opts}})
	}
	return b.Build()
}

func brewTypedReq(command string, cask, formula bool, pkgs ...string) sdk.Request {
	b := sdktest.NewRequest(command)
	for _, pkg := range pkgs {
		b.Item(BrewItem{
			PackagesItem: sdk.PackagesItem{ID: pkg, Packages: []string{pkg}},
			Cask:         cask,
			Formula:      formula,
		})
	}
	return b.Build()
}

var _ = Describe("Brew formula and Cask selection", func() {
	var (
		recorder *sdktest.Recorder
		plugin   *BrewPlugin
	)

	BeforeEach(func() {
		recorder = sdktest.NewRecorder(GinkgoT(), "brew")
		plugin = NewBrewPlugin()
	})

	type badCase struct {
		desc string
		opts map[string]any
		pkgs []string
	}
	for _, tc := range []badCase{
		{desc: "unsupported option force", opts: map[string]any{"force": true}, pkgs: []string{"git"}},
		{desc: "unsupported option f", opts: map[string]any{"f": true}, pkgs: []string{"git"}},
		{desc: "legacy options.cask", opts: map[string]any{"cask": true}, pkgs: []string{"firefox"}},
		{desc: "legacy options.formula", opts: map[string]any{"formula": true}, pkgs: []string{"docker"}},
		{desc: "non-boolean cask option", opts: map[string]any{"cask": "firefox"}, pkgs: []string{"firefox"}},
		{desc: "unsupported appdir option", opts: map[string]any{"appdir": "/tmp"}, pkgs: []string{"firefox"}},
		{desc: "path traversal", pkgs: []string{"../../etc/passwd"}},
		{desc: "shell injection", pkgs: []string{"git;id"}},
		{desc: "one slash package", pkgs: []string{"user/repo"}},
		{desc: "too many slashes", pkgs: []string{"a/b/c/d"}},
		{desc: "subshell", pkgs: []string{"$(id)"}},
		{desc: "flag as package", pkgs: []string{"--force"}},
	} {
		tc := tc
		for _, command := range []string{sdk.CommandInstall, sdk.CommandUninstall, sdk.CommandIsInstalled, sdk.CommandUpgrade, sdk.CommandEnsureInstalled} {
			command := command
			It(fmt.Sprintf("rejects %s (%s) without invoking Homebrew", command, tc.desc), func() {
				_, err := sdktest.RunProvider(context.Background(), plugin, brewReq(command, tc.opts, tc.pkgs...))
				Expect(err).To(HaveOccurred())
				Expect(recorder.Calls("brew")).To(BeEmpty())
			})
		}
	}

	It("rejects both cask and formula set on an item without invoking Homebrew", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, brewTypedReq(sdk.CommandInstall, true, true, "docker"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("accepts tap-qualified and versioned names in a single batch call when taps are declared", func() {
		recorder.Script("brew", []string{"tap-info", "--json", "homebrew/cask"}, sdktest.Response{Stdout: `[{"remote":"https://github.com/homebrew/homebrew-cask"}]`})
		recorder.Script("brew", []string{"tap-info", "--json", "jesseduffield/lazydocker"}, sdktest.Response{Stdout: `[{"remote":"https://github.com/jesseduffield/homebrew-lazydocker"}]`})
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				BrewItem{PackagesItem: sdk.PackagesItem{ID: "python@3.12", Packages: []string{"python@3.12"}}},
				BrewItem{PackagesItem: sdk.PackagesItem{ID: "firefox", Packages: []string{"homebrew/cask/firefox"}}, Tap: &BrewTap{Name: "homebrew/cask"}},
				BrewItem{PackagesItem: sdk.PackagesItem{ID: "lazydocker", Packages: []string{"jesseduffield/lazydocker/lazydocker"}}, Tap: &BrewTap{Name: "jesseduffield/lazydocker"}},
			).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(3))
		for _, res := range resp.Results {
			Expect(res.Status).To(Equal(sdk.StatusInstalled))
		}
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
			{Args: []string{"tap"}},
			{Args: []string{"tap", "homebrew/cask"}},
			{Args: []string{"tap-info", "--json", "homebrew/cask"}},
			{Args: []string{"tap", "jesseduffield/lazydocker"}},
			{Args: []string{"tap-info", "--json", "jesseduffield/lazydocker"}},
			{Args: []string{"install", "python@3.12", "homebrew/cask/firefox", "jesseduffield/lazydocker/lazydocker"}},
		}))
	})

	It("applies cask field from item or provider settings", func() {
		resp, err := sdktest.RunProvider(context.Background(), plugin, brewTypedReq(sdk.CommandInstall, true, false, "firefox"))
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusInstalled))
		Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: []string{"install", "--cask", "firefox"}}}))

		req := sdktest.NewRequest(sdk.CommandInstall).
			Settings(BrewSettings{Cask: true}).
			Item(BrewItem{PackagesItem: sdk.PackagesItem{ID: "ghostty", Packages: []string{"ghostty"}}}).
			Build()
		resp, err = sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(1))
		Expect(recorder.Calls("brew")[1]).To(Equal(sdktest.Call{Args: []string{"install", "--cask", "ghostty"}}))
	})

	It("supports dry_run without mutating the system", func() {
		req := sdktest.NewRequest(sdk.CommandInstall).
			Items(
				BrewItem{PackagesItem: sdk.PackagesItem{ID: "git", Packages: []string{"git"}}},
				BrewItem{PackagesItem: sdk.PackagesItem{ID: "firefox", Packages: []string{"firefox"}}, Cask: true},
			).
			DryRun(true).
			Build()
		resp, err := sdktest.RunProvider(context.Background(), plugin, req)
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Results).To(HaveLen(2))
		Expect(resp.Results[0].Status).To(Equal(sdk.StatusPlanned))
		Expect(resp.Results[1].Status).To(Equal(sdk.StatusPlanned))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("describes install, uninstall, upgrade, and update without running brew", func() {
		desc, err := sdktest.DescribeProvider(context.Background(), plugin, brewReq(sdk.CommandInstall, nil, "git", "curl"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Validate()).To(Succeed())
		Expect(desc.Actions).To(HaveLen(2))
		Expect(desc.Actions[0].Scope).To(Equal(sdk.ScopeUser))

		desc, err = sdktest.DescribeProvider(context.Background(), plugin, brewReq(sdk.CommandUninstall, nil, "git"))
		Expect(err).NotTo(HaveOccurred())
		Expect(desc.Actions).To(HaveLen(1))

		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("reports already_installed and installs only missing items in ensure-installed", func() {
		recorder.Script("brew", []string{"list", "--versions", "--formula", "ripgrep"}, sdktest.Response{ExitCode: 1})
		recorder.Script("brew", []string{"list", "--versions", "--cask", "ripgrep"}, sdktest.Response{ExitCode: 1})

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
		Expect(recorder.Calls("brew")).To(ContainElement(sdktest.Call{Args: []string{"install", "ripgrep"}}))
	})

	It("rejects an option-like search term", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, brewReq("search", nil, "--debug"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	It("rejects arguments to update", func() {
		_, err := sdktest.RunProvider(context.Background(), plugin, brewReq("update", nil, "git"))
		Expect(err).To(HaveOccurred())
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})

	Describe("is-installed", func() {
		absent := sdktest.Response{ExitCode: 1}

		It("finds a Cask when no selector is given and the formula is absent", func() {
			recorder.Script("brew", []string{"list", "--versions", "--formula", "ghostty"}, absent)
			resp, err := sdktest.RunProvider(context.Background(), plugin, brewReq(sdk.CommandIsInstalled, nil, "ghostty"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: "ghostty", Status: sdk.StatusInstalled}}))
			Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{
				{Args: []string{"list", "--versions", "--formula", "ghostty"}},
				{Args: []string{"list", "--versions", "--cask", "ghostty"}},
			}))
		})

		It("reports packages absent as formula and Cask with not_installed status and exit 0", func() {
			recorder.Script("brew", []string{"list", "--versions", "--formula", "nope"}, absent)
			recorder.Script("brew", []string{"list", "--versions", "--cask", "nope"}, absent)
			resp, err := sdktest.RunProvider(context.Background(), plugin, brewReq(sdk.CommandIsInstalled, nil, "git", "nope"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(Equal([]string{"nope"}))
			resGit, ok := resp.ResultFor("git")
			Expect(ok).To(BeTrue())
			Expect(resGit.Status).To(Equal(sdk.StatusInstalled))
			resNope, ok := resp.ResultFor("nope")
			Expect(ok).To(BeTrue())
			Expect(resNope.Status).To(Equal(sdk.StatusNotInstalled))
		})

		It("checks only the selected kind", func() {
			recorder.Script("brew", []string{"list", "--versions", "--cask", "bat"}, absent)
			resp, err := sdktest.RunProvider(context.Background(), plugin, brewTypedReq(sdk.CommandIsInstalled, true, false, "bat"))
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.MissingItems()).To(Equal([]string{"bat"}))
			Expect(recorder.Calls("brew")).To(HaveLen(1))
		})

		It("treats a status 1 with diagnostics as a failed query, not absence", func() {
			recorder.Script("brew", []string{"list", "--versions", "--formula", "git"}, sdktest.Response{ExitCode: 1, Stderr: "Error: broken Homebrew\n"})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, brewReq(sdk.CommandIsInstalled, nil, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
		})

		DescribeTable("reports the installed version from brew list --versions (#1756)", func(cask, formula bool, tap, pkg, selector, queryPkg, stdout, want string) {
			if selector == "--cask" && !cask && !formula {
				recorder.Script("brew", []string{"list", "--versions", "--formula", pkg}, absent)
			}
			recorder.Script("brew", []string{"list", "--versions", selector, queryPkg}, sdktest.Response{Stdout: stdout})
			item := BrewItem{PackagesItem: sdk.PackagesItem{ID: pkg, Packages: []string{pkg}}, Cask: cask, Formula: formula}
			if tap != "" {
				item.Tap = &BrewTap{Name: tap}
			}
			resp, err := sdktest.RunProvider(context.Background(), plugin, sdktest.NewRequest(sdk.CommandIsInstalled).Item(item).Build())
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{{Item: pkg, Status: sdk.StatusInstalled, Version: want}}))
		},
			Entry("formula", false, true, "", "git", "--formula", "git", "git 2.47.0\n", "2.47.0"),
			Entry("versioned formula with revision", false, true, "", "python@3.12", "--formula", "python@3.12", "python@3.12 3.12.7_1\n", "3.12.7_1"),
			Entry("formula with multiple kegs in Cellar returns empty", false, true, "", "git", "--formula", "git", "git 2.46.0 2.47.0\n", ""),
			Entry("tap-qualified formula", false, true, "acme/tools", "acme/tools/cli", "--formula", "acme/tools/cli", "cli 1.2.3\n", "1.2.3"),
			Entry("cask", true, false, "", "docker-desktop", "--cask", "docker-desktop", "docker-desktop 4.37.1,178610\n", "4.37.1,178610"),
			Entry("cask discovered without selector", false, false, "", "ghostty", "--cask", "ghostty", "ghostty 1.0.1\n", "1.0.1"),
			Entry("warning line before version", true, false, "", "firefox", "--cask", "firefox", "Warning: Treating firefox as a cask.\nfirefox 134.0.1\n", "134.0.1"),
		)

		It("leaves version empty for multi-package items and absent packages (#1756)", func() {
			recorder.Script("brew", []string{"list", "--versions", "--formula", "git"}, sdktest.Response{Stdout: "git 2.47.0\n"})
			recorder.Script("brew", []string{"list", "--versions", "--formula", "jq"}, sdktest.Response{Stdout: "jq 1.7.1\n"})
			recorder.Script("brew", []string{"list", "--versions", "--formula", "missing"}, absent)
			recorder.Script("brew", []string{"list", "--versions", "--cask", "missing"}, absent)
			req := sdktest.NewRequest(sdk.CommandIsInstalled).
				Item(BrewItem{PackagesItem: sdk.PackagesItem{ID: "tools", Packages: []string{"git", "jq"}}, Formula: true}).
				Item(BrewItem{PackagesItem: sdk.PackagesItem{ID: "missing", Packages: []string{"missing"}}}).
				Build()
			resp, err := sdktest.RunProvider(context.Background(), plugin, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(resp.Results).To(Equal([]sdk.Result{
				{Item: "tools", Status: sdk.StatusInstalled},
				{Item: "missing", Status: sdk.StatusNotInstalled},
			}))
		})

		It("propagates real brew probe errors during uninstall instead of treating them as absent", func() {
			recorder.Script("brew", []string{"list", "--versions", "--formula", "git"}, sdktest.Response{ExitCode: 1, Stderr: "Error: broken Homebrew\n"})
			var stdout, stderr bytes.Buffer
			_, exitCode, err := sdktest.RunProviderWithIO(context.Background(), plugin, brewReq(sdk.CommandUninstall, nil, "git"), &stdout, &stderr)
			Expect(err).NotTo(HaveOccurred())
			Expect(exitCode).To(Equal(1))
			Expect(recorder.Calls("brew")).To(Equal([]sdktest.Call{{Args: []string{"list", "--versions", "--formula", "git"}}}))
		})
	})
})

var _ = Describe("Brew executable discovery", func() {
	var original []string

	BeforeEach(func() {
		original = brewPrefixes
		DeferCleanup(func() { brewPrefixes = original })
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
	})

	fake := func(dir, name string, mode os.FileMode) string {
		path := filepath.Join(dir, name)
		Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
		Expect(os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode)).To(Succeed())
		return path
	}

	It("prefers brew on PATH", func() {
		testhost.SkipOnWindows(GinkgoT(), "the fake brew is a shell script")
		dir := GinkgoT().TempDir()
		onPath := fake(dir, "brew", 0o755)
		GinkgoT().Setenv("PATH", dir)
		brewPrefixes = []string{fake(GinkgoT().TempDir(), "opt/homebrew/bin/brew", 0o755)}
		Expect(findBrew()).To(Equal(onPath))
	})

	It("falls back to the first executable Homebrew prefix", func() {
		testhost.SkipOnWindows(GinkgoT(), "the fake brew is a shell script")
		root := GinkgoT().TempDir()
		notExecutable := fake(root, "opt/homebrew/bin/brew", 0o644)
		intel := fake(root, "usr/local/bin/brew", 0o755)
		brewPrefixes = []string{filepath.Join(root, "missing/bin/brew"), notExecutable, intel}
		Expect(findBrew()).To(Equal(intel))
	})

	It("explains how to install Homebrew when it is missing", func() {
		recorder := sdktest.NewRecorder(GinkgoT())
		brewPrefixes = []string{filepath.Join(GinkgoT().TempDir(), "bin/brew")}
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), brewReq(sdk.CommandInstall, nil, "git"))
		Expect(err).To(MatchError(And(ContainSubstring("homebrew is not installed"), ContainSubstring("devex install homebrew"), ContainSubstring("https://brew.sh"), ContainSubstring(`eval "$(`+installedBrew(runtime.GOOS, runtime.GOARCH)+` shellenv)"`))))
		Expect(recorder.Calls("sudo")).To(BeEmpty())
	})

	It("names the folder of this system", func() {
		Expect(installedBrew("darwin", "arm64")).To(Equal("/opt/homebrew/bin/brew"))
		Expect(installedBrew("darwin", "amd64")).To(Equal("/usr/local/bin/brew"))
		Expect(installedBrew("linux", "amd64")).To(Equal("/home/linuxbrew/.linuxbrew/bin/brew"))
	})

	It("reports an unknown command before looking for Homebrew", func() {
		brewPrefixes = nil
		_, err := sdktest.RunProvider(context.Background(), NewBrewPlugin(), sdktest.NewRequest("services").Build())
		Expect(err).To(MatchError(ContainSubstring("unknown command")))
	})
})

var _ = Describe("Brew under an elevated DevEx", func() {
	It("drops to the invoking user for Cask installation instead of running Homebrew as root", func() {
		recorder := sdktest.NewRecorder(GinkgoT(), "brew")
		home := GinkgoT().TempDir()
		GinkgoT().Setenv("SUDO_USER", "builder")
		sdk.NewPrivilegeResolver = func() sdk.PrivilegeResolver {
			return sdk.PrivilegeResolver{
				Elevated: true,
				CurrentUser: func() (*user.User, error) {
					return &user.User{Username: "root", Uid: "0", Gid: "0", HomeDir: "/root"}, nil
				},
				LookupUser: func(name string) (*user.User, error) {
					if name != "builder" {
						return nil, fmt.Errorf("unknown account %q", name)
					}
					return &user.User{Username: "builder", Uid: "1001", Gid: "1001", HomeDir: home}, nil
				},
				Getenv: os.Getenv,
			}
		}
		brew, err := findBrew()
		Expect(err).NotTo(HaveOccurred())
		switchArgv := []string{"-n", "-H", "-u", "builder", "--", "env", "HOME=" + home, "USER=builder", "LOGNAME=builder", "NONINTERACTIVE=1", brew, "install", "--cask", "firefox"}
		recorder.Script("sudo", switchArgv, sdktest.Response{})
		_, err = sdktest.RunProvider(context.Background(), NewBrewPlugin(), brewTypedReq(sdk.CommandInstall, true, false, "firefox"))
		Expect(err).NotTo(HaveOccurred())
		Expect(recorder.Calls("sudo")).To(Equal([]sdktest.Call{{Args: switchArgv}}))
		Expect(recorder.Calls("brew")).To(BeEmpty())

		GinkgoT().Setenv("SUDO_USER", "")
		_, err = sdktest.RunProvider(context.Background(), NewBrewPlugin(), brewTypedReq(sdk.CommandInstall, true, false, "firefox"))
		Expect(err).To(MatchError(ContainSubstring("user-scope operations cannot run as root")))
		Expect(recorder.Calls("brew")).To(BeEmpty())
	})
})
