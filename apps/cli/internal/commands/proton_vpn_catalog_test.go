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
})
