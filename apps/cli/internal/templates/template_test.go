package templates_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/testhelper"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

func TestTemplates(t *testing.T) {
	testhelper.ResolveTempDir()
	// Exercise inherited input isolation even on a clean CI runner.
	t.Setenv("DEVEX_INPUT_DOCKER_LABEL", "x")
	RegisterFailHandler(Fail)
	RunSpecs(t, "Templates Suite")
}

var _ = BeforeEach(func() {
	testhelper.ClearTemplateInputs(GinkgoT())
})

var _ = Describe("Template System", func() {
	var (
		templateManager *templates.TemplateManager
		tempDir         string
	)

	BeforeEach(func() {
		var err error
		tempDir, err = os.MkdirTemp("", "devex-templates-test")
		Expect(err).ToNot(HaveOccurred())
		testhelper.SetProfileEnv(GinkgoT(), tempDir)

		templateManager = templates.NewTemplateManager(tempDir)
	})

	AfterEach(func() {
		if tempDir != "" {
			os.RemoveAll(tempDir)
		}
	})

	Describe("TemplateManager", func() {
		It("should create a new template manager", func() {
			Expect(templateManager).ToNot(BeNil())
		})

		It("should get available built-in templates", func() {
			templates, err := templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())
			Expect(len(templates)).To(BeNumerically(">=", 3)) // flat and directory built-in templates

			// Check that we have the expected templates
			templateNames := make([]string, len(templates))
			for i, template := range templates {
				templateNames[i] = template.Metadata.Name
			}

			expectedTemplates := []string{
				"minimal",
				"backend",
				"full-stack",
			}

			for _, expected := range expectedTemplates {
				Expect(templateNames).To(ContainElement(expected))
			}
		})

		It("should validate template structure", func() {
			templates, err := templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())

			for _, template := range templates {
				err := templateManager.ValidateTemplate(template)
				Expect(err).ToNot(HaveOccurred(), "Template %s should be valid", template.Metadata.Name)

				// Check required metadata
				Expect(template.Metadata.Name).ToNot(BeEmpty())
				Expect(template.Metadata.Description).ToNot(BeEmpty())
				Expect(template.Metadata.Category).ToNot(BeEmpty())
				Expect(template.Metadata.Platforms).ToNot(BeEmpty())

				// Check that all templates have at least one application
				Expect(template.Applications).ToNot(BeEmpty())

				// Check environment settings
				Expect(template.Environment.Shell).ToNot(BeEmpty())
				Expect(template.Environment.Editor).ToNot(BeEmpty())
			}
		})

		It("should get a specific template by name", func() {
			template, err := templateManager.GetTemplate("minimal")
			Expect(err).ToNot(HaveOccurred())
			Expect(template).ToNot(BeNil())
			Expect(template.Metadata.Name).To(Equal("minimal"))
			Expect(template.Metadata.Category).To(Equal("development"))
			Expect(template.Metadata.Icon).To(Equal("⚡"))
		})

		It("should return error for non-existent template", func() {
			template, err := templateManager.GetTemplate("non-existent")
			Expect(err).To(HaveOccurred())
			Expect(template).To(BeNil())
			Expect(err.Error()).To(ContainSubstring("not found"))
		})

		It("returns available templates in deterministic category then name order (#1516)", func() {
			userDir := filepath.Join(devexpaths.ForHome(tempDir).Config, "templates")
			Expect(os.MkdirAll(userDir, 0o750)).To(Succeed())
			for _, tpl := range []struct {
				file, name, category string
			}{
				{"z.yaml", "z-first", "z-cat"},
				{"a2.yaml", "a-two", "a-cat"},
				{"a1.yaml", "a-one", "a-cat"},
				{"m.yaml", "m-mid", "m-cat"},
			} {
				body := "metadata:\n  name: " + tpl.name + "\n  version: 1.0.0\n  description: desc\n  category: " + tpl.category + "\n  platforms: [linux]\n  difficulty: beginner\n"
				Expect(os.WriteFile(filepath.Join(userDir, tpl.file), []byte(body), 0o600)).To(Succeed())
			}

			var firstOrder []string
			for run := range 30 {
				got, err := templateManager.GetAvailableTemplates()
				Expect(err).NotTo(HaveOccurred())
				order := make([]string, len(got))
				for i, item := range got {
					order[i] = item.Metadata.Category + "/" + item.Metadata.Name
					if i > 0 {
						prev := got[i-1]
						Expect(prev.Metadata.Category < item.Metadata.Category ||
							(prev.Metadata.Category == item.Metadata.Category && prev.Metadata.Name <= item.Metadata.Name)).To(
							BeTrue(), "expected %s/%s <= %s/%s on run %d", prev.Metadata.Category, prev.Metadata.Name, item.Metadata.Category, item.Metadata.Name, run)
					}
				}
				if run == 0 {
					firstOrder = order
				} else {
					Expect(order).To(Equal(firstOrder))
				}
			}
		})
	})

	Describe("Built-in Templates", func() {
		var availableTemplates []templates.Template

		BeforeEach(func() {
			var err error
			availableTemplates, err = templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())
		})

		It("should have a minimal template", func() {
			minimalTemplate := findTemplate(availableTemplates, "minimal")
			Expect(minimalTemplate).ToNot(BeNil())
			Expect(minimalTemplate.Metadata.Description).To(ContainSubstring("essential development tools"))
			Expect(minimalTemplate.Metadata.Difficulty).To(Equal("beginner"))
			Expect(minimalTemplate.Applications).To(HaveLen(1)) // Only vim
		})

		It("should load directory templates through the legacy API", func() {
			backendTemplate := findTemplate(availableTemplates, "backend")
			Expect(backendTemplate).ToNot(BeNil())
			Expect(backendTemplate.Metadata.Description).To(ContainSubstring("Backend development environment"))
			Expect(backendTemplate.Applications).To(ContainElement(HaveField("Name", "postgresql")))
		})
	})

	Describe("Template Specs", func() {
		It("should load flat and directory templates as canonical specs", func() {
			specs, err := templateManager.GetAvailableTemplateSpecs()
			Expect(err).ToNot(HaveOccurred())
			Expect(len(specs)).To(BeNumerically(">=", 7))

			Expect(findSpec(specs, "minimal")).ToNot(BeNil())
			Expect(findSpec(specs, "web-development")).ToNot(BeNil())
			Expect(findSpec(specs, "backend")).ToNot(BeNil())
			Expect(findSpec(specs, "full-stack")).ToNot(BeNil())
			Expect(findSpec(specs, "databases")).ToNot(BeNil())
			Expect(findSpec(specs, "server-stack")).ToNot(BeNil())
			Expect(findSpec(specs, "factorio-server")).ToNot(BeNil())
		})

		It("should convert legacy flat templates to install lifecycle steps", func() {
			spec, err := templateManager.GetTemplateSpec("minimal")
			Expect(err).ToNot(HaveOccurred())

			Expect(spec.SchemaVersion).To(Equal(templates.TemplateSchemaVersion))
			Expect(spec.ID).To(Equal("minimal"))
			Expect(spec.Lifecycle).To(HaveKey(templates.LifecycleInstall))
			Expect(spec.Lifecycle[templates.LifecycleInstall]).To(HaveLen(1))
			Expect(spec.Lifecycle[templates.LifecycleInstall][0].App).ToNot(BeNil())
			Expect(spec.Lifecycle[templates.LifecycleInstall][0].App.Name).To(Equal("vim"))
		})

		It("should convert directory templates to install lifecycle steps", func() {
			spec, err := templateManager.GetTemplateSpec("backend")
			Expect(err).ToNot(HaveOccurred())

			Expect(spec.SchemaVersion).To(Equal(templates.TemplateSchemaVersion))
			Expect(spec.ID).To(Equal("backend"))
			Expect(spec.Categories).To(ContainElement("backend"))
			Expect(spec.Lifecycle[templates.LifecycleInstall]).ToNot(BeEmpty())
			Expect(findStepApp(spec.Lifecycle[templates.LifecycleInstall], "postgresql")).ToNot(BeNil())
		})

		It("should load user canonical template specs", func() {
			userTemplatesDir := filepath.Join(devexpaths.ForHome(tempDir).Config, "templates")
			Expect(os.MkdirAll(userTemplatesDir, 0750)).To(Succeed())

			templateFile := filepath.Join(userTemplatesDir, "databases.yaml")
			Expect(os.WriteFile(templateFile, []byte(`
schema_version: devex.template/v1
id: databases
name: Databases
version: 1.0.0
description: Database template
inputs:
  db_password:
    type: text
    prompt: Database password
    sensitive: true
lifecycle:
  install:
    - id: postgres
      order: 10
      app:
        name: PostgreSQL
        category: databases
        installer: docker
        command: install
        args:
          - postgres:16
`), 0600)).To(Succeed())

			spec, err := templateManager.GetTemplateSpec("databases")
			Expect(err).ToNot(HaveOccurred())
			Expect(spec.Inputs["db_password"].Sensitive).To(BeTrue())
			Expect(spec.Lifecycle[templates.LifecycleInstall]).To(HaveLen(1))
		})

		It("should reject specs with unsupported schema versions", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: "devex.template/v0",
				ID:            "bad",
				Name:          "Bad",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unsupported template schema version"))
		})

		DescribeTable("validates a plugin step's min_version",
			func(minVersion string, valid bool) {
				spec := templates.TemplateSpec{
					SchemaVersion: templates.TemplateSchemaVersion,
					ID:            "versioned",
					Name:          "Versioned",
					Version:       "1.0.0",
					Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
						templates.LifecycleMaintain: {{
							ID:     "update",
							Plugin: &templates.TemplatePluginAction{Name: "package-manager-mise", Command: "update", MinVersion: minVersion},
						}},
					},
				}
				err := templateManager.ValidateTemplateSpec(spec)
				if valid {
					Expect(err).NotTo(HaveOccurred())
					return
				}
				Expect(err).To(MatchError(ContainSubstring("min_version")))
			},
			Entry("a release version", "0.2.9", true),
			Entry("a v-prefixed version", "v0.2.9", true),
			Entry("a partial version", "0.2", false),
			Entry("a version range", ">=0.2.9", false),
			Entry("text", "latest", false),
		)

		It("reports the same problem first every time", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "several-problems",
				Name:          "Several problems",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall:  {},
					templates.LifecycleMaintain: {},
				},
				Inputs: map[string]templates.TemplateInput{},
			}
			for _, key := range []string{"echo", "delta", "charlie", "bravo", "alpha"} {
				spec.Inputs[key] = templates.TemplateInput{}
			}
			for range 50 {
				Expect(templateManager.ValidateTemplateSpec(spec)).To(MatchError("input 'alpha' type is required"))
			}

			for _, action := range []templates.LifecycleAction{"echo", "delta", "charlie", "bravo", "alpha"} {
				spec.Lifecycle[action] = nil
			}
			for range 50 {
				Expect(templateManager.ValidateTemplateSpec(spec)).To(MatchError("invalid lifecycle action 'alpha'"))
			}
		})

		It("should reject specs with duplicate step IDs", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "bad",
				Name:          "Bad",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID: "same",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "status",
							},
						},
						{
							ID: "same",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "status",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("duplicate step id"))
		})

		It("should allow the same step ID in different lifecycle actions", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "database",
				Name:          "Database",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID: "postgres",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "install",
							},
						},
					},
					templates.LifecycleMaintain: {
						{
							ID: "postgres",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "restart",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).ToNot(HaveOccurred())
		})

		It("should reject specs with invalid input types", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "bad-input",
				Name:          "Bad Input",
				Version:       "1.0.0",
				Inputs: map[string]templates.TemplateInput{
					"databases": {
						Type:   "multselect",
						Prompt: "Choose databases",
					},
				},
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID: "postgres",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "install",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid type"))
		})

		It("should reject specs with multiple primary actions in one step", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "bad",
				Name:          "Bad",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID: "bad-step",
							App: &templates.TemplateAppAction{
								Name: "App",
							},
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "status",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("exactly one primary action"))
		})

		It("should reject unsupported on_error values", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "bad-policy",
				Name:          "Bad Policy",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID:      "postgres",
							OnError: "ignore",
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "install",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("unsupported on_error value"))
		})

		It("should reject unknown depends_on references during schema validation", func() {
			spec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "bad-dep",
				Name:          "Bad Dependency",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {
						{
							ID:        "postgres",
							DependsOn: []string{"docker"},
							Plugin: &templates.TemplatePluginAction{
								Name:    "package-manager-docker",
								Command: "install",
							},
						},
					},
				},
			}

			err := templateManager.ValidateTemplateSpec(spec)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("depends on unknown step"))
		})

		It("should reject dangerous shell, file, service, and docker arguments", func() {
			base := func(step templates.TemplateStepSpec) templates.TemplateSpec {
				return templates.TemplateSpec{
					SchemaVersion: templates.TemplateSchemaVersion,
					ID:            "bad-inputs",
					Name:          "Bad Inputs",
					Version:       "1.0.0",
					Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
						templates.LifecycleInstall: {step},
					},
				}
			}

			cases := []templates.TemplateStepSpec{
				{
					ID:    "bad-shell",
					Shell: &templates.TemplateShellAction{Command: "../bash"},
				},
				{
					ID: "bad-file",
					File: &templates.TemplateFileAction{
						Operation:   "write",
						Destination: "../profile",
					},
				},
				{
					ID:      "bad-service",
					Service: &templates.TemplateServiceAction{Name: "docker;rm", Action: "start"},
				},
				{
					ID: "bad-port",
					App: &templates.TemplateAppAction{
						Name:      "PostgreSQL",
						Installer: "docker",
						Args:      []string{"postgres:16", "--port=99999:5432"},
					},
				},
			}

			for _, step := range cases {
				err := templateManager.ValidateTemplateSpec(base(step))
				Expect(err).To(HaveOccurred())
			}
		})

		It("should slugify legacy display names when converting to specs", func() {
			legacy := templates.Template{
				Metadata: templates.TemplateMetadata{
					Name:        "Web Development",
					Version:     "1.0.0",
					Description: "Web development template",
					Category:    "development",
					Platforms:   []string{"linux"},
				},
			}

			spec, err := templates.ConvertLegacyTemplateToSpec(legacy)
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.ID).To(Equal("web-development"))
			Expect(spec.Name).To(Equal("Web Development"))
		})

		It("should not add a blank category when converting legacy templates", func() {
			legacy := templates.Template{
				Metadata: templates.TemplateMetadata{
					Name:        "Uncategorized",
					Version:     "1.0.0",
					Description: "Template without a category",
					Platforms:   []string{"linux"},
				},
			}

			spec, err := templates.ConvertLegacyTemplateToSpec(legacy)
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.Categories).To(BeEmpty())
		})

		It("should preserve quoted legacy install command arguments", func() {
			legacy := templates.Template{
				Metadata: templates.TemplateMetadata{
					Name:        "Quoted Args",
					Version:     "1.0.0",
					Description: "Template with quoted args",
					Category:    "development",
					Platforms:   []string{"linux"},
				},
				Applications: []types.AppConfig{
					{
						BaseConfig:     types.BaseConfig{Name: "Git Commit", Category: "development"},
						InstallMethod:  "shell",
						InstallCommand: `git commit -m "hello world" --author='Jane Doe'`,
					},
				},
			}

			spec, err := templates.ConvertLegacyTemplateToSpec(legacy)
			Expect(err).NotTo(HaveOccurred())
			Expect(spec.Lifecycle[templates.LifecycleInstall][0].App.Args).To(Equal([]string{
				"git",
				"commit",
				"-m",
				"hello world",
				"--author=Jane Doe",
			}))
		})
	})

	Describe("Template Categories", func() {
		It("should have proper category distribution", func() {
			templates, err := templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())

			categories := make(map[string]int)
			for _, template := range templates {
				categories[template.Metadata.Category]++
			}

			// Check that we have development category templates
			Expect(categories["development"]).To(BeNumerically(">", 0))
		})
	})

	Describe("Template Validation", func() {
		It("should reject template with missing name", func() {
			invalidTemplate := templates.Template{
				Metadata: templates.TemplateMetadata{
					Description: "Test template",
					Category:    "test",
				},
			}

			err := templateManager.ValidateTemplate(invalidTemplate)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("name is required"))
		})

		It("should reject template with invalid platform", func() {
			invalidTemplate := templates.Template{
				Metadata: templates.TemplateMetadata{
					Name:        "test",
					Description: "Test template",
					Category:    "test",
					Platforms:   []string{"invalid-platform"},
				},
			}

			err := templateManager.ValidateTemplate(invalidTemplate)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid platform"))
		})

		It("should reject template with invalid difficulty", func() {
			invalidTemplate := templates.Template{
				Metadata: templates.TemplateMetadata{
					Name:        "test",
					Description: "Test template",
					Category:    "test",
					Platforms:   []string{"linux"},
					Difficulty:  "invalid-difficulty",
				},
			}

			err := templateManager.ValidateTemplate(invalidTemplate)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("invalid difficulty"))
		})
	})

	Describe("User Templates", func() {
		It("should load user templates", func() {
			userTemplatesDir := filepath.Join(devexpaths.ForHome(tempDir).Config, "templates")
			Expect(os.MkdirAll(userTemplatesDir, 0750)).To(Succeed())

			templateFile := filepath.Join(userTemplatesDir, "custom-test.yaml")
			Expect(os.WriteFile(templateFile, []byte(`
metadata:
  name: custom-test
  version: 1.0.0
  description: Custom test template
  category: development
  platforms: [linux]
  difficulty: beginner
environment:
  shell: bash
  editor: vim
applications:
  - name: custom-tool
    description: Custom tool
    category: development
    install:
      - provider: apt
        apt:
          packages: [custom-tool]
`), 0600)).To(Succeed())

			// Load templates and verify our custom template is included
			templates, err := templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())

			customTemplate := findTemplate(templates, "custom-test")
			Expect(customTemplate).ToNot(BeNil())
			Expect(customTemplate.Metadata.Description).To(Equal("Custom test template"))
			Expect(customTemplate.Applications).To(HaveLen(1))
			Expect(customTemplate.Applications[0].InstallMethod).To(Equal("apt"))
			Expect(customTemplate.Applications[0].Packages).To(Equal([]string{"custom-tool"}))
		})

		It("should skip canonical template specs in the legacy template loader", func() {
			userTemplatesDir := filepath.Join(devexpaths.ForHome(tempDir).Config, "templates")
			Expect(os.MkdirAll(userTemplatesDir, 0750)).To(Succeed())

			templateFile := filepath.Join(userTemplatesDir, "canonical.yaml")
			Expect(os.WriteFile(templateFile, []byte(`
schema_version: devex.template/v1
id: canonical
name: Canonical
version: 1.0.0
lifecycle:
  install:
    - id: noop
      plugin:
        name: package-manager-docker
        command: status
`), 0600)).To(Succeed())

			templates, err := templateManager.GetAvailableTemplates()
			Expect(err).ToNot(HaveOccurred())
			Expect(findTemplate(templates, "canonical")).To(BeNil())

			spec, err := templateManager.GetTemplateSpec("canonical")
			Expect(err).ToNot(HaveOccurred())
			Expect(spec.ID).To(Equal("canonical"))
		})
	})

	Describe("Strict template application and schema validation (#1307)", func() {
		writeUserTemplate := func(relPath, content string) string {
			full := filepath.Join(devexpaths.ForHome(tempDir).Config, "templates", filepath.FromSlash(relPath))
			Expect(os.MkdirAll(filepath.Dir(full), 0750)).To(Succeed())
			Expect(os.WriteFile(full, []byte(content), 0600)).To(Succeed())
			return full
		}

		commandTemplate := func(directory bool, provider, command string) string {
			apps := fmt.Sprintf(`applications:
  - name: edge-tool
    install:
      - provider: %[1]s
        %[1]s:
          options:
            command: '%[2]s'
`, provider, command)
			if directory {
				writeUserTemplate("quotes/applications.yaml", apps)
				return writeUserTemplate("quotes/manifest.yaml", "id: quotes\nname: quotes\nversion: 1.0.0\ndescription: test\n")
			}
			return writeUserTemplate("quotes.yaml", "metadata: {name: quotes, version: 1.0.0, description: test, category: development}\n"+apps)
		}

		planCommand := func(path string) (*templates.ExecutionPlan, error) {
			planner := templates.TemplatePlanner{Manager: templateManager}
			return planner.Plan(context.Background(), path, templates.PlanOptions{})
		}

		DescribeTable("rejects invalid template command syntax", func(directory bool, provider, command string) {
			path := commandTemplate(directory, provider, command)
			_, err := templateManager.LoadTemplateSpecFile(path)
			Expect(err).To(MatchError(ContainSubstring("edge-tool")))
			_, err = planCommand(path)
			Expect(err).To(MatchError(ContainSubstring("edge-tool")))
			_, err = templateManager.GetTemplateSpec("quotes")
			Expect(err).To(MatchError(ContainSubstring("edge-tool")))
			_, err = templateManager.GetTemplateSpec("minimal")
			Expect(err).NotTo(HaveOccurred())
		},
			Entry("flat unclosed quote", false, "snap", `nvim --channel "edge`),
			Entry("directory unclosed quote", true, "snap", `nvim --channel "edge`),
			Entry("shell operator", false, "apt", "git && echo done"),
			Entry("container expansion", true, "docker", "docker run $IMAGE"),
			Entry("broken script", false, "script", `echo "oops`),
			Entry("plugin pipe", false, "plugin", "tool-x install | cat"),
			Entry("missing plugin command", false, "plugin", "tool-x"),
			Entry("invalid plugin name", true, "plugin", "Bad install"),
			Entry("invalid plugin version", false, "plugin", "tool-x@latest install"),
			Entry("blank plugin command", true, "plugin", "   "),
		)

		DescribeTable("skips malformed commands in template discovery for init", func(directory bool, provider, command string) {
			commandTemplate(directory, provider, command)
			_, err := templateManager.GetTemplate("quotes")
			Expect(err).To(MatchError(ContainSubstring("not found")))
			_, err = templateManager.GetTemplate("minimal")
			Expect(err).NotTo(HaveOccurred())
		},
			Entry("flat", false, "apt", `git "oops`),
			Entry("directory", true, "plugin", "tool-x"),
		)

		DescribeTable("plans quoted template commands", func(directory bool, provider, command string, want []string) {
			plan, err := planCommand(commandTemplate(directory, provider, command))
			Expect(err).NotTo(HaveOccurred())
			Expect(stepRequest(plan, "edge-tool").Args).To(Equal(want))
		},
			Entry("flat deb", false, "deb", `"C:\Program Files\x.deb"`, []string{`C:\Program Files\x.deb`}),
			Entry("directory deb", true, "deb", `"C:\Program Files\x.deb"`, []string{`C:\Program Files\x.deb`}),
			Entry("package list", false, "apt", "git>=2.40 uvicorn[standard]", []string{"git>=2.40", "uvicorn[standard]"}),
			Entry("container", false, "docker", `docker run img echo "two words"`, []string{"docker", "run", "img", "echo", "two words"}),
			Entry("shell script", false, "script", "echo ok | cat", []string{"echo ok | cat"}),
			Entry("plugin", false, "plugin", `tool-x install --label "two words"`, []string{"--label", "two words"}),
		)

		DescribeTable("rejects unknown or dropped keys in flat template application entries",
			func(appsYAML string, wantSubstrings ...string) {
				path := writeUserTemplate("bad-flat.yaml", `metadata:
  name: bad-flat
  version: 1.0.0
  description: Flat test
  category: development
  platforms: [linux]
  difficulty: beginner
applications:
`+appsYAML)
				_, err := templateManager.LoadTemplateSpecFile(path)
				Expect(err).To(HaveOccurred())
				for _, want := range wantSubstrings {
					Expect(err.Error()).To(ContainSubstring(want))
				}
			},
			Entry("legacy install_method points to install list", `  - name: my-tool
    description: Tool
    category: development
    install_method: apt
    install_command: my-tool
`, "install_method", "line 12", "install"),
			Entry("legacy install_command points to install list", `  - name: my-tool
    description: Tool
    category: development
    install_command: my-tool
`, "install_command", "line 12", "install"),
			Entry("unknown top-level key in app entry", `  - name: my-tool
    bogus_key: 1
    install:
      - provider: apt
        apt:
          packages: [my-tool]
`, "bogus_key", "line 10"),
			Entry("unknown nested key in app entry", `  - name: my-tool
    verify:
      binry: my-tool
    install:
      - provider: apt
        apt:
          packages: [my-tool]
`, "verify.binry", "line 11"),
			Entry("catalog reference with dropped hooks key", `  - name: docker
    hooks:
      post_install:
        - shell: echo hi
`, "hooks", "line 10", "install"),
			Entry("catalog reference with dropped depends_on key", `  - name: docker
    depends_on: [git]
`, "depends_on", "line 10", "install"),
		)

		It("accepts a catalog reference with only name, description, category and default", func() {
			path := writeUserTemplate("good-ref.yaml", `metadata:
  name: good-ref
  version: 1.0.0
  description: Good ref test
  category: development
  platforms: [linux]
  difficulty: beginner
applications:
  - name: docker
    description: Container platform
    category: container
    default: true
`)
			spec, err := templateManager.LoadTemplateSpecFile(path)
			Expect(err).ToNot(HaveOccurred())
			Expect(spec.Lifecycle[templates.LifecycleInstall]).To(HaveLen(1))
			Expect(spec.Lifecycle[templates.LifecycleInstall][0].App.Ref).To(Equal("docker"))
		})

		It("accepts install options that use merge keys and aliases", func() {
			path := writeUserTemplate("merged.yaml", `metadata:
  name: merged
  version: 1.0.0
  description: Merged
  category: development
  platforms: [linux]
  difficulty: beginner
applications:
  - name: my-tool
    install:
      - provider: &provider apt
        <<: {apt: {packages: [my-tool]}}
      - provider: *provider
        apt:
          packages: [my-tool]
`)
			_, err := templateManager.LoadTemplateSpecFile(path)
			Expect(err).ToNot(HaveOccurred())
		})

		It("rejects unknown keys in directory template applications.yaml", func() {
			manifestPath := writeUserTemplate("bad-dir/manifest.yaml", `id: bad-dir
name: Bad Dir
version: 1.0.0
description: Broken directory template
categories: [development]
`)
			writeUserTemplate("bad-dir/applications.yaml", `applications:
  - name: my-tool
    install_method: apt
    install_command: my-tool
`)
			_, err := templateManager.LoadTemplateSpecFile(manifestPath)
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("install_method"))
			Expect(err.Error()).To(ContainSubstring("install"))
		})

		DescribeTable("rejects unknown keys in devex.template/v1 templates",
			func(body, wantKey string) {
				path := writeUserTemplate("bad-v1.yaml", body)
				_, err := templateManager.LoadTemplateSpecFile(path)
				Expect(err).To(HaveOccurred())
				Expect(err.Error()).To(ContainSubstring(wantKey))
			},
			Entry("unknown key under app", `schema_version: devex.template/v1
id: bad-v1
name: Bad V1
version: 1.0.0
lifecycle:
  install:
    - id: git
      app:
        ref: git
        instaler: apt
`, "instaler"),
			Entry("unknown key under app.definition", `schema_version: devex.template/v1
id: bad-v1
name: Bad V1
version: 1.0.0
lifecycle:
  install:
    - id: git
      app:
        name: git
        definition:
          name: git
          instal_method: apt
`, "instal_method"),
		)

		It("returns the user template load error instead of falling back to a built-in template with the same id", func() {
			writeUserTemplate("override-databases.yaml", `schema_version: devex.template/v1
id: databases
name: Broken Databases Override
version: 1.0.0
lifecycle:
  install:
    - id: pg
      app:
        ref: git
        instaler: apt
`)
			_, err := templateManager.GetTemplateSpec("databases")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("instaler"))
			Expect(err.Error()).NotTo(ContainSubstring("template spec 'databases' not found"))

			_, err = templateManager.GetTemplateSpecByIDOrPath("databases")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("instaler"))
		})

		DescribeTable("finds the ID of a broken user template in a file with another name", func(content string) {
			writeUserTemplate("mine.yaml", content)
			_, err := templateManager.GetTemplateSpec("backend")
			Expect(err).To(MatchError(ContainSubstring("failed to load user template")))
		},
			Entry("metadata has the wrong type", "schema_version: devex.template/v1\nid: backend\nmetadata: text\n"),
			Entry("a key is repeated", "schema_version: devex.template/v1\nid: backend\nname: a\nname: b\n"),
		)

		It("returns the user template load error for a broken flat user template asked for by metadata.name", func() {
			writeUserTemplate("flat.yaml", `metadata:
  name: flat-test
  version: 1.0.0
  description: Flat test
  category: development
  platforms: [linux]
  difficulty: beginner
applications:
  - name: my-inline-tool
    description: Tool
    category: development
    install_method: apt
    install_command: my-inline-tool
`)
			_, err := templateManager.GetTemplateSpec("flat-test")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("install_method"))
			Expect(err.Error()).NotTo(ContainSubstring("not found"))
		})

		It("returns the user template load error for a broken directory template overriding a built-in id", func() {
			writeUserTemplate("backend/manifest.yaml", `id: backend
name: Broken Backend
version: 1.0.0
description: Broken backend override
categories: [backend]
`)
			writeUserTemplate("backend/applications.yaml", `applications:
  - name: my-tool
    install_method: apt
`)
			_, err := templateManager.GetTemplateSpec("backend")
			Expect(err).To(HaveOccurred())
			Expect(err.Error()).To(ContainSubstring("install_method"))
			Expect(err.Error()).NotTo(ContainSubstring("not found"))
		})
	})
})

// Helper function to find a template by name
func findTemplate(templates []templates.Template, name string) *templates.Template {
	for _, template := range templates {
		if template.Metadata.Name == name {
			return &template
		}
	}
	return nil
}

func findSpec(specs []templates.TemplateSpec, id string) *templates.TemplateSpec {
	for _, spec := range specs {
		if spec.ID == id {
			return &spec
		}
	}
	return nil
}

func findStepApp(steps []templates.TemplateStepSpec, name string) *templates.TemplateAppAction {
	for _, step := range steps {
		if step.App != nil && step.App.Name == name {
			return step.App
		}
	}
	return nil
}

var _ = BeforeSuite(func() { DeferCleanup(testhelper.PinFirstPartyProviders()) })
