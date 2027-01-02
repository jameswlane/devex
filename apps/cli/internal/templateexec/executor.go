package templateexec

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/scheduler"
	"github.com/jameswlane/devex/apps/cli/internal/security"

	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type StepExecutor interface {
	ExecuteStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error)
}

type PluginExecOptions struct {
	Env        map[string]string
	WorkingDir string
	// MinVersion is the oldest plugin release the step supports.
	MinVersion string
}

type PluginExecutor interface {
	RunPlugin(ctx context.Context, pluginName string, req sdk.Request, opts PluginExecOptions) (sdk.Response, error)
}

type ExecutionRuntime struct {
	Store          state.StateStore
	PluginExecutor PluginExecutor
	Executors      map[templates.StepType]StepExecutor
	Now            func() time.Time
	Hostname       func() (string, error)
}

type ExecuteOptions struct {
	Concurrency int
	ResumeRunID string
	// RepeatSteps are step IDs a resume runs again although they completed.
	RepeatSteps           []string
	Source                string
	DryRun                bool
	RedactedPlan          *templates.ExecutionPlan
	LockStaleTimeout      time.Duration
	LockHeartbeatInterval time.Duration
	ForceLock             bool
	RollbackOnFailure     bool
	// PluginSettings is the user's `plugins:` configuration. The policy check
	// reads the settings each step's plugin would receive from it.
	PluginSettings map[string]map[string]any
}

type StepFailure struct {
	StepID string `json:"step_id"`
	Error  string `json:"error"`
}

type ExecutionResult struct {
	RunID             string
	DryRun            bool
	StepsPlanned      int
	StepsExecuted     int
	Rollback          []RollbackOutcome `json:"rollback,omitempty"`
	ContinuedFailures []StepFailure     `json:"continued_failures,omitempty"`
}

const DefaultLockStaleTimeout = 30 * time.Minute

func NewExecutionRuntime(store state.StateStore, pluginExecutor PluginExecutor) *ExecutionRuntime {
	executors := map[templates.StepType]StepExecutor{
		templates.StepTypePlugin:  PluginStepExecutor{PluginExecutor: pluginExecutor},
		templates.StepTypeApp:     PluginStepExecutor{PluginExecutor: pluginExecutor},
		templates.StepTypeShell:   ShellStepExecutor{},
		templates.StepTypeFile:    FileStepExecutor{},
		templates.StepTypeService: ServiceStepExecutor{},
		templates.StepTypeGroup:   NoopStepExecutor{},
	}
	return &ExecutionRuntime{
		Store:          store,
		PluginExecutor: pluginExecutor,
		Executors:      executors,
	}
}

// pluginPreparer installs or updates a plugin the way running it would.
type pluginPreparer interface {
	PreparePlugin(ctx context.Context, pluginName, minVersion string) error
}

type configuredPluginSettings map[string]map[string]any

func (c configuredPluginSettings) PluginSettings(pluginName string) map[string]any {
	block := c[pluginName]
	if pluginschema.Disabled(block) {
		return nil
	}
	return pluginschema.ProviderSettings(block)
}

// CheckOrgPolicy loads the active organization policy and validates a template
// execution plan: each app step's definition, each plugin step's operands and
// the effective plugin settings for every app and plugin step. A step that
// removes or looks up what it names must work for whatever the policy denies,
// so only its settings are checked. Under source rules a real run first
// installs or updates the plugins it reads schemas of, so they are the ones the
// steps will use. Dry runs skip that and the plan approval check.
func CheckOrgPolicy(ctx context.Context, plan templates.ExecutionPlan, pluginExecutor PluginExecutor, opts ExecuteOptions) error {
	ctx = redact.WithValues(ctx, plan.SensitiveValues)
	installs := plan.Action == templates.LifecycleInstall || plan.Action == templates.LifecycleMaintain
	steps := plan.Steps
	if !installs && !slices.ContainsFunc(steps, func(step templates.PlannedStep) bool { return step.App != nil || step.UsesPlugin() }) {
		return nil
	}
	orgPolicy, err := security.LoadOrgPolicy("")
	if err != nil {
		return err
	}
	if orgPolicy == nil {
		return nil
	}
	if !opts.DryRun {
		// Template plans cannot carry an approval, so a policy that requires
		// one refuses them before any step runs.
		if installs {
			if err := orgPolicy.CheckApproval(ctx); err != nil {
				return err
			}
		}
		if preparer, ok := pluginExecutor.(pluginPreparer); ok && orgPolicy.HasSourceRules() {
			preparePlugins(ctx, preparer, steps)
		}
	}
	var violations []string
	seen := make(map[string]bool)
	addViolation := func(text string) {
		if seen[text] {
			return
		}
		seen[text] = true
		violations = append(violations, text)
	}
	configured := configuredPluginSettings(opts.PluginSettings)
	for i, step := range steps {
		removes := removesOrQueries(step)
		if step.App != nil && !removes {
			if err := checkPlannedApp(ctx, orgPolicy, step); err != nil {
				addViolation(denialText(err, step.App.Name, plan.SensitiveValues))
			}
		}
		if !step.UsesPlugin() {
			continue
		}
		req, err := sdk.RequestFromArgs(step.Request.Command, step.Request.Args)
		if err != nil {
			// The step itself refuses arguments that don't parse.
			continue
		}
		effective, err := installers.EffectiveRequestSettings(configured, step.Request.Plugin, req.Settings)
		if err == nil {
			err = orgPolicy.CheckPluginSettings(ctx, step.Request.Plugin, effective)
		}
		if err != nil {
			addViolation(denialText(err, "plugins."+step.Request.Plugin, plan.SensitiveValues))
		}
		// An app step's items were checked with its application above.
		if step.App == nil && !removes {
			if err := orgPolicy.CheckPluginItems(ctx, step.Request.Plugin, step.Request.Command, req.Items); err != nil {
				addViolation(denialText(err, "plugins."+step.Request.Plugin, plan.SensitiveValues))
			}
		}
		// A later step can depend on what an earlier one installs, such as
		// mise, so only the check right before it runs can tell what it
		// downloads.
		if i == 0 {
			err := orgPolicy.CheckPlannedDownloads(ctx, step.Request.Plugin, req, sdk.PluginRunOptions{
				Env: stepEnvironment(step.Request.Env), Dir: step.Request.WorkingDir,
			})
			if err != nil {
				addViolation(denialText(err, "plugins."+step.Request.Plugin, plan.SensitiveValues))
			}
		}
	}
	if len(violations) > 0 {
		return fmt.Errorf("organization policy denied installation:\n%s", strings.Join(violations, "\n"))
	}
	return nil
}

