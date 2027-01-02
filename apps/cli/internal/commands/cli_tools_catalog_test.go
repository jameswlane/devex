package commands_test

import (
	"context"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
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
	It("rechecks the administrator's EPEL repository after a successful RHEL install", func(ctx SpecContext) {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "rhel", Version: "9"}))
		repo := mocks.NewMockRepository()
		app := catalogApp("EPEL")
		Expect(inventory.RegisterInstalled(ctx, repo, app, nil)).To(Succeed())
		Expect(tui.RecordLifecycle(repo, app.Name, true)).To(Succeed())
		Expect(tui.CanUpdateInstalled(repo, app)).To(BeTrue())
		Expect(agentapi.DependencyPresent(repo, app, app.Name)).To(BeFalse())
	})

	It("shows EPEL once before the tools that require it in the confirmation plan (#1784)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(cliToolHost("centos-9")))
		settings := config.CrossPlatformSettings{ApplicationOverrides: readCatalog()}
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{
			FreshSystem: true, Names: []string{"bat", "fzf", "Neovim"},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"EPEL", "bat", "fzf", "Neovim"}))
	})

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
				if opt.Provider != "mise" && opt.Provider != "curlpipe" {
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
		Entry("act, which needs a host where DevEx installs Docker", "act", map[string]string{
			"ubuntu-24.04": "curlpipe", "debian-12": "curlpipe", "fedora-44": "curlpipe", "centos-9": "curlpipe",
			"almalinux-10": "curlpipe", "arch": "pacman act", "leap-16": "", "alpine": "",
			"macos": "brew act", "windows": "winget nektos.act",
		}),
		Entry("Biome", "Biome", map[string]string{
			"ubuntu-24.04": "mise", "fedora-44": "mise", "arch": "pacman biome",
			"macos": "brew biome", "windows": "winget BiomeJS.Biome",
		}),
		Entry("CodeRabbit CLI, which is built for glibc", "CodeRabbit CLI", map[string]string{
			"ubuntu-24.04": "curlpipe", "arch": "curlpipe", "alpine": "",
			"macos": "brew coderabbit", "windows": "curlpipe",
		}),
		Entry("Lefthook", "Lefthook", map[string]string{
			"ubuntu-24.04": "apt lefthook", "debian-12": "apt lefthook", "fedora-44": "mise", "arch": "mise",
			"macos": "brew lefthook", "windows": "winget evilmartians.lefthook",
		}),
		Entry("Starship, which older releases don't package", "Starship", map[string]string{
			"ubuntu-24.04": "curlpipe", "debian-12": "curlpipe", "amzn-2023": "curlpipe",
			"ubuntu-26.04": "apt starship", "debian-13": "apt starship", "fedora-44": "dnf starship",
			"centos-9": "dnf starship", "arch": "pacman starship", "leap-16": "zypper starship",
			"gentoo": "emerge app-shells/starship", "alpine": "apk starship", "void": "xbps starship",
			"solus": "eopkg starship", "macos": "brew starship", "windows": "winget Starship.Starship",
		}),
		Entry("Syncthing, which EPEL 9 doesn't have", "Syncthing", map[string]string{
			"ubuntu-24.04": "apt syncthing", "debian-12": "apt syncthing", "fedora-44": "dnf syncthing",
			"centos-9": "", "almalinux-10": "dnf-el syncthing", "amzn-2023": "", "arch": "pacman syncthing",
			"leap-16": "zypper syncthing", "tumbleweed": "zypper syncthing",
			"macos": "brew syncthing-app", "windows": "winget Syncthing.Syncthing",
		}),
		// The packages named task of Fedora and Arch are Taskwarrior.
		Entry("Task", "Task", map[string]string{
			"ubuntu-24.04": "apt task", "debian-12": "apt task", "fedora-44": "mise", "arch": "mise",
			"macos": "brew go-task", "windows": "winget Task.Task",
		}),
		Entry("uv, the copy that Python applications share", "uv", map[string]string{
			"ubuntu-24.04": "mise", "arch": "mise", "macos": "mise", "windows": "mise",
		}),
		Entry("Vercel CLI", "Vercel CLI", map[string]string{
			"ubuntu-24.04": "mise", "arch": "mise", "macos": "mise", "windows": "mise",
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
		Entry(nil, "act"),
		Entry(nil, "Biome"),
		Entry(nil, "CodeRabbit CLI"),
		Entry(nil, "Lefthook"),
		Entry(nil, "Starship"),
		Entry(nil, "Syncthing"),
		Entry(nil, "Task"),
		Entry(nil, "uv"),
		Entry(nil, "Vercel CLI"),
	)
})

// Primary executables from dpkg-deb -c on Debian 13 and dnf repoquery -l
// on Enterprise Linux. Keep the package names independent of the catalog so
// another application using the same package is checked too.
var _ = Describe("Catalog command names (#1785)", func() {
	It("declares commands that cannot be inferred from the package or app name", func() {
		files := map[string]map[string]string{
			"apt": {"neovim": "nvim", "ripgrep": "rg", "bat": "batcat", "fd-find": "fdfind", "7zip": "7z"},
			"dnf": {"neovim": "nvim", "ripgrep": "rg", "fd-find": "fd", "7zip": "7z"},
			"yum": {"neovim": "nvim"},
		}
		var missing []string
		for _, app := range readCatalog() {
			for _, opt := range app.Install {
				for _, pkg := range opt.Packages() {
					command := files[opt.Provider][pkg]
					if command == "" || command == app.Name || command == pkg {
						continue
					}
					if app.ResolvedOption(opt).StatusCommand() != command {
						missing = append(missing, app.Name+" ("+opt.OptionID()+") needs "+command)
					}
				}
			}
		}
		Expect(missing).To(BeEmpty())
	})

	It("finds 7-Zip on each supported package channel", func() {
		app := catalogApp("7zip")
		for _, opt := range app.Install {
			want := "7z"
			switch opt.Provider {
			case "nixpkgs", "brew", "emerge":
				want = "7zz"
			case "winget":
				continue // the Windows installer does not add 7-Zip to PATH
			}
			Expect(app.ResolvedOption(opt).StatusCommand()).To(Equal(want), opt.OptionID())
		}
	})

	It("uses the channel command only for diagnostics (#1785)", func() {
		for _, test := range []struct{ name, command string }{
			{"bat", "batcat"}, {"fd-find", "fdfind"}, {"7zip", "7z"}, {"ripgrep", "rg"},
		} {
			opt, ok := catalogApp(test.name).SelectedOptionForPlatform("linux", cliToolHost("debian-13"))
			Expect(ok).To(BeTrue())
			Expect(opt.StatusCommand()).To(Equal(test.command))
			Expect(opt.InstalledBinary()).To(BeEmpty())
			Expect(opt.UninstallCommand()).To(Equal(test.name))
		}
	})

	It("resolves every Neovim option to nvim without changing its package or removal target", func() {
		app := catalogApp("Neovim")
		for _, opt := range app.Install {
			Expect(app.ResolvedOption(opt).InstalledBinary()).To(Equal(opt.InstalledBinary()), opt.OptionID())
			// Pin one option at a time independently of the test host.
			only := app
			opt.Platforms = nil
			only.Install = []types.InstallOption{opt}
			cfg := only.ToLegacyAppConfig()
			Expect(cfg.StatusCommand).To(Equal("nvim"))
			Expect(cfg.UninstallCommand).To(Equal(opt.UninstallCommand()))
			Expect(cfg.ProviderConfig).To(Equal(opt.Config))
		}
	})
})
