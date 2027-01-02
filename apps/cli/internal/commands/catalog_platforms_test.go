package commands_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// packageManagerPlatforms names the operating systems and Linux distributions
// each package manager exists on, by os-release ID. "linux" means every
// distribution, and "linux:glibc" every distribution that uses glibc.
var packageManagerPlatforms = map[string][]string{
	"apk":      {"alpine"},
	"apt":      {"debian", "ubuntu"},
	"deb":      {"debian", "ubuntu"},
	"dnf":      {"fedora", "centos", "rhel", "rocky", "almalinux", "amzn@>=2023"},
	"emerge":   {"gentoo", "funtoo"},
	"eopkg":    {"solus"},
	"nixflake": {"nixos"},
	"nixpkgs":  {"nixos"},
	"pacman":   {"arch", "manjaro"},
	"xbps":     {"void"},
	"yay":      {"arch"},
	"yum":      {"centos", "rhel", "rocky", "almalinux", "amzn@2"},
	"zypper":   {"opensuse", "opensuse-leap", "opensuse-tumbleweed", "suse"},

	"brew":   {"macos", "linux:glibc"}, // Homebrew does not support musl
	"snap":   {"linux:glibc"},          // no musl distribution packages snapd
	"winget": {"windows"},

	"appimage":        {"linux"},
	"flatpak":         {"linux"},
	"config":          {"linux", "macos", "windows"},
	"curlpipe":        {"linux", "macos", "windows"},
	"docker":          {"linux", "macos", "windows"},
	"mise":            {"linux", "macos", "windows"},
	"npm":             {"linux", "macos", "windows"},
	"pip":             {"linux", "macos", "windows"},
	"plugin":          {"linux", "macos", "windows"},
	"pnpm":            {"linux", "macos", "windows"},
	"vendor":          {"macos", "windows"},
	"windows-feature": {"windows"},
}

// packageManagerExistsOn reports whether every host that claimed matches has
// the package manager.
func packageManagerExistsOn(provider string, claimed types.PlatformSpec) bool {
	return slices.ContainsFunc(packageManagerPlatforms[provider], func(raw string) bool {
		known, err := types.ParsePlatformSpec(raw)
		Expect(err).NotTo(HaveOccurred(), raw)
		if known.Target != claimed.Target && (known.Target != "linux" || claimed.OSFamily() != "linux") {
			return false
		}
		return (known.Version == "" || known.Version == claimed.Version) && (known.Libc == "" || known.Libc == claimed.Libc)
	})
}

func readCatalog() []types.CrossPlatformApp {
	GinkgoHelper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "config", "applications", "*", "*.yaml"))
	Expect(err).NotTo(HaveOccurred())
	Expect(paths).NotTo(BeEmpty())
	apps := make([]types.CrossPlatformApp, 0, len(paths))
	for _, path := range paths {
		data, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &app)).To(Succeed(), path)
		apps = append(apps, app)
	}
	return apps
}