// stepEnvironment returns env as NAME=value assignments, in order.
func stepEnvironment(env map[string]string) []string {
	assignments := make([]string, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		assignments = append(assignments, name+"="+env[name])
	}
	return assignments
}

// removesOrQueries reports whether step only removes or looks up what it names.
// A plugin-method app runs its hooks whatever its command is.
func removesOrQueries(step templates.PlannedStep) bool {
	return security.RemovesOrQueries(step.Request.Command) &&
		(step.App == nil || step.App.InstallMethod != types.InstallMethodPlugin)
}

// checkPlannedApp applies application policy to the request step will send.
func checkPlannedApp(ctx context.Context, orgPolicy *security.OrgPolicy, step templates.PlannedStep) error {
	command := cmp.Or(step.Request.Command, sdk.CommandInstall)
	return orgPolicy.CheckPlannedApp(ctx, *step.App, security.PlannedRequest{
		Plugin:       step.Request.Plugin,
		Command:      command,
		Args:         step.Request.Args,
		CatalogArgs:  step.CatalogArgs,
		SendsSection: templates.IsStructuredCatalogCommand(command),
	})
}

// secretStepValues returns the values in steps and in the settings configured
// for their plugins that plugin schemas mark secret.
// The run record is saved before the first step, so the plugins are brought to
// the version the steps will run with first: only their schemas tell which
// values must not be saved.
func (r *ExecutionRuntime) secretStepValues(ctx context.Context, steps []templates.PlannedStep) []string {
	source, ok := r.PluginExecutor.(interface{ Schemas() *pluginschema.Store })
	if !ok {
		return nil
	}
	if preparer, ok := r.PluginExecutor.(pluginPreparer); ok {
		preparePlugins(ctx, preparer, steps)
	}
	values := templates.SecretStepValues(ctx, source.Schemas(), steps)
	configured, ok := r.PluginExecutor.(pluginSettingsProvider)
	if !ok {
		return values
	}
	// A plugin can name a configured value as an item, and step errors quote
	// items.
	for _, step := range steps {
		if settings, err := json.Marshal(configured.PluginSettings(step.Request.Plugin)); err == nil && step.UsesPlugin() {
			values = append(values, source.Schemas().SecretValues(ctx, step.Request.Plugin, settings, nil)...)
		}
	}
	return values
}

// preparePlugins brings every plugin steps use to the version they will run
// with. All of them are prepared before any schema is read, because one step
// can update a plugin that another also uses. A failure is not a policy
// decision: the check refuses a plugin whose schema can't be read, and the
// step reports the rest.
func preparePlugins(ctx context.Context, preparer pluginPreparer, steps []templates.PlannedStep) {
	prepared := make(map[[2]string]bool)
	values := redact.ValuesFrom(ctx)
	for _, step := range steps {
		plugin, minVersion := step.Request.Plugin, step.Request.MinPluginVersion
		key := [2]string{plugin, minVersion}
		if !step.UsesPlugin() || prepared[key] {
			continue
		}
		prepared[key] = true
		if err := preparer.PreparePlugin(ctx, plugin, minVersion); err != nil {
			log.Warn("Failed to prepare plugin before the run", "plugin", redact.Values(plugin, values), "error", redactError(err, values))
		}
	}
}

// stepDenialError is a policy denial found when an app or plugin step runs. The step
// doesn't know the plan's sensitive answers, so Execute redacts it.
type stepDenialError struct{ error }

func (e stepDenialError) Unwrap() error { return e.error }

// denialText describes a denied app step without showing sensitive answers. A
// violation quotes the resolved name or source after escaping or normalizing
// it, so an answer inside it may no longer match its raw value; a plan with
// sensitive answers names the redacted app instead.
func denialText(err error, appName string, sensitive []string) string {
	var violation *security.PolicyViolationError
	if len(sensitive) > 0 && errors.As(err, &violation) {
		safe := *violation
		safe.Subject = templates.RedactStringWithSensitiveValues(appName, sensitive)
		// Subject now names the app; a quoted second copy could escape an answer.
		safe.Application = ""
		err = &safe
	}
	return templates.RedactStringWithSensitiveValues(err.Error(), sensitive)
}

// redactError hides sensitive answers in a step's error text, which is saved
// in the run record and printed.
func redactError(err error, sensitive []string) error {
	return redact.New(sensitive).Error(err)
}

func stepInherited(step templates.PlannedStep, completed map[string]bool) bool {
	return step.Idempotent && completed[step.ID]
}

