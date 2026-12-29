package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const (
	// recordedRemovalSource marks a removal step built from one recorded resource.
	recordedRemovalSource = "recorded-resource-removal-hints"
	// sourceRunKey names the install run in the metadata of its removal steps.
	sourceRunKey = "source_run_id"
)

type templateLifecycleOptions struct {
	Answers        []string
	AnswerFiles    []string
	NonInteractive bool
	DryRun         bool
	Force          bool
	Format         string
	Run            string
	Repo           types.Repository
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
	homeDir, err := utils.GetHomeDir()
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
	var earlier earlierRemovals
	if action == templates.LifecycleRemove {
		if earlier, err = loadEarlierRemovals(ctx, store, selectedRun); err != nil {
			return err
		}
		if len(earlier.attempts) > 0 {
			knownResources = knownResourcesByStep(earlier.known)
		}
	}

	planner := newTemplatePlanner(manager, settings, opts.Repo, getPluginBootstrap) //nolint:contextcheck // DependencyPresent takes no context; its probes have their own timeouts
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
	fullPlan := *plan
	if action == templates.LifecycleRemove {
		if !opts.Force {
			if err := earlier.checkOmittedSteps(fullPlan); err != nil {
				return err
			}
		}
		plan.Steps = earlier.remainingSteps(fullPlan, resources)
	}

	if opts.DryRun {
		if err := templateexec.CheckOrgPolicy(ctx, *plan, nil, templateexec.ExecuteOptions{DryRun: true, PluginSettings: settings.Plugins}); err != nil {
			return err
		}
		redactedPlan := templates.RedactPlan(*spec, *plan)
		return displayExecutionPlan(ctx, &redactedPlan, opts.Format, settings.Plugins)
	}

	if action == templates.LifecycleRemove {
		// A retry finds this run by the install run it removes.
		for index := range plan.Steps {
			if plan.Steps[index].Metadata == nil {
				plan.Steps[index].Metadata = map[string]any{}
			}
			plan.Steps[index].Metadata[sourceRunKey] = selectedRun.ID
		}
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
	if action == templates.LifecycleRemove && result != nil {
		// Record what was removed even when a later step failed, so a retry
		// doesn't clean up the same resources again.
		if markErr := markRemovedResources(ctx, store, fullPlan, *plan, result.RunID, resources); markErr != nil {
			err = errors.Join(err, markErr)
		}
	}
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

// markRemovedResources records the resources that are cleaned up now that the
// removal run runID has ended, whether it succeeded, failed or was canceled.
// executed is the part of plan that run carried out; earlier removals had
// finished the other steps.
func markRemovedResources(ctx context.Context, store state.StateStore, plan, executed templates.ExecutionPlan, runID string, resources []state.ManagedResource) error {
	ctx = context.WithoutCancel(ctx)
	operations, err := store.ListOperationsByRun(ctx, runID)
	if err != nil {
		return err
	}
	finished := finishedSteps(operations)
	for _, step := range plan.Steps {
		if !slices.ContainsFunc(executed.Steps, func(s templates.PlannedStep) bool { return s.ID == step.ID }) {
			finished[step.ID] = true
		}
	}
	removed := cleanedUpResourceIDs(plan, finished, resources)
	if len(removed) == 0 {
		return nil
	}
	remaining := map[string]bool{}
	for index := range resources {
		if removed[resources[index].ID] {
			resources[index].CurrentState = state.ResourceStateRemoved
		} else {
			remaining[resources[index].ID] = true
		}
	}
	recorded, err := store.ListResourcesByTemplate(ctx, plan.TemplateID)
	if err != nil {
		return err
	}
	for _, resource := range withCopies(recorded, removed) {
		if remaining[resource.ID] || resource.CurrentState == state.ResourceStateRemoved {
			continue
		}
		if err := store.MarkResourceRemoved(ctx, resource.ID); err != nil {
			return err
		}
	}
	return nil
}

// markRestoredResources records resources that rolling back the removal run
// runID put back as present again. Other runs' resources need no change.
func markRestoredResources(ctx context.Context, store state.StateStore, runID string, outcomes []templateexec.RollbackOutcome) error {
	ctx = context.WithoutCancel(ctx)
	run, err := store.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.Action != templates.LifecycleRemove {
		return nil
	}
	operations, err := store.ListOperationsByRun(ctx, runID)
	if err != nil {
		return err
	}
	// An outcome from an earlier rollback says nothing about the machine now.
	undone := undoneSteps(operations)
	restored := make(map[string]bool, len(outcomes))
	for _, outcome := range outcomes {
		if outcome.Status != "already-completed" && undone[outcome.StepID] {
			restored[outcome.StepID] = true
		}
	}
	recorded, err := store.ListResourcesByTemplate(ctx, run.TemplateID)
	if err != nil {
		return err
	}
	targeted := map[string]bool{}
	for _, step := range run.Plan.Steps {
		if !restored[step.ID] {
			continue
		}
		for _, resource := range recorded {
			if removeStepTargetsResource(step, resource) {
				targeted[resource.ID] = true
			}
		}
	}
	for _, resource := range withCopies(recorded, targeted) {
		if resource.RemovedAt == nil || resource.RemovedAt.Before(run.StartedAt) {
			continue
		}
		resource.CurrentState = state.ResourceStatePresent
		resource.RemovedAt = nil
		if err := store.UpsertResource(ctx, resource); err != nil {
			return err
		}
	}
	return nil
}

// withCopies returns the recorded resources with the given IDs and every other
// record of the same resource: each install, resume or removal of a template
// records its own copy, and two steps can declare the same resource.
func withCopies(recorded []state.ManagedResource, ids map[string]bool) []state.ManagedResource {
	type identity struct{ plugin, resourceType, name, externalID string }
	identify := func(r state.ManagedResource) identity {
		return identity{r.Plugin, r.Type, r.Name, r.ExternalID}
	}
	wanted := make(map[identity]bool, len(ids))
	for _, resource := range recorded {
		if ids[resource.ID] {
			wanted[identify(resource)] = true
		}
	}
	return slices.DeleteFunc(slices.Clone(recorded), func(r state.ManagedResource) bool { return !wanted[identify(r)] })
}

// earlierRemovals is what removals of an install run left for a retry.
type earlierRemovals struct {
	// attempts are the removals since the last complete one, oldest first.
	attempts []state.TemplateRun
	// done maps the template steps they finished to the request each one ran.
	done map[string]string
	// pending maps the template steps they planned but didn't finish to the
	// commands looked for when each one was last planned.
	pending map[string]map[string]bool
	// known are the resources present when the first attempt started, so that a
	// retry resolves every step the way that attempt did.
	known []state.ManagedResource
	// removed are the install run's resources that are gone.
	removed []state.ManagedResource
}

func unfinishedRemovals(ctx context.Context, store state.StateStore, installRun state.TemplateRun) ([]state.TemplateRun, error) {
	runs, err := store.ListRuns(ctx, state.RunFilter{TemplateID: installRun.TemplateID, Action: templates.LifecycleRemove})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].StartedAt.Before(runs[j].StartedAt) })
	var attempts []state.TemplateRun
	for _, run := range runs {
		if len(run.Plan.Steps) == 0 || stringFromAny(run.Plan.Steps[0].Metadata[sourceRunKey]) != installRun.ID {
			continue
		}
		if run.Status == state.RunStatusSucceeded && run.Error == "" {
			attempts = nil
			continue
		}
		attempts = append(attempts, run)
	}
	return attempts, nil
}

