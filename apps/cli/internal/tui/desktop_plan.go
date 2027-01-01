package tui

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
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
		preview, rollback := p.preview, p.rollback
		outcomes := outcomeRecorder(ctx)
		if outcomes == nil && !preview {
			outcomes = NewOutcomeRecorder()
		}
		p.desktopOutcomes = outcomes
		p.desktopReport = func(out io.Writer, result error) bool {
			installed := present || desktopSucceeded(app.Name, outcomes)
			// A rollback can leave a Desktop behind that it had just installed.
			if result != nil && !installed && (!rollback || !BinaryPresent(opt)) {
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
	plan := TerminalPlan{Ready: apps, preview: preview, rollback: true}
	plan.TrackDocker(ctx, apps)
	return plan
}

// CheckRollbackDocker refuses containers that would fail, because their failure
// also rolls back the rest of the batch.
func CheckRollbackDocker(ctx context.Context, apps []types.CrossPlatformApp, preview bool) error {
	plan := TerminalPlan{Ready: apps, preview: preview}
	plan.holdContainers(ctx, nil)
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

// previewPresent returns the apps that a run skips before it plans. A preview
// still has them in Ready, and they don't need the engine.
func (p *TerminalPlan) previewPresent(repo types.Repository) map[string]bool {
	if !p.preview || repo == nil {
		return nil
	}
	present := make(map[string]bool)
	for _, app := range p.Ready {
		channel := channels.InstalledChannelForApp(repo, app)
		switching := channel != "" && !strings.EqualFold(channel, app.SelectedChannel())
		present[app.Name] = !switching && BinaryPresent(app.SelectedOption())
	}
	return SkippableInstalledApps(repo, p.Ready, present)
}

func (p *TerminalPlan) holdContainers(ctx context.Context, repo types.Repository) {
	if !desktopOS() {
		return
	}
	present := p.previewPresent(repo)
	if !slices.ContainsFunc(p.Ready, func(app types.CrossPlatformApp) bool {
		return app.SelectedOption().Provider == "docker" && !present[app.Name]
	}) {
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
	p.deferContainers(present)
}

func (p *TerminalPlan) deferContainers(present map[string]bool) {
	deps := types.InRunDependencies(p.Ready)
	names := make([]string, 0, len(p.Ready))
	waiting := make(map[string]bool)
	for _, app := range p.Ready {
		names = append(names, app.Name)
		waiting[app.Name] = app.SelectedOption().Provider == "docker"
	}
	for _, name := range dependencyOrder(names, deps) {
		if present[name] {
			waiting[name] = false
			continue
		}
		if waiting[name] || slices.ContainsFunc(deps[name], func(dep string) bool { return waiting[dep] }) {
			waiting[name] = true
			p.Waiting = append(p.Waiting, name)
		}
	}
	p.pinDeferredChannels(p.Ready, waiting)
	p.Ready = slices.DeleteFunc(slices.Clone(p.Ready), func(app types.CrossPlatformApp) bool { return waiting[app.Name] })
}