func planWithoutInheritedSteps(plan templates.ExecutionPlan, completed map[string]bool) templates.ExecutionPlan {
	if len(completed) == 0 {
		return plan
	}
	steps := make([]templates.PlannedStep, 0, len(plan.Steps))
	for _, step := range plan.Steps {
		if !stepInherited(step, completed) {
			steps = append(steps, step)
		}
	}
	plan.Steps = steps
	return plan
}

func (r *ExecutionRuntime) Execute(ctx context.Context, plan templates.ExecutionPlan, opts ExecuteOptions) (*ExecutionResult, error) {
	if plan.ID == "" {
		return nil, fmt.Errorf("execution plan id is required")
	}
	if plan.TemplateID == "" {
		return nil, fmt.Errorf("execution plan template id is required")
	}
	ctx = redact.WithValues(ctx, plan.SensitiveValues)
	if opts.DryRun {
		if err := CheckOrgPolicy(ctx, plan, r.PluginExecutor, opts); err != nil {
			return nil, err
		}
		return &ExecutionResult{
			RunID:        plan.ID,
			DryRun:       true,
			StepsPlanned: len(plan.Steps),
		}, nil
	}
	if r.Store == nil {
		return nil, fmt.Errorf("state store is required")
	}
	ctx, release := keepawake.NewRun(ctx)
	defer release()
	fingerprint, err := PlanFingerprint(plan)
	if err != nil {
		return nil, err
	}
	completed, err := r.resumeSteps(ctx, plan, opts.ResumeRunID, fingerprint)
	if err != nil {
		return nil, err
	}
	for _, id := range opts.RepeatSteps {
		completed[id] = false
	}
	if err := CheckOrgPolicy(ctx, planWithoutInheritedSteps(plan, completed), r.PluginExecutor, opts); err != nil {
		return nil, err
	}
	plan.SensitiveValues = slices.Concat(plan.SensitiveValues, r.secretStepValues(ctx, plan.Steps))
	ctx = redact.WithValues(ctx, plan.SensitiveValues)
	redactedPlan := templates.RedactPlanWithSensitiveValues(plan)
	if opts.RedactedPlan != nil {
		redactedPlan = *opts.RedactedPlan
	}
	lockStaleTimeout := opts.LockStaleTimeout
	if lockStaleTimeout == 0 {
		lockStaleTimeout = DefaultLockStaleTimeout
	}
	if shouldLockAction(plan.Action) {
		if err := r.Store.AcquireLifecycleLock(ctx, state.LifecycleLock{
			TemplateID: plan.TemplateID,
			Action:     plan.Action,
			RunID:      plan.ID,
			PID:        os.Getpid(),
			Hostname:   r.hostname(),
			StartedAt:  r.now(),
			UpdatedAt:  r.now(),
		}, state.LockOptions{
			StaleTimeout: lockStaleTimeout,
			Force:        opts.ForceLock,
		}); err != nil {
			return nil, err
		}
		stopHeartbeat := r.startLockHeartbeat(ctx, plan.TemplateID, plan.ID, heartbeatInterval(lockStaleTimeout, opts.LockHeartbeatInterval))
		defer func() {
			stopHeartbeat()
			// Release even if ctx was canceled, keeping its values for tracing
			_ = r.Store.ReleaseLifecycleLock(context.WithoutCancel(ctx), plan.TemplateID, plan.ID)
		}()
	}

	run := state.TemplateRun{
		Fingerprint:     fingerprint,
		CommandProbes:   maps.Clone(plan.CommandProbes),
		AppProbes:       maps.Clone(plan.AppProbes),
		ResumeOf:        opts.ResumeRunID,
		Source:          opts.Source,
		ID:              plan.ID,
		TemplateID:      plan.TemplateID,
		TemplateVersion: plan.TemplateVersion,
		Action:          plan.Action,
		Inputs:          cloneMap(redactedPlan.Inputs),
		Plan:            redactedPlan,
		Status:          state.RunStatusRunning,
		Hostname:        r.hostname(),
		Platform: map[string]string{
			"os":   runtime.GOOS,
			"arch": runtime.GOARCH,
		},
		StartedAt: r.now(),
	}
	if err := r.Store.CreateRun(ctx, run); err != nil {
		return nil, err
	}

	result := &ExecutionResult{
		RunID:        run.ID,
		StepsPlanned: len(plan.Steps),
	}
	rollbackEnabled := opts.RollbackOnFailure
	for _, step := range plan.Steps {
		if step.OnError == templates.ErrorPolicyRollback {
			rollbackEnabled = true
		}
	}
	// unsaved holds, by operation ID, the compensations whose saved form is only
	// an instruction because they need a sensitive value.
	unsaved := make(map[string]Compensation)
	var unsavedMutex sync.Mutex
	finishFailure := func(cause error) error {
		// The scheduler's own errors name the steps they are about.
		cause = redactError(cause, plan.SensitiveValues)
		cleanupCtx, cancel := rollbackContext(ctx)
		defer cancel()
		var recoveryErr error
		if rollbackEnabled {
			result.Rollback, recoveryErr = r.rollback(cleanupCtx, run, false, unsaved)
		}
		status := state.RunStatusFailed
		if ctx.Err() != nil || errors.Is(cause, context.Canceled) || errors.Is(cause, context.DeadlineExceeded) {
			status = state.RunStatusCanceled
		}
		recordErr := r.Store.CompleteRun(context.WithoutCancel(ctx), run.ID, status, cause.Error())
		return errors.Join(cause, recoveryErr, recordErr)
	}
	runError := ""
	var resultMutex sync.Mutex
	tasks := make([]scheduler.Task, len(plan.Steps))
	for index, step := range plan.Steps {
		persistedStep := step
		if index < len(redactedPlan.Steps) {
			persistedStep = redactedPlan.Steps[index]
		}
		exclusive := (step.Type != templates.StepTypeApp && step.Type != templates.StepTypePlugin) || !strings.HasPrefix(step.Request.Plugin, "package-manager-")
		if app := step.App; app != nil {
			exclusive = exclusive || len(app.PreInstall)+len(app.PostInstall)+len(app.ConfigFiles)+len(app.Themes)+len(app.Conflicts) > 0
		}
		tasks[index] = scheduler.Task{
			ID: step.ID, DependsOn: step.DependsOn,
			Resource: scheduler.ManagerResource(step.Request.Plugin), Exclusive: exclusive,
			IgnoreFailure: step.OnError == templates.ErrorPolicyContinue,
			StopOnError:   step.OnError != templates.ErrorPolicyContinue,
		}
		runStep := func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if stepInherited(step, completed) {
				if err := r.inheritStep(ctx, run, step, persistedStep, index); err != nil {
					return err
				}
				return nil
			}
			opID := operationID(run.ID, persistedStep.ID, index)
			if err := r.startStep(ctx, run, persistedStep, opID); err != nil {
				return err
			}

			compensation, err := r.prepareCompensation(ctx, step)
			if err != nil {
				err = redactError(err, plan.SensitiveValues)
				return errors.Join(err, r.finishStep(ctx, opID, nil, err))
			}
			savedCompensation, complete := compensationToSave(step, compensation, plan.SensitiveValues)
			if !complete {
				unsavedMutex.Lock()
				unsaved[opID] = compensation
				unsavedMutex.Unlock()
			}
			journal := map[string]any{compensationKey: savedCompensation}
			if err := r.Store.CompleteOperation(ctx, opID, state.OperationStatusRunning, journal, ""); err != nil {
				return err
			}
			var outputs map[string]any
			if compensation.Kind == "noop" && (step.Type == templates.StepTypeApp || step.Type == templates.StepTypePlugin) {
				outputs = map[string]any{"skipped": "already installed"}
			} else {
				// A group step only orders other steps; it does nothing itself.
				if step.Type != templates.StepTypeGroup && (plan.Action == templates.LifecycleInstall || plan.Action == templates.LifecycleMaintain) {
					keepawake.Start(ctx)
				}
				outputs, err = r.executeStep(ctx, step)
				var denial stepDenialError
				if errors.As(err, &denial) {
					name := "plugins." + step.Request.Plugin
					if step.App != nil {
						name = step.App.Name
					}
					err = errors.New(denialText(denial.error, name, plan.SensitiveValues))
				}
				err = redactError(err, plan.SensitiveValues)
			}
			if outputs == nil {
				outputs = make(map[string]any)
			}
			persistedOutputs := templates.RedactMapWithSensitiveValues(outputs, plan.SensitiveValues)
			if persistedOutputs == nil {
				persistedOutputs = make(map[string]any)
			}
			persistedOutputs[compensationKey] = savedCompensation
			if err != nil {
				if completeErr := r.finishStep(ctx, opID, persistedOutputs, err); completeErr != nil {
					return errors.Join(err, completeErr)
				}
				if ctx.Err() != nil {
					return errors.Join(err, ctx.Err())
				}
				return err
			}

			if err := r.finishStep(ctx, opID, persistedOutputs, nil); err != nil {
				return err
			}
			if err := r.recordResources(ctx, run, step, persistedStep, index, persistedOutputs); err != nil {
				return err
			}
			resultMutex.Lock()
			result.StepsExecuted++
			resultMutex.Unlock()

			return nil
		}
		continued := func(err error) {
			if err == nil || step.OnError != templates.ErrorPolicyContinue || ctx.Err() != nil {
				return
			}
			resultMutex.Lock()
			defer resultMutex.Unlock()
			message := redactError(err, plan.SensitiveValues).Error()
			if runError == "" {
				runError = message
			}
			result.ContinuedFailures = append(result.ContinuedFailures, StepFailure{
				StepID: persistedStep.ID,
				Error:  message,
			})
		}
		tasks[index].Skipped = continued
		tasks[index].Run = func(ctx context.Context) error {
			err := runStep(ctx)
			continued(err)
			return err
		}
	}
	limit := opts.Concurrency
	if limit == 0 {
		limit = 1
	}
	if err := scheduler.Run(ctx, tasks, limit); err != nil {
		return result, finishFailure(err)
	}

	if err := ctx.Err(); err != nil {
		return result, finishFailure(err)
	}
	if err := r.Store.CompleteRun(context.WithoutCancel(ctx), run.ID, state.RunStatusSucceeded, runError); err != nil {
		return result, err
	}
	return result, nil
}