func loadEarlierRemovals(ctx context.Context, store state.StateStore, installRun state.TemplateRun) (earlierRemovals, error) {
	var earlier earlierRemovals
	recorded, err := store.ListResourcesByRun(ctx, installRun.ID)
	if err != nil {
		return earlier, err
	}
	if earlier.attempts, err = unfinishedRemovals(ctx, store, installRun); err != nil {
		return earlier, err
	}
	for _, resource := range sortTemplateResources(recorded) {
		gone := resourceRemoved(resource)
		if gone {
			earlier.removed = append(earlier.removed, resource)
		}
		if !gone || len(earlier.attempts) > 0 && resource.RemovedAt != nil && !resource.RemovedAt.Before(earlier.attempts[0].StartedAt) {
			earlier.known = append(earlier.known, resource)
		}
	}
	earlier.done, earlier.pending = map[string]string{}, map[string]map[string]bool{}
	for _, run := range earlier.attempts {
		operations, err := store.ListOperationsByRun(ctx, run.ID)
		if err != nil {
			return earlier, err
		}
		finished := finishedSteps(operations)
		for _, step := range run.Plan.Steps {
			if fromRecordedResource(step) {
				continue
			}
			delete(earlier.done, step.ID)
			earlier.pending[step.ID] = run.CommandProbes
			if finished[step.ID] {
				delete(earlier.pending, step.ID)
				if earlier.done[step.ID], err = requestKey(step); err != nil {
					return earlier, err
				}
			}
		}
	}
	return earlier, nil
}

