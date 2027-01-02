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
		DeferCleanup(types.PinCatalogArchForTesting("amd64"))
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
				Expect(opt.HasProviderSources()).To(BeTrue(), distro)
				rawSources, ok := opt.Config["sources"].([]any)
				Expect(ok).To(BeTrue(), distro)
				Expect(rawSources).NotTo(BeEmpty(), distro)
				src, ok := rawSources[0].(map[string]any)
				Expect(ok).To(BeTrue(), distro)
				Expect(src["uri"]).To(ContainSubstring(repoSubstring), distro)
				Expect(src["key_url"]).To(HavePrefix("https://"), distro)
				Expect(src["key_fingerprint"]).To(MatchRegexp(`^[0-9A-Fa-f]{40}$`), distro)

				if ref == "Google Chrome" {
					Expect(opt.Hooks.PreInstall).To(HaveLen(1), distro)
					hook := opt.Hooks.PreInstall[0]
					Expect(hook.Scope).To(Equal("system"), distro)
					Expect(hook.Shell).To(ContainSubstring("/etc/default/google-chrome"), distro)
					Expect(hook.Shell).NotTo(ContainSubstring("gpg"), distro)
					Expect(hook.Shell).NotTo(ContainSubstring("curl"), distro)
					Expect(hook.Shell).NotTo(ContainSubstring("apt-get"), distro)
					Expect(hook.Shell).NotTo(ContainSubstring("sudo"), distro)
					Expect(validator.ValidateCommandForApp(hook.Shell, app.Name)).To(Succeed())
					continue
				}
				Expect(opt.Hooks.PreInstall).To(BeEmpty(), distro)
			}
		},
		Entry("Visual Studio Code", "Visual Studio Code", "code", "code", "https://packages.microsoft.com/repos/code"),
		Entry("Google Chrome", "Google Chrome", "google-chrome-stable", "google-chrome", "https://dl.google.com/linux/chrome-stable/deb/"),
		Entry("Firefox Developer Edition", "Firefox Developer Edition", "firefox-devedition", "firefox-devedition", "https://packages.mozilla.org/apt"),
	)

	It("keeps Google Chrome on Linux amd64 only with a clear error on arm64 and configures its APT source without key downloads in hooks", func() {
		chrome := byName["google chrome"]
		for _, distro := range []string{"debian", "ubuntu"} {
			_, hasArm := chrome.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: "arm64"})
			Expect(hasArm).To(BeFalse(), distro)

			opt, hasAmd := chrome.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: "amd64"})
			Expect(hasAmd).To(BeTrue(), distro)
			rawSources := opt.Config["sources"].([]any)
			src := rawSources[0].(map[string]any)
			Expect(src["name"]).To(Equal("devex-google-chrome"))
			Expect(src["uri"]).To(Equal("https://dl.google.com/linux/chrome-stable/deb/"))
			Expect(src["suites"]).To(Equal([]any{"stable"}))
			Expect(src["components"]).To(Equal([]any{"main"}))
			Expect(src["arch"]).To(Equal([]any{"amd64"}))
			Expect(src["key_url"]).To(Equal("https://dl.google.com/linux/linux_signing_key.pub"))
			Expect(src["key_fingerprint"]).To(Equal("EB4C1BFD4F042F6DDDCCEC917721F63BD38B4796"))
		}

		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "arm64"}))
		_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Google Chrome"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Google Chrome is not supported on linux/arm64 (supported architectures: amd64)"))

		if runtime.GOOS == "linux" {
			opt, ok := chrome.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "amd64"})
			Expect(ok).To(BeTrue())
			settingsPath := filepath.Join(GinkgoT().TempDir(), "google-chrome")
			hook := strings.ReplaceAll(opt.Hooks.PreInstall[0].Shell, "/etc/default/google-chrome", settingsPath)
			runHook := func() string {
				GinkgoHelper()
				output, runErr := exec.CommandContext(GinkgoT().Context(), "sh", "-c", hook+"\ncat \"$settings\"").CombinedOutput()
				Expect(runErr).NotTo(HaveOccurred(), string(output))
				return string(output)
			}
			Expect(runHook()).To(And(
				ContainSubstring(`repo_add_once="false"`),
				ContainSubstring(`repo_reenable_on_distupgrade="false"`),
			))
			Expect(os.WriteFile(settingsPath, []byte("# mine\nrepo_add_once=\"true\"\nrepo_reenable_on_distupgrade=\"true\"\n"), 0o600)).To(Succeed())
			Expect(runHook()).To(Equal("# mine\nrepo_add_once=\"false\"\nrepo_reenable_on_distupgrade=\"false\"\n"))
		}
	})

	It("declares Mozilla's APT source and pin priority for Firefox Developer Edition without hooks", func() {
		firefox := byName["firefox developer edition"]
		Expect(firefox.Hooks.IsEmpty()).To(BeTrue())
		for _, distro := range []string{"debian", "ubuntu"} {
			for _, arch := range []string{"amd64", "arm64"} {
				opt, ok := firefox.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: arch})
				Expect(ok).To(BeTrue(), "%s/%s", distro, arch)
				Expect(opt.Hooks.IsEmpty()).To(BeTrue())
				rawSources := opt.Config["sources"].([]any)
				Expect(rawSources).To(HaveLen(1))
				src := rawSources[0].(map[string]any)
				Expect(src["name"]).To(Equal("mozilla"))
				Expect(src["uri"]).To(Equal("https://packages.mozilla.org/apt"))
				Expect(src["suites"]).To(Equal([]any{"mozilla"}))
				Expect(src["components"]).To(Equal([]any{"main"}))
				Expect(src["key_url"]).To(Equal("https://packages.mozilla.org/apt/repo-signing-key.gpg"))
				Expect(src["key_fingerprint"]).To(Equal("35BAA0B33E9EB396F59CA838C0BA5CE6DC6315A3"))
				Expect(src["pin"]).To(Equal(map[string]any{
					"package":  "*",
					"origin":   "packages.mozilla.org",
					"priority": 1000,
				}))
			}
		}
	})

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
			plan, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{name}})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.DependencyOrder).To(Equal([]string{name}))
			Expect(plan.Apps[0].Method).To(Equal(provider))
			Expect(slices.DeleteFunc(plan.Apps[0].Dependencies, func(name string) bool { return name == types.HomebrewApp })).To(BeEmpty())
			opt := byName[strings.ToLower(name)].SelectedOption()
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

	It("rejects non-amd64 architectures before running hooks or apt for Google Chrome", func() {
		app, ok := byName["google chrome"]
		Expect(ok).To(BeTrue())
		for _, distro := range []string{"debian", "ubuntu"} {
			_, hasOpt := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: distro, Architecture: "arm64"})
			Expect(hasOpt).To(BeFalse(), distro)
		}
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogArchForTesting("arm64"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Architecture: "arm64"}))
		_, err := agentapi.PlanInstall(context.Background(), settings, agentapi.PlanRequest{Names: []string{"Google Chrome"}})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("Google Chrome is not supported on linux/arm64 (supported architectures: amd64)"))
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