func shouldLockAction(action templates.LifecycleAction) bool {
	return action == templates.LifecycleInstall || action == templates.LifecycleMaintain || action == templates.LifecycleRemove
}

func (r *ExecutionRuntime) startLockHeartbeat(ctx context.Context, templateID string, runID string, interval time.Duration) func() {
	if interval <= 0 {
		return func() {}
	}
	heartbeatCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				_ = r.Store.UpdateLifecycleLock(heartbeatCtx, templateID, runID)
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

func heartbeatInterval(staleTimeout time.Duration, configured time.Duration) time.Duration {
	if configured > 0 {
		return configured
	}
	if staleTimeout <= 0 {
		return 0
	}
	interval := staleTimeout / 3
	if interval > time.Minute {
		return time.Minute
	}
	if interval < 5*time.Second {
		return 5 * time.Second
	}
	return interval
}

func (r *ExecutionRuntime) executeStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error) {
	executor, ok := r.Executors[step.Type]
	if !ok || executor == nil {
		return nil, fmt.Errorf("no executor registered for step type '%s'", step.Type)
	}
	return executor.ExecuteStep(ctx, step)
}

// recordResources records what planned, the plan's step at stepIndex, declares.
// step is its redacted form, the only one that may be saved.
func (r *ExecutionRuntime) recordResources(ctx context.Context, run state.TemplateRun, planned, step templates.PlannedStep, stepIndex int, outputs map[string]any) error {
	// The step has finished, so its resources exist even if the run was canceled.
	ctx = context.WithoutCancel(ctx)
	for index, declaration := range step.Resources {
		// Removing the same thing twice can fail. Redaction can make different
		// resources look the same, so only the planned declarations tell.
		if planned.Resources[index].ExternalID != "" && slices.ContainsFunc(planned.Resources[:index], func(earlier templates.ResourceDeclaration) bool {
			return reflect.DeepEqual(earlier, planned.Resources[index])
		}) {
			continue
		}
		metadata := resourceMetadataWithRemovalHints(step, declaration)
		if plannedID := planned.Resources[index].ExternalID; plannedID != declaration.ExternalID {
			key, err := state.KeyedFingerprint([]byte(plannedID))
			if err != nil {
				return err
			}
			metadata[externalIDKey] = key
		}
		resourceState := ResourceStateForAction(step, declaration)
		now := r.now()
		if err := r.Store.UpsertResource(ctx, state.ManagedResource{
			ID:           resourceID(operationID(run.ID, step.ID, stepIndex), index),
			RunID:        run.ID,
			TemplateID:   run.TemplateID,
			StepID:       step.ID,
			Type:         declaration.Type,
			Name:         declaration.Name,
			Installer:    installerFromPlugin(step.Request.Plugin),
			Plugin:       step.Request.Plugin,
			ExternalID:   declaration.ExternalID,
			DesiredState: resourceState,
			CurrentState: resourceState,
			Inputs:       cloneMap(step.Request.Metadata),
			Outputs:      cloneMap(outputs),
			Metadata:     metadata,
			CreatedAt:    now,
			UpdatedAt:    now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (r *ExecutionRuntime) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *ExecutionRuntime) hostname() string {
	if r.Hostname != nil {
		hostname, err := r.Hostname()
		if err == nil {
			return hostname
		}
		return ""
	}
	hostname, err := os.Hostname()
	if err != nil {
		return ""
	}
	return hostname
}

type PluginStepExecutor struct {
	Repository     types.Repository
	PluginExecutor PluginExecutor
	PluginSettings map[string]map[string]any
	// CommandValidator checks hook and script commands with the user's
	// security settings. When nil, the default security level applies.
	CommandValidator *security.CommandValidator
}

// HasItemSchema gives planning and execution the same view of installed plugins.
func (e PluginStepExecutor) HasItemSchema(ctx context.Context, provider string) bool {
	return installers.ProviderHasItemSchema(ctx, e.PluginExecutor, provider)
}

func (e PluginStepExecutor) ExecuteStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error) {
	isScript := step.App != nil && step.App.InstallMethod == "script"
	configures := step.App != nil && step.App.InstallMethod == types.InstallMethodConfig
	// A plugin-method app installs with its own plugin command, such as
	// ensure-installed; the planner accepts no other action for it.
	installs := step.App != nil && (step.Request.Command == sdk.CommandInstall || step.App.InstallMethod == types.InstallMethodPlugin)
	hookDriven := installs && step.App.IsHookDrivenCurlpipe()
	skipPlugin := isScript || configures || hookDriven

	if !skipPlugin {
		if e.PluginExecutor == nil {
			return nil, fmt.Errorf("plugin executor is required")
		}
		if step.Request.Plugin == "" {
			return nil, fmt.Errorf("plugin request is missing plugin name")
		}
	}
	if step.Request.Command == "" {
		return nil, fmt.Errorf("step %q is missing a command", step.ID)
	}

	var req sdk.Request
	structured := !skipPlugin && templates.IsStructuredCatalogStep(ctx, step, e.HasItemSchema)
	if !isScript && !configures {
		if structured {
			if err := templates.ValidateStructuredCatalogStepArgs(step); err != nil {
				return nil, err
			}
		}
		var err error
		req, err = sdk.RequestFromArgs(step.Request.Command, step.Request.Args)
		if err != nil {
			return nil, err
		}
		// A dry run is the whole template's choice; a step that plans instead of
		// changing anything would be recorded as done and run its hooks.
		if req.Options.DryRun {
			return nil, fmt.Errorf("step %q: --dry-run is not allowed in step args; dry-run the whole command instead", step.ID)
		}
	}

	if step.CatalogArgs && step.Request.Command == sdk.CommandInstall && !skipPlugin && !structured && !providers.Policy(step.App.InstallMethod).ScriptDownload {
		var err error
		req, err = installers.PackageInstallRequest(step.App.InstallMethod, step.App.InstallCommand, step.App.Packages, step.App.Options)
		if err != nil {
			return nil, err
		}
	}

	if !removesOrQueries(step) {
		orgPolicy, err := security.LoadOrgPolicy("")
		if err != nil {
			return nil, err
		}
		if step.App != nil {
			err = checkPlannedApp(ctx, orgPolicy, step)
		} else {
			err = orgPolicy.CheckPluginItems(ctx, step.Request.Plugin, step.Request.Command, req.Items)
		}
		if err != nil {
			return nil, stepDenialError{err}
		}
	}

	if !skipPlugin {
		if step.App != nil && step.Request.Command == sdk.CommandInstall {
			provider := strings.TrimPrefix(step.Request.Plugin, providers.PluginPrefix)
			if extra := installers.ListRefreshSettings(provider, len(step.App.PreInstall) > 0, false); len(extra) > 0 {
				merged, mergeErr := mergeRequestSettings(req.Settings, extra)
				if mergeErr != nil {
					return nil, mergeErr
				}
				req.Settings = merged
			}
		}
		if structured {
			raw, buildErr := installers.BuildOptionItem(step.App.Name, types.InstallOption{Provider: step.App.InstallMethod, Config: step.App.ProviderConfig})
			if buildErr != nil {
				return nil, fmt.Errorf("build %s request item for %s: %w", step.Request.Command, step.App.Name, buildErr)
			}
			req.Items = []json.RawMessage{raw}
			validReq, _, failed, valErr := installers.ValidateProviderRequest(ctx, e.PluginExecutor, step.Request.Plugin, req)
			if valErr != nil {
				return nil, valErr
			}
			if len(failed) > 0 {
				for _, res := range failed {
					return nil, errors.New(res.Error)
				}
			}
			req = validReq
		}
	}

	if step.App != nil && step.App.InstallMethod != types.InstallMethodPlugin && req.Options.Scope == "" {
		req.Options.Scope = step.App.InstallScope
	}
	opts := PluginExecOptions{
		Env:        maps.Clone(step.Request.Env),
		WorkingDir: step.Request.WorkingDir,
		MinVersion: step.Request.MinPluginVersion,
	}

	switch {
	case installs:
		if err := installers.CheckAppHookTerminal(ctx, *step.App); err != nil {
			return nil, fmt.Errorf("%s: %w", step.App.Name, err)
		}
		if err := installers.RunAppLifecycle(ctx, *step.App, installers.AppLifecycleOptions{
			RunHooks: func(hookCtx context.Context, hooks []types.InstallCommand) error {
				return e.executeAppHooks(hookCtx, step.App.Name, hooks)
			},
			WrapPreInstallError: func(err error) error {
				return fmt.Errorf("%s pre-install hook: %w", step.App.Name, err)
			},
			WrapPostInstallError: func(err error) error {
				return fmt.Errorf("%s post-install hook: %w", step.App.Name, err)
			},
			Install: func(installCtx context.Context) error {
				if hookDriven {
					log.Info("Executing hook-driven curlpipe installation", "app", step.App.Name)
					return nil
				}
				if configures {
					return nil
				}
				if isScript {
					command, cmdErr := installers.ScriptInstallCommand(*step.App)
					if cmdErr != nil {
						return cmdErr
					}
					return e.executeAppHooks(installCtx, step.App.Name, []types.InstallCommand{{Shell: command}})
				}
				_, runErr := e.PluginExecutor.RunPlugin(installCtx, step.Request.Plugin, req, opts)
				return runErr
			},
		}); err != nil {
			return nil, err
		}
	case isScript:
		if step.Request.Command == sdk.CommandUninstall || step.Request.Command == "remove" {
			if strings.TrimSpace(step.App.UninstallCommand) == "" {
				return nil, fmt.Errorf("script app %s has no uninstall_command", step.App.Name)
			}
			if err := e.executeAppHooks(ctx, step.App.Name, []types.InstallCommand{{Shell: step.App.UninstallCommand}}); err != nil {
				return nil, err
			}
		} else {
			return nil, fmt.Errorf("script app %s does not support command %q", step.App.Name, step.Request.Command)
		}
	case configures:
		return nil, fmt.Errorf("app %s installs no package and does not support command %q", step.App.Name, step.Request.Command)
	default:
		resp, err := e.PluginExecutor.RunPlugin(ctx, step.Request.Plugin, req, opts)
		if err != nil {
			return nil, err
		}
		// An is-installed step fails when something is missing, so dependent
		// steps don't run.
		if step.Request.Command == sdk.CommandIsInstalled {
			if missing := resp.MissingItems(); len(missing) > 0 {
				return nil, fmt.Errorf("%s is-installed: not installed: %s", step.Request.Plugin, strings.Join(missing, ", "))
			}
		}
	}

	return map[string]any{
		"plugin":  step.Request.Plugin,
		"command": step.Request.Command,
		"args":    append([]string(nil), step.Request.Args...),
	}, nil
}

func mergeRequestSettings(existing json.RawMessage, extra map[string]any) (json.RawMessage, error) {
	merged := make(map[string]any, len(extra))
	if trimmed := bytes.TrimSpace(existing); len(trimmed) > 0 && string(trimmed) != "null" {
		if err := json.Unmarshal(trimmed, &merged); err != nil {
			return nil, err
		}
	}
	maps.Copy(merged, extra)
	return sdk.MarshalSettings(merged)
}

func (e PluginStepExecutor) executeAppHooks(ctx context.Context, appName string, hooks []types.InstallCommand) error {
	redactor := redact.New(redact.ValuesFrom(ctx))
	return utils.RunInstallHooks(ctx, hooks, utils.InstallHookRunOptions{
		Policy: utils.InstallHookPolicy{Validator: e.CommandValidator, AppName: appName},
		OnShellOutput: func(output string) {
			fmt.Fprint(os.Stderr, redactor.Redact(output))
		},
	})
}

// ShellStepExecutor runs a shell step's executable directly with its argument
// list. No shell interprets the arguments. Like plugin steps, the command
// shares DevEx's stdin and writes its output to stderr. A "devex" command runs
// the current program with its global settings, not the devex on PATH.
type ShellStepExecutor struct {
	// Executable locates the current program; nil means os.Executable.
	Executable func() (string, error)
}

// devexCommand is the shell step command that runs DevEx itself.
const devexCommand = "devex"

// childSettings returns the environment that gives a child DevEx the effective
// global settings of this one, whether a flag, the environment or a file set
// them.
func childSettings() ([]string, error) {
	env := []string{}
	for _, key := range []string{"offline", "skip-plugin-download", "no-cache"} {
		name := "DEVEX_" + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
		env = append(env, fmt.Sprintf("%s=%t", name, viper.GetBool(key)))
	}
	file, err := absoluteConfigFile(viper.GetString("config"))
	if err != nil {
		return nil, err
	}
	// Empty selects the standard file, even when --config= overrode the
	// environment.
	return append(env, "DEVEX_CONFIG="+file), nil
}

// absoluteConfigFile makes file absolute, because a step can run in another
// directory. It keeps ".." as written: after a symlink, removing it names
// another file. Windows resolves ".." by name, so there Abs is right.
func absoluteConfigFile(file string) (string, error) {
	if file == "" || filepath.IsAbs(file) {
		return file, nil
	}
	if runtime.GOOS == "windows" {
		return filepath.Abs(file)
	}
	dir, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolve config file %q: %w", file, err)
	}
	return dir + string(filepath.Separator) + file, nil
}

func (e ShellStepExecutor) ExecuteStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error) {
	request := step.Request
	if request.Plugin != "" {
		return nil, fmt.Errorf("shell step %q cannot name a plugin; use type 'plugin' for plugin-dispatched steps", step.ID)
	}
	if err := templates.ValidateShellRequest(request.Command, request.Args); err != nil {
		return nil, fmt.Errorf("shell step %q: %w", step.ID, err)
	}
	command := request.Command
	var settings []string
	if command == devexCommand {
		executable := e.Executable
		if executable == nil {
			executable = os.Executable
		}
		var err error
		if command, err = executable(); err != nil {
			return nil, fmt.Errorf("shell step %q: locate the running devex: %w", step.ID, err)
		}
		if settings, err = childSettings(); err != nil {
			return nil, fmt.Errorf("shell step %q: %w", step.ID, err)
		}
	}
	cmd := exec.CommandContext(ctx, command, request.Args...)
	cmd.Dir = request.WorkingDir
	if len(settings) > 0 || len(request.Env) > 0 {
		cmd.Env = append(os.Environ(), settings...)
		for key, value := range request.Env {
			cmd.Env = append(cmd.Env, key+"="+value)
		}
	}
	cmd.Stdin = os.Stdin
	var live io.Writer = os.Stderr
	if values := redact.ValuesFrom(ctx); len(values) > 0 {
		hidden := redact.New(values).Writer(os.Stderr)
		defer func() { _ = hidden.Close() }()
		live = hidden
		// The step now writes to a pipe, which a background process it starts
		// can hold open after the step itself is done.
		cmd.WaitDelay = 2 * time.Second
	}
	cmd.Stdout = live
	cmd.Stderr = live
	if err := cmd.Run(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return nil, fmt.Errorf("%s failed: %w", request.Command, err)
	}
	return map[string]any{
		"command": request.Command,
		"args":    append([]string(nil), request.Args...),
	}, nil
}