// checkOmittedSteps refuses a plan that lacks a pending step when a command
// that was there for that step is gone, often because an earlier attempt removed
// it. Leaving the step out would report an unfinished removal as complete. A
// step that installs a missing command may go once the command is there.
func (e earlierRemovals) checkOmittedSteps(plan templates.ExecutionPlan) error {
	for _, id := range slices.Sorted(maps.Keys(e.pending)) {
		if slices.ContainsFunc(plan.Steps, func(s templates.PlannedStep) bool { return s.ID == id }) {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(e.pending[id])) {
			if !e.pending[id][name] {
				continue
			}
			if _, err := templates.DefaultLookPath(name); err != nil {
				return fmt.Errorf("step %s of an earlier removal hasn't finished, and the command %s, which was installed then, is gone; install it and try again, or use --force to leave the step out", id, name)
			}
		}
	}
	return nil
}

// remainingSteps returns the steps of a removal plan that still have work to
// do: not those an earlier removal finished, unless the template has changed
// them since, and not those that clean up only resources that are gone.
func (e earlierRemovals) remainingSteps(plan templates.ExecutionPlan, active []state.ManagedResource) []templates.PlannedStep {
	targets := func(step templates.PlannedStep, resources []state.ManagedResource) bool {
		return slices.ContainsFunc(resources, func(r state.ManagedResource) bool { return removeStepTargetsResource(step, r) })
	}
	// Recorded requests are redacted.
	redacted := templates.RedactPlanWithSensitiveValues(plan)
	dropped := map[string]bool{}
	for index, step := range plan.Steps {
		if fromRecordedResource(step) {
			continue
		}
		if done, ok := e.done[step.ID]; ok {
			key, err := requestKey(redacted.Steps[index])
			dropped[step.ID] = err == nil && key == done
			continue
		}
		dropped[step.ID] = targets(step, e.removed) && !targets(step, active)
	}
	remaining := make([]templates.PlannedStep, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		if dropped[step.ID] {
			continue
		}
		// A dependency that was left out counts as satisfied, as in planning.
		step.DependsOn = slices.DeleteFunc(slices.Clone(step.DependsOn), func(id string) bool { return dropped[id] })
		remaining = append(remaining, step)
	}
	return remaining
}

func requestKey(step templates.PlannedStep) (string, error) {
	data, err := json.Marshal(step.Request)
	return string(data), err
}

func fromRecordedResource(step templates.PlannedStep) bool {
	return stringFromAny(step.Metadata["source"]) == recordedRemovalSource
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
	used := make(map[string]bool, len(plan.Steps)+len(synthesized.Steps))
	for _, step := range plan.Steps {
		used[step.ID] = true
	}
	for _, step := range synthesized.Steps {
		step.Order = nextOrder
		step.ID = unusedStepID(used, "recorded-"+step.ID)
		plan.Steps = append(plan.Steps, step)
		nextOrder++
	}
	return plan, nil
}

