package commands_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// cliToolHosts are the hosts the entries of the command-line tools name.
var cliToolHosts = map[string]platform.DetectionResult{
	"almalinux-10": {OS: "linux", Distribution: "almalinux", DistributionLike: []string{"rhel", "centos", "fedora"}, Version: "10.1"},
	"alpine":       {OS: "linux", Distribution: "alpine", Version: "3.23", Libc: platform.LibcMusl},
	"amzn-2023":    {OS: "linux", Distribution: "amzn", DistributionLike: []string{"fedora"}, Version: "2023"},
	"arch":         {OS: "linux", Distribution: "arch"},
	"centos-9":     {OS: "linux", Distribution: "centos", DistributionLike: []string{"rhel", "fedora"}, Version: "9"},
	"debian-12":    {OS: "linux", Distribution: "debian", Version: "12"},
	"debian-13":    {OS: "linux", Distribution: "debian", Version: "13"},
	"fedora-44":    {OS: "linux", Distribution: "fedora", Version: "44"},
	"gentoo":       {OS: "linux", Distribution: "gentoo"},
	"leap-16":      {OS: "linux", Distribution: "opensuse-leap", DistributionLike: []string{"suse", "opensuse"}, Version: "16.0"},
	"macos":        {OS: "darwin", Distribution: "macos", Version: "15.0"},
	"solus":        {OS: "linux", Distribution: "solus"},
	"tumbleweed":   {OS: "linux", Distribution: "opensuse-tumbleweed", DistributionLike: []string{"opensuse", "suse"}, Version: "20261230"},
	"ubuntu-22.04": {OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "22.04"},
	"ubuntu-24.04": {OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04"},
	"ubuntu-26.04": {OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "26.04"},
	"void":         {OS: "linux", Distribution: "void"},
	"windows":      {OS: "windows", Distribution: "windows", Version: "11"},
}

func cliToolHost(name string) platform.DetectionResult {
	GinkgoHelper()
	Expect(cliToolHosts).To(HaveKey(name))
	host := cliToolHosts[name]
	host.Architecture = "amd64"
	if host.OS == "linux" && host.Libc == "" {
		host.Libc = platform.LibcGlibc
	}
	return host
}

var _ = Describe("Command-line tools catalog (#853)", func() {
	// Each entry was compared with the distribution's own package list.
	DescribeTable("selects the option and package each host has",
		func(app string, want map[string]string) {
			for name, expected := range want {
				host := cliToolHost(name)
				opt, ok := catalogApp(app).SelectedOptionForPlatform(host.OS, host)
				if expected == "" {
					Expect(ok).To(BeFalse(), "%s on %s", app, name)
					continue
				}
				Expect(ok).To(BeTrue(), "%s on %s", app, name)
				got := opt.OptionID()
				if opt.Provider != "mise" {
					Expect(opt.Packages()).To(HaveLen(1), "%s on %s", app, name)
					got += " " + opt.Packages()[0]
				}
				Expect(got).To(Equal(expected), "%s on %s", app, name)
			}
		},
		Entry("actionlint", "actionlint", map[string]string{
			"ubuntu-24.04": "mise", "fedora-44": "mise", "arch": "mise",
			"macos": "brew actionlint", "windows": "winget rhysd.actionlint",
		}),
		Entry("action-validator, which has no Windows release", "action-validator", map[string]string{
			"ubuntu-24.04": "mise", "alpine": "mise", "macos": "mise", "windows": "",
		}),
		Entry("ShellCheck, which RPM distributions spell with capitals", "ShellCheck", map[string]string{
			"ubuntu-24.04": "apt shellcheck", "fedora-44": "dnf ShellCheck", "centos-9": "dnf-el ShellCheck",
			"almalinux-10": "dnf-el ShellCheck", "amzn-2023": "mise", "arch": "pacman shellcheck",
			"leap-16": "zypper ShellCheck", "tumbleweed": "zypper ShellCheck", "gentoo": "emerge dev-util/shellcheck",
			"alpine": "apk shellcheck", "void": "xbps shellcheck", "solus": "eopkg shellcheck",
			"macos": "brew shellcheck", "windows": "winget koalaman.shellcheck",
		}),
		Entry("hadolint", "hadolint", map[string]string{
			"ubuntu-24.04": "mise", "arch": "mise", "macos": "brew hadolint", "windows": "winget hadolint.hadolint",
		}),
		Entry("golangci-lint", "golangci-lint", map[string]string{
			"ubuntu-24.04": "mise", "arch": "mise", "macos": "brew golangci-lint", "windows": "mise",
		}),
		Entry("yamllint, which openSUSE names after a Python version", "yamllint", map[string]string{
			"ubuntu-24.04": "apt yamllint", "fedora-44": "dnf yamllint", "centos-9": "dnf-el yamllint",
			"amzn-2023": "mise", "arch": "pacman yamllint", "leap-16": "mise", "tumbleweed": "mise",
			"gentoo": "emerge dev-util/yamllint", "alpine": "apk yamllint", "macos": "brew yamllint", "windows": "mise",
		}),
		Entry("yamlfmt", "yamlfmt", map[string]string{
			"ubuntu-24.04": "mise", "fedora-44": "mise", "macos": "mise", "windows": "mise",
		}),
		Entry("tree, a command that Windows has itself", "tree", map[string]string{
			"ubuntu-24.04": "apt tree", "fedora-44": "dnf tree", "centos-9": "dnf tree", "arch": "pacman tree",
			"leap-16": "zypper tree", "gentoo": "emerge app-text/tree", "alpine": "apk tree", "void": "xbps tree",
			"solus": "eopkg tree", "macos": "brew tree", "windows": "",
		}),
		Entry("7zip, which older releases call p7zip", "7zip", map[string]string{
			"ubuntu-22.04": "apt-p7zip p7zip-full", "debian-12": "apt-p7zip p7zip-full",
			"ubuntu-24.04": "apt 7zip", "ubuntu-26.04": "apt 7zip", "debian-13": "apt 7zip",
			"fedora-44": "dnf 7zip", "centos-9": "dnf-el 7zip", "amzn-2023": "dnf 7zip", "arch": "pacman 7zip",
			"leap-16": "zypper 7zip", "tumbleweed": "zypper 7zip", "gentoo": "emerge app-arch/7zip",
			"alpine": "apk 7zip", "void": "xbps 7zip", "solus": "eopkg 7zip",
			"macos": "brew sevenzip", "windows": "winget 7zip.7zip",
		}),
	)

	DescribeTable("marks at most one option as official on each host",
		func(app string) {
			for name := range cliToolHosts {
				host := cliToolHost(name)
				var official []string
				for _, opt := range catalogApp(app).SelectableOptionsForHost(host.OS, host) {
					if opt.Official {
						official = append(official, opt.OptionID())
					}
				}
				Expect(len(official)).To(BeNumerically("<=", 1), "%s on %s: %v", app, name, official)
			}
		},
		Entry(nil, "actionlint"),
		Entry(nil, "action-validator"),
		Entry(nil, "ShellCheck"),
		Entry(nil, "hadolint"),
		Entry(nil, "golangci-lint"),
		Entry(nil, "yamllint"),
		Entry(nil, "yamlfmt"),
		Entry(nil, "tree"),
		Entry(nil, "7zip"),
	)
})
