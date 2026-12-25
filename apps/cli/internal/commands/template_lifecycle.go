package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type templateLifecycleOptions struct {
	Answers        []string
	AnswerFiles    []string
	NonInteractive bool
	DryRun         bool
	Force          bool
	Format         string
	Run            string
}

type templateLifecycleResult struct {
	RunID         string                    `json:"run_id,omitempty" yaml:"run_id,omitempty"`
	SelectedRunID string                    `json:"selected_run_id,omitempty" yaml:"selected_run_id,omitempty"`
	TemplateID    string                    `json:"template_id" yaml:"template_id"`
	Action        templates.LifecycleAction `json:"action" yaml:"action"`
	DryRun        bool                      `json:"dry_run" yaml:"dry_run"`
	StepsPlanned  int                       `json:"steps_planned" yaml:"steps_planned"`
	StepsExecuted int                       `json:"steps_executed" yaml:"steps_executed"`
	Resources     []state.ManagedResource   `json:"resources,omitempty" yaml:"resources,omitempty"`
}

var templatePluginExecutorResolver = resolveTemplatePluginExecutor

func executeTemplateLifecycle(ctx context.Context, idOrPath string, action templates.LifecycleAction, opts templateLifecycleOptions, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) error {
	if idOrPath == "" {
		return fmt.Errorf("--template is required")
	}
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("failed to determine user home directory: %w", err)
	}

	manager := templates.NewTemplateManager(homeDir)
	spec, err := manager.GetTemplateSpecByIDOrPath(idOrPath)
	if err != nil {
		return err
	}
	if err := manager.ValidateTemplateSpec(*spec); err != nil {
		return err
	}

	store, err := openTemplateStateStore()
	if err != nil {
		return err
	}
	defer store.Close()

	selectedRun, resources, err := selectTemplateRunResources(ctx, store, spec.ID, action, opts.Run)
	if err != nil {
		return err
	}
	if action == templates.LifecycleStatus && len(spec.Lifecycle[templates.LifecycleStatus]) == 0 {
		// Templates without status steps (minimal, backend, full-stack) report
		// the successful install run and whatever resources it recorded.
		return displayRecordedTemplateResources(templateLifecycleResult{
			SelectedRunID: selectedRun.ID,
			TemplateID:    spec.ID,
			Action:        action,
			Resources:     resources,
		}, opts.Format)
	}
	knownResources := knownResourcesByStep(resources)

	planner := newTemplatePlanner(manager, settings, getPluginBootstrap)
	plan, err := planTemplateLifecycle(ctx, planner, idOrPath, action, selectedRun, resources, knownResources, opts)
	if err != nil {
		if action == templates.LifecycleStatus && len(resources) > 0 {
			return displayRecordedTemplateResources(templateLifecycleResult{
				SelectedRunID: selectedRun.ID,
				TemplateID:    spec.ID,
				Action:        action,
				Resources:     resources,
			}, opts.Format)
		}
		return err
	}

	if opts.DryRun {
		if err := templateexec.CheckOrgPolicy(ctx, *plan, nil, templateexec.ExecuteOptions{DryRun: true, PluginSettings: settings.Plugins}); err != nil {
			return err
		}
		redactedPlan := templates.RedactPlan(*spec, *plan)
		return displayExecutionPlan(&redactedPlan, opts.Format)
	}

	pluginExecutor, err := templatePluginExecutorResolver(getPluginBootstrap)
	if err != nil {
		return err
	}
	execRuntime, err := newTemplateRuntime(store, pluginExecutor, settings)
	if err != nil {
		return err
	}
	result, err := execRuntime.Execute(ctx, *plan, templateexec.ExecuteOptions{Concurrency: installConcurrency(), Source: idOrPath, PluginSettings: settings.Plugins})
	reportRollback(os.Stderr, result)
	reportContinuedFailures(os.Stderr, result)
	if err != nil {
		if action == templates.LifecycleStatus && len(resources) > 0 {
			return displayRecordedTemplateResources(templateLifecycleResult{
				SelectedRunID: selectedRun.ID,
				TemplateID:    spec.ID,
				Action:        action,
				Resources:     resources,
			}, opts.Format)
		}
		return err
	}
	if action == templates.LifecycleRemove {
		operations, err := store.ListOperationsByRun(ctx, result.RunID)
		if err != nil {
			return err
		}
		removedResourceIDs := removedResourceIDsForSuccessfulOperations(*plan, operations, resources)
		for index, resource := range resources {
			if resource.CurrentState == state.ResourceStateRemoved {
				continue
			}
			if !removedResourceIDs[resource.ID] {
				continue
			}
			if err := store.MarkResourceRemoved(ctx, resource.ID); err != nil {
				return err
			}
			resources[index].CurrentState = state.ResourceStateRemoved
		}
	}

	return displayTemplateLifecycleResult(templateLifecycleResult{
		RunID:         result.RunID,
		SelectedRunID: selectedRun.ID,
		TemplateID:    plan.TemplateID,
		Action:        action,
		StepsPlanned:  result.StepsPlanned,
		StepsExecuted: result.StepsExecuted,
		Resources:     resources,
	}, opts.Format)
}

