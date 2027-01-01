package config_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Directory application loader", func() {
	var homeDir string

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
	})

	AfterEach(func() {
		log.InitTestLogger()
	})

	It("loads nested applications and applies tier overrides by name", func() {
		defaultDir := devexpaths.ForHome(homeDir).Defaults()
		userDir := filepath.Join(devexpaths.ForHome(homeDir).Config, "config")
		writeConfigFile(filepath.Join(defaultDir, "applications/development/git.yaml"), `
name: git
description: Default Git
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [git]
`)
		writeConfigFile(filepath.Join(defaultDir, "applications/databases/postgresql.yaml"), `
name: postgresql
description: PostgreSQL database
category: Databases
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [postgresql]
`)
		writeConfigFile(filepath.Join(userDir, "applications/development/git.yaml"), `
name: git
description: User Git
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [git-custom]
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		apps := settings.GetAllApps()
		Expect(apps).To(HaveLen(2))
		Expect(apps).To(ContainElement(SatisfyAll(
			HaveField("Name", "git"),
			HaveField("Description", "User Git"),
			WithTransform(func(a types.CrossPlatformApp) string { return a.Install[0].InstallCommand() }, Equal("git-custom")),
		)))
		Expect(apps).To(ContainElement(HaveField("Name", "postgresql")))
	})

	It("loads the shipped tree without warnings", func() {
		configDir := devexpaths.ForHome(homeDir).Defaults()
		for _, name := range []string{"applications", "environments", "system", "desktop"} {
			Expect(os.MkdirAll(configDir, 0750)).To(Succeed())
			Expect(os.CopyFS(filepath.Join(configDir, name), os.DirFS(filepath.Join("../../config", name)))).To(Succeed())
		}
		for _, name := range []string{"dotfiles.yaml", "security.yaml"} {
			data, err := os.ReadFile(filepath.Join("../../config", name))
			Expect(err).NotTo(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(configDir, name), data, 0600)).To(Succeed())
		}
		var output bytes.Buffer
		log.InitDefaultLogger(&output)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		Expect(settings.GetAllApps()).To(ContainElement(HaveField("Name", "Go")))
		Expect(settings.Fonts).To(ContainElement(HaveField("Name", "Fira Code")))
		Expect(settings.DesktopEnvironments.GNOME.Themes).NotTo(BeEmpty())
		result, err := config.ValidateConfigDirs(context.Background(), config.CrossPlatformSettings{HomeDir: homeDir}, []string{configDir}, true)
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Diagnostics).To(BeEmpty())
		Expect(output.String()).NotTo(ContainSubstring("WARN"))
	})

	It("honors all six tiers even when higher tiers use legacy files", func() {
		paths := devexpaths.ForHome(homeDir)
		dirs := []string{
			paths.Defaults(),
			filepath.Join(paths.Defaults(), "environments/test"),
			filepath.Join(paths.Config, "team"),
			filepath.Join(paths.Config, "team/environments/test"),
			filepath.Join(paths.Config, "config"),
			filepath.Join(paths.Config, "config/environments/test"),
		}
		for index, dir := range dirs {
			name := fmt.Sprintf("tier-%d", index)
			if index%2 == 0 {
				writeConfigFile(filepath.Join(dir, "applications/development/git.yaml"), fmt.Sprintf(`
name: git
description: %s
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [git]
`, name))
			} else {
				writeConfigFile(filepath.Join(dir, "terminal.yaml"), fmt.Sprintf(`
terminal_applications:
  development:
    - name: git
      description: %s
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [git]
`, name))
			}
			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(settings.GetAllApps()).To(ConsistOf(SatisfyAll(HaveField("Name", "git"), HaveField("Description", name))))
		}
	})

	It("loads old init preferences without treating the shell name as an application", func() {
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "environment.yaml"), "shell: zsh\neditor: vim\nlanguages: [go]\n")
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Shell).To(BeEmpty())
	})

	It("loads canonical environment applications and preserves their platform configuration", func() {
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "environments/shell/zsh.yaml"), `
name: zsh
description: Z shell
install:
  - provider: apt
    apt:
      packages: [zsh]
`)
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.GetAllApps()).To(ContainElement(SatisfyAll(
			HaveField("Name", "zsh"),
			WithTransform(func(a types.CrossPlatformApp) string { return a.Install[0].InstallCommand() }, Equal("zsh")),
		)))
	})

	It("reports malformed nested application YAML with its path", func() {
		path := filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "applications/development/broken.yaml")
		writeConfigFile(path, "name: [broken")
		_, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(path))
	})

	It("keeps legacy monolithic applications loading with a deprecation warning", func() {
		configDir := devexpaths.ForHome(homeDir).Defaults()
		writeConfigFile(filepath.Join(configDir, "applications.yaml"), `
applications:
  - name: git
    description: Monolithic Git
    category: development
    install:
      - provider: apt
        platforms: [linux]
        apt:
          packages: [git]
`)
		writeConfigFile(filepath.Join(configDir, "terminal.yaml"), `
terminal_applications:
  development:
    - name: docker
      description: Legacy Docker
      category: Development Tools
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [docker.io]
`)
		var output bytes.Buffer
		log.InitDefaultLogger(&output)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.GetAllApps()).To(ConsistOf(
			HaveField("Name", "git"),
			HaveField("Name", "docker"),
		))
		Expect(output.String()).To(ContainSubstring("Deprecated configuration file"))
	})

	It("preserves provider sections for user overrides in consolidated files like terminal.yaml", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		defaultDir := devexpaths.ForHome(homeDir).Defaults()
		userDir := filepath.Join(devexpaths.ForHome(homeDir).Config, "config")
		writeConfigFile(filepath.Join(defaultDir, "applications/development/docker.yaml"), `
name: docker
description: Default Docker
category: Development Tools
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [docker-ce]
`)
		writeConfigFile(filepath.Join(userDir, "terminal.yaml"), `
terminal_applications:
  development:
    - name: docker
      description: User Docker Override
      category: Development Tools
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [docker.io]
            options:
              uninstall_command: docker.io
`)
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		var docker *types.CrossPlatformApp
		for i := range settings.GetAllApps() {
			apps := settings.GetAllApps()
			if apps[i].Name == "docker" {
				docker = &apps[i]
				break
			}
		}
		Expect(docker).NotTo(BeNil())
		Expect(docker.Install).To(HaveLen(1))
		Expect(docker.Install[0].Packages()).To(Equal([]string{"docker.io"}))
		Expect(docker.Install[0].UninstallCommand()).To(Equal("docker.io"))
		Expect(settings.Terminal.Development).To(HaveLen(1))
		Expect(settings.Terminal.Development[0].Install[0].Packages()).To(Equal([]string{"docker.io"}))
	})

	It("loads consolidated application groups supplied through a root YAML merge key", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "terminal.yaml"), `
base: &base
  terminal_applications:
    development:
      - name: htop
        description: Process viewer
        category: System Monitoring
        install:
          - provider: apt
            platforms: [linux]
            apt:
              packages: [htop]
<<: *base
`)
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Terminal.Development).To(HaveLen(1))
		Expect(settings.Terminal.Development[0].Name).To(Equal("htop"))
	})

	It("keeps an earlier consolidated group when a later file in the same tier declares it empty", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		userDir := filepath.Join(devexpaths.ForHome(homeDir).Config, "config")
		writeConfigFile(filepath.Join(userDir, "terminal.yaml"), `
terminal_applications:
  development:
    - name: htop
      description: Process viewer
      category: System Monitoring
      install:
        - provider: apt
          platforms: [linux]
          apt:
            packages: [htop]
`)
		writeConfigFile(filepath.Join(userDir, "desktop.yaml"), `
terminal_applications: {}
`)
		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Terminal.Development).To(HaveLen(1))
		Expect(settings.Terminal.Development[0].Name).To(Equal("htop"))
	})
})

func writeConfigFile(path, content string) {
	Expect(os.MkdirAll(filepath.Dir(path), 0750)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0600)).To(Succeed())
}

var _ = Describe("Plugin settings across configuration tiers", func() {
	It("keeps every plugin's block when a higher tier configures one of them", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "plugins.yaml"), `
plugins:
  package-manager-mise:
    enabled: false
  package-manager-brew:
    tap: homebrew/core
`)
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
plugins:
  package-manager-brew:
    cask: true
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		// The lower tier's disable survives, and inside the one plugin both
		// tiers configure, the higher tier adds to what the lower one set.
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{"enabled": false}))
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-brew", map[string]any{
			"tap":  "homebrew/core",
			"cask": true,
		}))
	})

	It("keeps dotted and uppercase setting keys as written", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
plugins:
  Package-Manager-Mise:
    settings:
      "python.compile": true
      "python.bad key!": 1
      Experimental: true
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{
			"settings": map[string]any{
				"python.compile":  true,
				"python.bad key!": 1,
				"Experimental":    true,
			},
		}))
	})

	It("keeps unquoted non-string keys as written", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
base: &base
  0x20: from-base
plugins:
  package-manager-mise:
    settings:
      <<: *base
      1000000.5: a
      0x10: hex
      2024-01-01: date
      &k 1: *k
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{
			"settings": map[string]any{
				"0x20":       "from-base",
				"1000000.5":  "a",
				"0x10":       "hex",
				"2024-01-01": "date",
				"1":          1,
			},
		}))
	})

	It("lets a blank value or an empty mapping in a higher tier keep the lower tier's setting", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Defaults(), "plugins.yaml"), `
plugins:
  package-manager-mise:
    enabled: false
    settings:
      jobs: 4
`)
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
plugins:
  package-manager-mise:
    enabled:
    settings: {}
    write_targets:
      1: one
    nested:
      - [{2: two}]
      - {options: {3: three, keep: null}}
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{
			"enabled":       false,
			"settings":      map[string]any{"jobs": 4},
			"write_targets": map[string]any{"1": "one"},
			"nested": []any{
				[]any{map[string]any{"2": "two"}},
				map[string]any{"options": map[string]any{"3": "three", "keep": nil}},
			},
		}))
	})

	It("lets the first of several merged mappings supply plugins, as YAML does", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
first: &first
  plugins:
    package-manager-mise:
      jobs: 1
second: &second
  plugins:
    package-manager-mise:
      jobs: 2
<<: [*first, *second]
`)

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{"jobs": 1}))
	})

	It("reads the plugins key when another spelling of it is also present", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
Plugins:
  package-manager-mise:
    jobs: 1
plugins:
  package-manager-mise:
    jobs: 2
`)

		for range 5 {
			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
			Expect(err).NotTo(HaveOccurred())
			Expect(settings.Plugins).To(HaveKeyWithValue("package-manager-mise", map[string]any{"jobs": 2}))
		}
	})

	It("rejects a plugin block that is not a mapping", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		writeConfigFile(filepath.Join(devexpaths.ForHome(homeDir).Config, "config", "plugins.yaml"), `
plugins:
  package-manager-mise: true
`)

		_, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).To(MatchError(ContainSubstring("plugins.package-manager-mise must be a mapping")))
	})
})

var _ = Describe("Shipped APT catalog debconf preseeds", func() {
	It("disables vendor postinst repo management for VS Code and every APT app with DevEx-managed sources", func() {
		homeDir := GinkgoT().TempDir()
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
		GinkgoT().Setenv("DEVEX_ENV", "test")
		Expect(config.WriteDefaultConfig(devexpaths.ForHome(homeDir).Defaults())).To(Succeed())

		settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		foundVSCode := false
		for _, app := range settings.GetAllApps() {
			for _, opt := range app.Install {
				if opt.Provider != "apt" || !opt.HasProviderSources() {
					continue
				}
				rawDebconf, ok := opt.Config["debconf"]
				if !ok {
					continue
				}
				lines, ok := rawDebconf.([]any)
				Expect(ok).To(BeTrue(), "app %s debconf should be a list", app.Name)
				for _, entry := range lines {
					line, _ := entry.(string)
					if strings.Contains(line, "-repo boolean") {
						Expect(strings.HasSuffix(strings.TrimSpace(line), "false")).To(BeTrue(),
							"app %s manages its APT source via DevEx and must disable postinst repo creation: %q", app.Name, line)
					}
					if app.Name == "Visual Studio Code" && line == "code code/add-microsoft-repo boolean false" {
						foundVSCode = true
					}
				}
			}
		}
		Expect(foundVSCode).To(BeTrue(), "expected Visual Studio Code to preseed code/add-microsoft-repo=false")
	})
})
