package commands_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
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

		loaded, err := config.LoadCrossPlatformSettings(homeDir)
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
		loaded, err := config.LoadCrossPlatformSettings(homeDir)
		Expect(err).NotTo(HaveOccurred())
		Expect(loaded.GetAllApps()).To(ContainElement(HaveField("Name", "imported-tool")))
		Expect(loaded.Dotfiles.Git).To(HaveLen(1))
		Expect(loaded.Dotfiles.Git[0].Aliases).To(HaveKeyWithValue("st", "status"))
		validate := commands.NewConfigCmd(mocks.NewMockRepository(), loaded)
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
})
