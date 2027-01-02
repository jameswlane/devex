package config_test

import (
	"context"
	"os"
	"path/filepath"

	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Shared semantic validation", func() {
	var settings config.CrossPlatformSettings
	BeforeEach(func() {
		home := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), home)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		settings = config.CrossPlatformSettings{HomeDir: home}
	})
	write := func(path, content string) {
		Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
		Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
	}
	DescribeTable("validates status commands in configuration and definitions", func(key, command string) {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "editor.yaml")
		write(path, "name: editor\ndescription: Editor\nverify:\n  status_commands: {"+key+": '"+command+"'}\ninstall: [{provider: apt, apt: {packages: [editor]}}]\n")
		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("Severity", config.SeverityError), HaveField("Field", "verify.status_commands"))))
		app := types.CrossPlatformApp{Name: "editor", Install: []types.InstallOption{{Provider: "apt"}}, Verify: types.Verify{StatusCommands: map[string]string{key: command}}}
		Expect(app.ValidateDefinition()).To(MatchError(ContainSubstring("verify.status_commands")))
	},
		Entry("unknown channel", "aptt", "edit"),
		Entry("command with arguments", "apt", "edit -v"),
		Entry("path", "default", "/bin/edit"),
		Entry("empty name", "default", ""),
	)

	It("warns when catalog metadata cannot establish script platform and download requirements", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "curlpipe", Plugin: "package-manager-curlpipe", Platforms: []string{"linux", "windows"}}))
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tool.yaml")
		write(path, "name: tool\ndescription: Tool\ninstall:\n  - provider: curlpipe\n    platforms: [linux, windows]\n    scope: invalid\n    hooks:\n      post_install:\n        - shell: echo ready\n")
		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("Severity", config.SeverityWarning), HaveField("Message", ContainSubstring("devex plugin update package-manager-curlpipe")))))
		Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring("Unsupported scope"))))
		Expect(result.Diagnostics).NotTo(ContainElement(HaveField("Message", ContainSubstring("Packages or download URL is required"))))
	})
	It("accepts a docker run command without a list of images", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "cache.yaml")
		const app = "name: cache\ndescription: Cache\ninstall:\n  - provider: docker\n    docker:\n      options:\n"
		write(path, app+"        command: docker run -d --name=cache redis:7\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Errors).To(BeZero(), "%v", result.Diagnostics)
		write(path, app+"        flags: [-d]\n")
		result, err = config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(HaveField("Message", "Packages or download URL is required")))
	})
	It("reports unknown nested and top-level application fields with source locations", func() {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "docker.yaml")
		write(path, "name: docker\ndescription: Docker\nextra_field: [git]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    typo: true\n    apt:\n      packages: [docker]\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Errors).To(BeNumerically(">=", 2))
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("File", path), HaveField("Field", "extra_field"), HaveField("Message", ContainSubstring("line 3")))))
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("File", path), HaveField("Field", "install[0].typo"))))
		result, err = config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("File", path), HaveField("Field", "extra_field"), HaveField("Severity", config.SeverityWarning))))
	})
	Describe("a provider name with no provider list to check it against (#934)", func() {
		BeforeEach(func() {
			for name, provider := range map[string]string{"one": "aptt", "two": "aptt", "three": "script"} {
				section := "    aptt:\n      packages: [x]\n"
				if provider == "script" {
					section = "    script:\n      packages: [echo x]\n"
				}
				write(filepath.Join(settings.GetUserConfigDir(), "applications", name+".yaml"),
					"name: "+name+"\ndescription: Tool\ncategory: Development Tools\ninstall:\n  - provider: "+provider+"\n    platforms: [linux]\n"+section)
			}
		})
		unchecked := HaveField("Category", config.CategoryProviderUnchecked)

		It("fails strict validation and says the provider was not checked", func() {
			DeferCleanup(providers.PinForTesting())
			result, err := config.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeFalse())
			var found []config.Diagnostic
			for _, d := range result.Diagnostics {
				if d.Category == config.CategoryProviderUnchecked {
					found = append(found, d)
				}
			}
			Expect(found).To(ConsistOf(And(
				HaveField("Severity", config.SeverityError),
				HaveField("File", ContainSubstring(".yaml")),
				HaveField("Field", "install[0].provider"),
				HaveField("Message", ContainSubstring(`provider "aptt" could not be checked: no provider list is available`)),
			)), "once per provider, and never for a built-in one")
		})

		It("leaves the missing metadata warning to normal validation", func() {
			DeferCleanup(providers.PinForTesting())
			result, err := config.ValidateConfig(context.Background(), settings, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
			Expect(result.Diagnostics).NotTo(ContainElement(unchecked))
			Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring("missing catalog metadata"))))
		})

		It("reports an unknown provider when the list is available", func() {
			result, err := config.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Diagnostics).NotTo(ContainElement(unchecked))
			Expect(result.Diagnostics).To(ContainElement(HaveField("Category", config.CategoryInstallMethodUnknown)))
		})
	})

	It("checks unknown fields through YAML aliases", func() {
		path := filepath.Join(settings.GetConfigDir(), "applications", "aliased.yaml")
		write(path, "name: aliased\ninstall:\n  - &opt\n    provider: curlpipe\n    platforms: [linux]\n    typo: true\n    curlpipe:\n      url: https://example.invalid/install.sh\n  - <<: *opt\n    id: alt\n    platforms: [windows]\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("Field", "install[1].typo"), HaveField("Severity", config.SeverityError))))
	})

	It("rejects malformed YAML in environment overlays", func() {
		dirs := config.EffectiveConfigDirs(settings)
		path := filepath.Join(dirs[1], "applications", "broken.yaml")
		write(path, "name: [\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(HaveField("File", path)))
	})
	It("checks cycles after layered overrides and retains the effective file location", func() {
		dirs := config.EffectiveConfigDirs(settings)
		a := "name: A\ndescription: A\ndepends_on: [B]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [a]\n"
		b := "name: B\ndescription: B\ndepends_on: [A]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [b]\n"
		write(filepath.Join(dirs[0], "applications", "a.yaml"), a)
		write(filepath.Join(dirs[0], "applications", "b.yaml"), b)
		_, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).To(MatchError(ContainSubstring("A -> B -> A")))
		write(filepath.Join(dirs[4], "applications", "b.yaml"), "name: B\ndescription: B\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [b]\n")
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		result, err := config.ValidateConfig(context.Background(), loaded, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})
	It("allows catalog system scope only when the provider supports it", func() {
		for _, provider := range []string{"winget", "apt"} {
			path := filepath.Join(settings.GetUserConfigDir(), "applications", "terminal.yaml")
			write(path, "name: terminal\ndescription: Terminal\ncategory: Tools\ninstall:\n  - provider: "+provider+"\n    scope: system\n    "+provider+":\n      packages: [Microsoft.WindowsTerminal]\n")
			result, err := config.ValidateConfig(context.Background(), settings, true)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(Equal(provider == "winget"), "%v", result.Diagnostics)
			if provider == "apt" {
				Expect(result.Diagnostics).To(ContainElement(HaveField("Message", ContainSubstring("Unsupported scope"))))
			}
		}
	})
	It("only warns about system scope while the provider's metadata is missing", func() {
		DeferCleanup(types.PinCatalogOSForTesting("windows"))
		DeferCleanup(providers.PinForTesting(providers.Provider{Name: "winget", Plugin: "package-manager-winget", Platforms: []string{"windows"}}))
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "terminal.yaml")
		write(path, "name: terminal\ndescription: Terminal\ncategory: Tools\ninstall:\n  - provider: winget\n    scope: system\n    winget:\n      packages: [Microsoft.WindowsTerminal]\n")
		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ContainElement(And(HaveField("Severity", config.SeverityWarning), HaveField("Message", ContainSubstring("devex plugin update package-manager-winget")))))
		Expect(result.Diagnostics).NotTo(ContainElement(HaveField("Message", ContainSubstring("Unsupported scope"))))
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})
	It("reports native dependencies as infos even in strict mode", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name:      "terminal",
			DependsOn: []string{"native-package"},
			Install:   []types.InstallOption{{Provider: "winget", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"Microsoft.WindowsTerminal"}}}},
		}}
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Diagnostics).To(ContainElement(
			And(HaveField("Category", config.CategoryDependencyNative), HaveField("Severity", config.SeverityInfo)),
		))
		Expect(result.Warnings).To(BeZero())
		Expect(result.Infos).To(Equal(1))
	})

	It("rejects a provider no plugin manifest declares, naming it", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{{
			Name:    "terminal",
			Install: []types.InstallOption{{Provider: "undeclaredpm", Platforms: []string{"windows"}, Config: map[string]any{"packages": []string{"terminal"}}}},
		}}
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("Category", config.CategoryInstallMethodUnknown),
			HaveField("Message", ContainSubstring(`unknown provider "undeclaredpm"`)),
		)))
	})

	It("validates every runtime schema in the source config tree strictly", func() {
		source, err := filepath.Abs(filepath.Join("..", "..", "config"))
		Expect(err).NotTo(HaveOccurred())
		result, err := config.ValidateConfigDirs(context.Background(), config.CrossPlatformSettings{HomeDir: settings.HomeDir}, []string{source}, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})

	It("warns about an unknown platform in separate and consolidated files even in strict mode", func() {
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{Distribution: "myhost", DistributionLike: []string{"parent"}}))
		dir := settings.GetUserConfigDir()
		write(filepath.Join(dir, "applications", "tool.yaml"), "name: Tool\ninstall: [{provider: apt, platforms: [ubunut@22.04/amd64, myhost, parent, opensuse, suse], apt: {packages: [tool]}}]\n")
		write(filepath.Join(dir, "terminal.yaml"), "terminal_applications:\n  utilities:\n    - name: Other\n      install: [{provider: apt, platforms: [unknown-distro], apt: {packages: [other]}}]\n")
		result, err := config.ValidateConfig(GinkgoT().Context(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Diagnostics).To(ConsistOf(
			And(HaveField("File", HaveSuffix("tool.yaml")), HaveField("Field", "install[0].platforms[0]"), HaveField("Message", And(ContainSubstring("Tool"), ContainSubstring("ubunut"), ContainSubstring("did you mean ubuntu?")))),
			And(HaveField("File", HaveSuffix("terminal.yaml")), HaveField("Message", And(ContainSubstring("Other"), ContainSubstring("unknown-distro"), Not(ContainSubstring("did you mean"))))),
		))
	})

	It("validates the shipped catalog strictly", func() {
		Expect(config.WriteDefaultConfig(settings.GetConfigDir())).To(Succeed())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), settings.HomeDir)
		Expect(err).NotTo(HaveOccurred())
		result, err := config.ValidateConfig(context.Background(), loaded, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Diagnostics).NotTo(ContainElement(HaveField("Category", config.CategoryDependencyNative)))
		Expect(result.Diagnostics).NotTo(ContainElement(HaveField("Field", ContainSubstring("platforms["))))
	})

	It("accepts scope user and rejects unknown scope values", func() {
		validPath := filepath.Join(settings.GetUserConfigDir(), "applications", "ai-agents", "valid.yaml")
		write(validPath, "name: valid-agent\ndescription: Valid agent\ncategory: AI Coding Agents\ndefault: false\ninstall:\n  - provider: curlpipe\n    platforms: [linux]\n    scope: user\n    self_updating: true\n    curlpipe:\n      url: https://claude.ai/install.sh\n      options:\n        uninstall_command: rm -f \"$HOME/.local/bin/claude\"\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)

		invalidPath := filepath.Join(settings.GetUserConfigDir(), "applications", "ai-agents", "invalid.yaml")
		write(invalidPath, "name: invalid-agent\ndescription: Invalid agent\ncategory: AI Coding Agents\ndefault: false\ninstall:\n  - provider: curlpipe\n    platforms: [linux]\n    scope: root\n    curlpipe:\n      url: https://claude.ai/install.sh\n")
		result, err = config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("File", invalidPath),
			HaveField("Field", "install[0].scope"),
			HaveField("Message", ContainSubstring("Unsupported scope")),
		)))
	})

	It("requires an AppImage URL even with a package identifier", func(ctx SpecContext) {
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "editor.yaml")
		const item = `name: editor
description: Example editor
category: Tools
install:
  - provider: appimage
    platforms: [linux]
    appimage:
      packages: [editor]
`
		write(path, item)
		result, err := config.ValidateConfig(ctx, settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(HaveField("Field", "install[0].appimage.url")))

		write(path, item+"      url: https://example.com/editor.AppImage\n")
		result, err = config.ValidateConfig(ctx, settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
	})

	It("requires curlpipe options to separate Windows and POSIX platforms (#961)", func() {
		winPath := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "win-ps.yaml")
		write(winPath, "name: win-ps\ndescription: Windows PowerShell tool\ncategory: Tools\ndefault: false\ninstall:\n  - provider: curlpipe\n    platforms: [windows]\n    scope: user\n    curlpipe:\n      url: https://mise.run/powershell\n")
		result, err := config.ValidateConfig(context.Background(), settings, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)

		for _, tc := range []struct {
			name string
			body string
			want string
		}{
			{
				name: "unbounded",
				body: "name: unbounded-script\ndescription: Missing platforms\ncategory: Tools\ndefault: false\ninstall:\n  - provider: curlpipe\n    curlpipe:\n      url: https://mise.run/powershell\n",
				want: "must declare platforms",
			},
			{
				name: "mixed",
				body: "name: mixed-script\ndescription: Mixed platforms\ncategory: Tools\ndefault: false\ninstall:\n  - provider: curlpipe\n    platforms: [linux, windows]\n    curlpipe:\n      url: https://mise.run/powershell\n",
				want: "cannot mix windows with POSIX platforms",
			},
		} {
			home := GinkgoT().TempDir()
			s := config.CrossPlatformSettings{HomeDir: home}
			p := filepath.Join(s.GetUserConfigDir(), "applications", "tools", tc.name+".yaml")
			write(p, tc.body)

			res, valErr := config.ValidateConfig(context.Background(), s, true)
			Expect(valErr).NotTo(HaveOccurred())
			Expect(res.Valid).To(BeFalse(), tc.name)
			Expect(res.Diagnostics).To(ContainElement(And(
				HaveField("File", p),
				HaveField("Field", "install[0].platforms"),
				HaveField("Message", ContainSubstring(tc.want)),
			)), tc.name)
		}
	})

	It("breaks ties over a shared package name in planning's catalog order (#1174)", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		local := linuxApp("Local Tool", "apt", "pkgx", "Registry Tool")
		write(filepath.Join(settings.GetUserConfigDir(), "applications", "local-tool.yaml"),
			"name: Local Tool\ndescription: Local\ndepends_on: [Registry Tool]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [pkgx]\n")
		settings.Catalog = &catalog.Result{Source: "registry", Apps: []types.CrossPlatformApp{linuxApp("Registry Tool", "apt", "pkgx", "pkgx")}}
		settings.ApplicationOverrides = []types.CrossPlatformApp{local}
		Expect(types.DependencyAliases(settings.GetAllApps())).To(HaveKeyWithValue("pkgx", "Registry Tool"))

		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).NotTo(ContainElement(HaveField("Category", config.CategoryDependencyCycle)))
	})

	It("emits native-package info when the only app installing the name is on another OS or distribution (#1205)", func() {
		settings.ApplicationOverrides = []types.CrossPlatformApp{
			{
				Name:      "Debian Tool",
				DependsOn: []string{"mac-only-pkg"},
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"debian"},
					DependsOn: []string{"fedora-only-pkg"},
					Config:    map[string]any{"packages": []string{"debian-tool"}},
				}},
			},
			{
				Name: "Mac Provider",
				Install: []types.InstallOption{{
					Provider:  "brew",
					Platforms: []string{"macos"},
					Config:    map[string]any{"packages": []string{"mac-only-pkg"}},
				}},
			},
			{
				Name: "Fedora Provider",
				Install: []types.InstallOption{{
					Provider:  "dnf",
					Platforms: []string{"fedora"},
					Config:    map[string]any{"packages": []string{"fedora-only-pkg"}},
				}},
			},
			{
				Name: "Ubuntu Tool",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"ubuntu"},
					DependsOn: []string{"debian-shared-pkg"},
					Config:    map[string]any{"packages": []string{"ubuntu-tool"}},
				}},
			},
			{
				Name: "Debian Provider",
				Install: []types.InstallOption{{
					Provider:  "apt",
					Platforms: []string{"debian"},
					Config:    map[string]any{"packages": []string{"debian-shared-pkg"}},
				}},
			},
		}

		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Diagnostics).To(ContainElements(
			And(
				HaveField("Category", config.CategoryDependencyNative),
				HaveField("Severity", config.SeverityInfo),
				HaveField("File", "Debian Tool"),
				HaveField("Field", "depends_on[0]"),
				HaveField("Message", ContainSubstring(`"mac-only-pkg"`)),
			),
			And(
				HaveField("Category", config.CategoryDependencyNative),
				HaveField("Severity", config.SeverityInfo),
				HaveField("File", "Debian Tool"),
				HaveField("Field", "install[0].depends_on[0]"),
				HaveField("Message", ContainSubstring(`"fedora-only-pkg"`)),
			),
		))
		Expect(result.Diagnostics).NotTo(ContainElement(And(
			HaveField("Category", config.CategoryDependencyNative),
			HaveField("Message", ContainSubstring(`"debian-shared-pkg"`)),
		)))
	})

	It("rejects removed v1 catalog keys as errors even in local non-strict validation", func() {
		for _, sample := range []struct {
			name  string
			field string
			body  string
		}{
			{"channel", "channel", "name: legacy-channel\ndescription: Legacy\ncategory: Tools\nchannel: stable\ninstall:\n  - provider: apt\n    apt:\n      packages: [jq]\n"},
			{"uninstall_command", "uninstall_command", "name: legacy-uninstall\ndescription: Legacy\ncategory: Tools\nuninstall_command: jq\ninstall:\n  - provider: apt\n    apt:\n      packages: [jq]\n"},
			{"alternatives", "alternatives", "name: legacy-alt\ndescription: Legacy\ncategory: Tools\nalternatives: []\ninstall:\n  - provider: apt\n    apt:\n      packages: [jq]\n"},
			{"linux", "linux", "name: legacy-linux\ndescription: Legacy\ncategory: Tools\nlinux:\n  install_method: apt\ninstall:\n  - provider: apt\n    apt:\n      packages: [jq]\n"},
		} {
			home := GinkgoT().TempDir()
			s := config.CrossPlatformSettings{HomeDir: home}
			appPath := filepath.Join(s.GetUserConfigDir(), "applications", "tools", sample.name+".yaml")
			write(appPath, sample.body)

			result, err := config.ValidateConfig(context.Background(), s, false)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.Valid).To(BeFalse(), "expected %s to fail non-strict validation", sample.name)
			Expect(result.Diagnostics).To(ContainElement(And(
				HaveField("File", appPath),
				HaveField("Field", sample.field),
				HaveField("Severity", config.SeverityError),
			)), "expected %s to be reported as an error", sample.name)
		}
	})

	It("accepts mise tools and npm packages in depends_on and reports unmatched names with the clear message (#1400)", func() {
		catalogApps := []types.CrossPlatformApp{
			{
				Name:      "Shipped Unmatched",
				DependsOn: []string{"shipped-unmatched-dep"},
				Install:   []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"shipped"}}}},
			},
			{
				Name: "Codex CLI",
				Install: []types.InstallOption{
					{
						Provider:  "mise",
						Platforms: []string{"linux"},
						Config: map[string]any{
							"tools": []any{
								map[string]any{"tool": "node", "version": "24", "keep_on_uninstall": true},
								map[string]any{"tool": "codex", "version": "latest"},
							},
						},
					},
					{
						Provider:  "npm",
						Platforms: []string{"linux"},
						Config:    map[string]any{"package": "@openai/codex"},
					},
				},
			},
		}
		probePath := filepath.Join(settings.GetUserConfigDir(), "applications", "probe.yaml")
		write(probePath, "name: Probe Agent\ndescription: Probe\ncategory: AI Coding Agents\ndepends_on:\n  - codex\n  - '@openai/codex'\n  - codex@latest\n  - not-a-package\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [probe]\n")

		result, err := config.ValidateConfigWithCatalog(context.Background(), settings, config.ListedApplications{}, catalogApps, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeTrue(), "%v", result.Diagnostics)
		Expect(result.Diagnostics).To(ConsistOf(
			config.Diagnostic{
				Severity: config.SeverityInfo,
				Category: config.CategoryDependencyNative,
				File:     probePath,
				Field:    "depends_on[2]",
				Message:  `"codex@latest" matches no application, package or tool in the catalog, so DevEx doesn't install it`,
			},
			config.Diagnostic{
				Severity: config.SeverityInfo,
				Category: config.CategoryDependencyNative,
				File:     probePath,
				Field:    "depends_on[3]",
				Message:  `"not-a-package" matches no application, package or tool in the catalog, so DevEx doesn't install it`,
			},
		))
	})

	It("doesn't validate catalog-only apps or report conflicts with them (#1400)", func() {
		option := func(provider, pkg string) []types.InstallOption {
			return []types.InstallOption{{Provider: provider, Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{pkg}}}}
		}
		catalogApps := []types.CrossPlatformApp{
			{Name: "Neovim", Install: option("apt", "neovim")},
			{Name: "Future App", Install: option("not-a-provider", "future")},
		}
		path := filepath.Join(settings.GetUserConfigDir(), "applications", "editor.yaml")
		write(path, "name: My Editor\ndescription: Editor\ncategory: Editors\nconflicts: [Neovim]\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [my-editor]\n")

		result, err := config.ValidateConfigWithCatalog(context.Background(), settings, config.ListedApplications{}, catalogApps, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(BeEmpty())

		// The catalog's Neovim doesn't hide a configured app installing the package.
		settings.ApplicationOverrides = []types.CrossPlatformApp{{Name: "My Neovim", Install: option("apt", "neovim")}}
		result, err = config.ValidateConfigWithCatalog(context.Background(), settings, config.ListedApplications{}, catalogApps, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ConsistOf(HaveField("Category", config.CategoryApplicationConflict)))

		settings.ApplicationOverrides = catalogApps[:1]
		result, err = config.ValidateConfigWithCatalog(context.Background(), settings, config.ListedApplications{}, catalogApps, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(ConsistOf(HaveField("Category", config.CategoryApplicationConflict)))
	})

	It("rejects list-shaped options and non-string packages in config validation (#1333)", func() {
		appPath := filepath.Join(settings.GetUserConfigDir(), "applications", "development", "secret-probe.yaml")
		write(appPath, `name: Secret Probe
description: Probe app
category: Development Tools
default: true
desktop_environments: [all]
verify:
  binary: devex-secret-probe-absent
install:
  - provider: plugin
    platforms: [linux]
    plugin:
      packages: [package-manager-docker@0.1.9, ensure-installed]
      options: ["--add-user"]
`)

		result, err := config.ValidateConfig(context.Background(), settings, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Valid).To(BeFalse())
		Expect(result.Diagnostics).To(ContainElement(And(
			HaveField("File", appPath),
			HaveField("Severity", config.SeverityError),
			HaveField("Message", And(
				ContainSubstring("options must be a map"),
				ContainSubstring("options.flags"),
				ContainSubstring("line 13"),
			)),
		)))
	})
})
