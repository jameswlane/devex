package commands_test

import (
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Full-stack catalog applications", func() {
	var (
		settings config.CrossPlatformSettings
		byName   map[string]types.CrossPlatformApp
	)

	BeforeEach(func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:               "linux",
			Distribution:     "ubuntu",
			DistributionLike: []string{"debian"},
			Version:          "24.04",
		}))
		settings = config.CrossPlatformSettings{}
		byName = map[string]types.CrossPlatformApp{}
		Expect(fs.WalkDir(shipconfig.Files, "applications", func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".yaml" {
				return err
			}
			data, readErr := fs.ReadFile(shipconfig.Files, path)
			if readErr != nil {
				return readErr
			}
			var app types.CrossPlatformApp
			if unmarshalErr := yaml.Unmarshal(data, &app); unmarshalErr != nil {
				return unmarshalErr
			}
			settings.ApplicationOverrides = append(settings.ApplicationOverrides, app)
			byName[strings.ToLower(app.Name)] = app
			return nil
		})).To(Succeed())
	})

	DescribeTable("resolves each full-stack editor and browser from the embedded catalog as an official Debian/Ubuntu APT package",
		func(ref, pkg, binary, repoSubstring string) {
			resolved, err := settings.GetApplicationByName(ref)
			Expect(err).NotTo(HaveOccurred())
			Expect(resolved.Name).To(Equal(ref))
			Expect(resolved.InstallMethod).To(Equal("apt"))
			Expect(resolved.Packages).To(Equal([]string{pkg}))
			Expect(resolved.UninstallCommand).To(Equal(pkg))

			app, ok := byName[strings.ToLower(ref)]
			Expect(ok).To(BeTrue(), "embedded catalog must include %s", ref)

			validator := security.NewCommandValidatorWithConfig(security.SecurityLevelModerate, nil)
			for _, distro := range []string{"debian", "ubuntu"} {
				opt, hasOpt := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: "amd64"})
				Expect(hasOpt).To(BeTrue(), distro)
				Expect(opt.Provider).To(Equal("apt"), distro)
				Expect(opt.InstallCommand()).To(Equal(pkg), distro)
				Expect(opt.InstalledBinary()).To(Equal(binary), distro)
				Expect(opt.UninstallCommand()).To(Equal(pkg), distro)
				Expect(opt.Official).To(BeTrue(), distro)
				if opt.HasProviderSources() {
					Expect(opt.Hooks.PreInstall).To(BeEmpty(), distro)
					rawSources, ok := opt.Config["sources"].([]any)
					Expect(ok).To(BeTrue(), distro)
					Expect(rawSources).NotTo(BeEmpty(), distro)
					src, ok := rawSources[0].(map[string]any)
					Expect(ok).To(BeTrue(), distro)
					Expect(src["uri"]).To(ContainSubstring(repoSubstring), distro)
					Expect(src["key_url"]).To(HavePrefix("https://"), distro)
					Expect(src["key_fingerprint"]).To(MatchRegexp(`^[0-9A-Fa-f]{40}$`), distro)
					continue
				}
				Expect(opt.Hooks.PreInstall).To(HaveLen(1), distro)
				hook := opt.Hooks.PreInstall[0]
				Expect(hook.Scope).To(Equal("system"), distro)
				Expect(hook.Shell).To(ContainSubstring(repoSubstring), distro)
				Expect(hook.Shell).To(ContainSubstring("apt-get update"), distro)
				Expect(hook.Shell).NotTo(ContainSubstring("sudo"), distro)
				Expect(validator.ValidateCommandForApp(hook.Shell, app.Name)).To(Succeed())

				if runtime.GOOS != "windows" {
					cmd := exec.CommandContext(context.Background(), "bash", "-n")
					cmd.Stdin = strings.NewReader(hook.Shell)
					output, synErr := cmd.CombinedOutput()
					Expect(synErr).NotTo(HaveOccurred(), "%s hook syntax: %s", ref, output)
				}
			}
		},
		Entry("Visual Studio Code", "Visual Studio Code", "code", "code", "https://packages.microsoft.com/repos/code"),
		Entry("Google Chrome", "Google Chrome", "google-chrome-stable", "google-chrome", "https://dl.google.com/linux/chrome/deb/"),
		Entry("Firefox Developer Edition", "Firefox Developer Edition", "firefox-devedition", "firefox-devedition", "https://packages.mozilla.org/apt"),
	)

	It("keeps Firefox Developer Edition limited to Linux", func() {
		for _, goos := range []string{"darwin", "windows"} {
			_, ok := byName["firefox developer edition"].SelectedOptionForPlatform(goos, platform.DetectionResult{OS: goos, Architecture: "amd64"})
			Expect(ok).To(BeFalse(), goos)
		}
	})

	DescribeTable("plans native packages without Linux hooks or prerequisites",
		func(goos, name, provider, pkg, scope string) {
			DeferCleanup(types.PinCatalogOSForTesting(goos))
			DeferCleanup(types.PinCatalogArchForTesting("amd64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: goos, Architecture: "amd64"}))
			app := byName[strings.ToLower(name)]
			channel := ""
			if goos == "windows" && (name == "Google Chrome" || name == "Tailscale") {
				channel = "winget"
			}
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}, Channel: channel})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{name}))
			Expect(plan.Apps[0].Method).To(Equal(provider))
			Expect(slices.DeleteFunc(plan.Apps[0].Dependencies, func(name string) bool { return name == types.HomebrewApp })).To(BeEmpty())
			selected, err := app.WithChannel(channel)
			Expect(err).NotTo(HaveOccurred())
			opt := selected.SelectedOption()
			Expect(opt.Official).To(Equal(pkg == "Microsoft.VisualStudioCode"), "the only one of these its vendor names (#1742)")
			Expect(opt.Hooks.IsEmpty()).To(BeTrue())
			request, err := opt.ResolvePackages()
			Expect(err).NotTo(HaveOccurred())
			Expect(request.Packages).To(Equal([]string{pkg}))
			if provider == "winget" {
				Expect(request.Options).To(Equal([]string{"--scope=" + scope}))
				Expect(opt.UninstallCommand()).To(Equal(pkg))
			} else {
				Expect(opt.Config).To(HaveKeyWithValue("cask", true))
			}
			if name == "Antigravity" || name == "Tailscale" {
				Expect(opt.Verify.Binary).To(BeEmpty(), "%s on %s must probe %s instead of a Linux binary", name, goos, provider)
			}
		},
		Entry("Antigravity IDE on Windows", "windows", "Antigravity", "winget", "Google.AntigravityIDE", "user"),
		Entry("VS Code on Windows", "windows", "Visual Studio Code", "winget", "Microsoft.VisualStudioCode", "user"),
		Entry("Chrome on Windows", "windows", "Google Chrome", "winget", "Google.Chrome", "machine"),
		Entry("Tailscale on Windows", "windows", "Tailscale", "winget", "Tailscale.Tailscale", "machine"),
		Entry("VS Code on macOS", "darwin", "Visual Studio Code", "brew", "visual-studio-code", ""),
		Entry("Chrome on macOS", "darwin", "Google Chrome", "brew", "google-chrome", ""),
		Entry("Tailscale on macOS", "darwin", "Tailscale", "brew", "tailscale-app", ""),
	)

	It("plans the Tailscale system installer on Linux and leaves login to the user", func() {
		plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Tailscale"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.DependencyOrder).To(Equal([]string{"Tailscale"}))
		Expect(plan.Apps[0].Method).To(Equal("curlpipe"))
		opt := byName["tailscale"].SelectedOption()
		Expect(opt.Official).To(BeTrue())
		Expect(opt.Scope).To(BeEmpty())
		Expect(opt.DownloadURL()).To(Equal("https://tailscale.com/install.sh"))
		Expect(opt.InstalledBinary()).To(Equal("tailscale"))
		Expect(opt.Hooks.IsEmpty()).To(BeTrue())
		Expect(opt.InstallCommand()).To(BeEmpty())
	})

	DescribeTable("removes only the Tailscale package on Linux",
		func(manager, args string) {
			if runtime.GOOS == "windows" {
				Skip("Linux uninstall scripts require a POSIX shell")
			}
			bin := GinkgoT().TempDir()
			stub := func(name, script string) {
				Expect(os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755)).To(Succeed())
			}
			stub("id", "echo 1000")
			stub("sudo", `echo "$*"`)
			if manager != "" {
				stub(manager, "exit 1")
			}
			cmd := exec.CommandContext(context.Background(), "sh", "-c", byName["tailscale"].SelectedOption().UninstallCommand())
			cmd.Env = []string{"PATH=" + bin}
			output, err := cmd.CombinedOutput()
			if manager == "" {
				Expect(err).To(HaveOccurred())
				Expect(string(output)).To(ContainSubstring("package manager"))
				return
			}
			Expect(err).NotTo(HaveOccurred(), "%s", output)
			Expect(strings.TrimSpace(string(output))).To(Equal(manager + " " + args))
		},
		Entry("Debian", "apt-get", "remove -y tailscale"),
		Entry("openSUSE", "zypper", "--non-interactive remove tailscale"),
		Entry("Fedora", "dnf", "remove -y tailscale"),
		Entry("CentOS", "yum", "remove -y tailscale"),
		Entry("Arch", "pacman", "-R --noconfirm tailscale"),
		Entry("Alpine", "apk", "del tailscale"),
		Entry("Photon", "tdnf", "remove -y tailscale"),
		Entry("Void", "xbps-remove", "-y tailscale"),
		Entry("Gentoo", "emerge", "--unmerge --ask=n net-vpn/tailscale"),
		Entry("reports an unsupported package manager", "", ""),
	)

	It("rejects non-amd64 architectures before running apt for Google Chrome", func() {
		if runtime.GOOS == "windows" {
			Skip("Linux apt pre-install hook execution requires bash")
		}
		app, ok := byName["google chrome"]
		Expect(ok).To(BeTrue())
		opt, hasOpt := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
		Expect(hasOpt).To(BeTrue())
		script := "dpkg() { echo arm64; }\napt-get() { echo 'apt-get-called'; exit 99; }\n" + opt.Hooks.PreInstall[0].Shell
		cmd := exec.CommandContext(context.Background(), "bash", "-c", script)
		output, err := cmd.CombinedOutput()
		Expect(err).To(HaveOccurred())
		Expect(string(output)).To(ContainSubstring("only available for amd64"))
		Expect(string(output)).NotTo(ContainSubstring("apt-get-called"))
	})

	It("resolves every full-stack template step without snap on Debian and Ubuntu", func() {
		manager := templates.NewTemplateManager(GinkgoT().TempDir())
		spec, err := manager.GetTemplateSpec("full-stack")
		Expect(err).NotTo(HaveOccurred())

		steps := spec.Lifecycle[templates.LifecycleInstall]
		Expect(steps).NotTo(BeEmpty())

		resolvedRefs := make([]string, 0, len(steps))
		for _, step := range steps {
			if step.App == nil {
				continue
			}
			Expect(step.App.Installer).NotTo(Equal("snap"), "step %s must not use snap", step.ID)
			if step.App.App != nil {
				Expect(step.App.App.InstallMethod).NotTo(Equal("snap"), "step %s must not use snap", step.ID)
			}
			if step.App.Ref != "" {
				resolved, resolveErr := settings.GetApplicationByName(step.App.Ref)
				Expect(resolveErr).NotTo(HaveOccurred(), "ref %s must resolve from embedded catalog", step.App.Ref)
				Expect(resolved.InstallMethod).NotTo(Equal("snap"), "ref %s must not use snap", step.App.Ref)
				app, ok := byName[strings.ToLower(resolved.Name)]
				Expect(ok).To(BeTrue())
				for _, distro := range []string{"debian", "ubuntu"} {
					opt, hasOpt := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: "amd64"})
					Expect(hasOpt).To(BeTrue(), "%s on %s", step.App.Ref, distro)
					Expect(opt.Provider).NotTo(Equal("snap"), "%s on %s", step.App.Ref, distro)
				}
				resolvedRefs = append(resolvedRefs, step.App.Ref)
			}
		}
		Expect(resolvedRefs).To(ContainElements("docker", "Visual Studio Code", "Google Chrome", "Firefox Developer Edition"))
	})
})
