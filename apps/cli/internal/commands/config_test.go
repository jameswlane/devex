package commands_test

import (
	"bytes"
	"encoding/json"
	"fmt"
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

	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/mocks"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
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
		// validate reads the applications list from viper.
		viper.Reset()
		DeferCleanup(viper.Reset)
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
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)

			Expect(cmd.Use).To(Equal("config"))
			Expect(cmd.Short).To(ContainSubstring("Manage DevEx configuration files"))
			Expect(cmd.RunE).ToNot(BeNil())
		})

		It("should have expected subcommands", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)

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
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"show"})

			err := cmd.Execute()
			Expect(err).ToNot(HaveOccurred())
		})

		It("should support different output formats", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)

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
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			})

			It("should support strict validation", func() {
				// No plugin is installed, so a section of the user's own would fail (#1469).
				Expect(os.WriteFile(filepath.Join(configDir, "applications.yaml"), []byte("applications: []\n"), 0o600)).To(Succeed())
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate", "--strict"})

				err := cmd.Execute()
				Expect(err).ToNot(HaveOccurred())
			})

			// validateInvalidFile runs config validate on a config file with this content, which must be invalid.
			validateInvalidFile := func(name, content string) (string, config.ValidationResult) {
				// No plugin is installed, so the shared fixture's apt section would add a warning on Linux.
				Expect(os.WriteFile(filepath.Join(configDir, "applications.yaml"), []byte("applications: []\n"), 0o600)).To(Succeed())
				viper.Reset()
				DeferCleanup(viper.Reset)
				cfgFile := filepath.Join(tempDir, name)
				Expect(os.WriteFile(cfgFile, []byte(content), 0o600)).To(Succeed())
				viper.SetConfigFile(cfgFile)
				Expect(viper.ReadInConfig()).To(Succeed())

				var out bytes.Buffer
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetOut(&out)
				cmd.SetErr(io.Discard)
				cmd.SetArgs([]string{"validate", "--format", "json"})
				Expect(cmd.Execute()).NotTo(Succeed())

				var report config.ValidationResult
				Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
				Expect(report.Valid).To(BeFalse())
				return cfgFile, report
			}

			It("reports the file line and column for a malformed inline application (#1539)", func() {
				content := "# one\n# two\n# three\nstack: {}\n\napplications:\n  - git\n  - name: my-tool\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [my-tool]\n"
				cfgFile, report := validateInvalidFile("c.yaml", content)
				Expect(report.Diagnostics).To(ConsistOf(And(
					HaveField("File", cfgFile),
					HaveField("Message", ContainSubstring(`unknown field "nonsense" in install option for provider "apt" (line 11, column 9)`)),
				)))
			})

			It("reports malformed inline plugin commands once through config validate", func() {
				DeferCleanup(types.PinCatalogOSForTesting("linux"))
				content := "applications:\n  - name: inline-plugin\n    install:\n      - provider: plugin\n        platforms: [linux]\n        plugin:\n          packages: [package-manager-docker, ensure-installed]\n          options:\n            uninstall_command: package-manager-docker@badver remove-engine\n            upgrade_command: package-manager-docker@badver upgrade-engine\n"
				cfgFile, report := validateInvalidFile("plugin-inline.yaml", content)
				Expect(report.Diagnostics).To(ConsistOf(
					And(HaveField("File", cfgFile), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.uninstall_command"), HaveField("Message", ContainSubstring("invalid minimum version"))),
					And(HaveField("File", cfgFile), HaveField("Category", config.CategorySchema), HaveField("Field", "install[0].plugin.options.upgrade_command"), HaveField("Message", ContainSubstring("invalid minimum version"))),
				))
			})

			It("says that no manifest declares a stack role when there is a provider list", func() {
				DeferCleanup(providers.PinForTesting(providers.Provider{Name: "apt", Plugin: "package-manager-apt", Roles: []string{"system-packages"}}))
				viper.Set("stack", map[string]any{"vcs-host": "github"})
				DeferCleanup(func() { viper.Set("stack", nil) })
				var out bytes.Buffer
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
					cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate"})
				Expect(cmd.Execute()).To(Succeed())
			})

			It("prints valid JSON with stable categories for --format json and still fails", func() {
				withProblems := *settings
				withProblems.ApplicationOverrides = []types.CrossPlatformApp{
					{Name: "C", Install: []types.InstallOption{{Provider: "aptt", Platforms: []string{"linux"}, Config: map[string]any{"packages": []string{"c"}}}}},
				}
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, withProblems, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				var out bytes.Buffer
				cmd.SetOut(&out)
				cmd.SetArgs([]string{"validate", "--format", "json"})

				Expect(cmd.Execute()).To(Succeed())
				Expect(json.Valid(out.Bytes())).To(BeTrue(), out.String())
				Expect(out.String()).To(ContainSubstring(`"valid": true`))
			})

			It("fails strict validation only for an unchecked section the user defined (#1469)", func() {
				testhelper.SetProfileEnv(GinkgoT(), tempDir)
				DeferCleanup(types.PinCatalogOSForTesting("linux"))
				DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}))
				validate := func() (config.ValidationResult, error) {
					cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
					var out bytes.Buffer
					cmd.SetOut(&out)
					cmd.SetErr(io.Discard)
					cmd.SetArgs([]string{"validate", "--strict", "--format", "json"})
					err := cmd.Execute()
					var report config.ValidationResult
					Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
					return report, err
				}
				report, err := validate()
				Expect(err).NotTo(HaveOccurred(), "%v", report.Diagnostics)
				Expect(report.Valid).To(BeTrue())

				file := filepath.Join(settings.GetUserConfigDir(), "applications", "tools", "pg.yaml")
				Expect(os.MkdirAll(filepath.Dir(file), 0o750)).To(Succeed())
				Expect(os.WriteFile(file, []byte("name: my-pg\ndescription: d\ncategory: tools\ninstall:\n  - provider: docker\n    platforms: [linux]\n    docker:\n      image: postgres:16\n      not_a_field: true\n"), 0o600)).To(Succeed())
				report, err = validate()
				Expect(err).To(HaveOccurred())
				Expect(report.Valid).To(BeFalse())
				Expect(report.Diagnostics).To(ConsistOf(And(HaveField("Category", config.CategoryPluginUnvalidated), HaveField("File", file),
					HaveField("Field", "my-pg install[0].docker"), HaveField("Message", ContainSubstring("package-manager-docker is not installed")))))
			})

			Describe("the applications list in config.yaml (#1450)", func() {
				var file string
				validate := func(content string) (config.ValidationResult, error) {
					testhelper.SetProfileEnv(GinkgoT(), tempDir)
					DeferCleanup(types.PinCatalogOSForTesting("linux"))
					DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{OS: "linux", Distribution: "ubuntu"}))
					viper.Reset()
					DeferCleanup(viper.Reset)
					viper.Set("offline", true)
					file = filepath.Join(tempDir, "config.yaml")
					Expect(os.WriteFile(file, []byte(content), 0o600)).To(Succeed())
					viper.SetConfigFile(file)
					Expect(viper.ReadInConfig()).To(Succeed())
					cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
					var out bytes.Buffer
					cmd.SetOut(&out)
					cmd.SetErr(io.Discard)
					cmd.SetArgs([]string{"validate", "--format", "json"})
					err := cmd.Execute()
					var report config.ValidationResult
					Expect(json.Unmarshal(out.Bytes(), &report)).To(Succeed(), out.String())
					return report, err
				}

				DescribeTable("fails with the error an install reports", func(content, message string) {
					report, err := validate(content)
					Expect(err).To(MatchError(ContainSubstring("validation failed")))
					Expect(report.Diagnostics).To(ConsistOf(And(HaveField("Severity", config.SeverityError), HaveField("File", file),
						HaveField("Message", HavePrefix(message)))))
				},
					Entry("for a malformed definition", "applications:\n  - name: my-tool\n    install:\n      - provider: apt\n        nonsense: true\n        apt:\n          packages: [my-tool]\n",
						`invalid application definition: unknown field "nonsense" in install option for provider "apt"`),
					Entry("for an unknown application", "applications: [git, no-such-app]\n", "applications not found: no-such-app"),
				)

				It("finds names in the shipped catalog", func() {
					report, err := validate("applications: [git, neovim]\n")
					Expect(err).NotTo(HaveOccurred(), "%v", report.Diagnostics)
				})
			})

			It("rejects unsupported validate formats", func() {
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate", "--format", "xml"})
				Expect(cmd.Execute()).To(MatchError(ContainSubstring("unsupported output format")))
			})

			It("prints real JSON for config show --format json", func() {
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, withProblems, nil)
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

				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate"})
				err := cmd.Execute()
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring("validation failed"))
			})
		})

		Context("with missing required files", func() {
			It("accepts an empty optional configuration tree", func() {
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
				cmd.SetArgs([]string{"validate"})

				err := cmd.Execute()
				Expect(err).NotTo(HaveOccurred())
			})

			It("loads the offline catalog without devex init and prints unmatched depends_on notes in table and JSON (#1400)", func() {
				probePath := filepath.Join(settings.GetUserConfigDir(), "applications", "ai-agents", "probe.yaml")
				Expect(os.MkdirAll(filepath.Dir(probePath), 0o750)).To(Succeed())
				// On Linux the option would add a warning, as no plugin is installed (#1469).
				DeferCleanup(types.PinCatalogOSForTesting("darwin"))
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
				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, bare, nil)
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
				jsonCmd := commands.NewConfigCmdWithPluginProvider(mockRepo, bare, nil)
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
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			editCmd := findSubcommand(cmd, "edit")

			Expect(editCmd).ToNot(BeNil())
			Expect(editCmd.Use).To(Equal("edit [config-type]"))
		})

		It("should support editor flag", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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

				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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

				cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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

	Describe("config diff subcommand (#1417)", func() {
		var userDir, appDir string
		BeforeEach(func() {
			testhelper.SetProfileEnv(GinkgoT(), tempDir)
			userDir = settings.GetUserConfigDir()
			appDir = filepath.Join(userDir, "applications", "tools")
			Expect(os.MkdirAll(appDir, 0o750)).To(Succeed())
			// The shipped tree is never compared, also when a backup holds it.
			// On Windows it moves when SetProfileEnv sets LOCALAPPDATA.
			Expect(os.MkdirAll(settings.GetConfigDir(), 0o750)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(settings.GetConfigDir(), "applications.yaml"), []byte("applications: []\n"), 0o600)).To(Succeed())
			for _, name := range []string{"changed", "removed", "same"} {
				Expect(os.WriteFile(filepath.Join(appDir, name+".yaml"), []byte("name: "+name+"\n"), 0o600)).To(Succeed())
			}
		})
		run := func(args ...string) (string, error) {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(args)
			return captureCmdStdout(cmd.Execute)
		}
		backUp := func(args ...string) string {
			_, err := run(append([]string{"backup", "create"}, args...)...)
			Expect(err).NotTo(HaveOccurred())
			list, err := backup.NewBackupManager(filepath.Dir(userDir)).ListBackups("", 1)
			Expect(err).NotTo(HaveOccurred())
			Expect(list).To(HaveLen(1))
			return list[0].ID
		}
		edit := func() {
			Expect(os.WriteFile(filepath.Join(appDir, "changed.yaml"), []byte("name: edited\n"), 0o600)).To(Succeed())
			Expect(os.WriteFile(filepath.Join(appDir, "added.yaml"), []byte("name: added\n"), 0o600)).To(Succeed())
			Expect(os.Remove(filepath.Join(appDir, "removed.yaml"))).To(Succeed())
		}
		// fakeTool records the arguments it gets, one per line, and whether
		// both files exist while it runs.
		fakeTool := func(name string, status int) (path, log string) {
			if runtime.GOOS == "windows" {
				Skip("the stand-in tool is a shell script")
			}
			dir := filepath.Join(GinkgoT().TempDir(), "with space")
			Expect(os.MkdirAll(dir, 0o750)).To(Succeed())
			path, log = filepath.Join(dir, name), filepath.Join(dir, "log")
			script := fmt.Sprintf("#!/bin/sh\nfor a; do printf '%%s\\n' \"$a\"; case $a in /*) cat \"$a\";; esac; done >>'%s'\nexit %d\n", log, status)
			Expect(os.WriteFile(path, []byte(script), 0o700)).To(Succeed())
			GinkgoT().Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			return path, log
		}

		DescribeTable("compares each file with its own copy in the latest backup", func(args ...string) {
			tool, log := fakeTool("mydiff", 1)
			backUp(args...)
			edit()

			output, err := run("diff", "--tool", tool)

			Expect(err).NotTo(HaveOccurred())
			added, changed, removed := filepath.Join("applications", "tools", "added.yaml"), filepath.Join("applications", "tools", "changed.yaml"), filepath.Join("applications", "tools", "removed.yaml")
			Expect(output).To(And(
				ContainSubstring(added+": not in the backup"),
				ContainSubstring("Comparing "+changed),
				ContainSubstring(removed+": only in the backup"),
				Not(ContainSubstring("same.yaml")), Not(ContainSubstring("applications.yaml")), Not(ContainSubstring("No differences"))))
			recorded, err := os.ReadFile(log)
			Expect(err).NotTo(HaveOccurred())
			lines := strings.Split(strings.TrimSpace(string(recorded)), "\n")
			Expect(lines).To(HaveLen(4))
			Expect(lines[0]).To(HaveSuffix(changed))
			Expect(lines[1:]).To(Equal([]string{"name: changed", filepath.Join(userDir, changed), "name: edited"}))
			Expect(lines[0]).NotTo(BeAnExistingFile(), "the backup's copy is removed afterwards")
		},
			Entry("compressed"),
			Entry("uncompressed", "--compress=false"),
		)

		It("says when nothing differs, and what backups don't hold", func() {
			backUp()
			output, err := run("diff")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(ContainSubstring("No differences found"), ContainSubstring("Only the files in "+userDir+" were compared")))
		})

		It("compares with the latest backup that holds the user configuration", func() {
			id := backUp()
			edit()
			_, err := backup.NewBackupManager(filepath.Dir(userDir)).CreateBackup(backup.BackupOptions{Type: "pre-operation", Parts: []backup.Part{backup.PartDefaults}})
			Expect(err).NotTo(HaveOccurred())
			output, err := run("diff")
			Expect(err).NotTo(HaveOccurred())
			Expect(output).To(And(ContainSubstring(id), ContainSubstring("changed.yaml")))
		})

		It("accepts a backup ID as an argument or with --backup", func() {
			first := backUp()
			edit()
			backUp()
			latest, err := run("diff")
			Expect(err).NotTo(HaveOccurred())
			Expect(latest).To(ContainSubstring("No differences found"))
			for _, args := range [][]string{{"diff", first}, {"diff", "--backup", first}} {
				output, err := run(args...)
				Expect(err).NotTo(HaveOccurred())
				Expect(output).To(And(ContainSubstring("backup "+first), ContainSubstring("removed.yaml: only in the backup")))
			}
			_, err = run("diff", first, "--backup", "other")
			Expect(err).To(MatchError(ContainSubstring("two backups named")))
		})

		DescribeTable("runs VS Code so that it waits and compares", func(tool string) {
			_, log := fakeTool("code", 0)
			backUp()
			edit()
			_, err := run("diff", "--tool", tool)
			Expect(err).NotTo(HaveOccurred())
			recorded, err := os.ReadFile(log)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(recorded)).To(HavePrefix("--wait\n--diff\n" + string(filepath.Separator)))
		},
			Entry("as the help shows it", "code --diff"),
			Entry("by name", "code"),
		)

		It("keeps quoted parts of --tool together", func() {
			tool, log := fakeTool("mydiff", 1)
			backUp()
			edit()
			_, err := run("diff", "--tool", `"`+tool+`" --label 'old copy'`)
			Expect(err).NotTo(HaveOccurred())
			recorded, err := os.ReadFile(log)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(recorded)).To(HavePrefix("--label\nold copy\n" + string(filepath.Separator)))
			_, err = run("diff", "--tool", `"`+tool)
			Expect(err).To(MatchError(ContainSubstring("unclosed quote")))
		})

		It("reports an editor that fails, and a tool that is missing", func() {
			fakeTool("code", 1)
			backUp()
			edit()
			_, err := run("diff", "--tool", "code --diff")
			Expect(err).To(MatchError(ContainSubstring("exit status 1")))
			_, err = run("diff", "--tool", "no-such-diff-tool -x")
			Expect(err).To(MatchError(ContainSubstring("diff tool not found")))
		})

		It("explains a missing backup", func() {
			_, err := run("diff")
			Expect(err).To(MatchError(ContainSubstring("devex config backup create")))
			backUp()
			_, err = run("diff", "nope")
			Expect(err).To(MatchError(And(ContainSubstring("backup nope not found"), ContainSubstring("devex config backup list"))))
			_, err = run("diff", filepath.Join(appDir, "same.yaml"))
			Expect(err).To(MatchError(ContainSubstring("invalid backup id")))
		})

		It("lists the same backups in config show", func() {
			id := backUp()
			output, err := run("show", "--format", "json")
			Expect(err).NotTo(HaveOccurred())
			var summary commands.ConfigSummary
			Expect(json.Unmarshal([]byte(output), &summary)).To(Succeed(), output)
			Expect(summary.Backups).To(Equal([]string{id}))
		})
	})

	Describe("Flag parsing", func() {
		It("should parse format flag for show command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			showCmd := findSubcommand(cmd, "show")

			err := showCmd.ParseFlags([]string{"--format", "json"})
			Expect(err).ToNot(HaveOccurred())

			formatFlag := showCmd.Flags().Lookup("format")
			Expect(formatFlag.Value.String()).To(Equal("json"))
		})

		It("should parse detailed flag for show command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			showCmd := findSubcommand(cmd, "show")

			err := showCmd.ParseFlags([]string{"--detailed"})
			Expect(err).ToNot(HaveOccurred())

			detailedFlag := showCmd.Flags().Lookup("detailed")
			Expect(detailedFlag.Value.String()).To(Equal("true"))
		})

		It("should reject the removed fix flag for validate command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			validateCmd := findSubcommand(cmd, "validate")

			err := validateCmd.ParseFlags([]string{"--fix"})
			Expect(err).To(MatchError(ContainSubstring("unknown flag: --fix")))
			Expect(validateCmd.Flags().Lookup("fix")).To(BeNil())
			Expect(validateCmd.Long).ToNot(ContainSubstring("--fix"))
		})

		It("should parse strict flag for validate command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			validateCmd := findSubcommand(cmd, "validate")

			err := validateCmd.ParseFlags([]string{"--strict"})
			Expect(err).ToNot(HaveOccurred())

			strictFlag := validateCmd.Flags().Lookup("strict")
			Expect(strictFlag.Value.String()).To(Equal("true"))
		})
	})

	Describe("Error handling", func() {
		It("should handle invalid config types for edit command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
			cmd.SetArgs([]string{"edit", "invalid-type"})

			err := cmd.Execute()
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unknown configuration type"))
		})

		It("should handle invalid format for show command", func() {
			cmd := commands.NewConfigCmdWithPluginProvider(mockRepo, *settings, nil)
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
