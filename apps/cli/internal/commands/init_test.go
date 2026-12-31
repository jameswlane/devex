package commands_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/jameswlane/devex/apps/cli/internal/version"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

var _ = Describe("Init command configuration layout", func() {
	var homeDir string

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
	})

	It("writes the shipped tree and loads it immediately", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(cmd.Execute()).To(Succeed())

		configDir := settings.GetConfigDir()
		Expect(filepath.Join(configDir, "applications", "development", "git.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(configDir, "environments", "programming-languages", "go.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(configDir, "applications.yaml")).NotTo(BeAnExistingFile())
		Expect(filepath.Join(configDir, "environment.yaml")).NotTo(BeAnExistingFile())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "PostgreSQL")))

		validate := commands.NewInitCmd(mocks.NewMockRepository(), loaded)
		validate.SetArgs([]string{"--validate"})
		Expect(validate.Execute()).To(Succeed())
	})

	It("overwrites modified shipped catalog files when --force is set", func() {
		const relPath = "applications/development/build-essential.yaml"
		shipped, err := shipconfig.Files.ReadFile(relPath)
		Expect(err).NotTo(HaveOccurred())

		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		target := filepath.Join(settings.GetConfigDir(), filepath.FromSlash(relPath))
		modified := strings.Replace(string(shipped), "Essential development tools", "User modified tools", 1)
		Expect(modified).NotTo(Equal(string(shipped)))
		Expect(os.WriteFile(target, []byte(modified), 0600)).To(Succeed())

		forceCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		forceCmd.SetArgs([]string{"--force", "--profile", "backend", "--interactive=false"})
		Expect(forceCmd.Execute()).To(Succeed())

		after, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(shipped))
	})

	It("replaces a malformed shipped catalog file when --force is set", func() {
		const relPath = "applications/development/build-essential.yaml"
		shipped, err := shipconfig.Files.ReadFile(relPath)
		Expect(err).NotTo(HaveOccurred())

		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		target := filepath.Join(settings.GetConfigDir(), filepath.FromSlash(relPath))
		Expect(os.WriteFile(target, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

		forceCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		forceCmd.SetArgs([]string{"--force", "--profile", "backend", "--interactive=false"})
		Expect(forceCmd.Execute()).To(Succeed())

		after, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(shipped))
	})

	It("fails and leaves the tree untouched when a non-shipped file is also malformed", func() {
		const shippedRelPath = "applications/development/build-essential.yaml"
		const customRelPath = "applications/development/my-tool.yaml"
		malformedShipped := []byte(":\n\tbroken-shipped: [\n")
		malformedCustom := []byte(":\n\tbroken-custom: [\n")

		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		shippedTarget := filepath.Join(settings.GetConfigDir(), filepath.FromSlash(shippedRelPath))
		customTarget := filepath.Join(settings.GetConfigDir(), filepath.FromSlash(customRelPath))
		Expect(os.WriteFile(shippedTarget, malformedShipped, 0600)).To(Succeed())
		Expect(os.WriteFile(customTarget, malformedCustom, 0600)).To(Succeed())

		forceCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		forceCmd.SetArgs([]string{"--force", "--profile", "backend", "--interactive=false"})
		forceCmd.SilenceUsage = true
		forceCmd.SilenceErrors = true
		err := forceCmd.Execute()
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring(customTarget))

		afterShipped, readErr := os.ReadFile(shippedTarget)
		Expect(readErr).NotTo(HaveOccurred())
		Expect(afterShipped).To(Equal(malformedShipped))
	})

	It("repairs a malformed shipped file when running --force --import", func() {
		const relPath = "applications/development/build-essential.yaml"
		shipped, err := shipconfig.Files.ReadFile(relPath)
		Expect(err).NotTo(HaveOccurred())

		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		target := filepath.Join(settings.GetConfigDir(), filepath.FromSlash(relPath))
		Expect(os.WriteFile(target, []byte(":\n\tbroken: [\n"), 0600)).To(Succeed())

		importPath := filepath.Join(homeDir, "import-force.yaml")
		content := `system:
  git:
    - aliases:
        st: status
`
		Expect(os.WriteFile(importPath, []byte(content), 0600)).To(Succeed())

		forceImportCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		forceImportCmd.SetArgs([]string{"--force", "--import", importPath})
		Expect(forceImportCmd.Execute()).To(Succeed())

		after, err := os.ReadFile(target)
		Expect(err).NotTo(HaveOccurred())
		Expect(after).To(Equal(shipped))
	})

	It("imports applications into the canonical tree", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		importPath := filepath.Join(homeDir, "import.yaml")
		content := `applications:
  - name: imported-tool
    description: Imported tool
    category: development
    install:
      - provider: apt
        platforms: [linux]
        apt:
          packages: [imported-tool]
environment:
  programming_languages: []
  fonts: []
  shell: []
system:
  git:
    - aliases:
        st: status
`
		Expect(os.WriteFile(importPath, []byte(content), 0600)).To(Succeed())
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--import", importPath})
		Expect(cmd.Execute()).To(Succeed())

		configDir := settings.GetConfigDir()
		Expect(filepath.Join(configDir, "applications", "development", "imported-tool.yaml")).To(BeAnExistingFile())
		Expect(filepath.Join(configDir, "applications.yaml")).NotTo(BeAnExistingFile())
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "imported-tool")))
		Expect(loaded.Dotfiles.Git).To(HaveLen(1))
		Expect(loaded.Dotfiles.Git[0].Aliases).To(HaveKeyWithValue("st", "status"))
		validate := commands.NewConfigCmdWithPluginProvider(mocks.NewMockRepository(), loaded, nil)
		validate.SetArgs([]string{"validate"})
		Expect(validate.Execute()).To(Succeed())
	})

	It("stores version and undo state in the state directory with no dotfiles under config", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "minimal", "--interactive=false"})
		Expect(cmd.Execute()).To(Succeed())

		dirs := devexpaths.ForHome(homeDir)
		var dotfiles []string
		Expect(filepath.WalkDir(dirs.Config, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasPrefix(d.Name(), ".") {
				dotfiles = append(dotfiles, path)
			}
			return nil
		})).To(Succeed())
		Expect(dotfiles).To(BeEmpty())

		Expect(filepath.Join(dirs.State, version.VersionFile)).To(BeAnExistingFile())
		Expect(filepath.Join(dirs.State, version.HistoryFile)).To(BeAnExistingFile())
		Expect(filepath.Join(dirs.State, undo.UndoHistoryFile)).To(BeAnExistingFile())
	})

	It("round-trips exported configuration with customizations into an empty home", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		configDir := settings.GetConfigDir()

		// 1. Customize global_theme
		globalPath := filepath.Join(configDir, "system", "global.yaml")
		Expect(os.WriteFile(globalPath, []byte("global_theme: 'Gruvbox'\n"), 0600)).To(Succeed())

		// 2. Customize Node.js version
		nodePath := filepath.Join(configDir, "environments", "programming-languages", "node.js.yaml")
		nodeData, err := os.ReadFile(nodePath)
		Expect(err).NotTo(HaveOccurred())
		modifiedNode := strings.Replace(string(nodeData), "version: lts", `version: "22"`, 1)
		Expect(modifiedNode).NotTo(Equal(string(nodeData)))
		Expect(os.WriteFile(nodePath, []byte(modifiedNode), 0600)).To(Succeed())

		// 3. Customize one GNOME setting value
		gnomePath := filepath.Join(configDir, "desktop", "gnome", "settings", "settings.yaml")
		gnomeData, err := os.ReadFile(gnomePath)
		Expect(err).NotTo(HaveOccurred())
		modifiedGnome := strings.Replace(
			string(gnomeData),
			"org.gnome.desktop.wm.preferences num-workspaces\n        value: 6",
			"org.gnome.desktop.wm.preferences num-workspaces\n        value: 8",
			1,
		)
		Expect(modifiedGnome).NotTo(Equal(string(gnomeData)))
		Expect(os.WriteFile(gnomePath, []byte(modifiedGnome), 0600)).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.Dotfiles.GlobalTheme).To(Equal("Gruvbox"))

		var exported bytes.Buffer
		exportCmd := commands.NewInitCmd(mocks.NewMockRepository(), loaded)
		exportCmd.SetOut(&exported)
		exportCmd.SetArgs([]string{"--export"})
		Expect(exportCmd.Execute()).To(Succeed())

		secondHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), secondHome)
		exportPath := filepath.Join(secondHome, "exported.yaml")
		Expect(os.WriteFile(exportPath, exported.Bytes(), 0600)).To(Succeed())

		destSettings := config.CrossPlatformSettings{HomeDir: secondHome}
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), destSettings)
		importCmd.SetArgs([]string{"--import", exportPath})
		Expect(importCmd.Execute()).To(Succeed())

		reloaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), secondHome)
		Expect(err).NotTo(HaveOccurred())

		loadedApps := make(map[string]types.CrossPlatformApp, len(loaded.GetAllApps()))
		for _, app := range loaded.GetAllApps() {
			loadedApps[app.Name] = app
		}
		reloadedApps := make(map[string]types.CrossPlatformApp, len(reloaded.GetAllApps()))
		for _, app := range reloaded.GetAllApps() {
			reloadedApps[app.Name] = app
		}
		Expect(reloaded.GetAllApps()).To(HaveLen(len(loaded.GetAllApps())))
		Expect(reloadedApps).To(Equal(loadedApps))
		Expect(reloaded.ProgrammingLanguages).To(ConsistOf(loaded.ProgrammingLanguages))
		Expect(reloaded.Fonts).To(ConsistOf(loaded.Fonts))
		Expect(reloaded.Dotfiles.Git).To(Equal(loaded.Dotfiles.Git))
		loadedDesktopYAML, err := yaml.Marshal(loaded.DesktopEnvironments)
		Expect(err).NotTo(HaveOccurred())
		reloadedDesktopYAML, err := yaml.Marshal(reloaded.DesktopEnvironments)
		Expect(err).NotTo(HaveOccurred())
		Expect(reloadedDesktopYAML).To(MatchYAML(loadedDesktopYAML))

		Expect(reloaded.Dotfiles.GlobalTheme).To(Equal("Gruvbox"))
		Expect(reloaded.ProgrammingLanguages).To(ContainElement(SatisfyAll(
			HaveField("Name", "Node.js"),
			HaveField("Install", ContainElement(HaveField("Config", HaveKeyWithValue("tools", ConsistOf(
				HaveKeyWithValue("version", "22"),
			))))),
		)))
		Expect(reloaded.DesktopEnvironments.GNOME.Settings).To(ContainElement(SatisfyAll(
			HaveField("Name", "Workspaces"),
			HaveField("Settings", ContainElement(SatisfyAll(
				HaveField("Key", "org.gnome.desktop.wm.preferences num-workspaces"),
				HaveField("Value", 8),
			))),
		)))

		// Programming languages must not be duplicated under applications/.
		langNames := make(map[string]struct{}, len(reloaded.ProgrammingLanguages))
		for _, lang := range reloaded.ProgrammingLanguages {
			langNames[lang.Name] = struct{}{}
		}
		appsDir := filepath.Join(destSettings.GetConfigDir(), "applications")
		Expect(filepath.WalkDir(appsDir, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || filepath.Ext(d.Name()) != ".yaml" {
				return walkErr
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			var app types.CrossPlatformApp
			if unmarshalErr := yaml.Unmarshal(raw, &app); unmarshalErr != nil {
				return unmarshalErr
			}
			Expect(langNames).NotTo(HaveKey(app.Name), "language %q was duplicated at %s", app.Name, path)
			return nil
		})).To(Succeed())
	})

	It("keeps sections the user cleared empty after export and import", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())
		configDir := settings.GetConfigDir()
		Expect(os.RemoveAll(filepath.Join(configDir, "environments", "fonts"))).To(Succeed())
		Expect(os.RemoveAll(filepath.Join(configDir, "desktop", "gnome"))).To(Succeed())
		Expect(os.WriteFile(filepath.Join(configDir, "system", "git.yaml"), []byte("[]\n"), 0600)).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		var exported bytes.Buffer
		exportCmd := commands.NewInitCmd(mocks.NewMockRepository(), loaded)
		exportCmd.SetOut(&exported)
		exportCmd.SetArgs([]string{"--export"})
		Expect(exportCmd.Execute()).To(Succeed())

		secondHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), secondHome)
		exportPath := filepath.Join(secondHome, "exported.yaml")
		Expect(os.WriteFile(exportPath, exported.Bytes(), 0600)).To(Succeed())
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), config.CrossPlatformSettings{HomeDir: secondHome})
		importCmd.SetArgs([]string{"--import", exportPath})
		Expect(importCmd.Execute()).To(Succeed())

		reloaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), secondHome)
		Expect(err).NotTo(HaveOccurred())
		Expect(reloaded.Fonts).To(BeEmpty())
		Expect(reloaded.Dotfiles.Git).To(BeEmpty())
		Expect(reloaded.DesktopEnvironments.GNOME.Settings).To(BeEmpty())
		Expect(reloaded.DesktopEnvironments.GNOME.Themes).To(BeEmpty())
		Expect(reloaded.GetAllApps()).To(HaveLen(len(loaded.GetAllApps())))
	})

	It("imports a shell name as a preference and keeps custom shell files", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		shellFile := filepath.Join(settings.GetConfigDir(), "environments", "shell", "my-shell.yaml")
		Expect(os.MkdirAll(filepath.Dir(shellFile), 0750)).To(Succeed())
		custom := []byte("name: my-shell\ndescription: Custom shell\ncategory: Shell\n" +
			"install:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [zsh]\n")
		Expect(os.WriteFile(shellFile, custom, 0600)).To(Succeed())

		importPath := filepath.Join(homeDir, "shell.yaml")
		Expect(os.WriteFile(importPath, []byte("environment:\n  shell: zsh\n"), 0600)).To(Succeed())
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		importCmd.SetArgs([]string{"--force", "--import", importPath})
		Expect(importCmd.Execute()).To(Succeed())

		Expect(os.ReadFile(shellFile)).To(Equal(custom))
		metadata, err := os.ReadFile(filepath.Join(settings.GetConfigDir(), "devex.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var saved struct {
			Environment struct {
				Shell     string   `yaml:"shell"`
				Editor    string   `yaml:"editor"`
				Languages []string `yaml:"languages"`
			} `yaml:"environment"`
		}
		Expect(yaml.Unmarshal(metadata, &saved)).To(Succeed())
		Expect(saved.Environment.Shell).To(Equal("zsh"))
		Expect(saved.Environment.Editor).To(Equal("vim"))
		Expect(saved.Environment.Languages).To(ConsistOf("go", "python", "rust"))
	})

	It("imports desktop settings wrapped in desktop_environments", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		importPath := filepath.Join(homeDir, "desktop.yaml")
		content := `desktop:
  desktop_environments:
    gnome:
      themes:
        - name: Wrapped
`
		Expect(os.WriteFile(importPath, []byte(content), 0600)).To(Succeed())
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		importCmd.SetArgs([]string{"--import", importPath})
		Expect(importCmd.Execute()).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.DesktopEnvironments.GNOME.Themes).To(ConsistOf(HaveField("Name", "Wrapped")))
	})

	It("preserves an application override that differs from a language of the same name", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		initCmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		initCmd.SetArgs([]string{"--profile", "backend", "--interactive=false"})
		Expect(initCmd.Execute()).To(Succeed())

		overridePath := filepath.Join(settings.GetConfigDir(), "applications", "development", "node-override.yaml")
		overrideYAML := `name: Node.js
description: Custom Node.js application override
category: Development
role: runtimes
install:
  - provider: mise
    mise:
      tools:
        - tool: node
          version: "24"
`
		Expect(os.WriteFile(overridePath, []byte(overrideYAML), 0600)).To(Succeed())

		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		var exported bytes.Buffer
		exportCmd := commands.NewInitCmd(mocks.NewMockRepository(), loaded)
		exportCmd.SetOut(&exported)
		exportCmd.SetArgs([]string{"--export"})
		Expect(exportCmd.Execute()).To(Succeed())

		secondHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), secondHome)
		exportPath := filepath.Join(secondHome, "exported.yaml")
		Expect(os.WriteFile(exportPath, exported.Bytes(), 0600)).To(Succeed())

		destSettings := config.CrossPlatformSettings{HomeDir: secondHome}
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), destSettings)
		importCmd.SetArgs([]string{"--import", exportPath})
		Expect(importCmd.Execute()).To(Succeed())

		reloaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), secondHome)
		Expect(err).NotTo(HaveOccurred())

		var found *types.CrossPlatformApp
		for _, app := range reloaded.GetAllApps() {
			if app.Name == "Node.js" {
				a := app
				found = &a
				break
			}
		}
		Expect(found).NotTo(BeNil())
		Expect(found.Description).To(Equal("Custom Node.js application override"))
		Expect(found.Install).To(HaveLen(1))
		Expect(found.Install[0].Provider).To(Equal("mise"))
		Expect(found.Install[0].Config).To(HaveKeyWithValue("tools", ConsistOf(
			HaveKeyWithValue("version", "24"),
		)))
	})

	It("exports from an uninitialized home and imports to yield the shipped apps", func() {
		loaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), homeDir)
		Expect(err).NotTo(HaveOccurred())

		var exported bytes.Buffer
		exportCmd := commands.NewInitCmd(mocks.NewMockRepository(), loaded)
		exportCmd.SetOut(&exported)
		exportCmd.SetArgs([]string{"--export"})
		Expect(exportCmd.Execute()).To(Succeed())
		Expect(strings.TrimSpace(exported.String())).To(Equal("{}"))

		secondHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), secondHome)
		exportPath := filepath.Join(secondHome, "exported.yaml")
		Expect(os.WriteFile(exportPath, exported.Bytes(), 0600)).To(Succeed())

		destSettings := config.CrossPlatformSettings{HomeDir: secondHome}
		importCmd := commands.NewInitCmd(mocks.NewMockRepository(), destSettings)
		importCmd.SetArgs([]string{"--import", exportPath})
		Expect(importCmd.Execute()).To(Succeed())

		reloaded, err := config.LoadCrossPlatformSettingsContext(context.Background(), secondHome)
		Expect(err).NotTo(HaveOccurred())
		Expect(reloaded.GetAllApps()).To(ContainElement(HaveField("Name", "git")))
		Expect(reloaded.GetAllApps()).To(ContainElement(HaveField("Name", "PostgreSQL")))
	})
})