var _ = Describe("Application catalog platforms", func() {
	It("claims only platforms the option's package manager exists on (#1066)", func() {
		var wrong []string
		for _, app := range readCatalog() {
			for _, opt := range app.Install {
				Expect(packageManagerPlatforms).To(HaveKey(opt.Provider), "add %s to packageManagerPlatforms", opt.Provider)
				// An option without platforms matches every host.
				claimed := opt.Platforms
				if len(claimed) == 0 {
					claimed = []string{"linux", "macos", "windows"}
				}
				for _, raw := range claimed {
					spec, err := types.ParsePlatformSpec(raw)
					Expect(err).NotTo(HaveOccurred(), app.Name)
					if !packageManagerExistsOn(opt.Provider, spec) {
						wrong = append(wrong, app.Name+": "+opt.OptionID()+" on "+raw)
					}
				}
			}
		}
		Expect(wrong).To(BeEmpty())
	})

	DescribeTable("rejects a claim the package manager can't meet",
		func(provider, claimed string, exists bool) {
			spec, err := types.ParsePlatformSpec(claimed)
			Expect(err).NotTo(HaveOccurred())
			Expect(packageManagerExistsOn(provider, spec)).To(Equal(exists))
		},
		Entry("apt on all of Linux", "apt", "linux", false),
		Entry("apt on Ubuntu", "apt", "ubuntu@>=26.04/amd64", true),
		Entry("dnf on a name no os-release uses", "dnf", "amazonlinux@>=2023", false),
		Entry("dnf on Amazon Linux 2, which has yum", "dnf", "amzn@>=2", false),
		Entry("Homebrew on musl", "brew", "linux", false),
		Entry("Homebrew on glibc", "brew", "linux/amd64:glibc", true),
		Entry("winget on macOS", "winget", "macos", false),
		Entry("mise on all of Linux", "mise", "linux", true),
	)

	DescribeTable("installs zsh with each distribution's own package manager (#1066)",
		func(provider string, detected platform.DetectionResult) {
			detected.OS, detected.Architecture = "linux", "amd64"
			opt, ok := catalogApp("zsh").SelectedOptionForPlatform("linux", detected)
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal(provider))
			Expect(opt.Packages()).To(Equal([]string{"zsh"}))
		},
		Entry("Debian", "apt", platform.DetectionResult{Distribution: "debian", Version: "13"}),
		Entry("Ubuntu", "apt", platform.DetectionResult{Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04"}),
		Entry("Fedora", "dnf", platform.DetectionResult{Distribution: "fedora", Version: "44"}),
		Entry("Rocky Linux", "dnf", platform.DetectionResult{Distribution: "rocky", DistributionLike: []string{"rhel", "centos", "fedora"}, Version: "9.4"}),
		Entry("Arch", "pacman", platform.DetectionResult{Distribution: "arch"}),
		Entry("openSUSE Leap", "zypper", platform.DetectionResult{Distribution: "opensuse-leap", DistributionLike: []string{"suse", "opensuse"}, Version: "16.0"}),
		Entry("openSUSE Tumbleweed", "zypper", platform.DetectionResult{Distribution: "opensuse-tumbleweed", DistributionLike: []string{"opensuse", "suse"}, Version: "20261201"}),
	)

	// These vendors ship only glibc binaries for Linux. Most of their
	// installers don't check, so DevEx would report an unusable program as installed.
	DescribeTable("does not offer a glibc-only download on musl Linux (#1103)",
		func(app string, optionIDs ...string) {
			matched := map[string][]string{}
			for _, opt := range catalogApp(app).Install {
				for _, libc := range []string{platform.LibcGlibc, platform.LibcMusl} {
					for _, arch := range []string{"amd64", "arm64"} {
						if opt.MatchesHost("linux", platform.DetectionResult{OS: "linux", Distribution: "alpine", Version: "3.22", Architecture: arch, Libc: libc}) {
							matched[libc] = append(matched[libc], opt.OptionID())
						}
					}
				}
			}
			for _, id := range optionIDs {
				Expect(matched[platform.LibcGlibc]).To(ContainElement(id))
				Expect(matched[platform.LibcMusl]).NotTo(ContainElement(id))
			}
		},
		Entry("Amp", "Amp", "curlpipe"),
		Entry("amp-acp", "amp-acp", "mise"),
		Entry("Cline", "Cline", "mise", "npm", "pnpm"),
		Entry("Codebuddy Code", "Codebuddy Code", "curlpipe"),
		Entry("Cortex Code", "Cortex Code", "curlpipe"),
		Entry("Cursor CLI", "Cursor CLI", "curlpipe"),
		Entry("DimCode", "DimCode", "mise", "npm", "pnpm"),
		Entry("Factory Droid", "Factory Droid", "curlpipe", "mise", "npm", "pnpm"),
		Entry("GitHub Copilot CLI", "GitHub Copilot CLI", "curlpipe"),
		Entry("Goose", "Goose", "curlpipe", "mise"),
		Entry("Harn", "Harn", "curlpipe", "mise"),
		Entry("Junie", "Junie", "curlpipe", "mise", "npm", "pnpm"),
		Entry("Kimchi", "Kimchi", "mise"),
		Entry("Kimi Code", "Kimi Code", "curlpipe"),
		Entry("Kiro CLI", "Kiro CLI", "curlpipe"),
		Entry("LM Studio", "LM Studio", "appimage"),
		Entry("Neovim", "Neovim", "curlpipe", "appimage"),
		Entry("Orca", "Orca", "appimage"),
		Entry("Ollama", "Ollama", "curlpipe"),
		Entry("Qwen Code", "Qwen Code", "curlpipe"),
		Entry("Superset", "Superset", "appimage"),
		Entry("T3 Code", "T3 Code", "curlpipe"),
		Entry("Zed", "Zed", "curlpipe"),
	)

	DescribeTable("selects the options written for Amazon Linux from its os-release values (#1214)",
		func(app, version string, like []string, optionID string) {
			opt, ok := catalogApp(app).SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: "amzn", DistributionLike: like, Version: version, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.OptionID()).To(Equal(optionID))
		},
		Entry("GitHub CLI on 2023", "GitHub CLI", "2023", []string{"fedora"}, "dnf-rhel"),
		Entry("GitHub CLI on 2", "GitHub CLI", "2", []string{"centos", "rhel", "fedora"}, "yum"),
		Entry("LazyGit on 2023", "LazyGit", "2023", []string{"fedora"}, "dnf-el"),
		Entry("Build Essential on 2023", "Build Essential", "2023", []string{"fedora"}, "dnf-amzn"),
	)

	It("offers no Fedora package list on Amazon Linux when one of its packages is missing there (#1214)", func() {
		for _, host := range []platform.DetectionResult{
			{OS: "linux", Distribution: "amzn", DistributionLike: []string{"fedora"}, Version: "2023", Architecture: "amd64"},
			{OS: "linux", Distribution: "amzn", DistributionLike: []string{"centos", "rhel", "fedora"}, Version: "2", Architecture: "amd64"},
		} {
			for _, name := range []string{"btop", "Build Essential", "LazyGit"} {
				for _, opt := range catalogApp(name).SelectableOptionsForHost("linux", host) {
					Expect(opt.OptionID()).NotTo(Equal("dnf"), "%s on Amazon Linux %s", name, host.Version)
				}
			}
		}
	})

	DescribeTable("installs GNOME Extensions under the package name DevEx can find again",
		func(distro, version string, like []string, optionID, pkg string) {
			opt, ok := catalogApp("GNOME Extensions").SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distro, DistributionLike: like, Version: version, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.OptionID()).To(Equal(optionID))
			Expect(opt.Packages()).To(Equal([]string{pkg}))
		},
		Entry("Debian 13", "debian", "13", nil, "apt", "gnome-browser-connector"),
		Entry("Ubuntu 26.04", "ubuntu", "26.04", []string{"debian"}, "apt", "gnome-browser-connector"),
		Entry("Ubuntu 22.04", "ubuntu", "22.04", []string{"debian"}, "apt-jammy", "chrome-gnome-shell"),
	)

	It("pins every Neovim download with a checksum and uses winget on Windows (#910)", func() {
		app, archives := catalogApp("Neovim"), 0
		for _, opt := range app.Install {
			if opt.DownloadURL() == "" {
				continue
			}
			archives++
			Expect(opt.DownloadURL()).To(HavePrefix("https://github.com/neovim/neovim/releases/download/v"))
			Expect(optionSHA256(opt)).To(MatchRegexp("^[0-9a-f]{64}$"), opt.DownloadURL())
		}
		Expect(archives).To(Equal(6))
		for _, opt := range app.SelectableOptionsForHost("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"}) {
			Expect(opt.Provider).To(Equal("winget"))
		}
	})
})

