package types_test

import (
	"io/fs"
	"path"
	"strings"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// Each distro selects the method the app's upstream project documents for it.
var _ = Describe("Shipped catalog official Linux install methods", func() {
	load := func(name string) types.CrossPlatformApp {
		data, err := fs.ReadFile(shipconfig.Files, path.Join("applications/development", name+".yaml"))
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

	DescribeTable("uses the package source for each Enterprise Linux release (#1784)", func(distro, version string) {
		host := platform.DetectionResult{Distribution: distro, Version: version, Architecture: "amd64", DistributionLike: []string{"fedora"}}
		for _, name := range []string{"bat", "fd-find", "fzf", "ripgrep", "tldr", "btop", "eza", "zoxide", "../optional/gnome-tweaks"} {
			opt, ok := load(name).SelectedOptionForPlatform("linux", host)
			Expect(ok).To(BeTrue(), name)
			if (name == "eza" && distro != "fedora") || (name == "zoxide" && strings.HasPrefix(version, "10")) {
				Expect(opt.Provider).To(Equal("curlpipe"))
				Expect(opt.InstalledBinary()).To(Equal(name))
				Expect(opt.UninstallCommand()).To(ContainSubstring("rm -f /usr/local/bin/" + name))
				continue
			}
			Expect(opt.Provider).To(Equal("dnf"), name)
			Expect(opt.Packages()).To(Equal([]string{path.Base(name)}))
			if distro == "fedora" || (name == "../optional/gnome-tweaks" && !strings.HasPrefix(version, "10")) {
				Expect(opt.DependsOn).To(BeEmpty(), name)
				Expect(opt.Config).NotTo(HaveKey("repo_id"))
				continue
			}
			Expect(opt.DependsOn).To(Equal([]string{"EPEL"}), name)
			Expect(opt.Config).To(HaveKeyWithValue("repo_id", "epel"))
		}
	},
		Entry("RHEL 8", "rhel", "8.10"),
		Entry("CentOS Stream 9", "centos", "9"),
		Entry("CentOS Stream 10", "centos", "10"),
		Entry("RHEL 10", "rhel", "10.1"),
		Entry("Fedora stays on the distribution repositories", "fedora", "44"),
	)

	It("uses one EPEL dependency and leaves RHEL repository setup to the administrator (#1784)", func() {
		app := load("epel")
		Expect(app.Name).To(Equal("EPEL"))
		for _, distro := range []string{"centos", "almalinux", "rocky", "rhel"} {
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: distro, Version: "9"})
			Expect(ok).To(BeTrue())
			if distro != "rhel" {
				Expect(opt.Packages()).To(Equal([]string{"epel-release"}))
				Expect(opt.Hooks.PreInstall).To(BeEmpty())
				continue
			}
			Expect(opt.Provider).To(Equal(types.InstallMethodConfig))
			Expect(opt.Packages()).To(BeEmpty())
			Expect(opt.UninstallCommand()).To(BeEmpty())
			Expect(opt.Hooks.PreInstall).To(HaveLen(1))
			hook := opt.Hooks.PreInstall[0]
			Expect(hook.Scope).To(Equal("user"))
			Expect(hook.Shell).To(And(ContainSubstring("repolist --enabled"), ContainSubstring("Enable CodeReady Builder and EPEL"), Not(ContainSubstring(".rpm"))))
		}
	})

	It("offers the yum channel for the EPEL release package on EL derivatives", func() {
		app := load("epel")
		app.SelectedOptionID = "yum"
		for _, distro := range []string{"centos", "rocky", "almalinux"} {
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: distro, Version: "9"})
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal("yum"))
			Expect(opt.Packages()).To(Equal([]string{"epel-release"}))
		}
	})

	It("limits the EPEL channels to supported releases", func() {
		for _, host := range []platform.DetectionResult{
			{Distribution: "amzn", Version: "2", DistributionLike: []string{"rhel", "fedora"}},
			{Distribution: "rhel", Version: "7", DistributionLike: []string{"fedora"}},
		} {
			for _, name := range []string{"btop", "eza"} {
				opt, _ := load(name).SelectedOptionForPlatform("linux", host)
				Expect(opt.Provider).NotTo(Equal("dnf"), name)
			}
		}
		for name, version := range map[string]string{"7zip": "9", "shellcheck": "9", "yamllint": "9", "syncthing": "10"} {
			opt, ok := load(name).SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "rhel", Version: version, Architecture: "amd64"})
			Expect(ok).To(BeTrue(), name)
			Expect(opt.DependsOn).To(ContainElement("EPEL"), name)
		}
	})

	It("pins both Eza archives on EL 8 through 10", func() {
		for arch, target := range map[string]string{"amd64": "x86_64", "arm64": "aarch64"} {
			for _, version := range []string{"8.10", "9", "10.1"} {
				opt, ok := load("eza").SelectedOptionForPlatform("linux", platform.DetectionResult{Distribution: "rhel", Version: version, Architecture: arch})
				Expect(ok).To(BeTrue())
				Expect(opt.DownloadURL()).To(ContainSubstring("eza_" + target + "-unknown-linux-gnu.tar.gz"))
				Expect(opt.Config["verification"]).To(HaveKeyWithValue("sha256", MatchRegexp("^[0-9a-f]{64}$")))
			}
		}
	})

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
		Expect(opt.DependsOn).To(ContainElement("EPEL"))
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
