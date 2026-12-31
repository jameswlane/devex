package templateexec_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

var _ = Describe("Template policy check for planned inline step arguments (#921)", func() {
	BeforeEach(func() {
		DeferCleanup(providers.PinForTesting(providers.Provider{
			Name:         "settings-only",
			Plugin:       "package-manager-settings-only",
			Platforms:    []string{providers.Linux, providers.MacOS, providers.Windows},
			CatalogKnown: true,
		}))
		policytest.Use(policytest.Schemas{
			"package-manager-settings-only": &pluginschema.Doc{
				Settings: policytest.Object(map[string]any{
					"note": map[string]any{"type": "string"},
					"url":  policytest.Source("url"),
				}),
			},
		})
		writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
	})

	planAction := func(action string, answers ...string) templates.ExecutionPlan {
		GinkgoHelper()
		dir := GinkgoT().TempDir()
		templatePath := filepath.Join(dir, "inline-args.yaml")
		specYAML := `schema_version: "devex.template/v1"
id: inline-args
name: Inline Args Test
version: "1.0.0"
description: Test inline app step args
inputs:
  token:
    type: text
    prompt: Token
    sensitive: true
    default: ""
lifecycle:
  install:
    - id: install-inline
      app:
` + action
		Expect(os.WriteFile(templatePath, []byte(specYAML), 0o600)).To(Succeed())

		planner := templates.TemplatePlanner{
			Manager:         templates.NewTemplateManager(dir),
			PluginAvailable: func(context.Context, string) bool { return true },
		}
		plan, err := planner.Plan(context.Background(), templatePath, templates.PlanOptions{
			Action: templates.LifecycleInstall,
			InputOptions: templates.InputResolverOptions{
				Answers:        answers,
				NonInteractive: true,
			},
			ValidatePlugins: true,
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(plan.Steps).To(HaveLen(1))
		return *plan
	}

	planInline := func(argsYAML string, answers ...string) templates.ExecutionPlan {
		GinkgoHelper()
		return planAction("        name: inline-tool\n        installer: settings-only\n        args:\n"+argsYAML, answers...)
	}

	It("checks the filled definition against policy and saves a redacted copy", func() {
		const definition = `        definition:
          name: "tool-{{ inputs.token }}"
          install_method: settings-only
          install_command: "--url={{ inputs.token }}"
          config_files:
            - source: "{{ inputs.token }}"
              destination: test
`
		exec := &recordingPluginExecutor{}
		store := newMemoryStateStore()
		runtime := templateexec.NewExecutionRuntime(store, exec)
		blocked := planAction(definition, "token=https://denied.example/private")
		_, err := runtime.Execute(GinkgoT().Context(), blocked, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(ContainSubstring("sources.deny"), Not(ContainSubstring("private")))))
		allowed := planAction(definition, "token=https://allowed.example/private")
		_, err = runtime.Execute(GinkgoT().Context(), allowed, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(store.runs).To(HaveLen(1))
		data, err := json.Marshal([]any{store.runs, store.operations})
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).NotTo(ContainSubstring("private"))
	})

	It("allows a planned inline step with a whitespace-containing flag value under a settings-only schema in preflight and execution", func() {
		plan := planInline("          - \"--note=hello world\"\n          - \"--url=https://allowed.example/pkg\"\n")
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"--note=hello world", "--url=https://allowed.example/pkg"}))

		exec := &recordingPluginExecutor{}
		runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec)

		res, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.DryRun).To(BeTrue())

		res, err = runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.StepsExecuted).To(Equal(1))
		Expect(exec.calls).To(HaveLen(1))
		Expect(exec.calls[0].req.Items).To(BeEmpty())

		var settings map[string]any
		Expect(json.Unmarshal(exec.calls[0].req.Settings, &settings)).To(Succeed())
		Expect(settings).To(Equal(map[string]any{
			"note": "hello world",
			"url":  "https://allowed.example/pkg",
		}))

		// Also check direct step execution (bypassing CheckOrgPolicy preflight).
		stepExec := templateexec.PluginStepExecutor{PluginExecutor: exec}
		_, err = stepExec.ExecuteStep(context.Background(), plan.Steps[0])
		Expect(err).NotTo(HaveOccurred())
	})

	It("refuses a planned inline step with a denied source URL after a space-containing flag value and redacts sensitive answers", func() {
		const secret = "S3cr3tToken"
		plan := planInline(
			"          - \"--note=hello world\"\n          - \"--url=https://denied.example/{{ inputs.token }}\"\n",
			"token="+secret,
		)
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"--note=hello world", "--url=https://denied.example/" + secret}))

		exec := &recordingPluginExecutor{}
		runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring(`"inline-tool"`),
			Not(ContainSubstring(secret)),
		)))
		Expect(exec.calls).To(BeEmpty())

		// Direct step execution denies the step too, naming the application.
		stepExec := templateexec.PluginStepExecutor{PluginExecutor: exec}
		_, err = stepExec.ExecuteStep(context.Background(), plan.Steps[0])
		Expect(err).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring(`for application "inline-tool"`),
		)))
		Expect(exec.calls).To(BeEmpty())

		// Running step denial through Execute redacts sensitive answers.
		statusPlan := plan
		statusPlan.Action = templates.LifecycleStatus
		_, err = runtime.Execute(context.Background(), statusPlan, templateexec.ExecuteOptions{})
		Expect(err).To(MatchError(And(
			ContainSubstring("sources.deny"),
			ContainSubstring(`"inline-tool"`),
			Not(ContainSubstring(secret)),
		)))
		Expect(exec.calls).To(BeEmpty())
	})

	It("refuses a planned inline step with an operand under a settings-only schema with publishes no item schema", func() {
		plan := planInline("          - \"--note=hello world\"\n          - extra-item\n")
		Expect(plan.Steps[0].Request.Args).To(Equal([]string{"--note=hello world", "extra-item"}))

		exec := &recordingPluginExecutor{}
		runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec)

		_, err := runtime.Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(
			ContainSubstring("publishes no item schema"),
			ContainSubstring("inline-tool"),
		)))
		Expect(exec.calls).To(BeEmpty())

		stepExec := templateexec.PluginStepExecutor{PluginExecutor: exec}
		_, err = stepExec.ExecuteStep(context.Background(), plan.Steps[0])
		Expect(err).To(MatchError(And(
			ContainSubstring("publishes no item schema"),
			ContainSubstring("inline-tool"),
		)))
		Expect(exec.calls).To(BeEmpty())
	})
})
