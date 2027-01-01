package templateexec

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// Compensation is persisted before execution. Unknown prior state must never be
// guessed: such steps are explicitly manual, rather than destructively undone.
type Compensation struct {
	Parents []string                   `json:"parents,omitempty"`
	AppName string                     `json:"app_name,omitempty"`
	Scope   string                     `json:"scope,omitempty"`
	Kind    string                     `json:"kind"`
	Target  string                     `json:"target,omitempty"`
	Backup  string                     `json:"backup,omitempty"`
	Mode    uint32                     `json:"mode,omitempty"`
	Request templates.ExecutionRequest `json:"request,omitempty"`
	Manual  string                     `json:"manual,omitempty"`
}

// CompensatingExecutor lets executors capture prior state without coupling the
// lifecycle runner to their implementation. Prepare must not mutate the target.
type CompensatingExecutor interface {
	PrepareCompensation(context.Context, templates.PlannedStep) (Compensation, error)
	Compensate(context.Context, Compensation) error
}

type RollbackOutcome struct {
	// OperationID is the operation that was undone. Step IDs can be equal once
	// they are redacted.
	OperationID string `json:"-"`
	StepID      string `json:"step_id"`
	Status      string `json:"status"`
	Detail      string `json:"detail,omitempty"`
}

const compensationKey = "lifecycle_compensation"

func (r *ExecutionRuntime) prepareCompensation(ctx context.Context, step templates.PlannedStep) (Compensation, error) {
	if executor, ok := r.Executors[step.Type].(CompensatingExecutor); ok {
		return executor.PrepareCompensation(ctx, step)
	}
	return Compensation{Kind: "manual", Manual: "Inspect and restore changes from step " + step.ID + "; no safe compensation is available"}, nil
}

// Rollback retries a recorded run, skipping compensation already proven complete.
// Dry-run reads the journal but does not acquire locks or change state.
func (r *ExecutionRuntime) Rollback(ctx context.Context, runID string, dryRun bool) ([]RollbackOutcome, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("state store is required")
	}
	run, err := r.Store.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if run.Status == state.RunStatusRunning {
		return nil, fmt.Errorf("run %s is still running", runID)
	}
	if !dryRun {
		err = r.Store.AcquireLifecycleLock(ctx, state.LifecycleLock{TemplateID: run.TemplateID, RunID: run.ID, Action: run.Action, PID: os.Getpid(), Hostname: r.hostname(), StartedAt: r.now(), UpdatedAt: r.now()}, state.LockOptions{StaleTimeout: DefaultLockStaleTimeout})
		if err != nil {
			return nil, err
		}
		stopHeartbeat := r.startLockHeartbeat(ctx, run.TemplateID, run.ID, time.Minute)
		defer stopHeartbeat()
		defer func() { _ = r.Store.ReleaseLifecycleLock(context.WithoutCancel(ctx), run.TemplateID, run.ID) }()
	}
	return r.rollback(ctx, *run, dryRun, nil)
}

// compensationToSave returns the form of c to save with the run, and whether
// it is complete. A compensation that needs a sensitive value is saved as an
// instruction instead: redacted, it would act on another file or package.
func compensationToSave(step templates.PlannedStep, c Compensation, sensitive []string) (Compensation, bool) {
	hide := func(text string) string { return templates.RedactStringWithSensitiveValues(text, sensitive) }
	if c.Kind == "manual" {
		c.Manual = hide(c.Manual)
		return c, true
	}
	target := c.Target
	if c.Kind != "noop" && step.Type == templates.StepTypeFile {
		// Cleaning the path can leave only a part of an answer in c.Target.
		target = writtenFileTarget(step)
	}
	values := slices.Concat(
		[]string{target, c.Target, c.Backup, c.AppName, c.Scope, c.Request.Plugin, c.Request.Command, c.Request.WorkingDir},
		c.Parents, c.Request.Args, slices.Collect(maps.Keys(c.Request.Env)), slices.Collect(maps.Values(c.Request.Env)))
	if !slices.ContainsFunc(values, func(value string) bool { return hide(value) != value }) {
		return c, true
	}
	var undo string
	switch c.Kind {
	case "remove-created":
		undo = fmt.Sprintf("Delete %s and any empty directories the step created for it", target)
	case "restore-file":
		undo = fmt.Sprintf("Restore %s from %s with permissions %04o", target, c.Backup, c.Mode)
	default:
		undo = "Inspect and restore changes from step " + step.ID
	}
	return Compensation{Kind: "manual", Manual: hide(undo + "; DevEx can't do it because it doesn't save the sensitive value this needs")}, false
}