func planTemplateLifecycle(ctx context.Context, planner templates.TemplatePlanner, idOrPath string, action templates.LifecycleAction, selectedRun state.TemplateRun, resources []state.ManagedResource, knownResources map[string]templates.ResourceDeclaration, opts templateLifecycleOptions) (*templates.ExecutionPlan, error) {
	inputOptions := templates.InputResolverOptions{
		Answers:        opts.Answers,
		AnswerFiles:    opts.AnswerFiles,
		NonInteractive: opts.NonInteractive,
	}
	if action == templates.LifecycleRemove {
		if plan, ok := recordedRemovePlan(selectedRun); ok {
			plan = prepareRecordedLifecyclePlan(plan, action, opts.Force)
			return &plan, nil
		}
	}

	plan, err := planner.Plan(ctx, idOrPath, templates.PlanOptions{
		Action:         action,
		KnownResources: knownResources,
		InputOptions:   inputOptions,
	})
	if err == nil {
		if action == templates.LifecycleRemove {
			prepared := prepareRecordedLifecyclePlan(*plan, action, opts.Force)
			if len(resources) > 0 {
				augmented, augmentErr := augmentRemovePlanWithRecordedResources(prepared, selectedRun, resources, opts.Force)
				if augmentErr != nil {
					return nil, augmentErr
				}
				prepared = augmented
			}
			return &prepared, nil
		}
		return plan, nil
	}
	// A step the template can't remove is a refusal, not a reason to build a
	// removal plan from recorded resources instead.
	var manual *sdk.ManualRemovalRequiredError
	if action != templates.LifecycleRemove || len(resources) == 0 || errors.As(err, &manual) {
		return nil, err
	}
	synthesized, synthErr := synthesizeRemovePlanFromResources(selectedRun, resources, opts.Force)
	if synthErr != nil {
		return nil, fmt.Errorf("%w; failed to synthesize remove plan from recorded resources: %w", err, synthErr)
	}
	return &synthesized, nil
}

func augmentRemovePlanWithRecordedResources(plan templates.ExecutionPlan, run state.TemplateRun, resources []state.ManagedResource, force bool) (templates.ExecutionPlan, error) {
	targeted := removedResourceIDsForPlan(plan, resources)
	var missing []state.ManagedResource
	for _, resource := range resources {
		if targeted[resource.ID] {
			continue
		}
		missing = append(missing, resource)
	}
	if len(missing) == 0 {
		return plan, nil
	}
	synthesized, err := synthesizeRemovePlanFromResources(run, missing, force)
	if err != nil {
		return templates.ExecutionPlan{}, err
	}
	nextOrder := len(plan.Steps) + 1
	for _, step := range synthesized.Steps {
		step.Order = nextOrder
		if step.ID != "" {
			step.ID = "recorded-" + step.ID
		}
		plan.Steps = append(plan.Steps, step)
		nextOrder++
	}
	return plan, nil
}

func recordedRemovePlan(run state.TemplateRun) (templates.ExecutionPlan, bool) {
	if run.Plan.Action != templates.LifecycleRemove || len(run.Plan.Steps) == 0 {
		return templates.ExecutionPlan{}, false
	}
	return run.Plan, true
}

