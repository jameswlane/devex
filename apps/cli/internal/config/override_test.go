package config_test

import (
	"context"
	"io"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Config Override Functionality", func() {
	var (
		tempHomeDir       string
		defaultConfigDir  string
		overrideConfigDir string
	)

	BeforeEach(func() {
		// Initialize the logger to discard output during tests
		log.InitDefaultLogger(io.Discard)

		// Create temporary directories for testing
		var err error
		tempHomeDir, err = os.MkdirTemp("", "devex-config-test")
		Expect(err).ToNot(HaveOccurred())

		dirs := devexpaths.ForHome(tempHomeDir)
		defaultConfigDir = dirs.Defaults()
		overrideConfigDir = filepath.Join(dirs.Config, "config")

		err = os.MkdirAll(defaultConfigDir, 0755)
		Expect(err).ToNot(HaveOccurred())

		err = os.MkdirAll(overrideConfigDir, 0755)
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		// Clean up temporary directories
		os.RemoveAll(tempHomeDir)
	})

	Context("LoadCrossPlatformSettings Override Functionality", func() {
		It("applies overrides to cross-platform settings", func() {
			// Create default terminal applications config
			defaultAppPath := filepath.Join(defaultConfigDir, "terminal.yaml")
			defaultAppConfig := `
terminal_applications:
  development:
    - name: "git"
      description: "Version control"
      category: "Development Tools"
      default: true
`
			err := os.WriteFile(defaultAppPath, []byte(defaultAppConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create override terminal applications config
			overrideAppPath := filepath.Join(overrideConfigDir, "terminal.yaml")
			overrideAppConfig := `
terminal_applications:
  development:
    - name: "git"
      description: "Custom Git Description"
      category: "Development Tools"
      default: false
    - name: "custom-tool"
      description: "User added tool"
      category: "Custom"
      default: true
`
			err = os.WriteFile(overrideAppPath, []byte(overrideAppConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create minimal other required config files for hybrid structure
			configFiles := map[string]string{
				"terminal-optional.yaml":     "terminal_optional_applications: {}",
				"desktop.yaml":               "desktop_applications: {}",
				"desktop-optional.yaml":      "desktop_optional_applications: {}",
				"databases.yaml":             "database_applications: {}",
				"programming-languages.yaml": "programming_languages: []",
				"fonts.yaml":                 "fonts: []",
				"shell.yaml":                 "shell: []",
				"dotfiles.yaml":              "git: []\nssh: {}\nterminal: {}",
				"gnome.yaml":                 "# GNOME config",
				"kde.yaml":                   "# KDE config",
				"macos.yaml":                 "# macOS config",
				"windows.yaml":               "# Windows config",
			}
			for filename, content := range configFiles {
				path := filepath.Join(defaultConfigDir, filename)
				err = os.WriteFile(path, []byte(content), 0644)
				Expect(err).ToNot(HaveOccurred())
			}

			// Load settings
			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), tempHomeDir)
			Expect(err).ToNot(HaveOccurred())

			// Verify override was applied to terminal development apps
			terminalDevApps := settings.Terminal.Development
			Expect(len(terminalDevApps)).To(Equal(2)) // git (overridden) + custom-tool (added)

			// Find the git app and verify it was overridden
			var gitApp *types.CrossPlatformApp
			for i := range terminalDevApps {
				if terminalDevApps[i].Name == "git" {
					gitApp = &terminalDevApps[i]
					break
				}
			}
			Expect(gitApp).ToNot(BeNil())
			Expect(gitApp.Description).To(Equal("Custom Git Description"))
			Expect(gitApp.Default).To(BeFalse()) // Should be overridden from true to false

			// Find the custom tool and verify it was added
			var customApp *types.CrossPlatformApp
			for i := range terminalDevApps {
				if terminalDevApps[i].Name == "custom-tool" {
					customApp = &terminalDevApps[i]
					break
				}
			}
			Expect(customApp).ToNot(BeNil())
			Expect(customApp.Description).To(Equal("User added tool"))
			Expect(customApp.Default).To(BeTrue())
		})

		It("handles partial config overrides correctly", func() {
			// Create default programming languages config
			defaultLangPath := filepath.Join(defaultConfigDir, "programming-languages.yaml")
			defaultLangConfig := `programming_languages:
  - name: "node"
    description: "Node.js runtime"
    default: true
`
			err := os.WriteFile(defaultLangPath, []byte(defaultLangConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create default fonts config
			defaultFontsPath := filepath.Join(defaultConfigDir, "fonts.yaml")
			defaultFontsConfig := `fonts:
  - name: "JetBrains Mono"
    description: "Programming font"
`
			err = os.WriteFile(defaultFontsPath, []byte(defaultFontsConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create override fonts config (only override fonts, not programming languages)
			overrideFontsPath := filepath.Join(overrideConfigDir, "fonts.yaml")
			overrideFontsConfig := `fonts:
  - name: "Fira Code"
    description: "Custom programming font"
`
			err = os.WriteFile(overrideFontsPath, []byte(overrideFontsConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create minimal other required config files for hybrid structure
			configFiles := map[string]string{
				"terminal.yaml":          "terminal_applications: {}",
				"terminal-optional.yaml": "terminal_optional_applications: {}",
				"desktop.yaml":           "desktop_applications: {}",
				"desktop-optional.yaml":  "desktop_optional_applications: {}",
				"databases.yaml":         "database_applications: {}",
				"shell.yaml":             "shell: []",
				"dotfiles.yaml":          "git: []\nssh: {}\nterminal: {}",
				"gnome.yaml":             "# GNOME config",
				"kde.yaml":               "# KDE config",
				"macos.yaml":             "# macOS config",
				"windows.yaml":           "# Windows config",
			}
			for filename, content := range configFiles {
				path := filepath.Join(defaultConfigDir, filename)
				err = os.WriteFile(path, []byte(content), 0644)
				Expect(err).ToNot(HaveOccurred())
			}

			// Load settings
			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), tempHomeDir)
			Expect(err).ToNot(HaveOccurred())

			// Verify programming languages use default (no override)
			langs := settings.ProgrammingLanguages
			Expect(len(langs)).To(Equal(1))
			Expect(langs[0].Name).To(Equal("node"))

			// Verify fonts from override are used
			fonts := settings.Fonts
			Expect(len(fonts)).To(Equal(1))
			Expect(fonts[0].Name).To(Equal("Fira Code"))
		})
	})

	Context("Real-world Integration Tests", func() {
		It("mimics actual DevEx configuration override workflow", func() {
			// Create realistic default terminal applications config
			defaultTerminalPath := filepath.Join(defaultConfigDir, "terminal.yaml")
			defaultTerminalConfig := `
terminal_applications:
  development:
    - name: "git"
      description: "Version control system"
      category: "Development Tools"
      default: true
      install:
        - provider: "apt"
          platforms: ["linux"]
          apt:
            packages: ["git"]
            options:
              uninstall_command: "git"
    - name: "docker"
      description: "Container platform"
      category: "Development Tools"
      default: false
      install:
        - provider: "apt"
          platforms: ["linux"]
          apt:
            packages: ["docker.io"]
            options:
              uninstall_command: "docker.io"
`
			err := os.WriteFile(defaultTerminalPath, []byte(defaultTerminalConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// User wants to customize: enable docker by default, add custom app
			overrideTerminalPath := filepath.Join(overrideConfigDir, "terminal.yaml")
			overrideTerminalConfig := `
terminal_applications:
  development:
    - name: "git"
      description: "Version control system"
      category: "Development Tools"
      default: true
      install:
        - provider: "apt"
          platforms: ["linux"]
          apt:
            packages: ["git"]
            options:
              uninstall_command: "git"
    - name: "docker"
      description: "Container platform"
      category: "Development Tools"
      default: true  # User enabled this
      install:
        - provider: "apt"
          platforms: ["linux"]
          apt:
            packages: ["docker.io"]
            options:
              uninstall_command: "docker.io"
    - name: "custom-tool"
      description: "User's custom development tool"
      category: "Custom"
      default: true
      install:
        - provider: "curlpipe"
          platforms: ["linux"]
          curlpipe:
            url: "https://example.com/install.sh"
`
			err = os.WriteFile(overrideTerminalPath, []byte(overrideTerminalConfig), 0644)
			Expect(err).ToNot(HaveOccurred())

			// Create minimal other required config files for hybrid structure
			configFiles := map[string]string{
				"terminal-optional.yaml":     "terminal_optional_applications: {}",
				"desktop.yaml":               "desktop_applications: {}",
				"desktop-optional.yaml":      "desktop_optional_applications: {}",
				"databases.yaml":             "database_applications: {}",
				"programming-languages.yaml": "programming_languages: []",
				"fonts.yaml":                 "fonts: []",
				"shell.yaml":                 "shell: []",
				"dotfiles.yaml":              "git: []\nssh: {}\nterminal: {}",
				"gnome.yaml":                 "# GNOME config",
				"kde.yaml":                   "# KDE config",
				"macos.yaml":                 "# macOS config",
				"windows.yaml":               "# Windows config",
			}
			for filename, content := range configFiles {
				path := filepath.Join(defaultConfigDir, filename)
				err = os.WriteFile(path, []byte(content), 0644)
				Expect(err).ToNot(HaveOccurred())
			}

			// Load cross-platform settings
			settings, err := config.LoadCrossPlatformSettingsContext(context.Background(), tempHomeDir)
			Expect(err).ToNot(HaveOccurred())

			// Verify the configuration was properly loaded with new hybrid structure
			allApps := settings.GetAllApps()
			Expect(len(allApps)).To(BeNumerically(">", 0)) // Should have some apps

			// Check that apps can be retrieved from terminal applications
			terminalDevApps := settings.Terminal.Development
			Expect(len(terminalDevApps)).To(Equal(3)) // git, docker, custom-tool

			// Check that docker was overridden to default: true
			var dockerApp *types.CrossPlatformApp
			for i := range terminalDevApps {
				if terminalDevApps[i].Name == "docker" {
					dockerApp = &terminalDevApps[i]
					break
				}
			}
			Expect(dockerApp).ToNot(BeNil())
			Expect(dockerApp.Default).To(BeTrue()) // This was overridden from false to true

			// Check that custom tool was added
			var customApp *types.CrossPlatformApp
			for i := range terminalDevApps {
				if terminalDevApps[i].Name == "custom-tool" {
					customApp = &terminalDevApps[i]
					break
				}
			}
			Expect(customApp).ToNot(BeNil())
			Expect(customApp.Category).To(Equal("Custom"))

			// Verify GetDefaultApps includes the overridden defaults
			defaultApps := settings.GetDefaultApps()
			defaultAppNames := make([]string, len(defaultApps))
			for i, app := range defaultApps {
				defaultAppNames[i] = app.Name
			}

			Expect(defaultAppNames).To(ContainElement("git"))
			Expect(defaultAppNames).To(ContainElement("docker"))      // Now default due to override
			Expect(defaultAppNames).To(ContainElement("custom-tool")) // User's custom default
		})
	})
})
