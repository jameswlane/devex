package tui

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// AppOutcome is what happened to one planned app during installation.
type AppOutcome string

const (
	OutcomeRestartNeeded         AppOutcome = "restart needed"
	OutcomeAdministratorRequired AppOutcome = "administrator rights needed"
	OutcomeInstalled             AppOutcome = "installed"
	OutcomeUpdated               AppOutcome = "updated"
	OutcomeSkipped               AppOutcome = "already installed"
	OutcomeFailed                AppOutcome = "failed"
	OutcomeCanceled              AppOutcome = "canceled"
	OutcomeNotRun                AppOutcome = "not run"
)

func (o AppOutcome) Installed() bool {
	return o == OutcomeInstalled || o == OutcomeRestartNeeded
}

// Status is the per-application value reported to machine-readable callers.
func (o AppOutcome) Status() string {
	switch o {
	case OutcomeRestartNeeded:
		return "restart_needed"
	case OutcomeAdministratorRequired:
		return "administrator_required"
	case OutcomeCanceled:
		return "cancelled"
	case OutcomeNotRun:
		return "not_run"
	case OutcomeSkipped:
		return "skipped"
	default:
		return string(o)
	}
}

func RestartMessage(name string) string {
	return fmt.Sprintf("restart needed %s: restart Windows to finish", name)
}

// ChangeFailure recognizes installer outcomes without cancelling the operation.
func ChangeFailure(err error) AppOutcome {
	switch {
	case errors.Is(err, installers.ErrInstallCancelled):
		return OutcomeCanceled
	case errors.Is(err, installers.ErrAdministratorRights):
		return OutcomeAdministratorRequired
	default:
		return OutcomeFailed
	}
}

func (o AppOutcome) FailureMessage(name string, err error) string {
	label := string(o)
	if o == OutcomeCanceled {
		label = o.Status()
	}
	return fmt.Sprintf("%s %s: %v", label, name, err)
}

func InstalledOutcome(app types.CrossPlatformApp) AppOutcome {
	if app.SelectedOption().IsVisualStudio() && installers.TakeRestartRequired(app.Name) {
		return OutcomeRestartNeeded
	}
	return OutcomeInstalled
}

// AppResult records one app's outcome and, for failures, the cause.
type AppResult struct {
	Name    string
	Outcome AppOutcome
	Err     error
}

// OutcomeRecorder collects per-app outcomes so the completion screen can list
// what was installed, skipped, failed or never run. The first outcome recorded
// for an app wins. A nil recorder ignores every call.
type OutcomeRecorder struct {
	mu      sync.Mutex
	order   []string
	results map[string]AppResult
}

// NewOutcomeRecorder returns an empty recorder.
func NewOutcomeRecorder() *OutcomeRecorder {
	return &OutcomeRecorder{results: map[string]AppResult{}}
}

// Record stores an app's outcome unless one was already recorded.
func (r *OutcomeRecorder) Record(name string, outcome AppOutcome, err error) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.results[name]; exists {
		return
	}
	r.order = append(r.order, name)
	r.results[name] = AppResult{Name: name, Outcome: outcome, Err: err}
}

// Results returns recorded outcomes in the order they were recorded.
func (r *OutcomeRecorder) Results() []AppResult {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	results := make([]AppResult, 0, len(r.order))
	for _, name := range r.order {
		results = append(results, r.results[name])
	}
	return results
}

type outcomeRecorderKey struct{}

// WithOutcomeRecorder makes installers started with ctx report to recorder.
func WithOutcomeRecorder(ctx context.Context, recorder *OutcomeRecorder) context.Context {
	return context.WithValue(ctx, outcomeRecorderKey{}, recorder)
}

func outcomeRecorder(ctx context.Context) *OutcomeRecorder {
	recorder, _ := ctx.Value(outcomeRecorderKey{}).(*OutcomeRecorder)
	return recorder
}

// installOutcome classifies an install attempt's result.
func installOutcome(ctx context.Context, err error) AppOutcome {
	switch {
	case err == nil:
		return OutcomeInstalled
	case runCanceled(ctx, err):
		return OutcomeCanceled
	default:
		return ChangeFailure(err)
	}
}

func runCanceled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// unstartedOutcome classifies an app that never reached its install step. Another
// app's cancelled installer does not cancel this one.
func unstartedOutcome(ctx context.Context, err error) AppOutcome {
	if err != nil && runCanceled(ctx, err) {
		return OutcomeCanceled
	}
	return OutcomeNotRun
}

// PreparationErrors excludes only the named apps from an installation.
// Their installed versions still satisfy other apps' dependencies.
type PreparationErrors []AppResult

func (failures PreparationErrors) Error() string {
	errs := make([]error, 0, len(failures))
	for _, failure := range failures {
		errs = append(errs, failure.Err)
	}
	if err := errors.Join(errs...); err != nil {
		return err.Error()
	}
	return "installation preparation failed"
}

func (failures PreparationErrors) Ready(apps []types.CrossPlatformApp) []types.CrossPlatformApp {
	refused := map[string]bool{}
	for _, failure := range failures {
		refused[failure.Name] = true
	}
	var ready []types.CrossPlatformApp
	for _, app := range apps {
		if !refused[app.Name] {
			ready = append(ready, app)
		}
	}
	return ready
}