func prepareRecordedLifecyclePlan(plan templates.ExecutionPlan, action templates.LifecycleAction, force bool) templates.ExecutionPlan {
	plan.ID = fmt.Sprintf("%s-%s-%d", plan.TemplateID, action, timeNow().UnixNano())
	plan.Action = action
	plan.CreatedAt = timeNow()
	if action == templates.LifecycleRemove && force {
		for index := range plan.Steps {
			plan.Steps[index].OnError = templates.ErrorPolicyContinue
			if plan.Steps[index].Metadata == nil {
				plan.Steps[index].Metadata = make(map[string]any)
			}
			plan.Steps[index].Metadata["force_remove"] = true
			plan.Steps[index].Metadata["audit"] = "forced template removal; failed operations are recorded and resource removal is audited"
		}
	}
	return plan
}

func synthesizeRemovePlanFromResources(run state.TemplateRun, resources []state.ManagedResource, force bool) (templates.ExecutionPlan, error) {
	if run.ID == "" {
		return templates.ExecutionPlan{}, fmt.Errorf("selected install run is required")
	}
	now := timeNow()
	steps := make([]templates.PlannedStep, 0, len(resources))
	for index, resource := range resources {
		request, ok := removeRequestForResource(resource)
		if !ok {
			return templates.ExecutionPlan{}, fmt.Errorf("resource '%s' does not include removal hints", resource.ID)
		}
		step := templates.PlannedStep{
			ID:          fmt.Sprintf("remove-%s", resource.StepID),
			Order:       index + 1,
			Type:        templates.StepTypePlugin,
			DisplayName: resource.Name,
			Request:     request,
			Resources: []templates.ResourceDeclaration{{
				Type:       resource.Type,
				Name:       resource.Name,
				ExternalID: resource.ExternalID,
				Metadata:   resource.Metadata,
			}},
			OnError: templates.ErrorPolicyStop,
			Metadata: map[string]any{
				"source_run_id": run.ID,
				"source":        "recorded-resource-removal-hints",
			},
		}
		if force {
			step.OnError = templates.ErrorPolicyContinue
			step.Metadata["force_remove"] = true
			step.Metadata["audit"] = "forced template removal synthesized from recorded resource state"
		}
		steps = append(steps, step)
	}
	return templates.ExecutionPlan{
		ID:              fmt.Sprintf("%s-remove-%d", run.TemplateID, now.UnixNano()),
		TemplateID:      run.TemplateID,
		TemplateVersion: run.TemplateVersion,
		Action:          templates.LifecycleRemove,
		Inputs:          run.Inputs,
		Steps:           steps,
		CreatedAt:       now,
	}, nil
}

func removeRequestForResource(resource state.ManagedResource) (templates.ExecutionRequest, bool) {
	removal, ok := mapFromAny(resource.Metadata["removal"])
	if !ok {
		return templates.ExecutionRequest{}, false
	}
	plugin := stringFromAny(removal["plugin"])
	command := stringFromAny(removal["command"])
	args := stringSliceFromAny(removal["args"])
	if plugin == "" {
		plugin = resource.Plugin
	}
	if command == "" {
		command = "remove"
	}
	if len(args) == 0 {
		target := resource.ExternalID
		if target == "" {
			target = resource.Name
		}
		if target != "" {
			args = []string{target}
		}
	}
	if plugin == "" || command == "" {
		return templates.ExecutionRequest{}, false
	}
	return templates.ExecutionRequest{
		Plugin:  plugin,
		Command: command,
		Args:    args,
		Metadata: map[string]any{
			"resource_id":          resource.ID,
			"resource_external_id": resource.ExternalID,
			"forced_audit":         removal["forced_audit"],
		},
	}, true
}

func openTemplateStateStore() (state.StateStore, error) {
	dbPath, err := state.ConfiguredDBPath()
	if err != nil {
		return nil, err
	}
	return state.OpenBoltStore(dbPath, 0o600)
}

func resolveTemplatePluginExecutor(getPluginBootstrap pluginBootstrapProvider) (templateexec.PluginExecutor, error) {
	if getPluginBootstrap != nil {
		if pluginBootstrap := getPluginBootstrap(); pluginBootstrap != nil {
			return pluginBootstrapExecutor{bootstrap: pluginBootstrap}, nil
		}
	}
	return nil, fmt.Errorf("plugin runtime is unavailable for template lifecycle action")
}