func catalogApp(name string) types.CrossPlatformApp {
	GinkgoHelper()
	apps := readCatalog()
	i := slices.IndexFunc(apps, func(app types.CrossPlatformApp) bool { return app.Name == name })
	Expect(i).To(BeNumerically(">=", 0), name)
	return apps[i]
}

var _ = Describe("Catalog repository declarations (#1778)", func() {
	It("names the source added by a pre-install hook", func() {
		for _, app := range readCatalog() {
			for _, raw := range app.Install {
				opt := app.ResolvedOption(raw)
				for _, hook := range opt.Hooks.PreInstall {
					switch opt.Provider {
					case "dnf", "yum", "zypper":
						for _, marker := range []string{"addrepo ", "--add-repo ", "copr enable ", "epel-release", "--repofrompath="} {
							if strings.Contains(hook.Shell, marker) {
								Expect(opt.Config).To(HaveKeyWithValue("repo_id", Not(BeEmpty())), app.Name)
							}
						}
					case "flatpak":
						if strings.Contains(hook.Shell, "flatpak remote-add ") {
							Expect(opt.Config).To(HaveKeyWithValue("remote", "flathub"), app.Name)
						}
					case "brew":
						if strings.Contains(hook.Shell, "brew tap ") {
							Expect(opt.Config).To(HaveKey("tap"), app.Name)
						}
					}
				}
			}
		}
	})
})
