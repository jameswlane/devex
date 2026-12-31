package commands_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Remove Command", func() {
	var (
		mockRepo  *mocks.MockRepository
		settings  *config.CrossPlatformSettings
		tempDir   string
		configDir string
	)

	BeforeEach(func() {
		mockRepo = mocks.NewMockRepository()

		// Create temporary directory for config
		var err error
		tempDir, err = os.MkdirTemp("", "devex-remove-test")
		Expect(err).ToNot(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), tempDir)

		settings = &config.CrossPlatformSettings{
			HomeDir: tempDir,
		}
		configDir = settings.GetConfigDir()

		// Ensure the config directory exists
		err = os.MkdirAll(configDir, 0750)
		Expect(err).ToNot(HaveOccurred())
	})

	AfterEach(func() {
		if tempDir != "" {
			os.RemoveAll(tempDir)
		}
	})

	Describe("Command Creation", func() {
		It("should create remove command with correct properties", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

			Expect(cmd.Use).To(Equal("remove [application-name...]"))
			Expect(cmd.Short).To(ContainSubstring("Remove applications from your DevEx configuration"))
			Expect(cmd.RunE).ToNot(BeNil())
		})

		It("should have expected flags", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

			forceFlag := cmd.Flags().Lookup("force")
			Expect(forceFlag).ToNot(BeNil())
			Expect(forceFlag.Shorthand).To(Equal("f"))

			noBackupFlag := cmd.Flags().Lookup("no-backup")
			Expect(noBackupFlag).ToNot(BeNil())

			cascadeFlag := cmd.Flags().Lookup("cascade")
			Expect(cascadeFlag).ToNot(BeNil())

			dryRunFlag := cmd.Flags().Lookup("dry-run")
			Expect(dryRunFlag).ToNot(BeNil())
		})
	})

	Describe("Application removal", func() {
		var appsConfigPath string

		BeforeEach(func() {
			appsConfigPath = filepath.Join(configDir, "applications.yaml")

			// Create initial configuration with test apps
			initialConfig := struct {
				Applications []types.CrossPlatformApp `yaml:"applications"`
			}{
				Applications: []types.CrossPlatformApp{
					{
						Name:        "git",
						Description: "Version control system",
						Category:    "development",
						Default:     true,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}},
					},
					{
						Name:        "docker",
						Description: "Container platform",
						Category:    "container",
						DependsOn:   []string{"git"},
						Default:     false,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"docker"}}}},
					},
					{
						Name:        "vscode",
						Description: "Code editor",
						Category:    "development",
						DependsOn:   []string{"git"},
						Default:     false,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"code"}}}},
					},
				},
			}

			data, err := yaml.Marshal(initialConfig)
			Expect(err).ToNot(HaveOccurred())

			err = os.WriteFile(appsConfigPath, data, 0600)
			Expect(err).ToNot(HaveOccurred())
		})

		Context("when removing an application without dependencies", func() {
			It("should remove the application successfully", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"vscode", "--no-backup"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				// Verify the application was removed
				data, err := readApplicationTree(configDir)
				Expect(err).ToNot(HaveOccurred())

				var config struct {
					Applications []types.AppConfig `yaml:"applications"`
				}
				err = yaml.Unmarshal(data, &config)
				Expect(err).ToNot(HaveOccurred())

				Expect(config.Applications).To(HaveLen(2))
				appNames := make([]string, len(config.Applications))
				for i, app := range config.Applications {
					appNames[i] = app.Name
				}
				Expect(appNames).To(ContainElements("git", "docker"))
				Expect(appNames).ToNot(ContainElement("vscode"))
			})
		})

		Context("when removing an application with dependencies", func() {
			It("should fail without force flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"git", "--no-backup"})

				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("required by"))
				Expect(err.Error()).To(ContainSubstring("docker"))
			})

			It("should succeed with force flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"git", "--force", "--no-backup"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				// Verify the application was removed
				data, err := readApplicationTree(configDir)
				Expect(err).ToNot(HaveOccurred())

				var config struct {
					Applications []types.AppConfig `yaml:"applications"`
				}
				err = yaml.Unmarshal(data, &config)
				Expect(err).ToNot(HaveOccurred())

				Expect(config.Applications).To(HaveLen(2))
				appNames := make([]string, len(config.Applications))
				for i, app := range config.Applications {
					appNames[i] = app.Name
				}
				Expect(appNames).ToNot(ContainElement("git"))
			})

			It("should remove dependents with cascade flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"git", "--cascade", "--no-backup"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				// Verify all dependent applications were removed
				data, err := readApplicationTree(configDir)
				Expect(err).ToNot(HaveOccurred())

				var config struct {
					Applications []types.AppConfig `yaml:"applications"`
				}
				err = yaml.Unmarshal(data, &config)
				Expect(err).ToNot(HaveOccurred())

				// Should only have apps without git dependency
				Expect(config.Applications).To(HaveLen(0))
			})
		})

		Context("when application doesn't exist", func() {
			It("should return an error", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"nonexistent-app", "--no-backup"})

				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("not found in configuration"))
			})
		})

		Context("with dry-run flag", func() {
			It("should show what would be removed without making changes", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"vscode", "--dry-run"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				// Verify no changes were made
				data, err := readApplicationTree(configDir)
				Expect(err).ToNot(HaveOccurred())

				var config struct {
					Applications []types.AppConfig `yaml:"applications"`
				}
				err = yaml.Unmarshal(data, &config)
				Expect(err).ToNot(HaveOccurred())

				// Should still have all 3 applications
				Expect(config.Applications).To(HaveLen(3))
			})

			It("should show cascade information in dry-run", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"git", "--cascade", "--dry-run"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			})
		})
	})

	Describe("Backup functionality", func() {
		var appsConfigPath string

		BeforeEach(func() {
			appsConfigPath = filepath.Join(configDir, "applications.yaml")

			// Create initial configuration
			initialConfig := struct {
				Applications []types.AppConfig `yaml:"applications"`
			}{
				Applications: []types.AppConfig{
					{
						BaseConfig: types.BaseConfig{
							Name:        "test-app",
							Description: "Test application",
							Category:    "test",
						},
					},
				},
			}

			data, err := yaml.Marshal(initialConfig)
			Expect(err).ToNot(HaveOccurred())

			err = os.WriteFile(appsConfigPath, data, 0600)
			Expect(err).ToNot(HaveOccurred())
		})

		Context("when backup is enabled (default)", func() {
			It("should create a backup before removal", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"test-app"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				Expect(backedUpFiles(tempDir)).To(ConsistOf("applications.yaml"))
				Expect(filepath.Join(configDir, "backups")).NotTo(BeADirectory())
			})
		})

		Context("when backup is disabled", func() {
			It("should not create a backup", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"test-app", "--no-backup"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				Expect(backedUpFiles(tempDir)).To(BeEmpty())
				Expect(filepath.Join(configDir, "backups")).NotTo(BeADirectory())
			})
		})
	})

	Describe("Flag parsing", func() {
		Context("with force flag", func() {
			It("should accept the force flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

				err := cmd.ParseFlags([]string{"--force"})
				Expect(err).ToNot(HaveOccurred())

				forceFlag := cmd.Flags().Lookup("force")
				Expect(forceFlag.Value.String()).To(Equal("true"))
			})

			It("should accept the force shorthand", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

				err := cmd.ParseFlags([]string{"-f"})
				Expect(err).ToNot(HaveOccurred())

				forceFlag := cmd.Flags().Lookup("force")
				Expect(forceFlag.Value.String()).To(Equal("true"))
			})
		})

		Context("with no-backup flag", func() {
			It("should accept the no-backup flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

				err := cmd.ParseFlags([]string{"--no-backup"})
				Expect(err).ToNot(HaveOccurred())

				noBackupFlag := cmd.Flags().Lookup("no-backup")
				Expect(noBackupFlag.Value.String()).To(Equal("true"))
			})
		})

		Context("with cascade flag", func() {
			It("should accept the cascade flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

				err := cmd.ParseFlags([]string{"--cascade"})
				Expect(err).ToNot(HaveOccurred())

				cascadeFlag := cmd.Flags().Lookup("cascade")
				Expect(cascadeFlag.Value.String()).To(Equal("true"))
			})
		})

		Context("with dry-run flag", func() {
			It("should accept the dry-run flag", func() {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)

				err := cmd.ParseFlags([]string{"--dry-run"})
				Expect(err).ToNot(HaveOccurred())

				dryRunFlag := cmd.Flags().Lookup("dry-run")
				Expect(dryRunFlag.Value.String()).To(Equal("true"))
			})
		})
	})

	Describe("Multi-application removal", func() {
		var appsConfigPath string

		BeforeEach(func() {
			appsConfigPath = filepath.Join(configDir, "applications.yaml")

			initialConfig := struct {
				Applications []types.CrossPlatformApp `yaml:"applications"`
			}{
				Applications: []types.CrossPlatformApp{
					{
						Name:        "git",
						Description: "Version control system",
						Category:    "development",
						Default:     true,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"git"}}}},
					},
					{
						Name:        "docker",
						Description: "Container platform",
						Category:    "container",
						DependsOn:   []string{"git"},
						Default:     false,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"docker"}}}},
					},
					{
						Name:        "ripgrep",
						Description: "Fast grep",
						Category:    "utilities",
						Default:     false,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"ripgrep"}}}},
					},
					{
						Name:        "jq",
						Description: "JSON processor",
						Category:    "utilities",
						Default:     false,
						Install:     []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{"jq"}}}},
					},
				},
			}

			data, err := yaml.Marshal(initialConfig)
			Expect(err).ToNot(HaveOccurred())
			Expect(os.WriteFile(appsConfigPath, data, 0600)).To(Succeed())
		})

		remainingAppNames := func() []string {
			data, err := readApplicationTree(configDir)
			Expect(err).ToNot(HaveOccurred())
			var cfg struct {
				Applications []types.AppConfig `yaml:"applications"`
			}
			Expect(yaml.Unmarshal(data, &cfg)).To(Succeed())
			names := make([]string, len(cfg.Applications))
			for i, app := range cfg.Applications {
				names[i] = app.Name
			}
			return names
		}

		It("removes every named app and creates one backup with the full app list", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"ripgrep", "jq"})
			Expect(cmd.Execute()).To(Succeed())

			Expect(remainingAppNames()).To(ConsistOf("git", "docker"))

			manager := backup.NewBackupManager(devexpaths.ForHome(tempDir).Config)
			Expect(manager.ListBackups("pre-operation", 0)).To(HaveLen(1))
			Expect(backedUpFiles(tempDir)).To(ConsistOf("applications.yaml"))
		})

		DescribeTable("allows removing an app and its dependent in either order",
			func(args []string) {
				cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs(append(args, "--no-backup"))
				Expect(cmd.Execute()).To(Succeed())
				Expect(remainingAppNames()).To(ConsistOf("ripgrep", "jq"))
			},
			Entry("dependency before dependent", []string{"git", "docker"}),
			Entry("dependent before dependency", []string{"docker", "git"}),
		)

		It("fails and removes nothing when any named app is unknown", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"ripgrep", "nonexistent"})
			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("nonexistent"))

			Expect(remainingAppNames()).To(ConsistOf("git", "docker", "ripgrep", "jq"))
			_, statErr := os.Stat(filepath.Join(configDir, "backups"))
			Expect(os.IsNotExist(statErr)).To(BeTrue())
		})

		It("fails and removes nothing when an app has a dependent not being removed", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"ripgrep", "git"})
			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("required by"))
			Expect(err.Error()).To(ContainSubstring("docker"))

			Expect(remainingAppNames()).To(ConsistOf("git", "docker", "ripgrep", "jq"))
			_, statErr := os.Stat(filepath.Join(configDir, "backups"))
			Expect(os.IsNotExist(statErr)).To(BeTrue())
		})

		It("counts case-insensitive duplicate names once", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"ripgrep", "RIPGREP", "jq", "--no-backup"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(remainingAppNames()).To(ConsistOf("git", "docker"))
		})

		It("ignores a later named app already removed by --cascade", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"git", "docker", "--cascade", "--no-backup"})
			Expect(cmd.Execute()).To(Succeed())
			Expect(remainingAppNames()).To(ConsistOf("ripgrep", "jq"))
		})

		It("prints one dry-run line per app and preserves dependent warnings", func() {
			var out strings.Builder
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"ripgrep", "git", "--dry-run"})
			Expect(cmd.Execute()).To(Succeed())

			Expect(out.String()).To(ContainSubstring("Would remove application 'ripgrep'"))
			Expect(out.String()).To(ContainSubstring("Would remove application 'git'"))
			Expect(out.String()).To(ContainSubstring("Warning: Required by docker; removal requires --force or --cascade"))
			Expect(remainingAppNames()).To(ConsistOf("git", "docker", "ripgrep", "jq"))
		})
	})

	Describe("Cascade", func() {
		writeApps := func(dependencies map[string][]string) {
			apps := make([]types.CrossPlatformApp, 0, len(dependencies))
			for name, dependsOn := range dependencies {
				apps = append(apps, types.CrossPlatformApp{
					Name: name, Description: name, Category: "development", DependsOn: dependsOn,
					Install: []types.InstallOption{{Provider: "apt", Config: map[string]any{"packages": []string{name}}}},
				})
			}
			data, err := yaml.Marshal(map[string]any{"applications": apps})
			Expect(err).ToNot(HaveOccurred())
			Expect(os.WriteFile(filepath.Join(configDir, "applications.yaml"), data, 0600)).To(Succeed())
		}
		remaining := func() []string {
			apps, err := config.LoadApplicationConfigs(configDir)
			Expect(err).ToNot(HaveOccurred())
			names := make([]string, 0, len(apps))
			for _, app := range apps {
				names = append(names, app.Name)
			}
			return names
		}
		// remove returns the apps that the output names, in order.
		remove := func(args ...string) ([]string, error) {
			var out strings.Builder
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(append(args, "--no-backup"))
			err := cmd.Execute()
			matches := regexp.MustCompile(`emoved? [^'\n]*'([^'\n]+)'`).FindAllStringSubmatch(out.String(), -1)
			names := make([]string, 0, len(matches))
			for _, match := range matches {
				names = append(names, match[1])
			}
			return names, err
		}

		DescribeTable("previews and removes every dependent before what it depends on",
			func(args, want []string) {
				writeApps(map[string][]string{
					"base": nil, "left": {"base"}, "right": {"base"}, "top": {"left", "right"}, "tip": {"top"},
					"other": nil, "bystander": {"other"},
				})
				preview, err := remove(append(args, "--dry-run")...)
				Expect(err).ToNot(HaveOccurred())
				Expect(preview).To(Equal(want))
				Expect(remaining()).To(HaveLen(7))

				removed, err := remove(args...)
				Expect(err).ToNot(HaveOccurred())
				Expect(removed).To(Equal(want))
				Expect(remaining()).To(HaveLen(7 - len(want)))
				for _, name := range want {
					Expect(remaining()).ToNot(ContainElement(name))
				}
			},
			Entry("from the bottom", []string{"base", "--cascade"}, []string{"tip", "top", "left", "right", "base"}),
			Entry("from the middle", []string{"left", "--cascade"}, []string{"tip", "top", "left"}),
			Entry("with a named dependent", []string{"base", "top", "--cascade"}, []string{"tip", "top", "left", "right", "base"}),
			Entry("named apps without --cascade", []string{"base", "tip", "--force"}, []string{"tip", "base"}),
		)

		DescribeTable("stops on a dependency loop and removes nothing",
			func(name string, extra ...string) {
				writeApps(map[string][]string{"base": nil, "a": {"c", "base"}, "b": {"a"}, "c": {"b"}})
				_, err := remove(append([]string{name, "--cascade"}, extra...)...)
				Expect(err).To(MatchError(ContainSubstring("dependency loop: a -> c -> b -> a")))
				Expect(remaining()).To(HaveLen(4))
			},
			Entry("in the loop", "a"),
			Entry("below the loop", "base"),
			Entry("in a dry run", "base", "--dry-run"),
			Entry("with --force", "base", "--force"),
		)

		It("doesn't treat an app that lists itself as a loop", func() {
			writeApps(map[string][]string{"self": {"self"}, "top": {"self"}})
			removed, err := remove("self", "--cascade")
			Expect(err).ToNot(HaveOccurred())
			Expect(removed).To(Equal([]string{"top", "self"}))
		})
	})

	Describe("Case sensitivity", func() {
		var appsConfigPath string

		BeforeEach(func() {
			appsConfigPath = filepath.Join(configDir, "applications.yaml")

			// Create initial configuration
			initialConfig := struct {
				Applications []types.AppConfig `yaml:"applications"`
			}{
				Applications: []types.AppConfig{
					{
						BaseConfig: types.BaseConfig{
							Name:        "Test-App",
							Description: "Test application",
							Category:    "test",
						},
					},
				},
			}

			data, err := yaml.Marshal(initialConfig)
			Expect(err).ToNot(HaveOccurred())

			err = os.WriteFile(appsConfigPath, data, 0600)
			Expect(err).ToNot(HaveOccurred())
		})

		It("should handle case-insensitive application names", func() {
			cmd := commands.NewRemoveCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"test-app", "--no-backup"}) // lowercase

			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())

			// Verify the application was removed
			data, err := readApplicationTree(configDir)
			Expect(err).ToNot(HaveOccurred())

			var config struct {
				Applications []types.AppConfig `yaml:"applications"`
			}
			err = yaml.Unmarshal(data, &config)
			Expect(err).ToNot(HaveOccurred())

			Expect(config.Applications).To(HaveLen(0))
		})
	})
})

// readApplicationTree presents the canonical files as a list for the removal assertions.
// backedUpFiles names the application files in all backups that commands made
// before a change.
func backedUpFiles(home string) []string {
	GinkgoHelper()
	manager := backup.NewBackupManager(devexpaths.ForHome(home).Config)
	backups, err := manager.ListBackups("pre-operation", 0)
	Expect(err).NotTo(HaveOccurred())
	var names []string
	for _, saved := range backups {
		sums, err := manager.BackupChecksums(saved.ID)
		Expect(err).NotTo(HaveOccurred())
		for file := range sums {
			if file.Part == backup.PartDefaults {
				names = append(names, file.Path)
			}
		}
	}
	return names
}

func readApplicationTree(dir string) ([]byte, error) {
	apps, err := config.LoadApplicationConfigs(dir)
	if err != nil {
		return nil, err
	}
	legacy := make([]types.AppConfig, 0, len(apps))
	for _, app := range apps {
		legacy = append(legacy, app.ToLegacyAppConfig())
	}
	return yaml.Marshal(struct {
		Applications []types.AppConfig `yaml:"applications"`
	}{legacy})
}