func selectTemplateRunResources(ctx context.Context, store state.StateStore, templateID string, action templates.LifecycleAction, runRef string) (state.TemplateRun, []state.ManagedResource, error) {
	if action == templates.LifecycleInstall {
		return state.TemplateRun{}, nil, nil
	}
	run, err := selectTemplateInstallRun(ctx, store, templateID, runRef)
	if err != nil {
		return state.TemplateRun{}, nil, err
	}
	resources, err := store.ListResourcesByRun(ctx, run.ID)
	if err != nil {
		return state.TemplateRun{}, nil, err
	}
	if action == templates.LifecycleStatus {
		// Templates that declare no resources (minimal, backend, full-stack)
		// never record any, so status runs from the spec's status actions alone.
		return run, sortTemplateResources(resources), nil
	}
	resources = filterActiveResources(resources)
	if len(resources) == 0 {
		return state.TemplateRun{}, nil, fmt.Errorf("run '%s' has no recorded resources for template '%s'", run.ID, templateID)
	}
	return run, resources, nil
}

func selectTemplateInstallRun(ctx context.Context, store state.StateStore, templateID string, runRef string) (state.TemplateRun, error) {
	if runRef != "" && runRef != "latest" {
		run, err := store.GetRun(ctx, runRef)
		if err != nil {
			return state.TemplateRun{}, err
		}
		if run.TemplateID != templateID {
			return state.TemplateRun{}, fmt.Errorf("run '%s' belongs to template '%s', not '%s'", run.ID, run.TemplateID, templateID)
		}
		if run.Action != templates.LifecycleInstall {
			return state.TemplateRun{}, fmt.Errorf("run '%s' is a '%s' run, not an install run", run.ID, run.Action)
		}
		if run.Status != state.RunStatusSucceeded {
			return state.TemplateRun{}, fmt.Errorf("run '%s' has status '%s', not '%s'", run.ID, run.Status, state.RunStatusSucceeded)
		}
		return *run, nil
	}

	runs, err := store.ListRuns(ctx, state.RunFilter{
		TemplateID: templateID,
		Action:     templates.LifecycleInstall,
		Status:     state.RunStatusSucceeded,
	})
	if err != nil {
		return state.TemplateRun{}, err
	}
	if len(runs) == 0 {
		return state.TemplateRun{}, fmt.Errorf("no successful install run found for template '%s'", templateID)
	}
	sort.SliceStable(runs, func(i, j int) bool {
		return runs[i].StartedAt.After(runs[j].StartedAt)
	})
	return runs[0], nil
}

func filterActiveResources(resources []state.ManagedResource) []state.ManagedResource {
	filtered := make([]state.ManagedResource, 0, len(resources))
	for _, resource := range resources {
		if resource.CurrentState == state.ResourceStateRemoved || resource.RemovedAt != nil {
			continue
		}
		filtered = append(filtered, resource)
	}
	return sortTemplateResources(filtered)
}

func sortTemplateResources(resources []state.ManagedResource) []state.ManagedResource {
	ordered := append([]state.ManagedResource(nil), resources...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].StepID == ordered[j].StepID {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].StepID < ordered[j].StepID
	})
	return ordered
}

func knownResourcesByStep(resources []state.ManagedResource) map[string]templates.ResourceDeclaration {
	known := make(map[string]templates.ResourceDeclaration, len(resources))
	for _, resource := range resources {
		if resource.StepID == "" {
			continue
		}
		if _, exists := known[resource.StepID]; exists {
			continue
		}
		known[resource.StepID] = templates.ResourceDeclaration{
			Type:       resource.Type,
			Name:       resource.Name,
			ExternalID: resource.ExternalID,
			Metadata:   resource.Metadata,
		}
	}
	return known
}

func isRemoveRequest(request templates.ExecutionRequest) bool {
	if request.Command == "remove" || request.Command == "uninstall" {
		return true
	}
	return request.Command == "devex" && len(request.Args) > 0 && request.Args[0] == "uninstall"
}