var _ = Describe("Init profiles from lifecycle templates", func() {
	var homeDir string

	BeforeEach(func() {
		homeDir = GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), homeDir)
		GinkgoT().Setenv("DEVEX_TEAM_CONFIG_DIR", "")
	})

	readInitConfig := func(settings config.CrossPlatformSettings) commands.InitConfig {
		data, err := os.ReadFile(filepath.Join(settings.GetConfigDir(), "devex.yaml"))
		Expect(err).NotTo(HaveOccurred())
		var written commands.InitConfig
		Expect(yaml.Unmarshal(data, &written)).To(Succeed())
		return written
	}

	DescribeTable("takes the profile's tools and languages from the template it names",
		func(profile string, tools []string, languages []string, category string) {
			settings := config.CrossPlatformSettings{HomeDir: homeDir}
			cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
			cmd.SetArgs([]string{"--profile", profile, "--interactive=false"})
			Expect(cmd.Execute()).To(Succeed())

			written := readInitConfig(settings)
			Expect(written.Profile).To(Equal(profile))
			Expect(written.Template).To(Equal(profile))
			Expect(written.Applications.Custom).To(Equal(tools))
			Expect(written.Environment.Languages).To(Equal(languages))
			Expect(written.Applications.Categories).To(Equal([]string{category}))
		},
		Entry("ai-assisted", "ai-assisted", []string{"Claude Code", "Codex CLI", "Gemini CLI", "GitHub Copilot CLI", "OpenCode", "Goose", "Aider", "Kimi Code"}, []string{}, "ai-agents"),
		Entry("devops", "devops", []string{"Docker", "kubectl", "Helm", "kind", "Terraform", "OpenTofu", "AWS CLI"}, []string{"go", "python"}, "infrastructure"),
		Entry("data-science", "data-science", []string{"Docker", "JupyterLab", "MLflow"}, []string{"python", "r"}, "science"),
		Entry("mobile", "mobile", []string{"Node.js", "Java JDK", "Flutter", "Android Studio", "CocoaPods"}, []string{"node", "java"}, "mobile"),
		Entry("game-development", "game-development", []string{"Godot", "Godot .NET"}, []string{}, "gaming"),
	)

	It("keeps static profiles that have no template", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "frontend", "--interactive=false"})
		Expect(cmd.Execute()).To(Succeed())
		written := readInitConfig(settings)
		Expect(written.Template).To(BeEmpty())
		Expect(written.Applications.Custom).To(ContainElement("chrome"))
	})

	It("lists template profiles when the profile is unknown", func() {
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "quantum", "--interactive=false"})
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		err := cmd.Execute()
		Expect(err).To(MatchError(And(
			ContainSubstring(`unknown profile "quantum"`),
			ContainSubstring("data-science, devops, game-development, mobile"),
		)))
	})

	It("records bash when SHELL isn't set (#1445)", func() {
		GinkgoT().Setenv("SHELL", "")
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "minimal"})
		Expect(cmd.Execute()).To(Succeed())

		written, err := os.ReadFile(filepath.Join(settings.GetConfigDir(), "devex.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(written)).To(ContainSubstring("shell: bash\n"))
	})

	It("records the invoking user's login shell under sudo instead of root's $SHELL", func() {
		if runtime.GOOS == "windows" {
			Skip("Unix sudo elevation does not apply on Windows")
		}
		rootHome := GinkgoT().TempDir()
		aliceHome := GinkgoT().TempDir()
		testhelper.SetProfileEnv(GinkgoT(), rootHome)
		GinkgoT().Setenv("SHELL", "/bin/bash")
		utils.ResetLoginShellCacheForTesting()
		DeferCleanup(utils.ResetLoginShellCacheForTesting)
		DeferCleanup(testhelper.FakeSudo(rootHome, aliceHome, "alice", os.Geteuid()+100, os.Getegid()+100))
		DeferCleanup(testhelper.FakePrivilegeAdapterInstall(func(_ context.Context, plan sdk.ExecutionPlan, streams sdk.OperationIO) error {
			Expect(plan.SwitchUser).To(BeTrue())
			Expect(plan.Name).To(Equal("printenv"))
			Expect(plan.Args).To(Equal([]string{"SHELL"}))
			_, _ = streams.Stdout.Write([]byte("/usr/bin/zsh\n"))
			return nil
		}))

		settings := config.CrossPlatformSettings{HomeDir: aliceHome}
		cmd := commands.NewInitCmd(mocks.NewMockRepository(), settings)
		cmd.SetArgs([]string{"--profile", "minimal", "--interactive=false"})
		Expect(cmd.Execute()).To(Succeed())

		written := readInitConfig(settings)
		Expect(written.Environment.Shell).To(Equal("zsh"))
		Expect(os.ReadDir(rootHome)).To(BeEmpty())
	})
})