// writtenFileTarget returns the absolute path a file step changes, with the
// rest of the path as the step writes it.
func writtenFileTarget(step templates.PlannedStep) string {
	target := fileTarget(step)
	if filepath.IsAbs(target) {
		return target
	}
	dir, err := os.Getwd()
	if err != nil {
		return target
	}
	return dir + string(filepath.Separator) + target
}

func fileTarget(step templates.PlannedStep) string {
	source, destination, _ := fileArguments(step)
	return cmp.Or(destination, source)
}

// rollback undoes run's steps. unsaved holds the compensations, by operation
// ID, that this process knows but the saved run has only an instruction for.
func (r *ExecutionRuntime) rollback(ctx context.Context, run state.TemplateRun, dryRun bool, unsaved map[string]Compensation) ([]RollbackOutcome, error) {
	operations, err := r.Store.ListOperationsByRun(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]state.OperationRecord, len(operations))
	for _, op := range operations {
		byID[op.ID] = op
	}
	// Index order is the executed plan order, including dependency sorting.
	order := make(map[string]int, len(operations))
	compensations := make(map[string]Compensation, len(operations))
	for _, op := range operations {
		value, exists := op.Outputs[compensationKey]
		if !exists {
			continue
		}
		data, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		var compensation Compensation
		if err := json.Unmarshal(data, &compensation); err != nil {
			return nil, err
		}
		if complete, ok := unsaved[op.ID]; ok {
			compensation = complete
		}
		compensations[op.ID] = compensation
		index, ok := StepIndex(run.ID, op.ID)
		// The order doesn't matter for an instruction to the user.
		if (!ok || index >= len(run.Plan.Steps)) && compensation.Kind != "manual" {
			return nil, fmt.Errorf("can't roll back run %s: its record doesn't say when step %s ran, and undoing steps in the wrong order would leave wrong files; nothing was changed", run.ID, op.StepID)
		}
		order[op.ID] = index
	}
	sort.SliceStable(operations, func(i, j int) bool { return order[operations[i].ID] > order[operations[j].ID] })
	var outcomes []RollbackOutcome
	var failures []error
	for _, op := range operations {
		compensation, exists := compensations[op.ID]
		if !exists {
			continue
		}
		outcome := RollbackOutcome{OperationID: op.ID, StepID: op.StepID}
		rollbackID := op.ID + "-rollback"
		if byID[rollbackID].Status == state.OperationStatusSucceeded {
			outcome.Status = "already-completed"
			outcomes = append(outcomes, outcome)
			continue
		}
		switch {
		case compensation.Kind == "manual":
			outcome.Status, outcome.Detail = "manual", compensation.Manual
			if !dryRun {
				if _, exists := byID[rollbackID]; !exists {
					if err := r.Store.RecordOperation(ctx, state.OperationRecord{ID: rollbackID, RunID: run.ID, TemplateID: run.TemplateID, StepID: op.StepID, Action: run.Action, Status: state.OperationStatusSkipped, Error: compensation.Manual, StartedAt: r.now()}); err != nil {
						return outcomes, err
					}
				}
			}
		case dryRun:
			outcome.Status = "planned"
		default:
			rollbackOp := state.OperationRecord{ID: rollbackID, RunID: run.ID, TemplateID: run.TemplateID, StepID: op.StepID, Action: run.Action, Status: state.OperationStatusRunning, StartedAt: r.now()}
			if _, exists := byID[rollbackID]; !exists {
				if err := r.Store.RecordOperation(ctx, rollbackOp); err != nil {
					return outcomes, err
				}
			} else if err := r.Store.CompleteOperation(ctx, rollbackID, state.OperationStatusRunning, nil, ""); err != nil {
				return outcomes, err
			}
			executor, ok := r.Executors[run.Plan.Steps[order[op.ID]].Type].(CompensatingExecutor)
			var undoErr error
			if !ok {
				undoErr = fmt.Errorf("compensating executor unavailable for %s", op.StepID)
			} else {
				undoErr = executor.Compensate(ctx, compensation)
			}
			status := state.OperationStatusSucceeded
			outcome.Status = "completed"
			if undoErr != nil {
				undoErr = redactError(undoErr, redact.ValuesFrom(ctx))
				status = state.OperationStatusFailed
				outcome.Status = "failed"
				outcome.Detail = undoErr.Error()
				failures = append(failures, undoErr)
			}
			if err := r.Store.CompleteOperation(ctx, rollbackID, status, nil, outcome.Detail); err != nil {
				return outcomes, err
			}
			if undoErr == nil && compensation.Kind != "noop" {
				resources, err := r.Store.ListResourcesByRun(ctx, run.ID)
				if err != nil {
					return outcomes, err
				}
				for _, resource := range resources {
					index, ok := StepIndex(run.ID, resource.ID)
					// Older versions didn't number resources.
					if ok && index == order[op.ID] || !ok && resource.StepID == op.StepID {
						if err := r.Store.MarkResourceRemoved(ctx, resource.ID); err != nil {
							return outcomes, err
						}
					}
				}
			}
		}
		outcomes = append(outcomes, outcome)
	}
	return outcomes, errors.Join(failures...)
}