type FileStepExecutor struct{}

func (FileStepExecutor) ExecuteStep(_ context.Context, step templates.PlannedStep) (map[string]any, error) {
	source, destination, content := fileArguments(step)

	switch step.Request.Command {
	case "write":
		if destination == "" {
			return nil, fmt.Errorf("file write requires a destination")
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(destination, []byte(content), 0o600); err != nil {
			return nil, err
		}
	case "copy":
		if source == "" || destination == "" {
			return nil, fmt.Errorf("file copy requires source and destination")
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			return nil, err
		}
		if err := copyFile(source, destination); err != nil {
			return nil, err
		}
	case "mkdir":
		if destination == "" {
			return nil, fmt.Errorf("file mkdir requires a destination")
		}
		if err := os.MkdirAll(destination, 0o755); err != nil {
			return nil, err
		}
	case "remove":
		target := destination
		if target == "" {
			target = source
		}
		if target == "" {
			return nil, fmt.Errorf("file remove requires a source or destination")
		}
		if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported file operation %q", step.Request.Command)
	}
	return map[string]any{
		"operation":   step.Request.Command,
		"source":      source,
		"destination": destination,
	}, nil
}

func fileArguments(step templates.PlannedStep) (string, string, string) {
	source := stringMetadata(step.Request.Metadata, "source")
	destination := stringMetadata(step.Request.Metadata, "destination")
	content := stringMetadata(step.Request.Metadata, "content")
	if source == "" || destination == "" || content == "" {
		for _, arg := range step.Request.Args {
			switch {
			case strings.HasPrefix(arg, "--source="):
				source = strings.TrimPrefix(arg, "--source=")
			case strings.HasPrefix(arg, "--destination="):
				destination = strings.TrimPrefix(arg, "--destination=")
			case strings.HasPrefix(arg, "--content="):
				content = strings.TrimPrefix(arg, "--content=")
			}
		}
	}

	return source, destination, content
}

func copyFile(source string, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()

	output, err := os.OpenFile(destination, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = output.Close() }()
	_, err = io.Copy(output, input)
	return err
}

func stringMetadata(metadata map[string]any, key string) string {
	if metadata == nil {
		return ""
	}
	value, _ := metadata[key].(string)
	return value
}

type ServiceStepExecutor struct {
	Run func(ctx context.Context, action string, serviceName string) error
}

func (e ServiceStepExecutor) ExecuteStep(ctx context.Context, step templates.PlannedStep) (map[string]any, error) {
	if len(step.Request.Args) != 1 {
		return nil, fmt.Errorf("service step requires exactly one service name")
	}
	action := step.Request.Command
	serviceName := step.Request.Args[0]
	run := e.Run
	if run == nil {
		run = runSystemServiceCommand
	}
	if err := run(ctx, action, serviceName); err != nil {
		return nil, err
	}
	return map[string]any{
		"action":  action,
		"service": serviceName,
	}, nil
}

func runSystemServiceCommand(ctx context.Context, action string, serviceName string) error {
	if runtime.GOOS != "linux" {
		return fmt.Errorf("service steps are only supported on linux")
	}
	cmd := exec.CommandContext(ctx, "systemctl", action, serviceName)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s %s failed: %w: %s", action, serviceName, err, strings.TrimSpace(string(output)))
	}
	return nil
}

