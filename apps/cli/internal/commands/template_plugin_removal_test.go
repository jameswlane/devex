package commands

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type pluginMethodAppResolver struct{}

func (pluginMethodAppResolver) ResolveTemplateApp(string) (*types.AppConfig, error) {
	return &types.AppConfig{
		BaseConfig:     types.BaseConfig{Name: "mise", Category: "development"},
		InstallMethod:  types.InstallMethodPlugin,
		InstallCommand: "package-manager-mise ensure-installed",
	}, nil
}

var _ = Describe("Template removal of a plugin-method app (#757)", func() {
	It("reports manual removal instead of building a removal plan from recorded resources", func() {
		dir := GinkgoT().TempDir()
		spec := templates.TemplateSpec{
			SchemaVersion: templates.TemplateSchemaVersion,
			ID:            "tools",
			Name:          "Tools",
			Version:       "1.0.0",
			Lifecycle: map[templates.LifecycleAction][]templates.TemplateStepSpec{
				templates.LifecycleInstall: {{ID: "mise", Order: 10, App: &templates.TemplateAppAction{Ref: "mise"}}},
				templates.LifecycleRemove:  {{ID: "mise", Order: 10, App: &templates.TemplateAppAction{Ref: "mise", Command: "remove"}}},
			},
		}
		data, err := yaml.Marshal(spec)
		Expect(err).NotTo(HaveOccurred())
		path := filepath.Join(dir, "tools.yaml")
		Expect(os.WriteFile(path, data, 0o600)).To(Succeed())

		run := state.TemplateRun{ID: "tools-install-1", TemplateID: "tools", TemplateVersion: "1.0.0", Action: templates.LifecycleInstall, Status: state.RunStatusSucceeded}
		resources := []state.ManagedResource{{
			ID: "mise-resource", RunID: run.ID, TemplateID: run.TemplateID, StepID: "mise", Type: "app", Name: "mise",
			Plugin: "package-manager-mise", CurrentState: state.ResourceStatePresent,
			Metadata: map[string]any{"removal": map[string]any{"plugin": "package-manager-mise", "command": "remove", "args": []string{"mise"}}},
		}}
		planner := templates.TemplatePlanner{Manager: templates.NewTemplateManager(dir), AppResolver: pluginMethodAppResolver{}}

		plan, err := planTemplateLifecycle(context.Background(), planner, path, templates.LifecycleRemove, run, resources, resources, knownResourcesByStep(resources), templateLifecycleOptions{NonInteractive: true})
		var manual *sdk.ManualRemovalRequiredError
		Expect(errors.As(err, &manual)).To(BeTrue(), "%v", err)
		Expect(plan).To(BeNil())
	})
})

var _ = Describe("Template cleanup steps matched to recorded resources (#772)", func() {
	run := state.TemplateRun{ID: "db-install-1", TemplateID: "db", Action: templates.LifecycleInstall, Status: state.RunStatusSucceeded}

	// recorded is what install step "db" left behind; an empty hintCommand
	// records no removal hint.
	recorded := func(hintCommand string) []state.ManagedResource {
		resource := state.ManagedResource{
			ID: "db-resource", RunID: run.ID, TemplateID: run.TemplateID, StepID: "db", Type: "container", Name: "devex-db",
			ExternalID: "devex-db", Plugin: "package-manager-docker", CurrentState: state.ResourceStatePresent,
		}
		if hintCommand != "" {
			resource.Metadata = map[string]any{"removal": map[string]any{
				"plugin": "package-manager-docker", "command": hintCommand, "args": []string{"devex-db"},
			}}
		}
		return []state.ManagedResource{resource}
	}
	removePlan := func(steps ...templates.PlannedStep) templates.ExecutionPlan {
		return templates.ExecutionPlan{Action: templates.LifecycleRemove, Steps: steps}
	}
	pluginStep := func(id, command string) templates.PlannedStep {
		return templates.PlannedStep{ID: id, Order: 1, Type: templates.StepTypePlugin, Request: templates.ExecutionRequest{
			Plugin: "package-manager-docker", Command: command, Args: []string{"devex-db"},
		}}
	}
	operation := func(stepID string, status state.OperationStatus) []state.OperationRecord {
		return []state.OperationRecord{{StepID: stepID, Action: templates.LifecycleRemove, Status: status}}
	}

	DescribeTable("a same-ID teardown step is the resource's only removal", func(hintCommand string) {
		resources := recorded(hintCommand)
		plan := removePlan(pluginStep("db", "teardown"))

		augmented, err := augmentRemovePlanWithRecordedResources(plan, run, resources, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(augmented.Steps).To(Equal(plan.Steps))
		Expect(cleanedUpResourceIDs(augmented, finishedSteps(operation("db", state.OperationStatusSucceeded), augmented.Steps), resources)).To(HaveKey("db-resource"))
		Expect(cleanedUpResourceIDs(augmented, finishedSteps(operation("db", state.OperationStatusFailed), augmented.Steps), resources)).To(BeEmpty())
	},
		Entry("without a removal hint", ""),
		Entry("with a removal hint", "uninstall"),
	)

	It("still refuses a resource without a hint that only a different-ID status step names", func() {
		_, err := augmentRemovePlanWithRecordedResources(removePlan(pluginStep("db-check", "status")), run, recorded(""), false)
		Expect(err).To(MatchError(ContainSubstring("does not include removal hints")))
	})

	It("still adds the recorded removal when the same-ID step is a group", func() {
		group := templates.PlannedStep{ID: "db", Order: 1, Type: templates.StepTypeGroup}
		augmented, err := augmentRemovePlanWithRecordedResources(removePlan(group), run, recorded("uninstall"), false)
		Expect(err).NotTo(HaveOccurred())
		Expect(augmented.Steps).To(HaveLen(2))
		Expect(augmented.Steps[1].Request.Command).To(Equal("uninstall"))
	})

	It("marks a resource removed after its own hint's custom command succeeds", func() {
		resources := recorded("teardown")
		augmented, err := augmentRemovePlanWithRecordedResources(removePlan(), run, resources, false)
		Expect(err).NotTo(HaveOccurred())
		Expect(augmented.Steps).To(HaveLen(1))
		Expect(augmented.Steps[0].Request.Command).To(Equal("teardown"))
		Expect(cleanedUpResourceIDs(augmented, finishedSteps(operation(augmented.Steps[0].ID, state.OperationStatusSucceeded), augmented.Steps), resources)).To(HaveKey("db-resource"))
	})
})