func (FileStepExecutor) PrepareCompensation(_ context.Context, step templates.PlannedStep) (Compensation, error) {
	target := fileTarget(step)
	if target == "" {
		return Compensation{}, fmt.Errorf("file step requires a target")
	}
	target, err := filepath.Abs(target)
	if err != nil {
		return Compensation{}, err
	}
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		if step.Request.Command == "remove" {
			return Compensation{Kind: "noop"}, nil
		}
		// Remember only missing ancestors. Cleanup uses non-recursive removal so
		// later user files can never be deleted with a created directory.
		var parents []string
		for parent := filepath.Dir(target); ; parent = filepath.Dir(parent) {
			if _, err := os.Stat(parent); err == nil {
				break
			} else if !os.IsNotExist(err) {
				return Compensation{}, err
			}
			parents = append(parents, parent)
			if parent == filepath.Dir(parent) {
				return Compensation{}, fmt.Errorf("no existing parent for %s", target)
			}
		}
		return Compensation{Kind: "remove-created", Target: target, Parents: parents}, nil
	}
	if err != nil {
		return Compensation{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		if info.IsDir() && step.Request.Command == "mkdir" {
			return Compensation{Kind: "noop"}, nil
		}
		return Compensation{}, fmt.Errorf("cannot back up non-regular file %s", target)
	}
	if step.Request.Command != "write" && step.Request.Command != "copy" && step.Request.Command != "remove" {
		return Compensation{Kind: "noop"}, nil
	}
	db, err := state.ConfiguredDBPath()
	if err != nil {
		return Compensation{}, err
	}
	dir := filepath.Join(filepath.Dir(db), "lifecycle-backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Compensation{}, err
	}
	backup, err := os.CreateTemp(dir, "file-*")
	if err != nil {
		return Compensation{}, err
	}
	name := backup.Name()
	if err := backup.Close(); err != nil {
		return Compensation{}, err
	}
	if err := copyFile(target, name); err != nil {
		return Compensation{}, err
	}
	return Compensation{Kind: "restore-file", Target: target, Backup: name, Mode: uint32(info.Mode().Perm())}, nil
}

func (FileStepExecutor) Compensate(_ context.Context, c Compensation) error {
	switch c.Kind {
	case "noop":
		return nil
	case "remove-created":
		for _, target := range append([]string{c.Target}, c.Parents...) {
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	case "restore-file":
		if info, err := os.Lstat(c.Target); err == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to restore over non-regular file %s", c.Target)
		}
		if err := copyFile(c.Backup, c.Target); err != nil {
			return err
		}
		return os.Chmod(c.Target, os.FileMode(c.Mode))
	default:
		return fmt.Errorf("unsupported file compensation %q", c.Kind)
	}
}

var reversiblePackageName = regexp.MustCompile(`^[a-z0-9][a-z0-9+.-]+(:[a-z0-9]+)?$`)

type pluginSettingsProvider interface {
	PluginSettings(pluginName string) map[string]any
}

func (e PluginStepExecutor) effectivePluginSettings(pluginName string) map[string]any {
	if e.PluginSettings != nil {
		if cfg := configuredPluginSettings(e.PluginSettings).PluginSettings(pluginName); len(cfg) > 0 {
			return cfg
		}
	}
	if provider, ok := e.PluginExecutor.(pluginSettingsProvider); ok {
		if cfg := provider.PluginSettings(pluginName); len(cfg) > 0 {
			return cfg
		}
	}
	return installers.EffectivePluginSettings(pluginName)
}

