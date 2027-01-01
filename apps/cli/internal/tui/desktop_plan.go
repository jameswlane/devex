package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var desktopState = dockerdesktop.State
var waitForDesktop = dockerdesktop.Wait

// SetDesktopStateForTesting replaces the Docker check and returns a restore
// function.
func SetDesktopStateForTesting(state dockerdesktop.Status) func() {
	prev := desktopState
	desktopState = func(context.Context) dockerdesktop.Status { return state }
	return func() { desktopState = prev }
}

// dockerUsable leaves a denied macOS socket to the installers, which reach it
// through sudo.
func dockerUsable(state dockerdesktop.Status) bool {
	return state == dockerdesktop.Ready || (state == dockerdesktop.Denied && types.CatalogOS() == "darwin")
}

func desktopOS() bool { return types.CatalogOS() == "darwin" || types.CatalogOS() == "windows" }

// TrackDocker includes Desktop installations already skipped by the caller.
func (p *TerminalPlan) TrackDocker(ctx context.Context, apps []types.CrossPlatformApp) {
	if !desktopOS() {
		return
	}
	for _, app := range apps {
		opt := app.SelectedOption()
		if !opt.SystemRequirements.DockerDesktop || slices.Contains(p.Other, app.Name) || slices.Contains(p.Blocked, app.Name) {
			continue
		}
		if slices.ContainsFunc(p.Refused, func(r AppResult) bool { return r.Name == app.Name }) {
			continue
		}
		present := BinaryPresent(opt) || slices.Contains(p.Present, app.Name)
		preview := p.preview
		outcomes := outcomeRecorder(ctx)
		if outcomes == nil && !preview {
			outcomes = NewOutcomeRecorder()
		}
		p.desktopOutcomes = outcomes
		p.desktopReport = func(out io.Writer, result error) bool {
			if result != nil && !present && !desktopSucceeded(app.Name, outcomes) {
				return false
			}
			reportDesktop(ctx, out, present, preview)
			return true
		}
		return
	}
}

// RollbackPlan reports on Docker Desktop for a batch that runs as a whole.
func RollbackPlan(ctx context.Context, apps []types.CrossPlatformApp, preview bool) TerminalPlan {
	plan := TerminalPlan{Ready: apps, preview: preview}
	plan.TrackDocker(ctx, apps)
	return plan
}

// CheckRollbackDocker refuses containers that would fail, because their failure
// also rolls back the rest of the batch.
func CheckRollbackDocker(ctx context.Context, apps []types.CrossPlatformApp, preview bool) error {
	plan := TerminalPlan{Ready: apps, preview: preview}
	plan.holdContainers(ctx)
	if len(plan.Waiting) == 0 {
		return nil
	}
	return fmt.Errorf("cannot install the rollback batch until Docker is ready: %s. %s", strings.Join(plan.Waiting, ", "), plan.WaitReason)
}

// RefuseDesktop drops the next steps of a Docker Desktop that can't be
// installed on this computer yet.
func (p *TerminalPlan) RefuseDesktop() {
	p.desktopReport = nil
	if len(p.Waiting) > 0 {
		p.WaitReason = string(dockerdesktop.NotInstalled)
	}
}

// RecordInstalled lets plain installs distinguish a Desktop failure from
// another application's failure in the same batch.
func (p TerminalPlan) RecordInstalled(name string) {
	p.desktopOutcomes.Record(name, OutcomeInstalled, nil)
}

func desktopSucceeded(name string, outcomes *OutcomeRecorder) bool {
	return slices.ContainsFunc(outcomes.Results(), func(r AppResult) bool {
		return r.Name == name && (r.Outcome == OutcomeInstalled || r.Outcome == OutcomeSkipped || r.Outcome == OutcomeUpdated)
	})
}

func reportDesktop(ctx context.Context, out io.Writer, present, preview bool) {
	if ctx.Err() != nil {
		return
	}
	if preview && !present {
		fmt.Fprintf(out, "After installing Docker Desktop: %s Wait for 'docker info' to succeed.\n", dockerdesktop.FirstStart)
		return
	}
	state := desktopState(ctx)
	if state == dockerdesktop.Ready || ctx.Err() != nil {
		return
	}
	if state == dockerdesktop.NotInstalled {
		state = dockerdesktop.NewTerminal
	}
	fmt.Fprintf(out, "Docker is installed but not ready. %s\n", state)
}

func (p *TerminalPlan) holdContainers(ctx context.Context) {
	if !desktopOS() || !slices.ContainsFunc(p.Ready, func(app types.CrossPlatformApp) bool { return app.SelectedOption().Provider == "docker" }) {
		return
	}
	state := desktopState(ctx)
	if !p.preview && state == dockerdesktop.Starting {
		fmt.Fprintln(tuiErrWriter, "Waiting up to 90 seconds for the Docker engine to start...")
		state = waitForDesktop(ctx, state)
	}
	if dockerUsable(state) || ctx.Err() != nil {
		return
	}
	p.WaitReason = string(state)
	if state == dockerdesktop.NotInstalled && p.desktopReport != nil {
		p.WaitReason = "Wait for the engine to respond before starting containers."
	}
	p.deferContainers()
}

func (p *TerminalPlan) deferContainers() {
	deps := types.InRunDependencies(p.Ready)
	names := make([]string, 0, len(p.Ready))
	waiting := make(map[string]bool)
	for _, app := range p.Ready {
		names = append(names, app.Name)
		waiting[app.Name] = app.SelectedOption().Provider == "docker"
	}
	for _, name := range dependencyOrder(names, deps) {
		if waiting[name] || slices.ContainsFunc(deps[name], func(dep string) bool { return waiting[dep] }) {
			waiting[name] = true
			p.Waiting = append(p.Waiting, name)
		}
	}
	p.pinDeferredChannels(p.Ready, waiting)
	p.Ready = slices.DeleteFunc(slices.Clone(p.Ready), func(app types.CrossPlatformApp) bool { return waiting[app.Name] })
}
