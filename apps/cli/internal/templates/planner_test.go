package templates_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type testAppResolver struct {
	apps map[string]*types.AppConfig
}

func (r testAppResolver) ResolveTemplateApp(ref string) (*types.AppConfig, error) {
	if app, ok := r.apps[ref]; ok {
		return app, nil
	}
	// The catalog matches names case-insensitively (provider requires say docker).
	for name, app := range r.apps {
		if strings.EqualFold(name, ref) {
			return app, nil
		}
	}
	return nil, nil
}

var _ = Describe("Template Runtime Planner", func() {
	DescribeTable("resolves Docker from the catalog in shipped directory templates",
		func(id string) {
			manager := templates.NewTemplateManager(GinkgoT().TempDir())
			spec, err := manager.GetTemplateSpec(id)
			Expect(err).NotTo(HaveOccurred())
			found := false
			for _, step := range spec.Lifecycle[templates.LifecycleInstall] {
				if step.ID == "docker" {
					Expect(step.App).NotTo(BeNil())
					Expect(step.App.Ref).To(Equal("docker"))
					Expect(step.App.App).To(BeNil())
					found = true
				}
			}
			Expect(found).To(BeTrue(), "template must retain Docker as a catalog reference")
		},
		Entry("backend", "backend"),
		Entry("full-stack", "full-stack"),
	)

	DescribeTable("resolves editor and browsers from the catalog in the full-stack template",
		func(stepID, ref string) {
			manager := templates.NewTemplateManager(GinkgoT().TempDir())
			spec, err := manager.GetTemplateSpec("full-stack")
			Expect(err).NotTo(HaveOccurred())
			found := false
			for _, step := range spec.Lifecycle[templates.LifecycleInstall] {
				if step.App != nil {
					Expect(step.App.Installer).NotTo(Equal("snap"), "full-stack step %s must not use snap", step.ID)
					if step.App.App != nil {
						Expect(step.App.App.InstallMethod).NotTo(Equal("snap"), "full-stack step %s must not use snap", step.ID)
					}
				}
				if step.ID == stepID {
					Expect(step.App).NotTo(BeNil())
					Expect(step.App.Ref).To(Equal(ref))
					Expect(step.App.App).To(BeNil())
					found = true
				}
			}
			Expect(found).To(BeTrue(), "full-stack template must retain %s as a catalog reference", ref)
		},
		Entry("Visual Studio Code", "visual-studio-code", "Visual Studio Code"),
		Entry("Google Chrome", "google-chrome", "Google Chrome"),
		Entry("Firefox Developer Edition", "firefox-developer-edition", "Firefox Developer Edition"),
	)
	var (
		tempDir string
		manager *templates.TemplateManager
		spec    templates.TemplateSpec
	)

	BeforeEach(func() {
		var err error
		tempDir, err = os.MkdirTemp("", "devex-template-runtime")
		Expect(err).ToNot(HaveOccurred())
		manager = templates.NewTemplateManager(tempDir)

		spec = templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "databases",
			Name:          "Databases",
			Version:       "1.0.0",
			Inputs: map[string]templates.TemplateInput{
				"databases": {
					Type:     "multiselect",
					Required: true,
					Options: []templates.TemplateInputOption{
						{Label: "PostgreSQL", Value: "postgres"},
						{Label: "Redis", Value: "redis"},
					},
				},
				"postgres_name": {
					Type:    "text",
					Default: "devex-postgres",
					Validation: &templates.TemplateInputValidation{
						Pattern: "^[a-zA-Z0-9_.-]+$",
					},
				},
				"postgres_password": {
					Type:      "text",
					Sensitive: true,
					Default:   "secret",
				},
			},
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "docker",
						Order: 10,
						If:    `contains(inputs.databases, "postgres")`,
						Plugin: &templates.TemplatePluginAction{
							Name:    "package-manager-docker",
							Command: "ensure-installed",
						},
					},
					{
						ID:        "postgres",
						Order:     20,
						DependsOn: []string{"docker"},
						If:        `contains(inputs.databases, "postgres")`,
						App: &templates.TemplateAppAction{
							Name:      "PostgreSQL",
							Category:  "databases",
							Installer: "docker",
							Command:   "install",
							Args: []string{
								"postgres:16",
								"--name={{ inputs.postgres_name }}",
							},
						},
						Resources: []templates.TemplateResource{
							{Type: "container", Name: "{{ inputs.postgres_name }}", ExternalID: "{{ inputs.postgres_name }}"},
						},
					},
				},
				templates.LifecycleMaintain: {
					{
						ID:    "postgres-restart",
						Order: 10,
						If:    `has_resource("postgres")`,
						Plugin: &templates.TemplatePluginAction{
							Name:    "package-manager-docker",
							Command: "restart",
							Args:    []string{"{{ resource.postgres.external_id }}"},
						},
					},
				},
			},
		}
	})

	AfterEach(func() {
		if tempDir != "" {
			_ = os.RemoveAll(tempDir)
		}
	})

	It("refuses broken catalog command syntax in the plan and structured argument checks", func() {
		app := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "broken-tool"}, InstallMethod: "snap", InstallCommand: `nvim --channel "edge`}
		step := templates.PlannedStep{App: app, Request: templates.ExecutionRequest{Args: []string{"nvim"}}}
		Expect(templates.ValidateStructuredCatalogStepArgs(step)).To(MatchError(And(ContainSubstring("broken-tool"), ContainSubstring("unclosed quote"))))
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "app", App: &templates.TemplateAppAction{Ref: app.Name}}}
		planner := templates.TemplatePlanner{Manager: manager, AppResolver: testAppResolver{apps: map[string]*types.AppConfig{app.Name: app}}}
		_, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{InputOptions: templates.InputResolverOptions{Answers: []string{"databases=postgres"}}})
		Expect(err).To(MatchError(And(ContainSubstring("broken-tool"), ContainSubstring("unclosed quote"))))
	})

	planInline := func(installer string, args []string) (*templates.ExecutionPlan, error) {
		GinkgoHelper()
		spec.Inputs = nil
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{
			Name: "demo", Installer: installer, Args: args,
		}}}
		planner := templates.TemplatePlanner{Manager: manager}
		return planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{})
	}

	It("keeps quoted plugin arguments in inline app steps", func() {
		plan, err := planInline("plugin", []string{"tool-x", "install", "--label=two words", "it's fine"})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepRequest(plan, "demo").Args).To(Equal([]string{"--label=two words", "it's fine"}))
	})

	It("checks v1 definition command syntax while allowing expressions", func() {
		spec.Inputs["image"] = templates.TemplateInput{Type: "text"}
		app := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "edge-tool"}, InstallMethod: "docker",
			InstallCommand: "docker run {{ inputs.image }}"}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{App: app}}}
		Expect(manager.ValidateTemplateSpec(spec)).To(Succeed())
		app.InstallCommand = `docker run "oops`
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(And(ContainSubstring(app.Name), ContainSubstring("unclosed quote"))))
	})

	It("refuses an inline step with only empty arguments", func() {
		_, err := planInline("deb", []string{"", ""})
		Expect(err).To(MatchError(And(ContainSubstring("demo"), ContainSubstring("install command"))))
	})

	DescribeTable("saves an inline step's command as the arguments it runs", func(installer string, args []string) {
		plan, err := planInline(installer, args)
		Expect(err).NotTo(HaveOccurred())
		Expect(stepRequest(plan, "demo").Args).To(Equal(args))
		// The source rules read the saved command.
		Expect(types.SplitInstallCommand(installer, plan.Steps[0].App.InstallCommand)).To(Equal(args))
	},
		Entry("a package provider", "deb", []string{`C:\Program Files\it's.deb`, "git>=2.40"}),
		Entry("a container provider", "docker", []string{"docker", "run", "img", "echo", "two words"}),
		Entry("a script", "script", []string{"echo ok | cat"}),
	)

	It("resolves inputs using CLI, file, env, and defaults precedence", func() {
		answersPath := filepath.Join(tempDir, "answers.yaml")
		data, err := yaml.Marshal(map[string]any{
			"databases":     []string{"redis"},
			"postgres_name": "from-file",
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(os.WriteFile(answersPath, data, 0600)).To(Succeed())
		GinkgoT().Setenv("DEVEX_INPUT_POSTGRES_NAME", "from-env")

		inputs, err := templates.ResolveInputs(context.Background(), spec, templates.InputResolverOptions{
			Answers:        []string{"databases=postgres"},
			AnswerFiles:    []string{answersPath},
			NonInteractive: true,
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(inputs["databases"]).To(Equal([]string{"postgres"}))
		Expect(inputs["postgres_name"]).To(Equal("from-file"))
		Expect(inputs["postgres_password"]).To(Equal("secret"))
	})

	It("fails missing required inputs in non-interactive mode", func() {
		_, err := templates.ResolveInputs(context.Background(), spec, templates.InputResolverOptions{
			NonInteractive: true,
		})
		Expect(err).To(MatchError(ContainSubstring("required input 'databases' is missing")))
	})

	It("evaluates conditions and interpolates planned requests", func() {
		planner := templates.TemplatePlanner{
			Manager: manager,
			Now:     func() time.Time { return time.Unix(10, 0) },
		}
		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "postgres_name=db-local"},
				NonInteractive: true,
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.TemplateID).To(Equal("databases"))
		Expect(plan.Inputs["postgres_password"]).To(Equal("[REDACTED]"))
		Expect(plan.Steps).To(HaveLen(2))
		Expect(plan.Steps[0].ID).To(Equal("docker"))
		Expect(plan.Steps[1].Request.Plugin).To(Equal("package-manager-docker"))
		Expect(plan.Steps[1].Request.Args).To(Equal([]string{"postgres:16", "--name=db-local"}))
		Expect(plan.Steps[1].Resources[0].ExternalID).To(Equal("db-local"))
	})

	It("fills a definition without splitting answers or exposing nested secrets", func() {
		const expr, public = "{{ inputs.postgres_password }}", "{{ inputs.label }}"
		spec.Inputs["label"] = templates.TemplateInput{Type: "text", Default: "two words"}
		const format = "docker inspect --format '{{.State.Status}}'"
		def := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "my-" + public},
			InstallMethod: "apt", InstallCommand: "first " + expr + " end", UninstallCommand: "remove " + public,
			PreInstall:     []types.InstallCommand{{Shell: format + " {{ system.arch }}"}},
			ConfigFiles:    []types.ConfigFile{{Source: public, Destination: "to"}},
			ProviderConfig: map[string]any{"nested": []any{map[string]any{"name": expr}}},
		}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "test", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		path := writeSpec(tempDir, spec)
		for _, value := range []string{"one's answer", "second answer"} {
			raw, plan, err := planner.PlanWithSpec(GinkgoT().Context(), path, templates.PlanOptions{InputOptions: templates.InputResolverOptions{Answers: []string{"databases=postgres", "postgres_password=" + value}}})
			Expect(err).NotTo(HaveOccurred())
			step := plan.Steps[0]
			Expect(step.Request.Args).To(Equal([]string{"first", value, "end"}))
			Expect(step.App.Name).To(Equal("my-two words"))
			Expect(step.App.UninstallCommand).To(Equal(types.JoinCommandWords([]string{"remove", "two words"})))
			Expect(step.App.PreInstall[0].Shell).To(Equal(format + " " + runtime.GOARCH))
			Expect(step.App.ConfigFiles[0].Source).To(Equal("two words"))
			Expect(step.App.ProviderConfig["nested"]).To(Equal([]any{map[string]any{"name": value}}))
			Expect(raw.Lifecycle[templates.LifecycleInstall][0].App.App.ProviderConfig).To(Equal(def.ProviderConfig))
			data, err := json.Marshal(templates.RedactPlan(*raw, *plan))
			Expect(err).NotTo(HaveOccurred())
			Expect(string(data)).NotTo(ContainSubstring("answer"))
			Expect(step.App.InstallCommand).To(ContainSubstring("answer"))
		}
	})

	It("keeps the removal shell text for a script download", func() {
		delete(spec.Inputs, "databases")
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "curlpipe", ProviderConfig: map[string]any{"url": "https://example.org/install"}, InstallCommand: "https://example.org/install", UninstallCommand: "rm -rf ~/.{{ system.arch }}"}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		raw, plan, err := planner.PlanWithSpec(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].App.UninstallCommand).To(Equal("rm -rf ~/." + runtime.GOARCH))
		Expect(templates.RedactPlan(*raw, *plan).Steps[0].App.UninstallCommand).To(Equal("rm -rf ~/." + runtime.GOARCH))
	})

	It("leaves script syntax and other tools' braces intact", func() {
		delete(spec.Inputs, "databases")
		const prefix = "docker inspect --format '{{.State.Status}}' "
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "script", InstallCommand: prefix + "{{ system.arch }} | cat"}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "test", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].App.InstallCommand).To(Equal(prefix + runtime.GOARCH + " | cat"))
	})

	It("preserves literal expressions in converted legacy applications", func() {
		path := writeSpecFile(tempDir, `metadata:
  name: Demo
  category: test
  description: Demo
  difficulty: beginner
applications:
  - name: echo
    install:
      - provider: script
        script:
          options:
            command: "echo '{{ inputs.literal }}'"
`)
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(GinkgoT().Context(), path, templates.PlanOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].App.InstallCommand).To(Equal("echo '{{ inputs.literal }}'"))
		Expect(plan.Steps[0].Request.Args).To(ContainElement("{{ inputs.literal }}"))
	})

	DescribeTable("checks expressions throughout a step", func(step templates.TemplateStepSpec, want string) {
		step.ID = "demo"
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{step}
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(ContainSubstring(want)))
	},
		Entry("app", templates.TemplateStepSpec{App: &templates.TemplateAppAction{Name: "test", Installer: "apt", Args: []string{"{{ inputs.typo }}"}}}, `unknown input "typo"`),
		Entry("plugin", templates.TemplateStepSpec{Plugin: &templates.TemplatePluginAction{Name: "tool-demo", Command: "install", Metadata: map[string]any{"nested": []any{"{{ inputs.typo }}"}}}}, `unknown input "typo"`),
		Entry("shell", templates.TemplateStepSpec{Shell: &templates.TemplateShellAction{Command: "echo", Args: []string{"{{ inputs.typo }}"}}}, `unknown input "typo"`),
		Entry("file", templates.TemplateStepSpec{File: &templates.TemplateFileAction{Operation: "write", Destination: "demo", Content: "{{ inputs.typo }}"}}, `unknown input "typo"`),
		Entry("condition", templates.TemplateStepSpec{If: `exists(inputs.typo)`, Shell: &templates.TemplateShellAction{Command: "echo"}}, `unknown input "typo"`),
		Entry("fact", templates.TemplateStepSpec{Shell: &templates.TemplateShellAction{Command: "echo", Args: []string{"{{ system.arhc }}"}}}, `unknown system fact "arhc"`),
	)

	It("accepts braces in a step's description", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", Description: "Shows {{ inputs.example }}", Shell: &templates.TemplateShellAction{Command: "echo"}}}
		Expect(manager.ValidateTemplateSpec(spec)).To(Succeed())
	})

	DescribeTable("refuses unsafe values in a definition", func(change func(*types.AppConfig), want string) {
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "apt", InstallCommand: "demo"}
		change(def)
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{App: def}}}
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(ContainSubstring(want)))
	},
		Entry("a hook", func(a *types.AppConfig) {
			a.PreInstall = []types.InstallCommand{{Shell: "echo '{{ inputs.postgres_name }}'"}}
		}, "pre_install: shell text cannot contain {{ inputs.postgres_name }}"),
		Entry("a hook's shell setup", func(a *types.AppConfig) {
			a.PostInstall = []types.InstallCommand{{ShellInit: map[string]string{"bash": "{{ inputs.postgres_name }}"}}}
		}, "post_install: shell text"),
		Entry("a hook's alias", func(a *types.AppConfig) {
			a.PostInstall = []types.InstallCommand{{Alias: map[string]string{"x": "{{ inputs.postgres_name }}"}}}
		}, "post_install: shell text"),
		Entry("shell updates", func(a *types.AppConfig) { a.ShellUpdates = []string{"{{ inputs.postgres_name }}"} }, "shell_updates: shell text"),
		Entry("a resource", func(a *types.AppConfig) {
			a.PostInstall = []types.InstallCommand{{Shell: "echo {{ resource.x.external_id }}"}}
		}, "post_install: shell text"),
		Entry("a script", func(a *types.AppConfig) { a.InstallMethod, a.InstallCommand = "script", "{{ inputs.postgres_name }}" }, "install_command: shell text"),
		Entry("a script's packages", func(a *types.AppConfig) {
			a.InstallMethod, a.InstallCommand, a.Packages = "script", "", []string{"{{ inputs.postgres_name }}"}
		}, "packages: shell text"),
		Entry("a script download's removal", func(a *types.AppConfig) {
			a.InstallMethod, a.UninstallCommand = "curlpipe", "rm -rf {{ inputs.postgres_name }}"
		}, "uninstall_command: shell text"),
		Entry("a sensitive name", func(a *types.AppConfig) { a.Name = "{{ inputs.postgres_password }}" }, `input "postgres_password" is sensitive`),
		Entry("a sensitive path", func(a *types.AppConfig) {
			a.ConfigFiles = []types.ConfigFile{{Source: "a", Destination: "{{ inputs.postgres_password }}"}}
		}, `input "postgres_password" is sensitive`),
	)

	It("refuses a sensitive input as an inline application's name", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{Name: "{{ inputs.postgres_password }}", Installer: "apt", Args: []string{"demo"}}}}
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(ContainSubstring(`input "postgres_password" is sensitive`)))
	})

	DescribeTable("checks an inline script's args", func(arg, want string) {
		delete(spec.Inputs, "databases")
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{Name: "demo", Installer: "script", Args: []string{"echo", arg}}}}
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{})
		if want != "" {
			Expect(err).To(MatchError(ContainSubstring(want)))
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].App.InstallCommand).To(Equal("echo " + runtime.GOARCH))
	},
		Entry("an answer", "{{ inputs.postgres_name }}", "shell text cannot contain"),
		Entry("a system fact", "{{ system.arch }}", ""),
	)

	DescribeTable("checks filled packages while planning", func(method, answer, want string) {
		delete(spec.Inputs, "databases")
		spec.Inputs["method"] = templates.TemplateInput{Type: "text", Default: method}
		spec.Inputs["value"] = templates.TemplateInput{Type: "text", Default: answer}
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "{{ inputs.method }}", Packages: []string{"{{ inputs.value }}"}}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{})
		if want == "" {
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Steps[0].Request.Args).To(Equal([]string{answer}))
			return
		}
		Expect(err).To(MatchError(ContainSubstring(want)))
	},
		Entry("a package", "apt", "ripgrep", ""),
		Entry("an option", "apt", "--allow-downgrades", "read it as an option"),
		Entry("a script", "script", "echo hi", "shell text cannot contain"),
	)

	DescribeTable("fills shell text and options safely while planning", func(method, command string, answer string, want string) {
		delete(spec.Inputs, "databases")
		spec.Inputs["value"] = templates.TemplateInput{Type: "text"}
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: method, InstallCommand: command}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		_, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{InputOptions: templates.InputResolverOptions{Answers: []string{"value=" + answer}}})
		if want == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(err).To(MatchError(ContainSubstring(want)))
	},
		Entry("an answer read as an option", "plugin", "tool-demo install {{ inputs.value }}", "--scope=system", "read it as an option"),
		Entry("an answer as an option's value", "plugin", "tool-demo install --label={{ inputs.value }}", "--scope=system", ""),
		Entry("an answer that makes the method a script", "{{ inputs.value }}", "echo {{ inputs.value }}", "script", "shell text cannot contain"),
	)

	It("preserves foreign braces alongside input and system expressions in arguments", func() {
		delete(spec.Inputs, "databases")
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "demo", Shell: &templates.TemplateShellAction{Command: "docker", Args: []string{"inspect", "--format", "{{.State.Status}}", "{{ inputs.postgres_name }}-{{ system.arch }}"}}}}
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"inspect", "--format", "{{.State.Status}}", "devex-postgres-" + runtime.GOARCH}))
	})

	It("rejects unknown inputs inside a definition", func() {
		def := &types.AppConfig{InstallMethod: "apt", InstallCommand: "test", ProviderConfig: map[string]any{"nested": []string{"{{ inputs.missing }}"}}}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "test", App: &templates.TemplateAppAction{App: def}}}
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(ContainSubstring("unknown input \"missing\"")))
	})

	It("redacts a filled definition in planning errors", func() {
		def := &types.AppConfig{BaseConfig: types.BaseConfig{Name: "demo"}, InstallMethod: "plugin", InstallCommand: "{{ inputs.postgres_password }}@bad install"}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{{ID: "test", App: &templates.TemplateAppAction{App: def}}}
		planner := templates.TemplatePlanner{Manager: manager}
		_, err := planner.Plan(GinkgoT().Context(), writeSpec(tempDir, spec), templates.PlanOptions{InputOptions: templates.InputResolverOptions{Answers: []string{"databases=postgres", "postgres_password=hidden-answer"}}})
		Expect(err).To(MatchError(And(ContainSubstring("[REDACTED]"), Not(ContainSubstring("hidden-answer")))))
	})

	It("keeps executable sensitive derivatives raw but builds redacted snapshots", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "secret-step",
				Order: 10,
				Plugin: &templates.TemplatePluginAction{
					Name:    "package-manager-docker",
					Command: "run",
					Args: []string{
						"--password={{ inputs.postgres_password }}",
					},
					Env: map[string]string{
						"POSTGRES_PASSWORD": "{{ inputs.postgres_password }}",
					},
					Metadata: map[string]any{
						"connection": "postgres://postgres:{{ inputs.postgres_password }}@localhost/postgres",
					},
				},
				Resources: []templates.TemplateResource{
					{
						Type:       "container",
						Name:       "postgres",
						ExternalID: "postgres",
						Metadata: map[string]any{
							"password": "{{ inputs.postgres_password }}",
						},
					},
				},
			},
			{
				ID:    "secret-file",
				Order: 20,
				File: &templates.TemplateFileAction{
					Operation:   "write",
					Destination: "/tmp/postgres.env",
					Content:     "POSTGRES_PASSWORD={{ inputs.postgres_password }}",
				},
			},
		}
		planner := templates.TemplatePlanner{Manager: manager}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "postgres_password=super-secret"},
				NonInteractive: true,
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.Steps[0].Request.Args).To(ContainElement("--password=super-secret"))
		Expect(plan.Steps[0].Request.Env["POSTGRES_PASSWORD"]).To(Equal("super-secret"))
		Expect(plan.Steps[0].Request.Metadata["connection"]).To(Equal("postgres://postgres:super-secret@localhost/postgres"))
		Expect(plan.Steps[1].Request.Args).To(ContainElement("--content=POSTGRES_PASSWORD=super-secret"))

		redacted := templates.RedactPlan(spec, *plan)
		Expect(redacted.Inputs["postgres_password"]).To(Equal("[REDACTED]"))
		Expect(redacted.Steps[0].Request.Args).To(ContainElement("--password=[REDACTED]"))
		Expect(redacted.Steps[0].Request.Env["POSTGRES_PASSWORD"]).To(Equal("[REDACTED]"))
		Expect(redacted.Steps[0].Request.Metadata["connection"]).To(Equal("postgres://postgres:[REDACTED]@localhost/postgres"))
		Expect(redacted.Steps[0].Resources[0].Metadata["password"]).To(Equal("[REDACTED]"))
		Expect(redacted.Steps[1].Request.Args).To(ContainElement("--content=POSTGRES_PASSWORD=[REDACTED]"))
	})

	It("uses recorded resources for has_resource conditions", func() {
		planner := templates.TemplatePlanner{Manager: manager}
		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleMaintain,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
			KnownResources: map[string]templates.ResourceDeclaration{
				"postgres": {Type: "container", Name: "db-local", ExternalID: "db-local"},
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.Steps).To(HaveLen(1))
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"db-local"}))
	})

	It("interpolates and reuses resource metadata", func() {
		spec.Inputs["compose_file"] = templates.TemplateInput{
			Type:    "text",
			Default: "compose.prod.yaml",
		}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "compose-stack",
				Order: 10,
				Plugin: &templates.TemplatePluginAction{
					Name:    "package-manager-docker",
					Command: "compose",
					Args:    []string{"up", "--file={{ inputs.compose_file }}"},
				},
				Resources: []templates.TemplateResource{
					{
						Type:       "compose_project",
						Name:       "devex-server",
						ExternalID: "devex-server",
						Metadata: map[string]any{
							"compose_file": "{{ inputs.compose_file }}",
							"args":         []any{"--file={{ inputs.compose_file }}", 2, true, []any{"{{ inputs.compose_file }}"}},
							"removal": map[string]any{
								"args":  []any{"down", "{{ inputs.compose_file }}"},
								"steps": []any{map[string]any{"{{ inputs.compose_file }}": []any{"{{ inputs.compose_file }}"}}},
							},
						},
					},
				},
			},
		}
		spec.Lifecycle[templates.LifecycleMaintain] = []templates.TemplateStepSpec{
			{
				ID:    "compose-pull",
				Order: 10,
				If:    `has_resource("compose-stack")`,
				Plugin: &templates.TemplatePluginAction{
					Name:    "package-manager-docker",
					Command: "compose",
					Args: []string{
						"pull",
						"--file={{ resource.compose-stack.metadata.compose_file }}",
						"--project={{ resource.compose-stack.external_id }}",
						"--args={{ resource.compose-stack.metadata.args }}",
					},
				},
			},
		}

		planner := templates.TemplatePlanner{Manager: manager}
		installPlan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "compose_file=compose.prod.yaml"},
				NonInteractive: true,
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(installPlan.Steps[0].Resources[0].Metadata).To(Equal(map[string]any{
			"compose_file": "compose.prod.yaml",
			"args":         []any{"--file=compose.prod.yaml", 2, true, []any{"compose.prod.yaml"}},
			"removal": map[string]any{
				"args":  []any{"down", "compose.prod.yaml"},
				"steps": []any{map[string]any{"compose.prod.yaml": []any{"compose.prod.yaml"}}},
			},
		}))

		maintainPlan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleMaintain,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
			KnownResources: map[string]templates.ResourceDeclaration{
				"compose-stack": {
					Type:       "compose_project",
					Name:       "devex-server",
					ExternalID: "devex-server",
					Metadata: map[string]any{
						"compose_file": "compose.prod.yaml",
						"args":         []any{"--detach", 2},
					},
				},
			},
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(maintainPlan.Steps[0].Request.Args).To(Equal([]string{
			"pull",
			"--file=compose.prod.yaml",
			"--project=devex-server",
			"--args=--detach,2",
		}))
	})

	It("resolves app refs through the planner resolver", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "git",
				Order: 10,
				App:   &templates.TemplateAppAction{Ref: "git"},
			},
		}
		planner := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"git": {
					BaseConfig:     types.BaseConfig{Name: "Git", Category: "development"},
					InstallMethod:  "apt",
					InstallCommand: "git",
				},
			}},
		}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.Steps[0].Request.Plugin).To(Equal("package-manager-apt"))
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"git"}))
	})

	It("runs a plugin-method app ref as its own plugin step (#757)", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "mise",
				Order: 10,
				App:   &templates.TemplateAppAction{Ref: "mise"},
			},
		}
		planner := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"mise": {
					BaseConfig:     types.BaseConfig{Name: "mise", Category: "development"},
					InstallMethod:  types.InstallMethodPlugin,
					InstallCommand: "package-manager-mise ensure-installed",
				},
			}},
		}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.Steps[0].Request.Plugin).To(Equal("package-manager-mise"))
		Expect(plan.Steps[0].Request.Command).To(Equal("ensure-installed"))
		Expect(plan.Steps[0].Request.Args).To(BeEmpty())
	})

	It("refuses to remove a plugin-method app through its app reference (#757)", func() {
		spec.Lifecycle[templates.LifecycleRemove] = []templates.TemplateStepSpec{
			{ID: "mise", Order: 10, App: &templates.TemplateAppAction{Ref: "mise", Command: "remove"}},
		}
		planner := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"mise": {
					BaseConfig:       types.BaseConfig{Name: "mise", Category: "development"},
					InstallMethod:    types.InstallMethodPlugin,
					InstallCommand:   "package-manager-mise ensure-installed",
					UninstallCommand: "tool-example teardown",
				},
			}},
		}
		_, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleRemove,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
		})
		var manual *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manual)).To(BeTrue(), "%v", err)
	})

	It("rejects dangerous shell input after interpolation", func() {
		spec.Inputs["message"] = templates.TemplateInput{Type: "text", Required: true}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "echo",
				Shell: &templates.TemplateShellAction{Command: "echo", Args: []string{"{{ inputs.message }}"}},
			},
		}
		planner := templates.TemplatePlanner{Manager: manager}

		_, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "message=; rm -rf /"},
				NonInteractive: true,
			},
		})

		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("shell argument must not start with a shell operator"))
	})

	It("allows shell metacharacters inside typed argument data", func() {
		spec.Inputs["message"] = templates.TemplateInput{Type: "text", Required: true}
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:    "echo",
				Shell: &templates.TemplateShellAction{Command: "echo", Args: []string{"--message={{ inputs.message }}"}},
			},
		}
		planner := templates.TemplatePlanner{Manager: manager}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "message=greeting; farewell"},
				NonInteractive: true,
			},
		})

		Expect(err).ToNot(HaveOccurred())
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"--message=greeting; farewell"}))
	})

	It("rejects dangerous file and service inputs after interpolation", func() {
		spec.Inputs["path"] = templates.TemplateInput{Type: "text", Required: true}
		spec.Inputs["service"] = templates.TemplateInput{Type: "text", Required: true}
		planner := templates.TemplatePlanner{Manager: manager}

		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID: "file",
				File: &templates.TemplateFileAction{
					Operation:   "write",
					Destination: "{{ inputs.path }}",
					Content:     "hello",
				},
			},
		}
		_, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "path=../profile", "service=docker"},
				NonInteractive: true,
			},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("path traversal"))

		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID:      "service",
				Service: &templates.TemplateServiceAction{Name: "{{ inputs.service }}", Action: "restart"},
			},
		}
		_, err = planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres", "path=/tmp/profile", "service=docker;rm"},
				NonInteractive: true,
			},
		})
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).To(ContainSubstring("service name"))
	})

	It("validates generated plugins for app and plugin steps but not shell steps", func() {
		spec.Lifecycle[templates.LifecycleInstall] = []templates.TemplateStepSpec{
			{
				ID: "app",
				App: &templates.TemplateAppAction{
					Name:      "PostgreSQL",
					Category:  "databases",
					Installer: "docker",
					Args:      []string{"postgres:16"},
				},
			},
			{
				ID:     "plugin",
				Plugin: &templates.TemplatePluginAction{Name: "package-manager-docker", Command: "status"},
			},
			{
				ID:    "shell",
				Shell: &templates.TemplateShellAction{Command: "echo", Args: []string{"hello"}},
			},
		}
		checked := map[string]bool{}
		planner := templates.TemplatePlanner{
			Manager: manager,
			PluginAvailable: func(_ context.Context, name string) bool {
				checked[name] = true
				return name != "tool-shell"
			},
		}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        []string{"databases=postgres"},
				NonInteractive: true,
			},
			ValidatePlugins: true,
		})

		Expect(err).NotTo(HaveOccurred())
		Expect(checked).To(HaveKey("package-manager-docker"))
		Expect(checked).NotTo(HaveKey("tool-shell"))
		Expect(plan.Steps).To(HaveLen(3))
		Expect(plan.Steps[2].Type).To(Equal(templates.StepTypeShell))
		Expect(plan.Steps[2].Request.Plugin).To(BeEmpty())
	})

	It("plans built-in database lifecycle requests with non-interactive answers", func() {
		planner := templates.TemplatePlanner{Manager: manager, AppResolver: dockerTestAppResolver(), LookPath: noCommandsOnPath}
		inputs := templates.InputResolverOptions{
			Answers: []string{
				"databases=postgres,redis,mysql",
				"postgres_name=devex-postgres",
				"redis_name=devex-redis",
				"mysql_name=devex-mysql",
				"mysql_password=devex-secret",
			},
			NonInteractive: true,
		}

		installPlan, err := planner.Plan(context.Background(), "databases", templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: inputs,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(installPlan, "postgres").Command).To(Equal("install"))
		Expect(stepRequest(installPlan, "postgres").Args).To(Equal([]string{
			"postgres:16",
			"--name=devex-postgres",
			"--port=127.0.0.1:5432:5432",
			"--env=POSTGRES_HOST_AUTH_METHOD=trust",
			"--volume=devex-postgres-data:/var/lib/postgresql/data",
			"--restart=unless-stopped",
			"--detach",
		}))
		Expect(stepRequest(installPlan, "redis").Args).To(ContainElements("redis:7", "--name=devex-redis", "--detach"))
		Expect(stepRequest(installPlan, "mysql").Args).To(ContainElements("mysql:8", "--name=devex-mysql", "--env=MYSQL_ROOT_PASSWORD=devex-secret"))

		resources := map[string]templates.ResourceDeclaration{
			"postgres": {Type: "container", Name: "devex-postgres", ExternalID: "devex-postgres"},
			"redis":    {Type: "container", Name: "devex-redis", ExternalID: "devex-redis"},
			"mysql":    {Type: "container", Name: "devex-mysql", ExternalID: "devex-mysql"},
		}

		maintainPlan, err := planner.Plan(context.Background(), "databases", templates.PlanOptions{
			Action:         templates.LifecycleMaintain,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(maintainPlan, "postgres-pull").Args).To(Equal([]string{"postgres:16"}))
		Expect(stepRequest(maintainPlan, "postgres-restart").Args).To(Equal([]string{"devex-postgres"}))

		statusPlan, err := planner.Plan(context.Background(), "databases", templates.PlanOptions{
			Action:         templates.LifecycleStatus,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(statusPlan, "redis-status").Command).To(Equal("status"))
		Expect(stepRequest(statusPlan, "redis-status").Args).To(Equal([]string{"devex-redis"}))

		removePlan, err := planner.Plan(context.Background(), "databases", templates.PlanOptions{
			Action:         templates.LifecycleRemove,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(removePlan, "mysql-remove").Args).To(Equal([]string{"devex-mysql", "--with-volumes"}))
	})

	It("plans built-in factorio server lifecycle requests with non-interactive answers", func() {
		planner := templates.TemplatePlanner{Manager: manager, AppResolver: dockerTestAppResolver(), LookPath: noCommandsOnPath}
		inputs := templates.InputResolverOptions{
			Answers:        []string{"container_name=devex-factorio", "server_port=34197"},
			NonInteractive: true,
		}

		installPlan, err := planner.Plan(context.Background(), "factorio-server", templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: inputs,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(installPlan, "factorio").Args).To(Equal([]string{
			"factoriotools/factorio:stable",
			"--name=devex-factorio",
			"--port=34197:34197/udp",
			"--volume=devex-factorio-data:/factorio",
			"--restart=unless-stopped",
			"--detach",
		}))

		resources := map[string]templates.ResourceDeclaration{
			"factorio": {Type: "container", Name: "devex-factorio", ExternalID: "devex-factorio"},
		}
		maintainPlan, err := planner.Plan(context.Background(), "factorio-server", templates.PlanOptions{
			Action:         templates.LifecycleMaintain,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(maintainPlan, "factorio-pull").Args).To(Equal([]string{"factoriotools/factorio:stable"}))
		Expect(stepRequest(maintainPlan, "factorio-restart").Args).To(Equal([]string{"devex-factorio"}))

		statusPlan, err := planner.Plan(context.Background(), "factorio-server", templates.PlanOptions{
			Action:         templates.LifecycleStatus,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(statusPlan, "factorio-status").Args).To(Equal([]string{"devex-factorio"}))

		removePlan, err := planner.Plan(context.Background(), "factorio-server", templates.PlanOptions{
			Action:         templates.LifecycleRemove,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(removePlan, "factorio-remove").Args).To(Equal([]string{"devex-factorio", "--with-volumes"}))
	})

	It("plans built-in server stack compose lifecycle requests with non-interactive answers", func() {
		planner := templates.TemplatePlanner{Manager: manager, AppResolver: dockerTestAppResolver(), LookPath: noCommandsOnPath}
		inputs := templates.InputResolverOptions{
			Answers:        []string{"project_name=devex-server", "compose_file=docker-compose.yml"},
			NonInteractive: true,
		}

		installPlan, err := planner.Plan(context.Background(), "server-stack", templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: inputs,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(installPlan, "compose-stack").Args).To(Equal([]string{
			"up",
			"--file=docker-compose.yml",
			"--project=devex-server",
			"--detach",
		}))

		resources := map[string]templates.ResourceDeclaration{
			"compose-stack": {
				Type:       "compose_project",
				Name:       "devex-server",
				ExternalID: "devex-server",
				Metadata: map[string]any{
					"compose_file": "docker-compose.yml",
				},
			},
		}
		maintainPlan, err := planner.Plan(context.Background(), "server-stack", templates.PlanOptions{
			Action:         templates.LifecycleMaintain,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(maintainPlan, "compose-pull").Args).To(Equal([]string{"pull", "--file=docker-compose.yml", "--project=devex-server"}))
		Expect(stepRequest(maintainPlan, "compose-restart").Args).To(Equal([]string{"up", "--file=docker-compose.yml", "--project=devex-server", "--detach"}))

		statusPlan, err := planner.Plan(context.Background(), "server-stack", templates.PlanOptions{
			Action:         templates.LifecycleStatus,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(statusPlan, "compose-status").Args).To(Equal([]string{"ps", "--file=docker-compose.yml", "--project=devex-server"}))

		removePlan, err := planner.Plan(context.Background(), "server-stack", templates.PlanOptions{
			Action:         templates.LifecycleRemove,
			InputOptions:   inputs,
			KnownResources: resources,
		})
		Expect(err).ToNot(HaveOccurred())
		Expect(stepRequest(removePlan, "compose-remove").Args).To(Equal([]string{"down", "--file=docker-compose.yml", "--project=devex-server", "--with-volumes"}))
	})

	It("rejects explicit positional args that override packages of a structured catalog apt app during planning", func() {
		ghApp := &types.AppConfig{
			BaseConfig:     types.BaseConfig{Name: "GitHub CLI"},
			InstallMethod:  "apt",
			Packages:       []string{"gh"},
			ProviderConfig: map[string]any{"packages": []string{"gh"}},
		}
		badSpec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "apt-override-args",
			Name:          "APT Override Args",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {{
					ID: "install-gh",
					App: &templates.TemplateAppAction{
						App:  ghApp,
						Args: []string{"different-pkg"},
					},
				}},
			},
		}
		badPath := writeSpec(tempDir, badSpec)
		planner := templates.TemplatePlanner{Manager: manager}

		_, err := planner.Plan(context.Background(), badPath, templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).To(MatchError(ContainSubstring("step install-gh: args cannot override the packages of catalog app GitHub CLI")))

		// Matching positional args or flags-only args plan successfully.
		okSpec := badSpec
		okSpec.ID = "apt-matching-args"
		okSpec.Lifecycle = map[templates.LifecycleAction][]templates.TemplateStepSpec{
			templates.LifecycleInstall: {{
				ID: "install-gh",
				App: &templates.TemplateAppAction{
					App:  ghApp,
					Args: []string{"--yes", "gh"},
				},
			}},
		}
		okPath := writeSpec(tempDir, okSpec)
		plan, err := planner.Plan(context.Background(), okPath, templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepRequest(plan, "install-gh").Args).To(Equal([]string{"--yes", "gh"}))
	})

	It("rejects explicit positional args that override packages of a structured tapped cask catalog app during planning", func() {
		orcaApp := &types.AppConfig{
			BaseConfig:    types.BaseConfig{Name: "Orca"},
			InstallMethod: "brew",
			Packages:      []string{"stablyai/orca/orca"},
			ProviderConfig: map[string]any{
				"packages": []string{"stablyai/orca/orca"},
				"cask":     true,
				"tap":      map[string]any{"name": "stablyai/orca"},
			},
		}
		for _, command := range []string{"install", "upgrade"} {
			badSpec := templates.TemplateSpec{
				SchemaVersion: templates.TemplateSchemaVersion,
				ID:            "brew-override-args-" + command,
				Name:          "Brew Override Args",
				Version:       "1.0.0",
				Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
					templates.LifecycleInstall: {{
						ID: "orca-" + command,
						App: &templates.TemplateAppAction{
							App:     orcaApp,
							Command: command,
							Args:    []string{"other-cask"},
						},
					}},
				},
			}
			badPath := writeSpec(tempDir, badSpec)
			planner := templates.TemplatePlanner{Manager: manager}

			_, err := planner.Plan(context.Background(), badPath, templates.PlanOptions{Action: templates.LifecycleInstall})
			Expect(err).To(MatchError(ContainSubstring("step orca-" + command + ": args cannot override the packages of catalog app Orca")))
		}
	})

	It("fails planning for a non-optional app ref with no host install option", func() {
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "required-unsupported-ref",
			Name:          "Required Unsupported Ref",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "install-tool",
						Order: 10,
						App:   &templates.TemplateAppAction{Ref: "LinuxOnly"},
					},
				},
			},
		}
		planner := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"LinuxOnly": {
					BaseConfig: types.BaseConfig{Name: "LinuxOnly", Category: "Development Tools"},
				},
			}},
		}

		_, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).To(MatchError(ContainSubstring("install method is required for app LinuxOnly")))
	})

	It("omits an optional app ref with no host option, prunes dependents, and records a visible skip reason", func() {
		DeferCleanup(types.PinCatalogOSForTesting("linux"))
		DeferCleanup(types.PinCatalogPlatformForTesting(platform.DetectionResult{
			OS:           "linux",
			Distribution: "opensuse-tumbleweed",
			Architecture: "amd64",
		}))

		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "optional-unsupported-ref",
			Name:          "Optional Unsupported Ref",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "catalog-step",
						Order: 5,
						App:   &templates.TemplateAppAction{Ref: "Docker", Optional: true},
					},
					{
						ID:        "fallback-step",
						Order:     10,
						DependsOn: []string{"catalog-step"},
						Plugin:    &templates.TemplatePluginAction{Name: "package-manager-docker", Command: "ensure-installed"},
					},
				},
			},
		}
		planner := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"Docker": {
					BaseConfig: types.BaseConfig{Name: "Docker", Category: "Development Tools"},
				},
			}},
			System: map[string]string{"os": "linux"},
		}

		plan, err := planner.Plan(context.Background(), writeSpec(tempDir, spec), templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"fallback-step"}))
		Expect(plannedStep(plan, "fallback-step").DependsOn).To(BeEmpty())
		Expect(plan.SkippedSteps).To(Equal([]templates.SkippedStep{{
			ID:     "catalog-step",
			Reason: "Docker has no install option for linux/opensuse-tumbleweed",
		}}))
	})

	It("does not require inputs that only an omitted optional app step uses", func() {
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "optional-ref-input",
			Name:          "Optional Ref Input",
			Version:       "1.0.0",
			Inputs: map[string]templates.TemplateInput{
				"docker_label": {Type: "text", Required: true},
			},
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "catalog-step",
						Order: 5,
						App: &templates.TemplateAppAction{
							Ref:      "Docker",
							Optional: true,
							Metadata: map[string]any{"label": "{{ inputs.docker_label }}"},
						},
					},
					{
						ID:     "fallback-step",
						Order:  10,
						Plugin: &templates.TemplatePluginAction{Name: "package-manager-docker", Command: "ensure-installed"},
					},
				},
			},
		}
		path := writeSpec(tempDir, spec)
		nonInteractive := templates.PlanOptions{
			Action:       templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{NonInteractive: true},
		}

		unsupported := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"Docker": {BaseConfig: types.BaseConfig{Name: "Docker", Category: "Development Tools"}},
			}},
		}
		plan, err := unsupported.Plan(context.Background(), path, nonInteractive)
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(plan)).To(Equal([]string{"fallback-step"}))
		Expect(plan.Inputs).NotTo(HaveKey("docker_label"))

		supported := templates.TemplatePlanner{
			Manager: manager,
			AppResolver: testAppResolver{apps: map[string]*types.AppConfig{
				"Docker": {
					BaseConfig:     types.BaseConfig{Name: "Docker", Category: "Development Tools"},
					InstallMethod:  "apt",
					InstallCommand: "docker.io",
				},
			}},
		}
		_, err = supported.Plan(context.Background(), path, nonInteractive)
		Expect(err).To(MatchError(ContainSubstring("docker_label")))
	})

	It("rejects app optional without ref during validation", func() {
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "invalid-optional-app",
			Name:          "Invalid Optional App",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:    "inline-app",
						Order: 10,
						App: &templates.TemplateAppAction{
							Name:      "Inline",
							Installer: "apt",
							Optional:  true,
						},
					},
				},
			},
		}
		Expect(manager.ValidateTemplateSpec(spec)).To(MatchError(ContainSubstring("app optional requires ref")))
	})

	It("evaluates command_exists conditions using the injected LookPath", func() {
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "command-exists-check",
			Name:          "Command Exists Check",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {
					{
						ID:     "when-missing",
						Order:  10,
						If:     `!command_exists("dockerd")`,
						Plugin: &templates.TemplatePluginAction{Name: "package-manager-apt", Command: "install", Args: []string{"docker-ce"}},
					},
					{
						ID:        "when-present",
						Order:     20,
						DependsOn: []string{"when-missing"},
						If:        `command_exists("dockerd")`,
						Plugin:    &templates.TemplatePluginAction{Name: "package-manager-docker", Command: "ensure-installed"},
					},
				},
			},
		}
		path := writeSpec(tempDir, spec)

		absentPlanner := templates.TemplatePlanner{
			Manager:  manager,
			LookPath: noCommandsOnPath,
		}
		absentPlan, err := absentPlanner.Plan(context.Background(), path, templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(absentPlan)).To(Equal([]string{"when-missing"}))

		presentPlanner := templates.TemplatePlanner{
			Manager: manager,
			LookPath: func(file string) (string, error) {
				if file == "dockerd" {
					return "/usr/bin/dockerd", nil
				}
				return "", exec.ErrNotFound
			},
		}
		presentPlan, err := presentPlanner.Plan(context.Background(), path, templates.PlanOptions{Action: templates.LifecycleInstall})
		Expect(err).NotTo(HaveOccurred())
		Expect(stepIDs(presentPlan)).To(Equal([]string{"when-present"}))
		Expect(plannedStep(presentPlan, "when-present").DependsOn).To(BeEmpty())
		Expect(absentPlan.CommandProbes).To(Equal(map[string]bool{"dockerd": false}))
		Expect(presentPlan.CommandProbes).To(Equal(map[string]bool{"dockerd": true}))
	})

	It("finds executables in injected system binary directories after LookPath fails, except on Windows", func() {
		if runtime.GOOS == "windows" {
			Skip("the sbin fallback is never searched on a Windows host")
		}
		sbinDir := GinkgoT().TempDir()
		dockerdPath := filepath.Join(sbinDir, "dockerd")
		Expect(os.WriteFile(dockerdPath, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		nonExecPath := filepath.Join(sbinDir, "not-exec")
		Expect(os.WriteFile(nonExecPath, []byte("plain file\n"), 0o644)).To(Succeed())

		found, err := templates.EvaluateCondition(`command_exists("dockerd")`, templates.EvaluationContext{
			System:           map[string]string{"os": "linux"},
			LookPath:         noCommandsOnPath,
			SystemBinaryDirs: []string{sbinDir},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(found).To(BeTrue())

		notExec, err := templates.EvaluateCondition(`command_exists("not-exec")`, templates.EvaluationContext{
			System:           map[string]string{"os": "linux"},
			LookPath:         noCommandsOnPath,
			SystemBinaryDirs: []string{sbinDir},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(notExec).To(BeFalse())

		windowsFound, err := templates.EvaluateCondition(`command_exists("dockerd")`, templates.EvaluationContext{
			System:           map[string]string{"os": "windows"},
			LookPath:         noCommandsOnPath,
			SystemBinaryDirs: []string{sbinDir},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(windowsFound).To(BeFalse())
	})

	It("rejects command_exists with an input reference so no input value is saved as a probe", func() {
		probed := false
		_, err := templates.EvaluateCondition(`command_exists(inputs.tool)`, templates.EvaluationContext{
			Inputs:         map[string]any{"tool": "secret-tool"},
			System:         map[string]string{"os": "linux"},
			LookPath:       noCommandsOnPath,
			OnCommandProbe: func(string, bool) { probed = true },
		})
		Expect(err).To(MatchError(ContainSubstring("command_exists takes a quoted command name")))
		Expect(probed).To(BeFalse())
	})

	It("replays recorded command_exists probes and delegates unrecorded commands to the fallback", func() {
		fallbackCalls := []string{}
		fallback := func(file string) (string, error) {
			fallbackCalls = append(fallbackCalls, file)
			if file == "git" || file == "dockerd" {
				return "/usr/sbin/" + file, nil
			}
			return "", exec.ErrNotFound
		}

		replay := templates.ReplayLookPath(map[string]bool{
			"dockerd": false,
			"podman":  true,
		}, fallback)

		_, err := replay("dockerd")
		Expect(err).To(MatchError(exec.ErrNotFound))

		gotPodman, err := replay("podman")
		Expect(err).NotTo(HaveOccurred())
		Expect(gotPodman).To(Equal("podman"))

		gotGit, err := replay("git")
		Expect(err).NotTo(HaveOccurred())
		Expect(gotGit).To(Equal("/usr/sbin/git"))
		Expect(fallbackCalls).To(Equal([]string{"git"}))
	})

	It("plans twice from answer files read once, as resume does with --answer-file /dev/stdin", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "template.yaml")
		Expect(os.WriteFile(path, []byte(`schema_version: devex.template/v1
id: needs-mode
name: Needs Mode
version: 1.0.0
inputs:
  mode:
    type: text
    required: true
lifecycle:
  install:
    - id: app
      plugin:
        name: package-manager-docker
        command: install
        args:
          - redis:7
`), 0o600)).To(Succeed())
		answerFile := filepath.Join(dir, "answers.yaml")
		Expect(os.WriteFile(answerFile, []byte("mode: fast\n"), 0o600)).To(Succeed())

		options, err := templates.InputResolverOptions{AnswerFiles: []string{answerFile}, NonInteractive: true}.WithAnswerFilesLoaded()
		Expect(err).NotTo(HaveOccurred())
		// A stream can be read only once; a deleted file stands in for it.
		Expect(os.Remove(answerFile)).To(Succeed())

		planner := templates.TemplatePlanner{Manager: templates.NewTemplateManager(GinkgoT().TempDir())}
		for range 2 {
			plan, err := planner.Plan(context.Background(), path, templates.PlanOptions{Action: templates.LifecycleInstall, InputOptions: options})
			Expect(err).NotTo(HaveOccurred())
			Expect(plan.Inputs).To(HaveKeyWithValue("mode", "fast"))
		}
	})

	It("redacts overlapping sensitive values through RedactStringWithSensitiveValues", func() {
		Expect(templates.RedactStringWithSensitiveValues("prefix abcdefgh suffix", []string{"abcdef", "cdefgh"})).To(Equal("prefix [REDACTED] suffix"))
	})
})

func writeSpec(tempDir string, spec templates.TemplateSpec) string {
	GinkgoHelper()
	path := filepath.Join(tempDir, spec.ID+".yaml")
	data, err := yaml.Marshal(spec)
	Expect(err).ToNot(HaveOccurred())
	Expect(os.WriteFile(path, data, 0600)).To(Succeed())
	return path
}

type schemaSource struct{ schema string }

func (s schemaSource) InstalledPlugins(context.Context) map[string]sdk.PluginMetadata {
	return map[string]sdk.PluginMetadata{"tool-x": {PluginInfo: sdk.PluginInfo{Name: "tool-x", Version: "1.0.0"}}}
}

func (s schemaSource) RunInstalledPlugin(context.Context, string, sdk.Request, sdk.PluginRunOptions) (sdk.Response, error) {
	return sdk.Response{Results: []sdk.Result{{Item: "schema", Data: json.RawMessage(s.schema)}}}, nil
}

var _ = Describe("Rejected answers for sensitive inputs", func() {
	DescribeTable("are not quoted in the error",
		func(input templates.TemplateInput, reason string) {
			input.Sensitive = true
			_, err := templates.ResolveInputs(context.Background(), templates.TemplateSpec{
				Inputs: map[string]templates.TemplateInput{"key": input},
			}, templates.InputResolverOptions{Answers: []string{"key=S3cr3tTok"}, NonInteractive: true})
			Expect(err).To(MatchError(And(ContainSubstring("'key'"), ContainSubstring(reason))))
			Expect(err.Error()).NotTo(ContainSubstring("S3cr3tTok"))
		},
		Entry("select", templates.TemplateInput{Type: "select", Options: []templates.TemplateInputOption{{Value: "a"}}}, "unsupported option '[REDACTED]'"),
		Entry("multiselect", templates.TemplateInput{Type: "multiselect", Options: []templates.TemplateInputOption{{Value: "a"}}}, "unsupported option '[REDACTED]'"),
		Entry("bool", templates.TemplateInput{Type: "bool"}, "expected true or false"),
	)
})

var _ = Describe("Values plugin schemas mark secret", func() {
	redactStep := func(step templates.PlannedStep) string {
		GinkgoHelper()
		schemas := pluginschema.NewStore(GinkgoT().TempDir(), schemaSource{schema: `{"properties":{
			"settings":{"type":"object","properties":{"license":{"type":"string","x-devex-secret":true}}},
			"item":{"type":"object","properties":{"id":{"type":"string"},"pin":{"type":"integer","x-devex-secret":true},"command":{"type":"array","x-devex-secret":true}}}}}`})
		steps := []templates.PlannedStep{step}
		plan := templates.RedactPlanWithSensitiveValues(templates.ExecutionPlan{
			Steps:           steps,
			SensitiveValues: templates.SecretStepValues(context.Background(), schemas, steps),
		})
		out, err := json.Marshal(plan)
		Expect(err).NotTo(HaveOccurred())
		return string(out)
	}

	DescribeTable("redacts by the words an install runs", func(method, command string) {
		out := redactStep(templates.PlannedStep{Type: templates.StepTypeApp,
			App:     &types.AppConfig{InstallMethod: method, InstallCommand: command, ProviderConfig: types.ProviderConfig(nil, map[string]any{"command": command})},
			Request: templates.ExecutionRequest{Plugin: "tool-x", Command: "install", Args: []string{"--license=first second"}},
		})
		Expect(out).NotTo(Or(ContainSubstring("first"), ContainSubstring("second")))
	},
		Entry("plugin", "plugin", `tool-x install --license=first\ second`),
		Entry("package", "apt", `--license=first\ second`),
		Entry("container", "docker", `docker run --license=first\ second img`),
		Entry("invalid command", "deb", `--license=first\ second "oops`),
	)

	DescribeTable("redacts quoted sensitive template inputs", func(method string) {
		const value = "my'sample"
		command := types.JoinCommandWords([]string{"echo", "--label=" + value})
		if method == "script" {
			command += " | cat"
		}
		app := &types.AppConfig{InstallMethod: method, InstallCommand: command, ProviderConfig: types.ProviderConfig(nil, map[string]any{"command": command})}
		plan := templates.RedactPlanWithSensitiveValues(templates.ExecutionPlan{
			SensitiveValues: []string{value}, Steps: []templates.PlannedStep{{App: app}},
		})
		got := plan.Steps[0].App
		Expect(got.InstallCommand).To(And(ContainSubstring("[REDACTED]"), Not(ContainSubstring("sample"))))
		Expect(got.ProviderConfig).To(Equal(types.ProviderConfig(nil, map[string]any{"command": got.InstallCommand})))
		Expect(app.InstallCommand).To(Equal(command))
	},
		Entry("package", "deb"),
		Entry("script", "script"),
	)

	It("hides them when the step's other arguments are invalid", func() {
		out := redactStep(templates.PlannedStep{Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
			Plugin: "tool-x", Command: "install", Args: []string{"--scope=everywhere", "--license=Marked-1", "pkg", "--", "Marked-2", "--scope=Marked-3"},
		}})
		Expect(out).To(ContainSubstring(`["--scope=everywhere","--license=[REDACTED]","pkg","--","[REDACTED]","[REDACTED]"]`))
	})

	It("hides them in an app's options and numeric provider fields", func() {
		out := redactStep(templates.PlannedStep{
			Type: templates.StepTypeApp,
			App: &types.AppConfig{
				Options:        []string{"--license=Marked-1"},
				ProviderConfig: map[string]any{"pin": 8675309, "port": 8080},
			},
			Request: templates.ExecutionRequest{Plugin: "tool-x", Command: "install", Args: []string{"--license=Marked-1", "pkg"}},
		})
		Expect(out).NotTo(ContainSubstring("Marked-1"))
		Expect(out).To(ContainSubstring(`"pin":"[REDACTED]","port":8080`))
	})
})

func stepRequest(plan *templates.ExecutionPlan, stepID string) templates.ExecutionRequest {
	GinkgoHelper()
	for _, step := range plan.Steps {
		if step.ID == stepID {
			return step.Request
		}
	}
	Fail("missing planned step " + stepID)
	return templates.ExecutionRequest{}
}