func (e PluginStepExecutor) PrepareCompensation(ctx context.Context, step templates.PlannedStep) (Compensation, error) {
	manual := Compensation{Kind: "manual", Manual: "Inspect changes from " + step.ID + "; package dependencies, hooks and external effects require manual recovery"}
	provider, ok := strings.CutPrefix(step.Request.Plugin, providers.PluginPrefix)
	policy := providers.Policy(provider)
	if !ok || !policy.Known || !policy.Reversible || step.Request.Command != "install" || len(step.Request.Args) != 1 || !reversiblePackageName.MatchString(step.Request.Args[0]) {
		return manual, nil
	}
	if types.MapHasSources(e.effectivePluginSettings(step.Request.Plugin)) {
		return manual, nil
	}
	if step.App != nil && (len(step.App.PreInstall) > 0 || len(step.App.PostInstall) > 0 || step.App.HasProviderSources() || types.MapHasNonEmptyKey(step.App.ProviderConfig, "debconf") || types.HasStructuredProviderFields(step.App.ProviderConfig) || len(step.App.ConfigFiles) > 0 || len(step.App.Themes) > 0 || len(step.App.CleanupFiles) > 0 || len(step.App.Dependencies) > 0 || len(step.App.ShellUpdates) > 0 || len(step.App.Options) > 0 || len(step.App.Packages) > 1 || (len(step.App.Packages) == 1 && step.App.Packages[0] != step.Request.Args[0])) {
		return manual, nil
	}

	// The registry's policy can describe a newer release than the installed
	// executable. Only an executable that itself declares reversibility
	// reports residual package state, so an older one gets manual recovery.
	info, err := installers.ProviderPluginInfo(ctx, provider)
	if ctx.Err() != nil {
		return Compensation{}, ctx.Err()
	}
	if err != nil || info.Catalog == nil || !info.Catalog.Reversible || !info.HasCommand(sdk.CommandIsInstalled) || !info.HasCommand(sdk.CommandUninstall) {
		return manual, nil //nolint:nilerr // without plugin info, the user gets the manual steps
	}

	var appName, scope string
	if step.App != nil {
		appName, scope = step.App.Name, step.App.InstallScope
		ctx = installers.WithItemScope(ctx, scope)
	}
	// Query exact prior state; no removal is permitted on an ambiguous query.
	result, err := installers.QueryPackageResult(ctx, provider, sdk.CommandIsInstalled, step.Request.Args[0])
	if ctx.Err() != nil {
		return Compensation{}, ctx.Err()
	}
	if err != nil {
		return manual, nil //nolint:nilerr // when the state is unclear, the user gets the manual steps
	}
	if result.Status == sdk.StatusInstalled {
		return Compensation{Kind: "noop"}, nil
	}
	// Residual state (for example, retained configuration) belongs to
	// the user. Do not authorize removal on an ambiguous or partial result.
	if result.Status != sdk.StatusNotInstalled || len(result.Data) > 0 {
		return manual, nil
	}
	return Compensation{Kind: "package-remove", AppName: appName, Scope: scope, Request: templates.ExecutionRequest{Plugin: step.Request.Plugin, Command: "uninstall", Args: append([]string(nil), step.Request.Args...)}}, nil
}

func (e PluginStepExecutor) Compensate(ctx context.Context, c Compensation) error {
	if c.Kind == "noop" {
		return nil
	}
	if c.Kind != "package-remove" {
		return fmt.Errorf("unsupported plugin compensation %q", c.Kind)
	}
	if e.PluginExecutor == nil {
		return fmt.Errorf("plugin executor is required")
	}
	var req sdk.Request
	var err error
	provider := ""
	if strings.HasPrefix(c.Request.Plugin, "package-manager-") {
		provider = strings.TrimPrefix(c.Request.Plugin, "package-manager-")
	}
	// Remove exactly the packages whose prior state was probed; apps with
	// structured provider fields never get an automatic compensation.
	providerConfig := map[string]any{"packages": c.Request.Args}
	if c.AppName != "" && provider != "" && installers.UsesStructuredProviderItemForExecutor(ctx, e.PluginExecutor, provider, providerConfig) {
		raw, buildErr := installers.BuildProviderItem(c.AppName, providerConfig)
		if buildErr != nil {
			return buildErr
		}
		req = sdk.NewRequest(c.Request.Command)
		req.Items = []json.RawMessage{raw}
		validReq, _, failed, valErr := installers.ValidateProviderRequest(ctx, e.PluginExecutor, c.Request.Plugin, req)
		if valErr != nil {
			return valErr
		}
		if len(failed) > 0 {
			for _, res := range failed {
				return errors.New(res.Error)
			}
		}
		req = validReq
	} else {
		req, err = sdk.RequestFromArgs(c.Request.Command, c.Request.Args)
		if err != nil {
			return err
		}
	}
	if req.Options.Scope == "" {
		req.Options.Scope = c.Scope
	}
	opts := PluginExecOptions{
		Env:        maps.Clone(c.Request.Env),
		WorkingDir: c.Request.WorkingDir,
	}
	if err := systemduser.Uninstall(ctx, c.AppName, func() error {
		_, err := e.PluginExecutor.RunPlugin(ctx, c.Request.Plugin, req, opts)
		return err
	}); err != nil {
		return err
	}
	if e.Repository != nil && c.AppName != "" {
		return inventory.Untrack(e.Repository, c.AppName, nil)
	}
	return nil
}

// Automatic cleanup gets a bounded independent context after cancellation.
func rollbackContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
}
