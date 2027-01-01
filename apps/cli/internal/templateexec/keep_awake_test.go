package templateexec_test

import (
	"context"
	"errors"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

type stepFunc func(context.Context) error

func (f stepFunc) ExecuteStep(ctx context.Context, _ templates.PlannedStep) (map[string]any, error) {
	return nil, f(ctx)
}

var _ = Describe("Keeping a Mac awake during a template run", func() {
	DescribeTable("holds only while it installs", func(action templates.LifecycleAction, dryRun bool, outcome string, want ...string) {
		events := []string{}
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runtime := templateexec.NewExecutionRuntime(newMemoryStateStore(), nil)
		runtime.Executors[templates.StepTypeShell] = stepFunc(func(context.Context) error {
			events = append(events, "step")
			switch outcome {
			case "failure":
				return errors.New("no network")
			case "cancellation":
				cancel()
				return ctx.Err()
			}
			return nil
		})
		step := func(id string, needs ...string) templates.PlannedStep {
			return templates.PlannedStep{ID: id, Type: templates.StepTypeShell, DependsOn: needs, OnError: templates.ErrorPolicyStop}
		}
		plan := templates.ExecutionPlan{ID: "run", TemplateID: "demo", Action: action, Steps: []templates.PlannedStep{step("first"), step("second", "first")}}
		_, err := runtime.Execute(ctx, plan, templateexec.ExecuteOptions{DryRun: dryRun})
		Expect(err != nil).To(Equal(outcome != "success"))
		Expect(events).To(Equal(append([]string{}, want...)))
	},
		Entry("success", templates.LifecycleInstall, false, "success", "awake", "step", "step", "released"),
		Entry("maintenance", templates.LifecycleMaintain, false, "success", "awake", "step", "step", "released"),
		Entry("failure", templates.LifecycleInstall, false, "failure", "awake", "step", "released"),
		Entry("cancellation", templates.LifecycleInstall, false, "cancellation", "awake", "step", "released"),
		Entry("dry run", templates.LifecycleInstall, true, "success"),
		Entry("removal", templates.LifecycleRemove, false, "success", "step", "step"),
	)

	It("does nothing for a plan with only group steps", func() {
		events := []string{}
		DeferCleanup(keepawake.RecordForTesting(func(event string) { events = append(events, event) }))
		plan := templates.ExecutionPlan{ID: "run", TemplateID: "demo", Action: templates.LifecycleInstall, Steps: []templates.PlannedStep{{ID: "tools", Type: templates.StepTypeGroup}}}
		_, err := templateexec.NewExecutionRuntime(newMemoryStateStore(), nil).Execute(context.Background(), plan, templateexec.ExecuteOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(events).To(BeEmpty())
	})
})