type NoopStepExecutor struct{}

func (NoopStepExecutor) ExecuteStep(_ context.Context, step templates.PlannedStep) (map[string]any, error) {
	return map[string]any{
		"skipped": true,
		"type":    string(step.Type),
	}, nil
}

func ResourceStateForAction(step templates.PlannedStep, declaration templates.ResourceDeclaration) state.ResourceState {
	if step.Type == templates.StepTypeGroup || declaration.Type == "" {
		return state.ResourceStateUnknown
	}
	if step.Request.Command == string(templates.LifecycleRemove) || step.Request.Command == "uninstall" {
		return state.ResourceStateRemoved
	}
	return state.ResourceStatePresent
}

// operationID names an operation by its step's position in the plan. stepID is
// the redacted ID, because operation IDs are saved.
func operationID(runID string, stepID string, index int) string {
	return fmt.Sprintf("%s-%03d-%s", runID, index+1, stepID)
}

// StepIndex returns the position in run runID's plan of the step that an
// operation or a resource with this ID belongs to. A step ID can't tell:
// redaction can change it, or make two of them equal.
func StepIndex(runID string, id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, runID+"-")
	if !ok {
		return 0, false
	}
	position, _, ok := strings.Cut(rest, "-")
	number, err := strconv.Atoi(position)
	if !ok || err != nil || len(position) < 3 || number < 1 {
		return 0, false
	}
	return number - 1, true
}

