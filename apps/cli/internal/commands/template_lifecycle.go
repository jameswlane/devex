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
	// stepKeyKey holds the fingerprint of a removal step's ID when the ID is
	// saved redacted, and requestKeyKey the one of its request. A retry finds
	// the step by them.
	stepKeyKey    = "step_key"
	requestKeyKey = "request_key"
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
	plan, err := planTemplateLifecycle(ctx, planner, idOrPath, action, selectedRun, resources, earlier.recorded, knownResources, opts)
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
	var keys map[string]removalStepKeys
	if action == templates.LifecycleRemove {
		if keys, err = keysOfSteps(fullPlan); err != nil {
			return err
		}
		if !opts.Force {
			if err := earlier.checkOmittedSteps(keys); err != nil {
				return err
			}
		}
		if plan.Steps, err = earlier.remainingSteps(fullPlan, keys); err != nil {
			return err
		}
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
			key := keys[plan.Steps[index].ID]
			plan.Steps[index].Metadata[sourceRunKey] = selectedRun.ID
			plan.Steps[index].Metadata[stepKeyKey] = key.step
			plan.Steps[index].Metadata[requestKeyKey] = key.request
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
		if markErr := markRemovedResources(ctx, store, fullPlan, *plan, result.RunID, resources, earlier.recorded); markErr != nil {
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
// finished the other steps. resources are the ones of installed, the install
// run's, that were still there.
func markRemovedResources(ctx context.Context, store state.StateStore, plan, executed templates.ExecutionPlan, runID string, resources, installed []state.ManagedResource) error {
	ctx = context.WithoutCancel(ctx)
	operations, err := store.ListOperationsByRun(ctx, runID)
	if err != nil {
		return err
	}
	finished := finishedSteps(operations, executed.Steps)
	for _, step := range plan.Steps {
		if !slices.ContainsFunc(executed.Steps, func(s templates.PlannedStep) bool { return s.ID == step.ID }) {
			finished[step.ID] = true
		}
	}
	removed := cleanedUpResourceIDs(plan, finished, installed)
	maps.DeleteFunc(removed, func(id string, _ bool) bool {
		return !slices.ContainsFunc(resources, func(r state.ManagedResource) bool { return r.ID == id })
	})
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
	undone := undoneOperations(operations)
	var restored []templates.PlannedStep
	for _, outcome := range outcomes {
		index, ok := templateexec.StepIndex(runID, outcome.OperationID)
		if ok && index < len(run.Plan.Steps) && outcome.Status != "already-completed" && undone[outcome.OperationID] {
			restored = append(restored, run.Plan.Steps[index])
		}
	}
	recorded, err := store.ListResourcesByTemplate(ctx, run.TemplateID)
	if err != nil {
		return err
	}
	targeted := map[string]bool{}
	for _, step := range restored {
		// The removal matched its steps to the resources of this install run.
		installed := slices.DeleteFunc(slices.Clone(recorded), func(r state.ManagedResource) bool {
			return r.RunID != stringFromAny(step.Metadata[sourceRunKey])
		})
		maps.Copy(targeted, stepTargets(step, installed))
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
	return slices.DeleteFunc(slices.Clone(recorded), func(r state.ManagedResource) bool {
		return !slices.ContainsFunc(recorded, func(target state.ManagedResource) bool {
			return ids[target.ID] && target.Plugin == r.Plugin && target.Type == r.Type && target.Name == r.Name && templateexec.SameExternalID(target, r)
		})
	})
}

// earlierRemovals is what removals of an install run left for a retry.
type earlierRemovals struct {
	// attempts are the removals since the last complete one, oldest first.
	attempts []state.TemplateRun
	// done maps the keys of the template steps they finished to the request
	// each one ran.
	done map[string]string
	// pending maps the keys of the template steps they planned but didn't
	// finish to what the last attempt saved about each one.
	pending map[string]pendingStep
	// known are the resources present when the first attempt started, so that a
	// retry resolves every step the way that attempt did.
	known []state.ManagedResource
	// recorded are all the install run's resources, also those that are gone.
	recorded []state.ManagedResource
}

type pendingStep struct {
	id string
	// commands are those looked for when the step was planned.
	commands map[string]bool
}

// removalStepKeys identify a removal step and its request in a later attempt.
// Unlike the saved step, they don't change or become equal by redaction.
type removalStepKeys struct{ step, request string }

// keysOfSteps returns the keys of plan's steps by step ID.
func keysOfSteps(plan templates.ExecutionPlan) (map[string]removalStepKeys, error) {
	keys := make(map[string]removalStepKeys, len(plan.Steps))
	for _, step := range plan.Steps {
		// Also for an ID without an answer, because a plugin's schema can mark
		// a part of it secret when the step runs.
		id, err := state.KeyedFingerprint([]byte(step.ID))
		if err != nil {
			return nil, err
		}
		request, err := json.Marshal(step.Request)
		if err != nil {
			return nil, err
		}
		key, err := state.KeyedFingerprint(request)
		if err != nil {
			return nil, err
		}
		keys[step.ID] = removalStepKeys{step: id, request: key}
	}
	return keys, nil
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
	earlier.recorded = sortTemplateResources(recorded)
	for _, resource := range earlier.recorded {
		if !resourceRemoved(resource) || len(earlier.attempts) > 0 && resource.RemovedAt != nil && !resource.RemovedAt.Before(earlier.attempts[0].StartedAt) {
			earlier.known = append(earlier.known, resource)
		}
	}
	earlier.done, earlier.pending = map[string]string{}, map[string]pendingStep{}
	for _, run := range earlier.attempts {
		operations, err := store.ListOperationsByRun(ctx, run.ID)
		if err != nil {
			return earlier, err
		}
		steps := slices.Clone(run.Plan.Steps)
		for index := range steps {
			key := stringFromAny(steps[index].Metadata[stepKeyKey])
			if key == "" {
				if key, err = state.KeyedFingerprint([]byte(steps[index].ID)); err != nil {
					return earlier, err
				}
			}
			steps[index].ID = key
		}
		finished := finishedSteps(operations, steps)
		for index, step := range steps {
			if fromRecordedResource(step) {
				continue
			}
			delete(earlier.done, step.ID)
			earlier.pending[step.ID] = pendingStep{id: run.Plan.Steps[index].ID, commands: run.CommandProbes}
			if finished[step.ID] {
				delete(earlier.pending, step.ID)
				if earlier.done[step.ID], err = savedRequest(step); err != nil {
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
func (e earlierRemovals) checkOmittedSteps(planned map[string]removalStepKeys) error {
	inPlan := make(map[string]bool, len(planned))
	for _, key := range planned {
		inPlan[key.step] = true
	}
	for _, key := range slices.Sorted(maps.Keys(e.pending)) {
		if inPlan[key] {
			continue
		}
		step := e.pending[key]
		for _, name := range slices.Sorted(maps.Keys(step.commands)) {
			if !step.commands[name] {
				continue
			}
			if _, err := templates.DefaultLookPath(name); err != nil {
				return fmt.Errorf("step %s of an earlier removal hasn't finished, and the command %s, which was installed then, is gone; install it and try again, or use --force to leave the step out", step.id, name)
			}
		}
	}
	return nil
}

// remainingSteps returns the steps of a removal plan that still have work to
// do: not those an earlier removal finished, unless the template has changed
// them since, and not those that clean up only resources that are gone.
func (e earlierRemovals) remainingSteps(plan templates.ExecutionPlan, keys map[string]removalStepKeys) ([]templates.PlannedStep, error) {
	redacted := templates.RedactPlanWithSensitiveValues(plan)
	dropped := map[string]bool{}
	for index, step := range plan.Steps {
		if fromRecordedResource(step) {
			continue
		}
		if done, ok := e.done[keys[step.ID].step]; ok {
			// Older versions saved only the redacted request.
			request, err := savedRequest(redacted.Steps[index])
			if err != nil {
				return nil, err
			}
			dropped[step.ID] = done == keys[step.ID].request || done == request
			continue
		}
		targets := stepTargets(step, e.recorded)
		dropped[step.ID] = len(targets) > 0 && !slices.ContainsFunc(e.recorded, func(r state.ManagedResource) bool {
			return targets[r.ID] && !resourceRemoved(r)
		})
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
	return remaining, nil
}

// savedRequest returns the request key saved with step, or else its request.
func savedRequest(step templates.PlannedStep) (string, error) {
	if key := stringFromAny(step.Metadata[requestKeyKey]); key != "" {
		return key, nil
	}
	data, err := json.Marshal(step.Request)
	return string(data), err
}

func fromRecordedResource(step templates.PlannedStep) bool {
	return stringFromAny(step.Metadata["source"]) == recordedRemovalSource
}

func planTemplateLifecycle(ctx context.Context, planner templates.TemplatePlanner, idOrPath string, action templates.LifecycleAction, selectedRun state.TemplateRun, resources, recorded []state.ManagedResource, knownResources map[string]templates.ResourceDeclaration, opts templateLifecycleOptions) (*templates.ExecutionPlan, error) {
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
				augmented, augmentErr := augmentRemovePlanWithRecordedResources(prepared, selectedRun, recorded, opts.Force)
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

// augmentRemovePlanWithRecordedResources adds a step for every resource of run
// that is still there and that no step of plan removes.
func augmentRemovePlanWithRecordedResources(plan templates.ExecutionPlan, run state.TemplateRun, recorded []state.ManagedResource, force bool) (templates.ExecutionPlan, error) {
	targeted := removedResourceIDsForPlan(plan, recorded)
	var missing []state.ManagedResource
	for _, resource := range recorded {
		if targeted[resource.ID] || resourceRemoved(resource) {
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

func removedResourceIDsForPlan(plan templates.ExecutionPlan, recorded []state.ManagedResource) map[string]bool {
	removed := make(map[string]bool)
	for _, step := range plan.Steps {
		maps.Copy(removed, stepTargets(step, recorded))
	}
	return removed
}

func removedResourceIDsForSuccessfulOperations(plan templates.ExecutionPlan, operations []state.OperationRecord, resources []state.ManagedResource) map[string]bool {
	return cleanedUpResourceIDs(plan, finishedSteps(operations, plan.Steps), resources)
}

// cleanedUpResourceIDs returns the resources that at least one step of plan
// targets and whose targeting steps are all finished.
func cleanedUpResourceIDs(plan templates.ExecutionPlan, finished map[string]bool, recorded []state.ManagedResource) map[string]bool {
	removed := removedResourceIDsForPlan(plan, recorded)
	for _, step := range plan.Steps {
		if finished[step.ID] {
			continue
		}
		for id := range stepTargets(step, recorded) {
			delete(removed, id)
		}
	}
	return removed
}

// finishedSteps returns, by their ID in steps, the steps of one run that
// succeeded and that no rollback undid. steps are the ones the run planned; the
// operations may have redacted step IDs.
func finishedSteps(operations []state.OperationRecord, steps []templates.PlannedStep) map[string]bool {
	undone := undoneOperations(operations)
	forward := forwardOperations(operations)
	finished := make(map[string]bool, len(operations))
	for _, operation := range operations {
		if _, isRollback := forward[operation.ID]; isRollback || operation.Status != state.OperationStatusSucceeded {
			continue
		}
		stepID := operation.StepID
		if index, ok := templateexec.StepIndex(operation.RunID, operation.ID); ok && index < len(steps) {
			stepID = steps[index].ID
		}
		finished[stepID] = !undone[operation.ID]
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

// undoneOperations returns the IDs of the operations a rollback reverted. A skipped
// rollback left a manual instruction instead, and a "noop" compensation means
// the step had changed nothing. A failed one counts only if it put the file
// back before it failed.
func undoneOperations(operations []state.OperationRecord) map[string]bool {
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
		undone[original.ID] = true
	}
	return undone
}

// stepTargets returns the IDs of the recorded resources that a removal step
// cleans up. recorded must hold all resources of the install run, also those
// that are gone: the one a step names may be gone already, and then the step
// doesn't remove another one that shares its name or external ID.
func stepTargets(step templates.PlannedStep, recorded []state.ManagedResource) map[string]bool {
	targets := map[string]bool{}
	if step.Type == templates.StepTypeGroup {
		return targets
	}
	matching := func(match func(state.ManagedResource) bool) []state.ManagedResource {
		return slices.DeleteFunc(slices.Clone(recorded), func(r state.ManagedResource) bool { return !match(r) })
	}
	add := func(resources []state.ManagedResource) {
		for _, resource := range resources {
			targets[resource.ID] = true
		}
	}
	if id := stringFromAny(step.Request.Metadata["resource_id"]); id != "" || fromRecordedResource(step) {
		add(matching(func(r state.ManagedResource) bool { return r.ID == id }))
	}
	if fromRecordedResource(step) {
		return targets
	}

	declared := map[string]bool{}
	for _, declaration := range step.Resources {
		sameType := func(r state.ManagedResource) bool { return declaration.Type == "" || declaration.Type == r.Type }
		sameID := func(r state.ManagedResource) bool { return hasExternalID(r, declaration.ExternalID) }
		sameName := func(r state.ManagedResource) bool { return declaration.Name != "" && declaration.Name == r.Name }
		found := matching(func(r state.ManagedResource) bool { return sameType(r) && sameID(r) && sameName(r) })
		if len(found) == 0 {
			found = removedTogether(step, matching(func(r state.ManagedResource) bool { return sameType(r) && (sameID(r) || sameName(r)) }))
		}
		for _, resource := range found {
			declared[resource.ID] = true
		}
	}
	// A step that declares resources removes nothing of another type.
	declaredType := func(r state.ManagedResource) bool {
		return len(step.Resources) == 0 || slices.ContainsFunc(step.Resources, func(d templates.ResourceDeclaration) bool {
			return d.Type == "" || d.Type == r.Type
		})
	}
	if isRemoveRequest(step.Request) {
		maps.Copy(targets, declared)
		for _, value := range requestTargetValues(step.Request) {
			add(removedTogether(step, matching(func(r state.ManagedResource) bool {
				return declaredType(r) && value != "" && (hasExternalID(r, value) || r.Name == value)
			})))
		}
	}
	// A step named after the install step cleans up what that step made, or
	// only what it declares of it.
	own := matching(func(r state.ManagedResource) bool { return step.ID != "" && r.StepID == step.ID && declaredType(r) })
	if slices.ContainsFunc(own, func(r state.ManagedResource) bool { return declared[r.ID] }) {
		own = slices.DeleteFunc(own, func(r state.ManagedResource) bool { return !declared[r.ID] })
	}
	add(own)
	return targets
}

// removedTogether returns the resources among found, which all have the name or
// external ID a step gives, that the step removes. When they are different
// resources, those are the ones whose recorded removal the step carries out. If
// no record tells, the step counts for none of them, so none is left behind
// without a word.
func removedTogether(step templates.PlannedStep, found []state.ManagedResource) []state.ManagedResource {
	differ := func(same func(a, b state.ManagedResource) bool) bool {
		return slices.ContainsFunc(found, func(r state.ManagedResource) bool { return !same(found[0], r) })
	}
	if !differ(func(a, b state.ManagedResource) bool {
		return a.Type == b.Type && a.Name == b.Name && templateexec.SameExternalID(a, b)
	}) {
		return found
	}
	values := requestTargetValues(step.Request)
	removes := func(r state.ManagedResource) bool {
		request, ok := removeRequestForResource(r)
		if !ok || step.Request.Plugin != "" && step.Request.Plugin != request.Plugin {
			return false
		}
		names := slices.DeleteFunc(slices.Clone(request.Args), func(arg string) bool { return strings.HasPrefix(arg, "-") })
		return len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(values, name) })
	}
	if slices.ContainsFunc(found, removes) {
		found = slices.DeleteFunc(found, func(r state.ManagedResource) bool { return !removes(r) })
		// Two recorded removals can differ only in a flag, such as --cask.
		if differ(func(a, b state.ManagedResource) bool {
			requestA, _ := removeRequestForResource(a)
			requestB, _ := removeRequestForResource(b)
			return sameRemoval(requestA, requestB)
		}) {
			found = slices.DeleteFunc(found, func(r state.ManagedResource) bool {
				request, _ := removeRequestForResource(r)
				return !sameRemoval(request, step.Request)
			})
		}
		return found
	}
	// Without recorded removals, one type and external ID is one thing.
	if !differ(func(a, b state.ManagedResource) bool {
		_, removable := removeRequestForResource(b)
		return !removable && a.Type == b.Type && a.ExternalID != "" && templateexec.SameExternalID(a, b)
	}) {
		return found
	}
	return nil
}

// sameRemoval compares all that decides what a removal acts on, except the names.
func sameRemoval(a, b templates.ExecutionRequest) bool {
	flags := func(request templates.ExecutionRequest) []string {
		found := slices.DeleteFunc(slices.Clone(request.Args), func(arg string) bool { return !strings.HasPrefix(arg, "-") })
		slices.Sort(found)
		return found
	}
	return a.Plugin == b.Plugin && a.Command == b.Command && slices.Equal(flags(a), flags(b))
}

// hasExternalID reports whether id is the external ID of resource, which may be
// saved redacted.
func hasExternalID(resource state.ManagedResource, id string) bool {
	if id == "" {
		return false
	}
	if key := templateexec.ExternalIDKey(resource); key != "" {
		fingerprint, err := state.KeyedFingerprint([]byte(id))
		return err == nil && fingerprint == key
	}
	return id == resource.ExternalID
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
