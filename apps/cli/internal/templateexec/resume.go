package templateexec

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
)

// PlanFingerprint excludes only attempt identity and creation time. Authenticate
// the resolved plan with the installation key so secret inputs cannot be guessed
// from a database copy, while changed secrets still reject a resume.
func PlanFingerprint(plan templates.ExecutionPlan) (string, error) {
	plan.ID = ""
	plan.CreatedAt = time.Time{}
	data, err := json.Marshal(struct {
		Plan      templates.ExecutionPlan
		RawInputs map[string]any
	}{plan, plan.RawInputs})
	if err != nil {
		return "", fmt.Errorf("fingerprint plan: %w", err)
	}
	return state.KeyedFingerprint(data)
}

func (r *ExecutionRuntime) resumeSteps(ctx context.Context, plan templates.ExecutionPlan, id, fingerprint string) (map[string]bool, error) {
	completed := map[string]bool{}
	if id == "" {
		return completed, nil
	}
	if id == plan.ID {
		return nil, fmt.Errorf("resume requires a new plan attempt id")
	}
	run, err := r.Store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.Fingerprint == "" {
		return nil, fmt.Errorf("run %s predates resumable plans; start a new install", id)
	}
	if run.Fingerprint != fingerprint {
		return nil, fmt.Errorf("configuration/plan fingerprint differs from run %s; restore the original configuration and answers or start a new install", id)
	}
	if run.Status == state.RunStatusSucceeded && run.Error == "" {
		return nil, fmt.Errorf("run %s already succeeded", id)
	}
	return CompletedSteps(ctx, r.Store, id, plan)
}

// CompletedSteps reports, by step ID in plan, whether run id completed that
// step. A step that was rolled back, or whose resources were removed since the
// run started, counts as not completed. plan is the run's plan, made again: the
// saved one has redacted step IDs.
func CompletedSteps(ctx context.Context, store state.StateStore, id string, plan templates.ExecutionPlan) (map[string]bool, error) {
	completed := map[string]bool{}
	run, err := store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	ops, err := store.ListOperationsByRun(ctx, id)
	if err != nil {
		return nil, err
	}
	// Positions only tell the steps apart while the template hasn't changed.
	samePlan := slices.EqualFunc(plan.Steps, run.Plan.Steps, func(step, saved templates.PlannedStep) bool {
		return step.ID == saved.ID || strings.Contains(saved.ID, "[REDACTED]")
	})
	stepID := func(recordID, saved string) string {
		if index, ok := StepIndex(id, recordID); ok && samePlan && index < len(plan.Steps) {
			return plan.Steps[index].ID
		}
		return saved
	}
	ids := make(map[string]bool, len(ops))
	for _, op := range ops {
		ids[op.ID] = true
	}
	// A rollback record's ID is its forward operation's ID plus "-rollback";
	// a forward step that is merely named like "prepare-rollback" is not one.
	isRollback := func(op state.OperationRecord) bool {
		forward, ok := strings.CutSuffix(op.ID, "-rollback")
		return ok && ids[forward]
	}
	for _, op := range ops {
		if !isRollback(op) {
			completed[stepID(op.ID, op.StepID)] = op.Status == state.OperationStatusSucceeded
		}
	}
	// Rollback invalidates completion evidence, even when an operation succeeded.
	for _, op := range ops {
		if isRollback(op) {
			completed[stepID(op.ID, op.StepID)] = false
		}
	}
	// A later attempt records its own copy of an inherited resource, so the
	// removal of one of this run's resources can be recorded under another run.
	resources, err := store.ListResourcesByTemplate(ctx, run.TemplateID)
	if err != nil {
		return nil, err
	}
	identity := func(r state.ManagedResource) [5]string {
		return [5]string{r.StepID, r.Type, r.Name, r.ExternalID, ExternalIDKey(r)}
	}
	own := make(map[[5]string][]string)
	for _, resource := range resources {
		if resource.RunID == id {
			own[identity(resource)] = append(own[identity(resource)], stepID(resource.ID, resource.StepID))
		}
	}
	for _, resource := range resources {
		if resource.RemovedAt != nil && resource.RemovedAt.After(run.StartedAt) {
			for _, step := range own[identity(resource)] {
				completed[step] = false
			}
		}
	}
	return completed, nil
}

// inheritStep journals a skipped execution as completed in the new attempt so
// a second interruption retains the same evidence. Resource declarations are
// carried forward; no compensation is fabricated for inherited work.
func (r *ExecutionRuntime) inheritStep(ctx context.Context, run state.TemplateRun, step, persistedStep templates.PlannedStep, index int) error {
	id := operationID(run.ID, persistedStep.ID, index)
	if err := r.Store.RecordOperation(ctx, state.OperationRecord{ID: id, RunID: run.ID, TemplateID: run.TemplateID, StepID: persistedStep.ID, Action: run.Action, Status: state.OperationStatusRunning, StartedAt: r.now()}); err != nil {
		return err
	}
	if err := r.Store.CompleteOperation(ctx, id, state.OperationStatusSucceeded, map[string]any{"resumed_from": run.ResumeOf}, ""); err != nil {
		return err
	}
	return r.recordResources(ctx, run, step, persistedStep, index, nil)
}
