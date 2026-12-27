package templateexec_test

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security/policytest"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

var _ = Describe("Template policy check for plugin step operands (#1254)", func() {
	planWith := func(action templates.LifecycleAction, operand string) templates.ExecutionPlan {
		return templates.ExecutionPlan{
			ID: "plan-operands", TemplateID: "policy-test", Action: action,
			Steps: []templates.PlannedStep{{
				ID: "a", Type: templates.StepTypePlugin,
				Request: templates.ExecutionRequest{Plugin: "package-manager-deb", Command: "install", Args: []string{operand}},
			}},
		}
	}

	BeforeEach(func() {
		// The deb plugin marks its packages as sources, since they can be URLs.
		policytest.Use(policytest.Schemas{"package-manager-deb": &pluginschema.Doc{
			Item: policytest.Object(map[string]any{"packages": policytest.List(policytest.Source("url"))}),
		}})
		writeTestOrgPolicy("version: '1'\nsources:\n  deny: ['https://denied.example/']\n")
	})

	DescribeTable("refuses a denied source before any step runs", func(action templates.LifecycleAction, dryRun bool) {
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(),
			planWith(action, "https://denied.example/x.deb"), templateexec.ExecuteOptions{DryRun: dryRun})
		Expect(err).To(MatchError(And(ContainSubstring("https://denied.example/x.deb"), ContainSubstring("sources.deny"))))
		Expect(exec.calls).To(BeEmpty())
	},
		Entry("install dry run", templates.LifecycleInstall, true),
		Entry("install", templates.LifecycleInstall, false),
		Entry("maintain", templates.LifecycleMaintain, false),
	)

	It("checks an operand by what the step's command does with it (#1256)", func() {
		item := policytest.Object(map[string]any{"packages": policytest.List(map[string]any{"type": "string"})})
		item["x-devex-operand-sources"] = map[string]any{"pull": "image"}
		policytest.Use(policytest.Schemas{"package-manager-docker": &pluginschema.Doc{Item: item}})
		writeTestOrgPolicy("version: '1'\nsources:\n  allow: ['docker.io/']\n")
		run := func(command, operand string) (*recordingPluginExecutor, error) {
			plan := planWith(templates.LifecycleInstall, operand)
			plan.Steps[0].Request.Plugin, plan.Steps[0].Request.Command = "package-manager-docker", command
			exec := &recordingPluginExecutor{}
			_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
			return exec, err
		}
		exec, err := run("pull", "evil.example/img:1")
		Expect(err).To(MatchError(And(ContainSubstring("evil.example/img:1"), ContainSubstring("sources.allow"))))
		Expect(exec.calls).To(BeEmpty())
		exec, err = run("restart", "postgres16")
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.calls).To(HaveLen(1))
	})

	It("redacts a sensitive answer in the denied source", func() {
		plan := planWith(templates.LifecycleInstall, "https://denied.example/S3cr3t/x.deb")
		plan.SensitiveValues = []string{"S3cr3t"}
		_, err := templateexec.NewExecutionRuntime(nil, nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{DryRun: true})
		Expect(err).To(MatchError(And(ContainSubstring("sources.deny"), Not(ContainSubstring("S3cr3t")))))
	})

	It("runs a step whose source is allowed", func() {
		exec := &recordingPluginExecutor{}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), exec).Execute(context.Background(),
			planWith(templates.LifecycleInstall, "https://allowed.example/x.deb"), templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(exec.calls).To(HaveLen(1))
	})
})