// resourceID names a resource by its position in the plan. Its type, name and
// external ID can't tell it apart: they can be shared, missing or redacted.
func resourceID(operationID string, index int) string {
	return fmt.Sprintf("%s-resource-%03d", operationID, index+1)
}

// externalIDKey is the metadata that holds the keyed fingerprint of an external
// ID that is saved redacted. It tells such resources apart without the answer.
const externalIDKey = "external_id_key"

// ExternalIDKey returns the keyed fingerprint of resource's external ID, or
// nothing when the ID itself is saved.
func ExternalIDKey(resource state.ManagedResource) string {
	key, _ := resource.Metadata[externalIDKey].(string)
	return key
}

// SameExternalID reports whether a and b have the same external ID. Older
// versions saved a redacted ID without its fingerprint, so then only the
// redacted form can tell.
func SameExternalID(a, b state.ManagedResource) bool {
	keyA, keyB := ExternalIDKey(a), ExternalIDKey(b)
	return a.ExternalID == b.ExternalID && (keyA == keyB || keyA == "" || keyB == "")
}

func installerFromPlugin(plugin string) string {
	return strings.TrimPrefix(plugin, "package-manager-")
}

func cloneMap(source map[string]any) map[string]any {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = cloneValue(value)
	}
	return clone
}

