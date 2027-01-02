package commands_test

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Proton VPN application catalog", func() {
	DescribeTable("installs Proton VPN from Proton's apt repository on Debian and Ubuntu",
		func(distribution string) {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "optional", "proton-vpn.yaml"))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())

			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal("apt"))
			Expect(opt.Official).To(BeTrue())
			// The apt plugin uninstalls exactly these packages, so the shared tray
			// packages belong in the hook: ubuntu-desktop depends on one of them.
			Expect(opt.Packages()).To(Equal([]string{
				"proton-vpn-gnome-desktop", "proton-vpn-gtk-app", "proton-vpn-cli", "proton-vpn-daemon",
			}))
			Expect(opt.UninstallCommand()).To(Equal(strings.Join(opt.Packages(), " ")))
			Expect(opt.Hooks.PostInstall).To(HaveLen(1))
			Expect(opt.Hooks.PostInstall[0].Scope).To(Equal("system"))
			hook := opt.Hooks.PostInstall[0].Shell
			// Without the flag, gnome-shell would bring gdm3 to a Cinnamon desktop.
			Expect(hook).To(ContainSubstring("--no-install-recommends gnome-shell-extension-appindicator"))
			Expect(security.NewCommandValidatorWithConfig(security.SecurityLevelStrict, nil).ValidateCommandForApp(hook, app.Name)).To(Succeed())
			Expect(opt.Config["sources"]).To(ConsistOf(And(
				HaveKeyWithValue("uri", "https://repo.protonvpn.com/debian"),
				HaveKeyWithValue("key_url", "https://repo.protonvpn.com/debian/public_key.asc"),
				HaveKeyWithValue("key_fingerprint", "84B0D3492C76C9C6F5873C18EDA3E22630349F1C"),
			)))
		},
		Entry("Ubuntu", "ubuntu"),
		Entry("Debian", "debian"),
	)

	DescribeTable("installs Proton VPN from Proton's DNF repository on Fedora 44 and 45 (#1166)",
		func(distribution, version, arch string, supported bool) {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			data, err := os.ReadFile(filepath.Join("..", "..", "config", "applications", "optional", "proton-vpn.yaml"))
			Expect(err).NotTo(HaveOccurred())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal(data, &app)).To(Succeed())

			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: distribution, Version: version, Architecture: arch,
			})
			Expect(ok).To(Equal(supported))
			if !supported {
				return
			}
			Expect(opt.Provider).To(Equal("dnf"))
			Expect(opt.Official).To(BeTrue())
			Expect(opt.UninstallCommand()).To(Equal(strings.Join(opt.Packages(), " ")))
			Expect(opt.Hooks.PreInstall).To(HaveLen(1))
			repo := opt.Hooks.PreInstall[0]
			Expect(repo.Scope).To(Equal("system"))
			id, ok := opt.Config["repo_id"].(string)
			Expect(ok).To(BeTrue())
			Expect(id).To(Equal("protonvpn-fedora-stable"))
			Expect(repo.Shell).To(And(
				ContainSubstring("https://repo.protonvpn.com/fedora-"),
				ContainSubstring("rpm -q protonvpn-stable-release >/dev/null || dnf install"),
				ContainSubstring(`--repofrompath="`+id+`,$repo"`),
				ContainSubstring("--repo="+id+" "),
				ContainSubstring("--setopt="+id+".gpgcheck=1"),
				ContainSubstring("--setopt="+id+`.gpgkey="file://$key"`),
			))
			Expect(repo.Shell).To(MatchRegexp(version+`\) want=[0-9A-F]{40} ;;`), "the signing key of Fedora %s", version)
			// In one transaction Proton's daemon starts before the library it
			// needs is visible, and DNF exits 1.
			Expect(repo.Shell).To(ContainSubstring("dnf install -y python3-bcc"))
		},
		Entry("Fedora 44", "fedora", "44", "amd64", true),
		Entry("Fedora 45 on arm64", "fedora", "45", "arm64", true),
		Entry("Fedora 43, which is past its end of life", "fedora", "43", "amd64", false),
		Entry("Fedora 46, whose signing key is not known yet", "fedora", "46", "amd64", false),
		Entry("Rocky Linux, which Proton does not support", "rocky", "10.0", "amd64", false),
	)
})
