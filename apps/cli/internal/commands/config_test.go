package commands_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var _ = Describe("Config Command", func() {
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
		tempDir, err = os.MkdirTemp("", "devex-config-test")
		Expect(err).ToNot(HaveOccurred())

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

	Describe("Main config command", func() {
		It("should create config command with correct properties", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)

			Expect(cmd.Use).To(Equal("config"))
			Expect(cmd.Short).To(ContainSubstring("Manage DevEx configuration files"))
			Expect(cmd.RunE).ToNot(BeNil())
		})

		It("should have expected subcommands", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)

			subcommands := cmd.Commands()
			subcommandNames := make([]string, len(subcommands))
			for i, subcmd := range subcommands {
				subcommandNames[i] = subcmd.Name()
			}

			Expect(subcommandNames).To(ContainElements("show", "edit", "validate", "diff"))
		})
	})

	Describe("config show subcommand", func() {
		BeforeEach(func() {
			// Create test configuration files
			testConfigs := map[string]string{
				"applications.yaml": `applications:
  - name: git
    category: development`,
				"environment.yaml": `shell: bash
languages:
  - node
  - python`,
				"system.yaml": `configure_git: true
configure_ssh: false`,
			}

			for filename, content := range testConfigs {
				path := filepath.Join(configDir, filename)
				err := os.WriteFile(path, []byte(content), 0600)
				Expect(err).ToNot(HaveOccurred())
			}
		})

		It("should show configuration status in table format", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"show"})

			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())
		})

		It("should support different output formats", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)

			// Test YAML format
			cmd.SetArgs([]string{"show", "--format", "yaml"})
			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())

			// Test JSON format
			cmd.SetArgs([]string{"show", "--format", "json"})
			err = cmd.Execute()
			Expect(err).ToNot(HaveOccurred())
		})

		It("should support detailed output", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"show", "--detailed"})

			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())
		})
	})

	Describe("config validate subcommand", func() {
		Context("with valid configuration files", func() {
			BeforeEach(func() {
				// Create valid test configuration files
				testConfigs := map[string]interface{}{
					"applications.yaml": map[string]interface{}{
						"applications": []map[string]interface{}{
							{
								"name":        "git",
								"category":    "development",
								"description": "Version control",
								"install": []map[string]interface{}{
									{
										"provider":  "apt",
										"platforms": []string{"linux"},
										"apt":       map[string]interface{}{"packages": []string{"git"}},
									},
								},
							},
						},
					},
					"environment.yaml": map[string]interface{}{
						"shell":     "bash",
						"languages": []string{"node", "python"},
					},
					"system.yaml": map[string]interface{}{
						"git": []interface{}{},
						"ssh": map[string]interface{}{},
					},
				}

				for filename, content := range testConfigs {
					data, err := yaml.Marshal(content)
					Expect(err).ToNot(HaveOccurred())

					path := filepath.Join(configDir, filename)
					err = os.WriteFile(path, data, 0600)
					Expect(err).ToNot(HaveOccurred())
				}
			})

			It("should validate successfully", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			})

			It("should support strict validation", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate", "--strict"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			})

			It("says that no manifest declares a stack role when there is a provider list", func() {
				DeferCleanup(providers.PinForTesting(providers.Provider{Name: "apt", Plugin: "package-manager-apt", Roles: []string{"system-packages"}}))
				viper.Set("stack", map[string]any{"vcs-host": "github"})
				DeferCleanup(func() { viper.Set("stack", nil) })
				var out bytes.Buffer
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetOut(&out)
				cmd.SetErr(io.Discard)
				cmd.SetArgs([]string{"validate", "--strict", "--format", "json"})
				Expect(cmd.Execute()).NotTo(Succeed())
				var report config.ValidationResult
				Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
				Expect(report.Diagnostics).To(ContainElement(And(HaveField("Field", "stack.vcs-host"),
					HaveField("Message", ContainSubstring(`no available plugin manifest declares the "vcs-host" role`)))))
			})

			It("fails strict validation of a stack provider it could not check (#934)", func() {
				DeferCleanup(providers.PinForTesting())
				viper.Set("stack", map[string]any{"system-packages": "aptt", "desktop-apps": "native"})
				DeferCleanup(func() { viper.Set("stack", nil) })
				run := func(args ...string) (config.ValidationResult, error) {
					var out bytes.Buffer
					cmd := commands.NewConfigCmd(mockRepo, *settings)
					cmd.SetOut(&out)
					cmd.SetErr(io.Discard)
					cmd.SetArgs(append([]string{"validate", "--format", "json"}, args...))
					runErr := cmd.Execute()
					var report config.ValidationResult
					Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
					return report, runErr
				}
				stackRole := func(severity config.Severity) OmegaMatcher {
					return And(HaveField("Category", config.CategoryProviderUnchecked), HaveField("Field", "stack.system-packages"),
						HaveField("Severity", severity), HaveField("Message", ContainSubstring(`provider "aptt" could not be checked`)))
				}

				report, err := run("--strict")
				Expect(err).To(HaveOccurred())
				Expect(report.Valid).To(BeFalse())
				Expect(report.Diagnostics).To(ContainElement(stackRole(config.SeverityError)))
				Expect(report.Diagnostics).NotTo(ContainElement(HaveField("Field", "stack.desktop-apps")))

				report, err = run()
				Expect(err).NotTo(HaveOccurred())
				Expect(report.Diagnostics).To(ContainElement(stackRole(config.SeverityWarning)))
			})

			It("rejects file arguments instead of ignoring them", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				cmd.SetArgs([]string{"validate", filepath.Join(configDir, "applications.yaml")})

				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("unknown command"))
			})
		})

		Context("with invalid configuration files", func() {
			BeforeEach(func() {
				// Create invalid YAML
				invalidYaml := "invalid: yaml: content: ["
				path := filepath.Join(configDir, "applications.yaml")
				err := os.WriteFile(path, []byte(invalidYaml), 0600)
				Expect(err).ToNot(HaveOccurred())
			})

			It("should detect validation errors", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate"})

				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("validation failed"))
			})
		})

		Context("with canonical directory configuration", func() {
			BeforeEach(func() {
				Expect(config.WriteDefaultConfig(configDir)).To(Succeed())
			})

			It("validates the shipped tree", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate"})
				Expect(cmd.Execute()).To(Succeed())
			})

			It("prints valid JSON with stable categories for --format json and still fails", func() {
				withProblems := *settings
				withProblems.ApplicationOverrides = []types.CrossPlatformApp{
					{Name: "C", Install: []types.InstallOption{{Provider: "aptt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"c"}}}}},
				}
				cmd := commands.NewConfigCmd(mockRepo, withProblems)
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetArgs([]string{"validate", "--format", "json"})

				err := cmd.Execute()

				Expect(err).To(MatchError(ContainSubstring("validation failed")))
				Expect(json.Valid(out.Bytes())).To(BeTrue(), out.String())
				var result map[string]any
				Expect(json.Unmarshal(out.Bytes(), &result)).To(Succeed())
				Expect(result).To(HaveKeyWithValue("valid", false))
				Expect(out.String()).To(ContainSubstring(`"category": "install_method_unknown"`))
				Expect(out.String()).NotTo(ContainSubstring("Validating DevEx Configuration"))
			})

			It("prints a valid JSON result for the shipped tree", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetArgs([]string{"validate", "--format", "json"})

				Expect(cmd.Execute()).To(Succeed())
				Expect(json.Valid(out.Bytes())).To(BeTrue(), out.String())
				Expect(out.String()).To(ContainSubstring(`"valid": true`))
			})

			It("rejects unsupported validate formats", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate", "--format", "xml"})
				Expect(cmd.Execute()).To(MatchError(ContainSubstring("unsupported output format")))
			})

			It("prints real JSON for config show --format json", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"show", "--format", "json"})

				var err error
				output := captureStatusStdout(func() { err = cmd.Execute() })

				Expect(err).NotTo(HaveOccurred())
				Expect(json.Valid([]byte(output))).To(BeTrue(), output)
				Expect(output).To(ContainSubstring(`"config_dir"`))
			})

			It("fails on a dependency cycle and an unknown install method, naming them", func() {
				withProblems := *settings
				withProblems.ApplicationOverrides = []types.CrossPlatformApp{
					{Name: "A", DependsOn: []string{"B"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"a"}}}}},
					{Name: "B", DependsOn: []string{"A"}, Install: []types.InstallOption{{Provider: "apt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"b"}}}}},
					{Name: "C", Install: []types.InstallOption{{Provider: "aptt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"c"}}}}},
				}
				cmd := commands.NewConfigCmd(mockRepo, withProblems)
				cmd.SetArgs([]string{"validate"})

				var err error
				output := captureStatusStdout(func() { err = cmd.Execute() })

				Expect(err).To(MatchError(ContainSubstring("validation failed")))
				Expect(output).To(ContainSubstring("dependency cycle: A -> B -> A"))
				Expect(output).To(ContainSubstring(`unknown provider "aptt"`))
			})

			It("detects content errors in nested application files", func() {
				path := filepath.Join(configDir, "applications", "development", "git.yaml")
				content := []byte("description: Missing name\ninstall:\n  - provider: apt\n    platforms: [linux]\n    apt:\n      packages: [git]\n")
				Expect(os.WriteFile(path, content, 0600)).To(Succeed())

				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate"})
				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("validation failed"))
			})
		})

		Context("with missing required files", func() {
			It("accepts an empty optional configuration tree", func() {
				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"validate"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})

			It("loads the offline catalog without devex init and prints unmatched depends_on notes in table and JSON (#1400)", func() {
				probePath := filepath.Join(settings.GetUserConfigDir(), "applications", "ai-agents", "probe.yaml")
				Expect(os.MkdirAll(filepath.Dir(probePath), 0o750)).To(Succeed())
				Expect(os.WriteFile(probePath, []byte(`name: Probe Agent
description: Probe
category: AI Coding Agents
depends_on:
  - gh
  - codex
  - '@openai/codex'
  - codex@latest
  - typo-dep
install:
  - provider: apt
    platforms: [linux]
    apt:
      packages: [probe]
`), 0o600)).To(Succeed())

				// main starts this command with settings that hold only the home.
				bare := config.CrossPlatformSettings{HomeDir: settings.HomeDir}

				var tableOut bytes.Buffer
				cmd := commands.NewConfigCmd(mockRepo, bare)
				cmd.SetOut(&tableOut)
				cmd.SetArgs([]string{"validate"})
				Expect(cmd.Execute()).To(Succeed())

				table := tableOut.String()
				Expect(table).To(ContainSubstring(`  Note: "codex@latest" matches no application, package or tool in the catalog, so DevEx doesn't install it in ` + probePath + `.depends_on[3]`))
				Expect(table).To(ContainSubstring(`  Note: "typo-dep" matches no application, package or tool in the catalog, so DevEx doesn't install it in ` + probePath + `.depends_on[4]`))
				Expect(table).NotTo(ContainSubstring(`"gh"`))
				Expect(table).NotTo(ContainSubstring(`"codex"`))
				Expect(table).NotTo(ContainSubstring(`"@openai/codex"`))
				Expect(table).To(ContainSubstring("All configuration files are valid!"))

				var jsonOut bytes.Buffer
				jsonCmd := commands.NewConfigCmd(mockRepo, bare)
				jsonCmd.SetOut(&jsonOut)
				jsonCmd.SetArgs([]string{"validate", "--format", "json"})
				Expect(jsonCmd.Execute()).To(Succeed())

				var report config.ValidationResult
				Expect(json.Unmarshal(jsonOut.Bytes(), &report)).To(Succeed())
				Expect(report.Valid).To(BeTrue())
				Expect(report.Errors).To(Equal(0))
				Expect(report.Infos).To(Equal(2))
				Expect(report.Diagnostics).To(ConsistOf(
					And(HaveField("Category", config.CategoryDependencyNative), HaveField("Severity", config.SeverityInfo), HaveField("Field", "depends_on[3]"), HaveField("Message", ContainSubstring(`"codex@latest"`))),
					And(HaveField("Category", config.CategoryDependencyNative), HaveField("Severity", config.SeverityInfo), HaveField("Field", "depends_on[4]"), HaveField("Message", ContainSubstring(`"typo-dep"`))),
				))
			})
		})
	})

	Describe("config edit subcommand", func() {
		It("should have correct usage", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			editCmd := findSubcommand(cmd, "edit")

			Expect(editCmd).ToNot(BeNil())
			Expect(editCmd.Use).To(Equal("edit [config-type]"))
		})

		It("should support editor flag", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			editCmd := findSubcommand(cmd, "edit")

			editorFlag := editCmd.Flags().Lookup("editor")
			Expect(editorFlag).ToNot(BeNil())
			Expect(editorFlag.Shorthand).To(Equal("e"))
		})

		Context("when creating missing config files", func() {
			It("should create files if they don't exist", func() {
				// Set EDITOR to a command that exits cleanly without interactive input
				editor := "touch"
				if runtime.GOOS == "windows" {
					noopEditor := filepath.Join(GinkgoT().TempDir(), "noop-editor.cmd")
					Expect(os.WriteFile(noopEditor, []byte("@exit /b 0\r\n"), 0o700)).To(Succeed())
					editor = noopEditor
				}
				GinkgoT().Setenv("EDITOR", editor)

				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"edit", "applications"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())

				// Verify a canonical file was created
				appPath := filepath.Join(configDir, "applications", "development", "git.yaml")
				Expect(appPath).To(BeAnExistingFile())
				Expect(filepath.Join(configDir, "applications.yaml")).NotTo(BeAnExistingFile())
			})

			It("runs the editor in the config directory with relative paths, so the Windows command line stays short", func() {
				if runtime.GOOS == "windows" {
					Skip("records arguments with a POSIX shell script")
				}
				record := filepath.Join(GinkgoT().TempDir(), "editor-args")
				editor := filepath.Join(GinkgoT().TempDir(), "record-editor")
				Expect(os.WriteFile(editor, []byte("#!/bin/sh\npwd -P > \""+record+"\"\nprintf '%s\\n' \"$@\" >> \""+record+"\"\n"), 0o700)).To(Succeed())
				GinkgoT().Setenv("EDITOR", editor)

				cmd := commands.NewConfigCmd(mockRepo, *settings)
				cmd.SetArgs([]string{"edit", "applications"})
				Expect(cmd.Execute()).To(Succeed())

				data, err := os.ReadFile(record)
				Expect(err).NotTo(HaveOccurred())
				lines := strings.Split(strings.TrimSpace(string(data)), "\n")
				resolvedConfigDir, err := filepath.EvalSymlinks(configDir)
				Expect(err).NotTo(HaveOccurred())
				Expect(lines[0]).To(Equal(resolvedConfigDir))
				Expect(len(lines)).To(BeNumerically(">", 1))
				for _, arg := range lines[1:] {
					Expect(filepath.IsAbs(arg)).To(BeFalse(), arg)
					Expect(filepath.Join(configDir, arg)).To(BeAnExistingFile())
				}
			})
		})
	})

	Describe("config diff subcommand", func() {
		var backupDir string

		BeforeEach(func() {
			backupDir = filepath.Join(configDir, "backups")
			err := os.MkdirAll(backupDir, 0750)
			Expect(err).ToNot(HaveOccurred())

			// Create a backup file
			backupContent := struct {
				Applications []types.AppConfig `yaml:"applications"`
			}{
				Applications: []types.AppConfig{
					{
						BaseConfig: types.BaseConfig{
							Name:        "git",
							Description: "Version control",
							Category:    "development",
						},
					},
				},
			}

			data, err := yaml.Marshal(backupContent)
			Expect(err).ToNot(HaveOccurred())

			backupPath := filepath.Join(backupDir, "backup-test.yaml")
			err = os.WriteFile(backupPath, data, 0600)
			Expect(err).ToNot(HaveOccurred())

			// Create current config file
			currentPath := filepath.Join(configDir, "applications.yaml")
			err = os.WriteFile(currentPath, data, 0600)
			Expect(err).ToNot(HaveOccurred())
		})

		It("should have correct usage", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			diffCmd := findSubcommand(cmd, "diff")

			Expect(diffCmd).ToNot(BeNil())
			Expect(diffCmd.Use).To(Equal("diff [backup-file]"))
		})

		It("should support tool flag", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			diffCmd := findSubcommand(cmd, "diff")

			toolFlag := diffCmd.Flags().Lookup("tool")
			Expect(toolFlag).ToNot(BeNil())
			Expect(toolFlag.Shorthand).To(Equal("t"))
		})

		It("should find backup files automatically", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"diff"})

			// This will try to run diff, which might fail in test environment
			// but should not fail due to missing backup files
			err := cmd.Execute()
			// We don't expect success here since diff command might not be available
			// in all test environments, but we should not get backup-related errors
			if err != nil {
				Expect(err.Error()).ToNot(ContainSubstring("no backup files found"))
			}
		})
	})

	Describe("Flag parsing", func() {
		It("should parse format flag for show command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			showCmd := findSubcommand(cmd, "show")

			err := showCmd.ParseFlags([]string{"--format", "json"})
			Expect(err).ToNot(HaveOccurred())

			formatFlag := showCmd.Flags().Lookup("format")
			Expect(formatFlag.Value.String()).To(Equal("json"))
		})

		It("should parse detailed flag for show command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			showCmd := findSubcommand(cmd, "show")

			err := showCmd.ParseFlags([]string{"--detailed"})
			Expect(err).ToNot(HaveOccurred())

			detailedFlag := showCmd.Flags().Lookup("detailed")
			Expect(detailedFlag.Value.String()).To(Equal("true"))
		})

		It("should reject the removed fix flag for validate command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			validateCmd := findSubcommand(cmd, "validate")

			err := validateCmd.ParseFlags([]string{"--fix"})
			Expect(err).To(MatchError(ContainSubstring("unknown flag: --fix")))
			Expect(validateCmd.Flags().Lookup("fix")).To(BeNil())
			Expect(validateCmd.Long).ToNot(ContainSubstring("--fix"))
		})

		It("should parse strict flag for validate command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			validateCmd := findSubcommand(cmd, "validate")

			err := validateCmd.ParseFlags([]string{"--strict"})
			Expect(err).ToNot(HaveOccurred())

			strictFlag := validateCmd.Flags().Lookup("strict")
			Expect(strictFlag.Value.String()).To(Equal("true"))
		})
	})

	Describe("Error handling", func() {
		It("should handle invalid config types for edit command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"edit", "invalid-type"})

			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unknown configuration type"))
		})

		It("should handle missing backup directory for diff command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"diff"})

			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("no backups directory found"))
		})

		It("should handle invalid format for show command", func() {
			cmd := commands.NewConfigCmd(mockRepo, *settings)
			cmd.SetArgs([]string{"show", "--format", "invalid"})

			err := cmd.Execute()
			// Should fall back to table format without error
			Expect(err).ToNot(HaveOccurred())
		})
	})
})

// Helper function to find a subcommand by name
func findSubcommand(parent *cobra.Command, name string) *cobra.Command {
	for _, cmd := range parent.Commands() {
		if cmd.Name() == name {
			return cmd
		}
	}
	return nil
}
