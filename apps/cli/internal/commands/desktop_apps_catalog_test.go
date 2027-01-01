package commands_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func desktopAppOption(name, goos, distribution, version, arch string) (types.InstallOption, bool) {
	GinkgoHelper()
	return catalogApp(name).SelectedOptionForPlatform(goos, platform.DetectionResult{
		OS: goos, Distribution: distribution, Version: version, Architecture: arch,
	})
}

var _ = Describe("Desktop apps catalog (#853)", func() {
	DescribeTable("is opt-in and skipped on a computer without a desktop",
		func(name string) {
			app := catalogApp(name)
			Expect(app.Default).To(BeFalse())
			Expect(app.DesktopEnvironments).To(Equal([]string{"graphical"}))
		},
		Entry(nil, "Slack"),
		Entry(nil, "Zoom"),
		Entry(nil, "ChatGPT"),
		Entry(nil, "Claude Desktop"),
		Entry(nil, "JetBrains Toolbox"),
		Entry(nil, "Cider"),
		Entry(nil, "Flatseal"),
		Entry(nil, "Warehouse"),
		Entry(nil, "Gear Lever"),
		Entry(nil, "Forge Sparks"),
		Entry(nil, "GNOME Boxes"),
		Entry(nil, "LocalSend"),
		Entry(nil, "Remmina"),
	)

	DescribeTable("installs the developers' own Flatpak from Flathub",
		func(name, id string) {
			for _, distribution := range []string{"ubuntu", "fedora", "arch"} {
				opt, ok := desktopAppOption(name, "linux", distribution, "", "arm64")
				Expect(ok).To(BeTrue(), distribution)
				Expect(opt.Provider).To(Equal("flatpak"))
				Expect(opt.Official).To(BeTrue())
				Expect(opt.Packages()).To(Equal([]string{id}))
				Expect(opt.DependsOn).To(ContainElement("flatpak"))
				// A fresh Flatpak installation has no Flathub remote.
				Expect(opt.Hooks.PreInstall).To(HaveLen(1))
				Expect(opt.Hooks.PreInstall[0].Scope).To(Equal("system"))
				Expect(opt.Hooks.PreInstall[0].Shell).To(Equal("flatpak remote-add --if-not-exists --system flathub https://dl.flathub.org/repo/flathub.flatpakrepo"))
				// Without a command of its own, the plugin removes the package
				// and leaves the user's files in ~/.var/app.
				Expect(opt.UninstallCommand()).To(BeEmpty())
			}
		},
		Entry(nil, "Flatseal", "com.github.tchx84.Flatseal"),
		Entry(nil, "Warehouse", "io.github.flattool.Warehouse"),
		Entry(nil, "Gear Lever", "it.mijorus.gearlever"),
		Entry(nil, "Forge Sparks", "com.mardojai.ForgeSparks"),
		Entry(nil, "GNOME Boxes", "org.gnome.Boxes"),
		Entry(nil, "LocalSend", "org.localsend.localsend_app"),
		Entry(nil, "Remmina", "org.remmina.Remmina"),
	)

	It("marks LocalSend's Homebrew and winget packages official, as LocalSend names them", func() {
		mac, ok := desktopAppOption("LocalSend", "macos", "", "", "arm64")
		Expect(ok).To(BeTrue())
		Expect(mac.Provider).To(Equal("brew"))
		Expect(mac.Packages()).To(Equal([]string{"localsend"}))
		Expect(mac.Official).To(BeTrue())
		windows, ok := desktopAppOption("LocalSend", "windows", "", "", "amd64")
		Expect(ok).To(BeTrue())
		Expect(windows.Provider).To(Equal("winget"))
		Expect(windows.Packages()).To(Equal([]string{"LocalSend.LocalSend"}))
		Expect(windows.Official).To(BeTrue())
	})

	DescribeTable("installs from the vendor's signed apt repository",
		func(name, version, arch, pkg, uri, key, fingerprint string) {
			opt, ok := desktopAppOption(name, "linux", "ubuntu", version, arch)
			Expect(ok).To(BeTrue())
			Expect(opt.Provider).To(Equal("apt"))
			Expect(opt.Official).To(BeTrue())
			Expect(opt.Packages()).To(Equal([]string{pkg}))
			Expect(opt.Config["sources"]).To(ConsistOf(And(
				HaveKeyWithValue("uri", uri),
				HaveKey(key),
				HaveKeyWithValue("key_fingerprint", fingerprint),
			)))
		},
		Entry("Slack", "Slack", "24.04", "amd64", "slack-desktop", "https://packagecloud.io/slacktechnologies/slack/debian", "key_url", "DB085A08CA13B8ACB917E0F6D938EC0D038651BD"),
		Entry("ChatGPT", "ChatGPT", "24.04", "arm64", "chatgpt", "https://persistent.oaistatic.com/codex-app-prod/linux/deb", "key_data", "3BFA0E4AE8B8CC16A2D9BA684A3B4A566C4660E4"),
		Entry("Claude Desktop", "Claude Desktop", "22.04", "arm64", "claude-desktop", "https://downloads.claude.ai/claude-desktop/apt/stable", "key_data", "31DDDE24DDFAB679F42D7BD2BAA929FF1A7ECACE"),
		Entry("Cider", "Cider", "24.04", "arm64", "cider", "https://repo.cider.sh/apt", "key_url", "A0CD6B993438E22634450CDD2A236C3F42A61682"),
	)

	DescribeTable("offers nothing where the vendor has no build",
		func(name, goos, distribution, version, arch string) {
			_, ok := desktopAppOption(name, goos, distribution, version, arch)
			Expect(ok).To(BeFalse())
		},
		Entry("Slack on arm64", "Slack", "linux", "ubuntu", "24.04", "arm64"),
		Entry("Zoom on arm64", "Zoom", "linux", "ubuntu", "24.04", "arm64"),
		Entry("ChatGPT on Ubuntu 22.04", "ChatGPT", "linux", "ubuntu", "22.04", "amd64"),
		Entry("ChatGPT on Debian 12", "ChatGPT", "linux", "debian", "12", "amd64"),
		Entry("Claude Desktop on Debian 11", "Claude Desktop", "linux", "debian", "11", "amd64"),
		Entry("Cider on macOS, sold in its own shop", "Cider", "macos", "", "", "arm64"),
	)

	DescribeTable("offers macOS and Windows without calling those channels official",
		func(name, cask, winget string) {
			mac, ok := desktopAppOption(name, "macos", "", "", "arm64")
			Expect(ok).To(BeTrue())
			Expect(mac.Provider).To(Equal("brew"))
			Expect(mac.Packages()).To(Equal([]string{cask}))
			Expect(mac.Config).To(HaveKeyWithValue("cask", true))
			Expect(mac.Official).To(BeFalse())

			windows, ok := desktopAppOption(name, "windows", "", "", "amd64")
			Expect(ok).To(BeTrue())
			Expect(windows.Provider).To(Equal("winget"))
			Expect(windows.Packages()).To(Equal([]string{winget}))
			Expect(windows.Official).To(BeFalse())
		},
		Entry("Slack", "Slack", "slack", "SlackTechnologies.Slack"),
		Entry("Zoom", "Zoom", "zoom", "Zoom.Zoom"),
		Entry("ChatGPT", "ChatGPT", "chatgpt", "OpenAI.ChatGPT"),
		Entry("Claude Desktop", "Claude Desktop", "claude", "Anthropic.Claude"),
		Entry("JetBrains Toolbox", "JetBrains Toolbox", "jetbrains-toolbox", "JetBrains.Toolbox"),
	)

	It("downloads Zoom's own package, which has no checksum to check", func() {
		opt, ok := desktopAppOption("Zoom", "linux", "debian", "13", "amd64")
		Expect(ok).To(BeTrue())
		Expect(opt.Provider).To(Equal("deb"))
		Expect(opt.Official).To(BeTrue())
		Expect(opt.Config).To(HaveKeyWithValue("url", "https://zoom.us/client/latest/zoom_amd64.deb"))
		Expect(opt.Config).NotTo(HaveKey("verification"))
	})

	Describe("Slack's update job", func() {
		var settings, hook string

		BeforeEach(func() {
			if runtime.GOOS != "linux" {
				Skip("the hook runs on Linux and uses GNU sed")
			}
			opt, ok := desktopAppOption("Slack", "linux", "ubuntu", "24.04", "amd64")
			Expect(ok).To(BeTrue())
			Expect(opt.Hooks.PreInstall).To(HaveLen(1))
			Expect(opt.Hooks.PreInstall[0].Scope).To(Equal("system"))
			hook = opt.Hooks.PreInstall[0].Shell
			Expect(security.NewCommandValidatorWithConfig(security.SecurityLevelModerate, nil).ValidateCommandForApp(hook, "Slack")).To(Succeed())
			settings = filepath.Join(GinkgoT().TempDir(), "slack")
			hook = strings.ReplaceAll(hook, "/etc/default/slack", settings)
		})

		run := func() string {
			GinkgoHelper()
			output, err := exec.CommandContext(GinkgoT().Context(), "sh", "-c", hook).CombinedOutput()
			Expect(err).NotTo(HaveOccurred(), string(output))
			data, err := os.ReadFile(settings)
			Expect(err).NotTo(HaveOccurred())
			return string(data)
		}

		It("does not add the repository a second time", func() {
			Expect(run()).To(ContainSubstring("\nrepo_add_once=\"false\"\n"))
		})

		It("keeps the other settings of an existing file", func() {
			Expect(os.WriteFile(settings, []byte("# mine\nrepo_add_once=\"true\"\nrepo_reenable_on_distupgrade=\"true\"\n"), 0o600)).To(Succeed())
			Expect(run()).To(Equal("# mine\nrepo_add_once=\"false\"\nrepo_reenable_on_distupgrade=\"true\"\n"))
		})
	})

	Describe("JetBrains Toolbox", func() {
		DescribeTable("checks the archive against JetBrains' checksum file",
			func(arch, suffix string) {
				opt, ok := desktopAppOption("JetBrains Toolbox", "linux", "ubuntu", "24.04", arch)
				Expect(ok).To(BeTrue())
				Expect(opt.Provider).To(Equal("curlpipe"))
				Expect(opt.Official).To(BeTrue())
				url, _ := opt.Config["url"].(string)
				Expect(url).To(MatchRegexp(`^https://download\.jetbrains\.com/toolbox/jetbrains-toolbox-[\d.]+%s\.tar\.gz$`, suffix))
				Expect(opt.Config).To(HaveKeyWithValue("extract_path", strings.TrimSuffix(filepath.Base(url), ".tar.gz")))
				Expect(opt.Config["verification"]).To(And(
					HaveKeyWithValue("policy", "required"),
					HaveKeyWithValue("checksum_url", url+".sha256"),
				))
			},
			Entry(nil, "amd64", ""),
			Entry(nil, "arm64", "-arm64"),
		)

		DescribeTable("removes the app and its launchers, and keeps the user's IDEs and settings",
			func(arch string) {
				if runtime.GOOS != "linux" {
					Skip("the command runs on Linux")
				}
				opt, ok := desktopAppOption("JetBrains Toolbox", "linux", "ubuntu", "24.04", arch)
				Expect(ok).To(BeTrue())
				root := GinkgoT().TempDir()
				// The path goes into an rm -rf command.
				Expect(root).To(MatchRegexp(`^/[\w./-]+$`))
				home := filepath.Join(root, "home")
				write := func(path, content string) string {
					GinkgoHelper()
					Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
					Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
					return path
				}
				installed := filepath.Join(root, "opt", "jetbrains-toolbox")
				write(filepath.Join(installed, "bin", "jetbrains-toolbox"), "")
				launcher := write(filepath.Join(home, ".local/share/applications/jetbrains-toolbox.desktop"), "[Desktop Entry]\nExec="+installed+"/bin/jetbrains-toolbox %u\n")
				// Written by another copy of Toolbox, which still works.
				autostart := write(filepath.Join(home, ".config/autostart/jetbrains-toolbox.desktop"), "[Desktop Entry]\nExec="+home+"/toolbox/jetbrains-toolbox\n")
				ide := write(filepath.Join(home, ".local/share/JetBrains/Toolbox/apps/goland/bin/goland"), "")

				// A stand-in for sudo, so the spec never asks for a password.
				bin := filepath.Join(root, "bin")
				sudo := write(filepath.Join(bin, "sudo"), "#!/bin/sh\nexec \"$@\"\n")
				Expect(os.Chmod(sudo, 0o700)).To(Succeed()) // #nosec G302 -- the stand-in must be executable
				command := strings.ReplaceAll(opt.UninstallCommand(), "/opt/jetbrains-toolbox", installed)
				Expect(command).NotTo(Equal(opt.UninstallCommand()))
				cmd := exec.CommandContext(GinkgoT().Context(), "sh", "-c", command)
				cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin"}
				output, err := cmd.CombinedOutput()
				Expect(err).NotTo(HaveOccurred(), string(output))

				Expect(installed).NotTo(BeAnExistingFile())
				Expect(launcher).NotTo(BeAnExistingFile())
				Expect(autostart).To(BeAnExistingFile())
				Expect(ide).To(BeAnExistingFile())
			},
			Entry(nil, "amd64"),
			Entry(nil, "arm64"),
		)
	})
})