func resourceMetadataWithRemovalHints(step templates.PlannedStep, declaration templates.ResourceDeclaration) map[string]any {
	metadata := cloneMap(declaration.Metadata)
	if metadata == nil {
		metadata = make(map[string]any)
	}
	if _, exists := metadata["removal"]; exists {
		return metadata
	}
	// Guess a removal only for an app its install method's own package
	// manager installed. A plugin-method app (or one whose method a sensitive
	// input redacted) has no removal to guess: without a hint, removal is
	// refused.
	if step.App != nil && (step.App.InstallMethod == types.InstallMethodPlugin || step.Request.Plugin != "package-manager-"+step.App.InstallMethod) {
		return metadata
	}
	target := declaration.ExternalID
	if target == "" {
		target = declaration.Name
	}
	args := []string(nil)
	if target != "" {
		args = []string{target}
	}
	metadata["removal"] = map[string]any{
		"plugin":      step.Request.Plugin,
		"command":     defaultRemovalCommand(step),
		"args":        args,
		"external_id": declaration.ExternalID,
		"resource_id": target,
	}
	return metadata
}

func defaultRemovalCommand(templates.PlannedStep) string {
	return sdk.CommandUninstall
}

func cloneValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneMap(typed)
	case map[string]string:
		clone := make(map[string]string, len(typed))
		for key, value := range typed {
			clone[key] = value
		}
		return clone
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneValue(item)
		}
		return clone
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}