// unusedStepID returns base, or base with the first free number appended when
// used already has it, and adds the result to used.
func unusedStepID(used map[string]bool, base string) string {
	id := base
	for n := 2; used[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	used[id] = true
	return id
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
	// One install step can record several resources.
	used := make(map[string]bool, len(resources))
	for index, resource := range resources {
		request, ok := removeRequestForResource(resource)
		if !ok {
			return templates.ExecutionPlan{}, fmt.Errorf("resource '%s' does not include removal hints", resource.ID)
		}
		step := templates.PlannedStep{
			ID:          unusedStepID(used, "remove-"+resource.StepID),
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
				sourceRunKey: run.ID,
				"source":     recordedRemovalSource,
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
	if len(resources) == 0 && action == templates.LifecycleRemove {
		// A step after the last resource's cleanup can still be unfinished.
		attempts, err := unfinishedRemovals(ctx, store, run)
		if err != nil {
			return state.TemplateRun{}, nil, err
		}
		if len(attempts) > 0 {
			return run, nil, nil
		}
	}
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
	return sortTemplateResources(slices.DeleteFunc(slices.Clone(resources), resourceRemoved))
}

func resourceRemoved(resource state.ManagedResource) bool {
	return resource.CurrentState == state.ResourceStateRemoved || resource.RemovedAt != nil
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
	return cleanedUpResourceIDs(plan, finishedSteps(operations), resources)
}

// cleanedUpResourceIDs returns the resources that at least one step of plan
// targets and whose targeting steps are all finished.
func cleanedUpResourceIDs(plan templates.ExecutionPlan, finished map[string]bool, resources []state.ManagedResource) map[string]bool {
	removed := removedResourceIDsForPlan(plan, resources)
	for _, step := range plan.Steps {
		if finished[step.ID] {
			continue
		}
		for _, resource := range resources {
			if removeStepTargetsResource(step, resource) {
				delete(removed, resource.ID)
			}
		}
	}
	return removed
}

// finishedSteps returns the steps of one run that succeeded and that no
// rollback undid.
func finishedSteps(operations []state.OperationRecord) map[string]bool {
	undone := undoneSteps(operations)
	forward := forwardOperations(operations)
	finished := make(map[string]bool, len(operations))
	for _, operation := range operations {
		if _, isRollback := forward[operation.ID]; !isRollback && operation.Status == state.OperationStatusSucceeded {
			finished[operation.StepID] = !undone[operation.StepID]
		}
	}
	return finished
}

// forwardOperations maps the ID of each rollback record to the operation it
// compensates. A rollback record is named after that operation, so a step that
// is merely called "something-rollback" doesn't count as one.
func forwardOperations(operations []state.OperationRecord) map[string]state.OperationRecord {
	byID := make(map[string]state.OperationRecord, len(operations))
	for _, operation := range operations {
		byID[operation.ID] = operation
	}
	forward := map[string]state.OperationRecord{}
	for id := range byID {
		if base, ok := strings.CutSuffix(id, "-rollback"); ok {
			if operation, exists := byID[base]; exists {
				forward[id] = operation
			}
		}
	}
	return forward
}

// undoneSteps returns the steps whose changes a rollback reverted. A skipped
// rollback left a manual instruction instead, and a "noop" compensation means
// the step had changed nothing. A failed one counts only if it put the file
// back before it failed.
func undoneSteps(operations []state.OperationRecord) map[string]bool {
	forward := forwardOperations(operations)
	undone := map[string]bool{}
	for _, operation := range operations {
		original, isRollback := forward[operation.ID]
		if !isRollback || operation.Status == state.OperationStatusSkipped {
			continue
		}
		compensation, _ := mapFromAny(original.Outputs["lifecycle_compensation"])
		if stringFromAny(compensation["kind"]) == "noop" {
			continue
		}
		if operation.Status != state.OperationStatusSucceeded {
			if _, err := os.Lstat(stringFromAny(compensation["target"])); err != nil {
				continue
			}
		}
		undone[operation.StepID] = true
	}
	return undone
}

func removeStepTargetsResource(step templates.PlannedStep, resource state.ManagedResource) bool {
	if step.Type == templates.StepTypeGroup {
		return false
	}
	if fromRecordedResource(step) {
		return stringFromAny(step.Request.Metadata["resource_id"]) == resource.ID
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