func removedResourceIDsForPlan(plan templates.ExecutionPlan, resources []state.ManagedResource) map[string]bool {
	removed := make(map[string]bool)
	for _, step := range plan.Steps {
		for _, resource := range resources {
			if removeStepTargetsResource(step, resource) {
				removed[resource.ID] = true
			}
		}
	}
	return removed
}

func removedResourceIDsForSuccessfulOperations(plan templates.ExecutionPlan, operations []state.OperationRecord, resources []state.ManagedResource) map[string]bool {
	succeeded := make(map[string]bool, len(operations))
	for _, operation := range operations {
		if operation.Status == state.OperationStatusSucceeded {
			succeeded[operation.StepID] = true
		}
	}
	// Operations do not record step type, so filter the executed plan's steps.
	succeededSteps := make([]templates.PlannedStep, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		if succeeded[step.ID] {
			succeededSteps = append(succeededSteps, step)
		}
	}
	plan.Steps = succeededSteps
	return removedResourceIDsForPlan(plan, resources)
}

func removeStepTargetsResource(step templates.PlannedStep, resource state.ManagedResource) bool {
	if step.Type == templates.StepTypeGroup {
		return false
	}
	if step.ID != "" && step.ID == resource.StepID {
		return true
	}
	if id := stringFromAny(step.Request.Metadata["resource_id"]); id != "" && id == resource.ID {
		return true
	}
	if !isRemoveRequest(step.Request) {
		return false
	}
	for _, declaration := range step.Resources {
		if declaration.ExternalID != "" && declaration.ExternalID == resource.ExternalID {
			return true
		}
		if declaration.Name != "" && declaration.Name == resource.Name && (declaration.Type == "" || declaration.Type == resource.Type) {
			return true
		}
	}
	for _, value := range requestTargetValues(step.Request) {
		if value == "" {
			continue
		}
		if resource.ExternalID != "" && value == resource.ExternalID {
			return true
		}
		if resource.Name != "" && value == resource.Name {
			return true
		}
	}
	return false
}

func requestTargetValues(request templates.ExecutionRequest) []string {
	values := append([]string(nil), request.Args...)
	for _, arg := range request.Args {
		for _, separator := range []string{"=", ":"} {
			if before, after, found := strings.Cut(arg, separator); found && before != "" && after != "" {
				values = append(values, after)
			}
		}
	}
	return values
}

func mapFromAny(value any) (map[string]any, bool) {
	switch typed := value.(type) {
	case map[string]any:
		return typed, true
	default:
		return nil, false
	}
}

func stringFromAny(value any) string {
	if typed, ok := value.(string); ok {
		return typed
	}
	return ""
}

func stringSliceFromAny(value any) []string {
	switch typed := value.(type) {
	case []string:
		return append([]string(nil), typed...)
	case []any:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok {
				values = append(values, text)
			}
		}
		return values
	default:
		return nil
	}
}

var timeNow = time.Now

func displayRecordedTemplateResources(result templateLifecycleResult, format string) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(result)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		fmt.Printf("Recorded resources for template %s\n", result.TemplateID)
		if result.SelectedRunID != "" {
			fmt.Printf("Selected install run: %s\n", result.SelectedRunID)
		}
		if len(result.Resources) == 0 {
			fmt.Println("The install run succeeded and recorded no resources.")
			return nil
		}
		return printTemplateResourceTable(result.Resources)
	}
	return nil
}

func displayTemplateLifecycleResult(result templateLifecycleResult, format string) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(result)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		fmt.Printf("Template %s run %s completed: %d/%d step(s) executed\n", result.Action, result.RunID, result.StepsExecuted, result.StepsPlanned)
		if result.SelectedRunID != "" {
			fmt.Printf("Selected install run: %s\n", result.SelectedRunID)
		}
		return printTemplateResourceTable(result.Resources)
	}
	return nil
}

func printTemplateResourceTable(resources []state.ManagedResource) error {
	if len(resources) == 0 {
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "STEP\tTYPE\tNAME\tEXTERNAL ID\tSTATE")
	fmt.Fprintln(w, "----\t----\t----\t-----------\t-----")
	for _, resource := range resources {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", resource.StepID, resource.Type, resource.Name, resource.ExternalID, resource.CurrentState)
	}
	return w.Flush()
}
