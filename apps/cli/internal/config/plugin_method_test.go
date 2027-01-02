package config_test

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var _ = Describe("plugin install method in the catalog (#757)", func() {
	var settings config.CrossPlatformSettings

	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})

	It("installs mise through the plugin on Linux and macOS and PowerShell curlpipe on Windows (with winget alternative)", func() {
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())

		var mise *types.CrossPlatformApp
		for _, app := range loaded.GetAllApps() {
			if app.Name == "mise" {
				mise = &app
				break
			}
		}
		Expect(mise).NotTo(BeNil())
		for _, osName := range []string{"linux", "darwin"} {
			opt, ok := mise.SelectedOptionForPlatform(osName, platform.DetectionResult{OS: osName, Architecture: "amd64"})
			Expect(ok).To(BeTrue(), osName)
			Expect(opt.Provider).To(Equal(types.InstallMethodPlugin))
			Expect(opt.InstallCommand()).To(Equal("package-manager-mise ensure-installed"))
			Expect(opt.Verify.Binary).To(Equal("mise"))
		}
		Expect(sdk.MiseInstallScriptURL).To(Equal("https://github.com/jdx/mise/releases/latest/download/install.sh"))
		Expect(sdk.MiseInstallSignatureURL).To(Equal("https://github.com/jdx/mise/releases/latest/download/install.sh.sig"))
		Expect(path.Dir(sdk.MiseInstallScriptURL)).To(Equal(path.Dir(sdk.MiseInstallSignatureURL)))
		win, ok := mise.SelectedOptionForPlatform("windows", platform.DetectionResult{OS: "windows", Architecture: "amd64"})
		Expect(ok).To(BeTrue())
		Expect(win.Provider).To(Equal("curlpipe"))
		Expect(win.Official).To(BeTrue())
		Expect(win.Scope).To(Equal("user"))
		Expect(win.DownloadURL()).To(Equal("https://github.com/jdx/mise/releases/latest/download/install.ps1"))
		Expect(win.Config["latest"]).To(BeTrue(), "without latest, upgrade would treat the signature as a pin and skip mise")
		verification, ok := win.Config["verification"].(map[string]any)
		Expect(ok).To(BeTrue(), "Windows mise option must declare verification")
		Expect(verification["policy"]).To(Equal("required"))
		Expect(verification["signature_url"]).To(Equal("https://github.com/jdx/mise/releases/latest/download/install.ps1.sig"))
		Expect(path.Dir(win.DownloadURL())).To(Equal(path.Dir(verification["signature_url"].(string))))
		Expect(verification["fingerprint"]).To(Equal(sdk.MiseReleaseKeyFingerprint))
		Expect(win.InstalledBinary()).To(Equal("mise"))
		Expect(win.Verify.Binary).To(Equal("mise"))
		Expect(win.UninstallCommand()).To(And(
			ContainSubstring(`$HOME\.local\bin\mise.exe`),
			ContainSubstring(`$HOME\.local\bin\mise-shim.exe`),
			ContainSubstring(`Test-Path -LiteralPath $f`),
			ContainSubstring(`Remove-Item -LiteralPath $f`),
		))

		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
		altApp, err := mise.WithChannel("winget")
		Expect(err).NotTo(HaveOccurred())
		alt := altApp.SelectedOption()
		Expect(alt.Provider).To(Equal("winget"))
		Expect(alt.Official).To(BeFalse())
		Expect(alt.InstallCommand()).To(Equal("jdx.mise"))
		Expect(alt.UninstallCommand()).To(Equal("jdx.mise"))
	})

	It("has every mise-installed entry reach the mise entry through its dependencies", func() {
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())

		languages := map[string][]string{}
		for _, language := range loaded.ProgrammingLanguages {
			languages[strings.ToLower(language.Name)] = language.SelectedOption().DependsOn
		}
		var reaches func([]string, map[string]bool) bool
		reaches = func(dependencies []string, seen map[string]bool) bool {
			for _, dependency := range dependencies {
				key := strings.ToLower(dependency)
				if key == "mise" {
					return true
				}
				if next, ok := languages[key]; ok && !seen[key] {
					seen[key] = true
					if reaches(next, seen) {
						return true
					}
				}
			}
			return false
		}

		var missing []string
		for _, app := range append(loaded.GetAllApps(), loaded.ProgrammingLanguages...) {
			for i, opt := range app.Install {
				resolved := app.ResolvedOption(opt)
				if resolved.Provider == "mise" && !reaches(resolved.DependsOn, map[string]bool{}) {
					missing = append(missing, fmt.Sprintf("%s #%d", app.Name, i))
				}
			}
		}
		Expect(missing).To(BeEmpty())
	})

	It("rejects a plugin option that doesn't name a plugin and a command", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "broken.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("name: broken\ndescription: Broken\ncategory: Development Tools\ndefault: false\ninstall:\n  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [../bin/sh]\n"), 0o600)).To(Succeed())

		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("File", path),
			HaveField("Field", "install[0].plugin.packages"),
			HaveField("Message", ContainSubstring("must name a plugin and a command")),
		)))
	})

	DescribeTable("rejects invalid plugin and upgrade declarations",
		func(option, field, message string) {
			path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "broken.yaml")
			Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
			Expect(os.WriteFile(path, []byte("name: broken\ndescription: Broken\ncategory: Development Tools\ndefault: false\ninstall:\n"+option), 0o600)).To(Succeed())

			result, err := config.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeFalse())
			Expect(result.Diagnostics).To(ContainElement(And(
				HaveField("File", path),
				HaveField("Field", field),
				HaveField("Message", ContainSubstring(message)),
			)))
		},
		Entry("unclosed quoted plugin argument", `  - provider: plugin
    plugin:
      options:
        command: 'package-manager-x install --label "two words'
`, "install[0].plugin.packages", "unclosed quote"),
		Entry("a plugin step whose upgrade_command names no command", `  - provider: plugin
    platforms: [linux]
    plugin:
      packages: [package-manager-docker, ensure-installed]
      options:
        upgrade_command: ../bin/sh
`, "install[0].plugin.options.upgrade_command", "must name a plugin and a command"),
		Entry("a plugin step whose uninstall_command has an invalid minimum version", `  - provider: plugin
    platforms: [linux]
    plugin:
      packages: [package-manager-docker, ensure-installed]
      options:
        uninstall_command: package-manager-docker@badver remove-engine
`, "install[0].plugin.options.uninstall_command", "invalid minimum version"),
		Entry("a version on an entry upgraded from its download", `  - provider: curlpipe
    platforms: [linux]
    curlpipe:
      url: https://example.invalid/install.sh
      options:
        version: "1.0"
`, "install[0].curlpipe.options.version", "only for an entry its hooks install"),
	)

	It("reports malformed plugin commands once for directory apps and once for inline apps", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "broken-dir.yaml")
		Expect(os.MkdirAll(filepath.Dir(path), 0o750)).To(Succeed())
		Expect(os.WriteFile(path, []byte("name: broken-dir\ndescription: Broken\ncategory: Development Tools\ndefault: false\ninstall:\n  - provider: plugin\n    platforms: [linux]\n    plugin:\n      packages: [package-manager-docker, ensure-installed]\n      options:\n        uninstall_command: package-manager-docker@badver remove-engine\n        upgrade_command: package-manager-docker@badver upgrade-engine\n"), 0o600)).To(Succeed())

		cfgFile := filepath.Join(settings.HomeDir, "config.yaml")
		Expect(os.WriteFile(cfgFile, []byte("applications: []\n"), 0o600)).To(Succeed())
		inline := config.ListedApplications{
			File: cfgFile,
			Apps: []types.CrossPlatformApp{{
				Name: "broken-inline",
				Install: []types.InstallOption{{
					Provider:  "plugin",
					Platforms: []string{"linux"},
					Config: map[string]any{
						"packages": []string{"package-manager-docker", "ensure-installed"},
						"options": map[string]any{
							"uninstall_command": "package-manager-docker@badver remove-engine",
							"upgrade_command":   "package-manager-docker@badver upgrade-engine",
						},
					},
				}},
			}},
		}
		result, err := config.ValidateConfigWithCatalog(context.Background(), settings, inline, nil, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(HaveLen(4))
		Expect(result.Diagnostics).To(ConsistOf(
			And(HaveField("File", path), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.uninstall_command")),
			And(HaveField("File", path), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.upgrade_command")),
			And(HaveField("File", cfgFile), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.uninstall_command")),
			And(HaveField("File", cfgFile), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.upgrade_command")),
		))
	})
})
