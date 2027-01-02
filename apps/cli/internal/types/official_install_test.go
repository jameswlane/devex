package types_test

import (
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// Each distro selects the method the app's upstream project documents for it.
var _ = Describe("Shipped catalog official Linux install methods", func() {
	load := func(name string) types.CrossPlatformApp {
		data, err := os.ReadFile(filepath.Join("../../config/applications/development", name+".yaml"))
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed())
		return app
	}

	DescribeTable("selects the upstream-documented method",
		func(name, distro, version, method string, like ...string) {
			app := load(name)
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				Distribution: distro, DistributionLike: like, Version: version, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal(method))
		},
		Entry("LazyGit on Fedora", "lazygit", "fedora", "44", "dnf"),
		Entry("LazyGit on CentOS Stream 10", "lazygit", "centos", "10", "dnf", "rhel", "fedora"),
		Entry("LazyGit on CentOS Stream 9, which its COPR has no EPEL build for", "lazygit", "centos", "9", "curlpipe", "rhel", "fedora"),
		Entry("LazyGit on Rocky Linux 9", "lazygit", "rocky", "9.4", "curlpipe", "rhel", "centos", "fedora"),
		Entry("LazyGit on Amazon Linux 2", "lazygit", "amzn", "2", "curlpipe", "centos", "rhel", "fedora"),
		Entry("LazyGit on Arch", "lazygit", "arch", "", "pacman"),
		Entry("LazyGit on Debian 13", "lazygit", "debian", "13", "apt"),
		Entry("LazyGit on Ubuntu 25.10", "lazygit", "ubuntu", "25.10", "apt", "debian"),
		Entry("LazyGit on Debian 12", "lazygit", "debian", "12", "curlpipe"),
		Entry("LazyGit on Ubuntu 24.04", "lazygit", "ubuntu", "24.04", "curlpipe", "debian"),
		Entry("LazyGit on an unknown distro", "lazygit", "unknown", "1", "curlpipe"),
		Entry("Ghostty on Fedora", "ghostty", "fedora", "44", "dnf"),
		Entry("Ghostty on Arch", "ghostty", "arch", "", "pacman"),
		Entry("Ghostty on Void", "ghostty", "void", "", "xbps"),
		Entry("Ghostty on Ubuntu 26.04", "ghostty", "ubuntu", "26.04", "apt", "debian"),
		Entry("curl on Ubuntu", "curl", "ubuntu", "24.04", "apt", "debian"),
		Entry("curl on Fedora", "curl", "fedora", "44", "dnf"),
		Entry("curl on Arch", "curl", "arch", "", "pacman"),
		Entry("curl on openSUSE Tumbleweed", "curl", "opensuse-tumbleweed", "", "zypper", "suse", "opensuse"),
		Entry("curl on Linux Mint", "curl", "linuxmint", "22", "apt", "ubuntu", "debian"),
	)

	DescribeTable("installs Neovim and its Python provider from the matching EPEL release (#1777)", func(distro, version, channel string) {
		app := load("neovim")
		if channel == "yum" {
			app.SelectedOptionID = channel
		}
		opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
			Distribution: distro, DistributionLike: []string{"rhel", "fedora"}, Version: version, Architecture: "amd64",
		})
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal(channel))
		Expect(opt.Packages()).To(Equal([]string{"neovim", "python3-neovim"}))
		Expect(opt.UninstallCommand()).To(Equal("neovim python3-neovim"))
		Expect(opt.Hooks.PreInstall).To(HaveLen(1))
		hook := opt.Hooks.PreInstall[0]
		Expect(hook.Scope).To(Equal("system"))
		if distro == "rhel" {
			Expect(hook.Shell).To(And(ContainSubstring("repolist --enabled"), ContainSubstring("Enable CodeReady Builder and EPEL"), Not(ContainSubstring(".rpm"))))
		} else {
			Expect(hook.Shell).To(Equal("dnf install -y epel-release"))
		}
		Expect(opt.Config).To(HaveKeyWithValue("repo_id", "epel"))
	},
		Entry("CentOS Stream 9", "centos", "9", "dnf"),
		Entry("CentOS Stream 10", "centos", "10", "dnf"),
		Entry("the yum channel on Stream 10", "centos", "10", "yum"),
		Entry("RHEL 8", "rhel", "8.10", "dnf"),
		Entry("the yum channel on RHEL 9", "rhel", "9.7", "yum"),
		Entry("the yum channel on Rocky Linux 9", "rocky", "9.5", "yum"),
		Entry("the yum channel on AlmaLinux 10", "almalinux", "10.1", "yum"),
		Entry("Rocky Linux 8", "rocky", "8.10", "dnf"),
		Entry("AlmaLinux 9", "almalinux", "9.7", "dnf"),
	)

	It("adds the openSUSE Go repository for LazyGit at the path each release publishes", func() {
		app := load("lazygit")
		for distro, repo := range map[string]string{
			"opensuse-tumbleweed": "/openSUSE_Factory/devel:languages:go.repo",
			"opensuse-leap":       "/$VERSION_ID/devel:languages:go.repo",
		} {
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: distro, DistributionLike: []string{"suse", "opensuse"}, Version: "16.0", Architecture: "amd64"})
			Expect(ok).To(BeTrue(), distro)
			Expect(opt.Provider).To(Equal("zypper"), distro)
			Expect(opt.Hooks.PreInstall).NotTo(BeEmpty(), distro)
			Expect(opt.Hooks.PreInstall[0].Shell).To(ContainSubstring(repo), distro)
		}
	})

	It("falls back to snap without third-party APT sources for Ghostty on older Debian and Ubuntu", func() {
		app := load("ghostty")
		for _, detected := range []platform.DetectionResult{
			{Distribution: "debian", Version: "12", Architecture: "amd64"},
			{Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "22.04", Architecture: "amd64"},
		} {
			opt, ok := app.SelectedOptionForPlatform("linux", detected)
			Expect(ok).To(BeTrue(), detected.Distribution)
			Expect(opt.Provider).To(Equal("snap"), detected.Distribution)
			Expect(opt.HasProviderSources()).To(BeFalse(), detected.Distribution)
		}
	})

	It("adds the COPR before installing Ghostty and LazyGit on Fedora", func() {
		fedora := platform.DetectionResult{Distribution: "fedora", Version: "44", Architecture: "amd64"}
		for name, copr := range map[string]string{
			"lazygit": "dnf copr enable -y dejan/lazygit",
			"ghostty": "dnf copr enable -y scottames/ghostty",
		} {
			app := load(name)
			opt, ok := app.SelectedOptionForPlatform("linux", fedora)
			Expect(ok).To(BeTrue(), name)
			Expect(opt.Hooks.PreInstall).NotTo(BeEmpty(), name)
			Expect(opt.Hooks.PreInstall[0].Shell).To(Equal(copr), name)
		}
	})
})
