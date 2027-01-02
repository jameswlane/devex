package types_test

import (
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

var _ = Describe("Catalog v2 InstallOption", func() {
	It("inherits status commands and binary independently and ignores case in channel keys", func() {
		var app types.CrossPlatformApp
		Expect(yaml.Unmarshal([]byte(`name: editor
verify: {binary: editor, status_commands: {APT: editor-cli, DEFAULT: edit}}
install:
  - provider: apt
    verify: {binary: /opt/editor}
  - provider: brew
    verify: {status_commands: {BrEw: brew-editor}}
  - provider: dnf
`), &app)).To(Succeed())
		Expect(app.ValidateDefinition()).To(Succeed())
		data, err := yaml.Marshal(app)
		Expect(err).NotTo(HaveOccurred())
		var restored types.CrossPlatformApp
		Expect(yaml.Unmarshal(data, &restored)).To(Succeed())
		for i, command := range []string{"editor-cli", "brew-editor", "edit"} {
			opt := restored.ResolvedOption(restored.Install[i])
			Expect(opt.StatusCommand()).To(Equal(command))
			Expect(opt.InstalledBinary()).To(Equal([]string{"/opt/editor", "editor", "editor"}[i]))
		}
	})

	It("rejects ambiguous and unknown status channels on an option", func() {
		app := types.CrossPlatformApp{Name: "tool", Install: []types.InstallOption{{Provider: "apt"}}}
		app.Install[0].Verify.StatusCommands = map[string]string{"apt": "tool", "APT": "other"}
		Expect(app.ValidateDefinition()).To(MatchError(ContainSubstring("duplicate channel")))
		app.Install[0].Verify.StatusCommands = map[string]string{"apt-old": "tool"}
		Expect(app.ValidateDefinition()).To(MatchError(ContainSubstring("unknown channel")))
	})

	DescribeTable("rejects Visual Studio installer overrides", func(option string) {
		var opt types.InstallOption
		data := "provider: winget\nscope: system\nwinget:\n  packages: [Microsoft.VisualStudio.Community]\n  visual_studio: {components: [android]}\n  options: {" + option + "}"
		Expect(yaml.Unmarshal([]byte(data), &opt)).To(MatchError(And(ContainSubstring("visual_studio"), ContainSubstring("scope: system"))))
	}, Entry("empty flags", "flags: []"), Entry("machine flags", "flags: [--scope=machine]"), Entry("custom uninstall", "uninstall_command: custom"))
	It("treats an empty visual_studio key as an ordinary winget entry, as the plugin does", func() {
		var opt types.InstallOption
		Expect(yaml.Unmarshal([]byte("provider: winget\nwinget:\n  packages: [Git.Git]\n  visual_studio:\n  options: {flags: [--scope=machine]}"), &opt)).To(Succeed())
		Expect(opt.IsVisualStudio()).To(BeFalse())
	})
	Describe("selection specificity", func() {
		It("ranks exact distro > nearest ID_LIKE parent > OS-only/empty, breaking ties by list order", func() {
			app := types.CrossPlatformApp{
				Name: "demo",
				Install: []types.InstallOption{
					{ID: "any", Provider: "mise"},
					{ID: "linux-only", Provider: "snap", Platforms: []string{"linux"}},
					{ID: "debian-parent", Provider: "apt", Platforms: []string{"debian"}},
					{ID: "ubuntu-parent", Provider: "apt", Platforms: []string{"ubuntu"}},
					{ID: "mint-exact", Provider: "apt", Platforms: []string{"linuxmint"}},
				},
			}

			// Exact distro wins over ID_LIKE parents and OS-only.
			opt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.OptionID()).To(Equal("mint-exact"))

			// Nearest ID_LIKE parent ("ubuntu" at index 0) beats farther parent ("debian" at index 1).
			opt, ok = app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: "pop", DistributionLike: []string{"ubuntu", "debian"}, Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.OptionID()).To(Equal("ubuntu-parent"))

			// OS-only and empty platforms tie at rank 1000, so list order picks "any" before "linux-only".
			opt, ok = app.SelectedOptionForPlatform("linux", platform.DetectionResult{
				OS: "linux", Distribution: "gentoo", Architecture: "amd64",
			})
			Expect(ok).To(BeTrue())
			Expect(opt.OptionID()).To(Equal("any"))
		})

		It("reports unsupported when no option matches the host platform", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogArchForTesting("amd64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64",
			}))

			app := types.CrossPlatformApp{
				Name: "debian-only",
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"debian", "ubuntu"}},
				},
			}
			Expect(app.IsSupported()).To(BeFalse())
			Expect(app.SelectedOption().Provider).To(BeEmpty())
		})

		It("requires an explicit channel selection to match the host platform", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogArchForTesting("amd64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "24.04", Architecture: "amd64",
			}))

			app := types.CrossPlatformApp{
				Name: "tool",
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"debian", "ubuntu"}},
					{Provider: "dnf", Platforms: []string{"fedora"}},
				},
			}
			_, err := app.WithChannel("dnf")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`channel "dnf" is not available on linux`))
		})
	})

	Describe("YAML decoding and marshaling", func() {
		It("decodes the provider-named section and round-trips cleanly", func() {
			raw := `name: ripgrep
description: Fast search
category: Development
install:
  - provider: apt
    platforms: [debian, ubuntu]
    official: true
    apt:
      packages: [ripgrep]
      options:
        uninstall_command: ripgrep
`
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal([]byte(raw), &app)).To(Succeed())
			Expect(app.Install).To(HaveLen(1))
			opt := app.Install[0]
			Expect(opt.Provider).To(Equal("apt"))
			Expect(opt.OptionID()).To(Equal("apt"))
			Expect(opt.Official).To(BeTrue())
			Expect(opt.Packages()).To(Equal([]string{"ripgrep"}))
			Expect(opt.UninstallCommand()).To(Equal("ripgrep"))

			marshaled, err := yaml.Marshal(app)
			Expect(err).NotTo(HaveOccurred())
			var roundTrip types.CrossPlatformApp
			Expect(yaml.Unmarshal(marshaled, &roundTrip)).To(Succeed())
			Expect(roundTrip.Install[0].Packages()).To(Equal([]string{"ripgrep"}))
			Expect(roundTrip.Install[0].UninstallCommand()).To(Equal("ripgrep"))
		})

		It("accepts an install option with no provider section", func() {
			raw := `name: hook-app
install:
  - provider: curlpipe
    platforms: [linux]
    hooks:
      post_install:
        - shell: echo hi
`
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal([]byte(raw), &app)).To(Succeed())
			Expect(app.Install).To(HaveLen(1))
			Expect(app.Install[0].IsHookDrivenCurlpipe()).To(BeTrue())
		})

		It("rejects a provider section named after a different provider", func() {
			raw := `name: mismatched
install:
  - provider: apt
    brew:
      packages: [ripgrep]
`
			var app types.CrossPlatformApp
			err := yaml.Unmarshal([]byte(raw), &app)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`unknown field "brew"`))
		})

		It("rejects unknown fields in an install option", func() {
			raw := `name: bad
install:
  - provider: apt
    install_method: apt
    apt:
      packages: [ripgrep]
`
			var app types.CrossPlatformApp
			err := yaml.Unmarshal([]byte(raw), &app)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`unknown field "install_method"`))
		})

		DescribeTable("rejects invalid options and packages shapes with line numbers",
			func(raw string, wantSubstrings ...string) {
				var app types.CrossPlatformApp
				err := yaml.Unmarshal([]byte(raw), &app)
				Expect(err).To(HaveOccurred())
				for _, want := range wantSubstrings {
					Expect(err.Error()).To(ContainSubstring(want))
				}
			},
			Entry("options as a list names options.flags", `name: probe
install:
  - provider: plugin
    platforms: [linux]
    plugin:
      packages: [package-manager-docker, ensure-installed]
      options: ["--add-user"]
`, "options must be a map", "options.flags", "line 7"),
			Entry("options as a scalar names options.flags", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options: --yes
`, "options must be a map", "options.flags", "line 6"),
			Entry("options.flags as a string", `name: probe
install:
  - provider: snap
    snap:
      packages: [code]
      options:
        flags: --classic
`, "options.flags must be a list of strings", "line 7"),
			Entry("options.flags containing a non-string", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options:
        flags: [--yes, 1]
`, "options.flags", "quote", "line 7"),
			Entry("options.cleanup_files as a string", `name: probe
install:
  - provider: curlpipe
    curlpipe:
      url: https://example.invalid/install.sh
      options:
        cleanup_files: /tmp/foo
`, "options.cleanup_files must be a list of strings", "line 7"),
			Entry("options.cleanup_files containing a non-string", `name: probe
install:
  - provider: curlpipe
    curlpipe:
      url: https://example.invalid/install.sh
      options:
        cleanup_files: [/tmp/foo, true]
`, "options.cleanup_files", "quote", "line 7"),
			Entry("options.command as a list", `name: probe
install:
  - provider: script
    script:
      options:
        command: [echo, hi]
`, "options.command must be a string", "line 6"),
			Entry("options.uninstall_command as an int", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options:
        uninstall_command: 123
`, "options.uninstall_command must be a string", "line 7"),
			Entry("options.version as a number", `name: probe
install:
  - provider: curlpipe
    curlpipe:
      installed_binary: probe
      options:
        version: 1.0
`, "options.version must be a string", "line 7"),
			Entry("options.version on a provider whose manager picks the version", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options:
        version: "1.0"
`, `unknown key "version"`, "line 7"),
			Entry("options.upgrade_command as a list", `name: probe
install:
  - provider: plugin
    plugin:
      packages: [package-manager-docker, ensure-installed]
      options:
        upgrade_command: [package-manager-dnf, upgrade]
`, "options.upgrade_command must be a string", "line 7"),
			Entry("options.upgrade_command on a provider that upgrades itself", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options:
        upgrade_command: apt-get install git
`, `unknown key "upgrade_command"`, "line 7"),
			Entry("unknown key inside options", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options:
        flag: [--x]
`, `unknown key "flag"`, "line 7"),
			Entry("installed_ids on a provider other than winget", `name: probe
install:
  - provider: brew
    brew:
      packages: [git]
      installed_ids: [git-other]
`, "installed_ids is only for provider winget", "line 6"),
			Entry("installed_ids as a scalar string", `name: probe
install:
  - provider: winget
    winget:
      packages: [Google.Chrome]
      installed_ids: Google.Chrome.EXE
`, "installed_ids must be a list of strings", "line 6"),
			Entry("installed_ids for several packages", `name: probe
install:
  - provider: winget
    winget:
      installed_ids: [Example.Other]
      packages: [Example.One, Example.Two]
`, "installed_ids needs exactly one entry in packages", "line 5"),
			Entry("installed_ids without packages", `name: probe
install:
  - provider: winget
    winget:
      installed_ids: [Example.Other]
`, "installed_ids needs exactly one entry in packages", "line 5"),
			Entry("packages containing a float", `name: probe
install:
  - provider: apt
    apt:
      packages: [git, 3.12]
`, "packages", "quote", "3.12", "line 5"),
			Entry("packages as a scalar string", `name: probe
install:
  - provider: apt
    apt:
      packages: git
`, "packages must be a list of strings", "line 5"),
			Entry("bad options via YAML alias", `name: probe
install:
  - provider: apt
    apt:
      packages: [git]
      options: &bad_opts [--yes]
  - provider: dnf
    platforms: [fedora]
    dnf:
      packages: [git]
      options: *bad_opts
`, "options must be a map", "options.flags"),
			Entry("bad options via YAML merge key", `name: probe
install:
  - provider: apt
    apt:
      <<: &merged
        packages: [git, 3.12]
`, "packages", "quote", "3.12"),
		)

		It("accepts options.version before any provider's policy is known, as on the first run", func() {
			DeferCleanup(providers.PinForTesting())
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal([]byte(`name: probe
install:
  - provider: curlpipe
    curlpipe:
      installed_binary: probe
      options:
        version: "1.0"
`), &app)).To(Succeed())
			Expect(app.Install[0].HookVersion()).To(Equal("1.0"))
		})

		It("accepts null options and valid aliases/merge keys", func() {
			raw := `name: probe
install:
  - provider: apt
    platforms: [debian]
    apt: &apt_cfg
      packages: [git, "3.12"]
      options:
        flags: [--no-install-recommends]
        uninstall_command: git
  - provider: apt
    id: apt-ubuntu
    platforms: [ubuntu]
    apt:
      <<: *apt_cfg
  - provider: brew
    platforms: [macos]
    brew:
      packages: [git]
      options: null
`
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal([]byte(raw), &app)).To(Succeed())
			Expect(app.Install).To(HaveLen(3))
			Expect(app.Install[0].Packages()).To(Equal([]string{"git", "3.12"}))
			Expect(app.Install[1].Flags()).To(Equal([]string{"--no-install-recommends"}))
		})
	})

	Describe("option id defaulting and uniqueness validation", func() {
		It("defaults id to provider and rejects duplicate ids on overlapping platforms", func() {
			app := types.CrossPlatformApp{
				Name: "btop",
				Install: []types.InstallOption{
					{Provider: "dnf", Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"btop"}}},
					{Provider: "dnf", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"btop"}}},
				},
			}
			Expect(app.Install[0].OptionID()).To(Equal("dnf"))
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`duplicate install option id "dnf"`))
		})

		It("allows distinct ids for overlapping platform options of the same provider", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
				OS: "linux", Distribution: "fedora", Version: "44", Architecture: "amd64",
			}))
			app := types.CrossPlatformApp{
				Name: "btop",
				Install: []types.InstallOption{
					{Provider: "dnf", Platforms: []string{"fedora"}, Config: map[string]any{"packages": []string{"btop"}}},
					{ID: "dnf-rhel", Provider: "dnf", Platforms: []string{"rhel"}, Config: map[string]any{"packages": []string{"btop"}}},
				},
			}
			Expect(app.Validate()).To(Succeed())
		})

		It("allows shared implicit ids when options are disjoint by OS or architecture", func() {
			DeferCleanup(types.PinCatalogOSForTesting("linux"))
			DeferCleanup(types.PinCatalogArchForTesting("amd64"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu", Version: "24.04"}))
			app := types.CrossPlatformApp{
				Name: "tool",
				Install: []types.InstallOption{
					{Provider: "curlpipe", Platforms: []string{"linux/amd64"}, Config: map[string]any{"url": "https://example.invalid/amd64.tar.gz"}},
					{Provider: "curlpipe", Platforms: []string{"linux/arm64"}, Config: map[string]any{"url": "https://example.invalid/arm64.tar.gz"}},
					{Provider: "curlpipe", Platforms: []string{"macos"}, Config: map[string]any{"url": "https://example.invalid/macos.sh"}},
				},
			}
			Expect(app.Validate()).To(Succeed())
		})

		It("shares one channel id between per-distribution variants and resolves each host to its most specific one", func() {
			app := types.CrossPlatformApp{
				Name: "Docker",
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"ubuntu"}, Config: map[string]any{"packages": []string{"docker-ubuntu"}}},
					{Provider: "apt", Platforms: []string{"debian"}, Config: map[string]any{"packages": []string{"docker-debian"}}},
				},
			}
			for _, host := range []struct {
				distro string
				like   []string
				pkg    string
			}{
				{"ubuntu", []string{"debian"}, "docker-ubuntu"},
				{"linuxmint", []string{"ubuntu", "debian"}, "docker-ubuntu"},
				{"debian", nil, "docker-debian"},
				{"kali", []string{"debian"}, "docker-debian"},
			} {
				restoreOS := types.PinCatalogOSForTesting("linux")
				restorePlatform := types.PinCatalogPlatformForTesting(platform.DetectionResult{
					OS: "linux", Distribution: host.distro, DistributionLike: host.like, Architecture: "amd64",
				})
				Expect(app.Validate()).To(Succeed(), host.distro)
				Expect(app.Channels()).To(Equal([]types.ChannelInfo{
					{Name: "apt", InstallMethod: "apt", Default: true, Available: true},
				}), host.distro)
				selected, err := app.WithChannel("apt")
				Expect(err).NotTo(HaveOccurred(), host.distro)
				Expect(selected.SelectedOption().Packages()).To(Equal([]string{host.pkg}), host.distro)
				restorePlatform()
				restoreOS()
			}
		})

		DescribeTable("still rejects a shared id when one entry can shadow the other on a host",
			func(first, second string) {
				app := types.CrossPlatformApp{
					Name: "tool",
					Install: []types.InstallOption{
						{Provider: "apt", Platforms: []string{first}, Config: map[string]any{"packages": []string{"a"}}},
						{Provider: "apt", Platforms: []string{second}, Config: map[string]any{"packages": []string{"b"}}},
					},
				}
				err := app.Validate()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(`duplicate install option id "apt"`))
			},
			Entry("a distribution and the whole OS family", "ubuntu", "linux"),
			Entry("two versions of one distribution", "ubuntu@<24", "ubuntu@>=24"),
			Entry("macos and darwin", "macos", "darwin"),
		)

		It("rejects per-distribution variants sharing an id when only one is official", func() {
			app := types.CrossPlatformApp{
				Name: "tool",
				Install: []types.InstallOption{
					{Provider: "apt", Platforms: []string{"debian"}, Official: true, Config: map[string]any{"packages": []string{"a"}}},
					{Provider: "apt", Platforms: []string{"ubuntu"}, Config: map[string]any{"packages": []string{"b"}}},
				},
			}
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`duplicate install option id "apt"`))
		})

		It("allows the same channel id across disjoint OS families even with different providers", func() {
			DeferCleanup(types.PinCatalogOSForTesting("windows"))
			DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "windows", Architecture: "amd64"}))
			app := types.CrossPlatformApp{
				Name: "mise",
				Install: []types.InstallOption{
					{ID: "curlpipe", Provider: "plugin", Platforms: []string{"linux", "macos"}, Config: map[string]any{"packages": []string{"package-manager-mise", "ensure-installed"}}},
					{Provider: "curlpipe", Platforms: []string{"windows"}, Scope: "user", Config: map[string]any{"url": "https://mise.run/powershell"}},
				},
			}
			Expect(app.Validate()).To(Succeed())
		})

		It("rejects the reserved id 'official'", func() {
			app := types.CrossPlatformApp{
				Name: "tool",
				Install: []types.InstallOption{
					{ID: "official", Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"tool"}}},
				},
			}
			err := app.Validate()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring(`reserved`))
		})
	})

	Describe("hoisting and override precedence", func() {
		It("unions depends_on and replaces non-merged fields when set on the option", func() {
			app := types.CrossPlatformApp{
				Name:                 "editor",
				DependsOn:            []string{"curl", "git"},
				Verify:               types.Verify{Binary: "editor"},
				Hooks:                types.Hooks{PostInstall: []types.InstallCommand{{Shell: "echo app"}}},
				SystemRequirements:   types.SystemRequirements{MinMemoryMB: 1024},
				ConfigFiles:          []types.ConfigFile{{Source: "app.conf", Destination: "~/.editor"}},
				Themes:               []types.Theme{{Name: "dark"}},
				SandboxPrerequisites: []string{"bubblewrap"},
				Install: []types.InstallOption{
					{
						ID:        "default",
						Provider:  "apt",
						Platforms: []string{"debian"},
						DependsOn: []string{"git", "gnupg"},
						Config:    map[string]any{"packages": []string{"editor"}},
					},
					{
						ID:                   "override",
						Provider:             "curlpipe",
						Platforms:            []string{"fedora"},
						DependsOn:            []string{"tar"},
						Verify:               types.Verify{Binary: "/opt/editor/bin/editor"},
						Hooks:                types.Hooks{PreInstall: []types.InstallCommand{{Shell: "echo opt"}}},
						SystemRequirements:   types.SystemRequirements{MinMemoryMB: 2048},
						ConfigFiles:          []types.ConfigFile{{Source: "opt.conf", Destination: "~/.editor-opt"}},
						Themes:               []types.Theme{{Name: "light"}},
						SandboxPrerequisites: []string{"socat"},
						Config:               map[string]any{"url": "https://example.invalid/editor.tar.gz"},
					},
				},
			}

			defOpt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "debian", Architecture: "amd64"})
			Expect(ok).To(BeTrue())
			Expect(defOpt.DependsOn).To(Equal([]string{"curl", "git", "gnupg"}))
			Expect(defOpt.Verify.Binary).To(Equal("editor"))
			Expect(defOpt.Hooks.PostInstall).To(Equal([]types.InstallCommand{{Shell: "echo app"}}))
			Expect(defOpt.SystemRequirements.MinMemoryMB).To(Equal(1024))
			Expect(defOpt.ConfigFiles).To(Equal([]types.ConfigFile{{Source: "app.conf", Destination: "~/.editor"}}))
			Expect(defOpt.Themes).To(Equal([]types.Theme{{Name: "dark"}}))
			Expect(defOpt.SandboxPrerequisites).To(Equal([]string{"bubblewrap"}))

			ovOpt, ok := app.SelectedOptionForPlatform("linux", platform.DetectionResult{OS: "linux", Distribution: "fedora", Architecture: "amd64"})
			Expect(ok).To(BeTrue())
			Expect(ovOpt.DependsOn).To(Equal([]string{"curl", "git", "tar"}))
			Expect(ovOpt.Verify.Binary).To(Equal("/opt/editor/bin/editor"))
			Expect(ovOpt.Hooks.PreInstall).To(Equal([]types.InstallCommand{{Shell: "echo opt"}}))
			Expect(ovOpt.Hooks.PostInstall).To(BeEmpty()) // replaced without merging
			Expect(ovOpt.SystemRequirements.MinMemoryMB).To(Equal(2048))
			Expect(ovOpt.ConfigFiles).To(Equal([]types.ConfigFile{{Source: "opt.conf", Destination: "~/.editor-opt"}}))
			Expect(ovOpt.Themes).To(Equal([]types.Theme{{Name: "light"}}))
			Expect(ovOpt.SandboxPrerequisites).To(Equal([]string{"socat"}))
		})
	})

	Describe("typed accessors", func() {
		It("reads all provider-section fields cleanly without mutating config", func() {
			raw := `name: sample
install:
  - provider: curlpipe
    curlpipe:
      packages: [sample]
      sources:
        - name: sample
          uri: https://example.invalid
          suites: [stable]
          components: [main]
      url: https://example.invalid/sample.tar.gz
      installed_binary: sample
      options:
        flags: [--user]
        uninstall_command: sample-rm
        cleanup_files: [/tmp/sample.tar.gz]
        install_dir_file: ~/.sample/dir
`
			var app types.CrossPlatformApp
			Expect(yaml.Unmarshal([]byte(raw), &app)).To(Succeed())
			opt := app.Install[0]
			Expect(opt.Packages()).To(Equal([]string{"sample"}))
			Expect(opt.Flags()).To(Equal([]string{"--user"}))
			Expect(opt.UninstallCommand()).To(Equal("sample-rm"))
			Expect(opt.DownloadURL()).To(Equal("https://example.invalid/sample.tar.gz"))
			Expect(opt.InstalledBinary()).To(Equal("sample"))
			Expect(opt.CleanupFiles()).To(Equal([]string{"/tmp/sample.tar.gz"}))
			Expect(opt.InstallDirFile()).To(Equal("~/.sample/dir"))
			Expect(opt.HasProviderSources()).To(BeTrue())
		})
	})

	Describe("ParsePlatformSpec validation", func() {
		It("rejects invalid target tokens, unknown architectures, and versions on macOS or Windows", func() {
			for _, bad := range []string{
				"linux with spaces",
				"-ubuntu",
				"ubuntu!/amd64",
				"linux/mips64",
				"linux/riscv64",
				"macos@>=14",
				"darwin@14.0/arm64",
				"windows@>=11",
			} {
				_, err := types.ParsePlatformSpec(bad)
				Expect(err).To(HaveOccurred(), "expected %q to be rejected", bad)
			}

			for _, good := range []string{
				"linux",
				"ubuntu@>=22.04/amd64",
				"debian@>=12/x86_64",
				"fedora/aarch64",
				"linux/386",
				"linux/arm",
				"macos/arm64",
				"darwin/amd64",
				"windows/amd64",
				"pop_os",
				"linux:glibc",
				"linux/amd64:glibc",
				"alpine/arm64:musl",
				"ubuntu@>=22.04/amd64:GLIBC",
			} {
				_, err := types.ParsePlatformSpec(good)
				Expect(err).NotTo(HaveOccurred(), "expected %q to be accepted", good)
			}
		})

		It("parses a libc constraint and rejects unknown or non-Linux ones", func() {
			spec, err := types.ParsePlatformSpec("debian@>=12/x86_64:glibc")
			Expect(err).NotTo(HaveOccurred())
			Expect(spec).To(Equal(types.PlatformSpec{Target: "debian", Version: ">=12", Arch: "amd64", Libc: "glibc"}))

			for _, bad := range []string{"linux:uclibc", "linux:", "macos:glibc", "windows/amd64:musl", "linux:glibc:musl"} {
				_, err := types.ParsePlatformSpec(bad)
				Expect(err).To(HaveOccurred(), "expected %q to be rejected", bad)
			}
		})
	})

	Describe("libc platform matching", func() {
		glibcOnly := types.InstallOption{Provider: "npm", Platforms: []string{"linux/amd64:glibc", "macos"}}
		host := func(libc string) platform.DetectionResult {
			return platform.DetectionResult{OS: "linux", Distribution: "alpine", Architecture: "amd64", Libc: libc}
		}

		It("skips a glibc-only option on a musl host", func() {
			Expect(glibcOnly.MatchesHost("linux", host("musl"))).To(BeFalse())
		})

		It("matches a glibc-only option on a glibc host", func() {
			Expect(glibcOnly.MatchesHost("linux", host("glibc"))).To(BeTrue())
		})

		It("matches when the host libc is unknown", func() {
			Expect(glibcOnly.MatchesHost("linux", host(""))).To(BeTrue())
		})
	})

	Describe("parent distribution version matching", func() {
		DescribeTable("compares ID_LIKE constraints with the parent release",
			func(detected platform.DetectionResult, spec string, want bool) {
				opt := types.InstallOption{Provider: "apt", Platforms: []string{spec}}
				Expect(opt.MatchesHost("linux", detected)).To(Equal(want))
			},
			Entry("LMDE 7 matches debian@>=10",
				platform.DetectionResult{OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"debian"}, Version: "7", DebianRelease: "13", Architecture: "amd64"},
				"debian@>=10", true,
			),
			Entry("Linux Mint 22.3 matches ubuntu@>=24.04",
				platform.DetectionResult{OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Version: "22.3", UbuntuRelease: "24.04", Architecture: "amd64"},
				"ubuntu@>=24.04", true,
			),
			Entry("Linux Mint 22.3 does not match debian@>=13",
				platform.DetectionResult{OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Version: "22.3", UbuntuRelease: "24.04", Architecture: "amd64"},
				"debian@>=13", false,
			),
			Entry("Ubuntu 22.04 does not match debian@>=13",
				platform.DetectionResult{OS: "linux", Distribution: "ubuntu", DistributionLike: []string{"debian"}, Version: "22.04", UbuntuRelease: "22.04", Architecture: "amd64"},
				"debian@>=13", false,
			),
			Entry("Pop!_OS 24.04 matches ubuntu@>=24.04",
				platform.DetectionResult{OS: "linux", Distribution: "pop", DistributionLike: []string{"ubuntu", "debian"}, Version: "24.04", Architecture: "amd64"},
				"ubuntu@>=24.04", true,
			),
			Entry("Rocky 9.9 matches rhel@>=9",
				platform.DetectionResult{OS: "linux", Distribution: "rocky", DistributionLike: []string{"rhel", "centos", "fedora"}, Version: "9.9", Architecture: "amd64"},
				"rhel@>=9", true,
			),
			Entry("Rocky 9.9 does not match fedora@<45",
				platform.DetectionResult{OS: "linux", Distribution: "rocky", DistributionLike: []string{"rhel", "centos", "fedora"}, Version: "9.9", Architecture: "amd64"},
				"fedora@<45", false,
			),
			Entry("Amazon Linux 2023 does not match fedora@>=41",
				platform.DetectionResult{OS: "linux", Distribution: "amzn", DistributionLike: []string{"fedora"}, Version: "2023", Architecture: "amd64"},
				"fedora@>=41", false,
			),
			Entry("Amazon Linux AMI 2018.03 does not match rhel@>=9",
				platform.DetectionResult{OS: "linux", Distribution: "amzn", DistributionLike: []string{"rhel", "fedora"}, Version: "2018.03", Architecture: "amd64"},
				"rhel@>=9", false,
			),
			Entry("Nobara 43 matches fedora@>=41",
				platform.DetectionResult{OS: "linux", Distribution: "nobara", DistributionLike: []string{"fedora"}, Version: "43", Architecture: "amd64"},
				"fedora@>=41", true,
			),
			Entry("Kali 2026.4 matches debian@>=10",
				platform.DetectionResult{OS: "linux", Distribution: "kali", DistributionLike: []string{"debian"}, Version: "2026.4", Architecture: "amd64"},
				"debian@>=10", true,
			),
			Entry("Linux Mint 22.3 matches plain debian",
				platform.DetectionResult{OS: "linux", Distribution: "linuxmint", DistributionLike: []string{"ubuntu", "debian"}, Version: "22.3", UbuntuRelease: "24.04", Architecture: "amd64"},
				"debian", true,
			),
		)
	})
})
