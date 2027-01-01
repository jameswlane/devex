package agentapi

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	editedSuffix  = " was edited"
	ConfigMissing = "config_missing"
	configEdited  = "config_edited"
	configChanged = "config_changed"
	configUnknown = "config_unknown"
)

type driftReport struct {
	name     string
	redact   func(string) string
	findings []status.ConfigDrift
}

// ConfigDrift compares the same batch as config apply, independently of any
// package checks. Its settings already include the applications list.
func ConfigDrift(ctx context.Context, settings config.CrossPlatformSettings, reader StatusReader, requested []types.AppConfig) map[string][]status.ConfigDrift {
	repo, ok := reader.(types.Repository)
	if !ok || len(requested) == 0 {
		return nil
	}
	selection, err := SelectConfig(repo, settings, nil)
	if err != nil {
		return nil
	}
	wanted := map[string]bool{}
	for _, app := range requested {
		wanted[app.Name] = true
	}
	apps, saved := selection.driftApps(repo, wanted)
	results := selection.unavailableDrift(wanted)
	owners := map[string]string{}
	updates := tui.UpdateInstalled(ctx, repo, settings, apps, &tui.HookPreview{})
	for i, u := range updates {
		report := driftReport{name: u.Name, redact: tui.UpdateRedactor(settings, saved[u.Name], apps[i])}
		report.preview(u)
		report.copies(repo, u, owners)
		report.startup(ctx)
		results[u.Name] = report.findings
	}
	return results
}

func (selection ConfigSelection) driftApps(repo types.Repository, wanted map[string]bool) ([]types.CrossPlatformApp, map[string]types.CrossPlatformApp) {
	var apps []types.CrossPlatformApp
	saved := map[string]types.CrossPlatformApp{}
	for _, app := range selection.Apps {
		if !wanted[app.Name] {
			continue
		}
		old, _ := inventory.RecordedDefinition(repo, app.Name)
		if hasConfiguration(old) || hasConfiguration(app) {
			apps = append(apps, app)
			saved[app.Name] = old
		}
	}
	return apps, saved
}

func (selection ConfigSelection) unavailableDrift(wanted map[string]bool) map[string][]status.ConfigDrift {
	results := map[string][]status.ConfigDrift{}
	for name, app := range selection.unavailable {
		if wanted[name] && app.Name != "" && hasConfiguration(app) {
			report := driftReport{name: name, redact: state.AuditRedactor(app)}
			report.add(configUnknown, "", selection.Skipped[name].Error())
			results[name] = report.findings
		}
	}
	return results
}

func hasConfiguration(app types.CrossPlatformApp) bool {
	opt := app.SelectedOption()
	if len(opt.ConfigFiles) > 0 {
		return true
	}
	for _, hooks := range [][]types.InstallCommand{opt.Hooks.PreInstall, opt.Hooks.PostInstall} {
		for _, hook := range hooks {
			if hook.HasShellActions() || hook.SystemdUser != nil {
				return true
			}
		}
	}
	return false
}

func (r *driftReport) add(kind, path, detail string) {
	if kind == configChanged {
		detail += ". Run devex config apply " + tui.InstallArg(r.name)
	}
	finding := status.ConfigDrift{Kind: kind, Path: r.redact(path), Detail: r.redact(detail)}
	if !slices.Contains(r.findings, finding) {
		r.findings = append(r.findings, finding)
	}
}

func (r *driftReport) preview(u tui.InstalledUpdate) {
	for _, problem := range u.Files.Problems {
		r.add(configUnknown, problem.Destination, problem.Detail)
	}
	if u.Err != nil {
		if len(u.Files.Problems) == 0 {
			r.add(configUnknown, "", u.Err.Error())
		}
		return
	}
	for _, file := range u.Files.Copies {
		r.add(configChanged, file.Destination, "Configuration would update "+file.Destination)
	}
	for _, step := range u.Steps {
		r.step(step)
	}
	if u.Pending() && len(r.findings) == 0 && !u.Files.Recovered {
		r.add(configChanged, "", "Recorded configuration would change")
	}
}

func (r *driftReport) step(step tui.HookStep) {
	path := step.File
	if path == "" {
		path = step.Unit
	}
	if step.Operation == systemduser.OpKeep {
		r.add(configEdited, path, "Unit file "+path+editedSuffix)
	} else if !step.Unchanged && path != "" {
		r.add(configChanged, path, strings.TrimSpace(strings.Join(step.Lines(), " ")))
	}
}

func (r *driftReport) copies(repo types.Repository, u tui.InstalledUpdate, owners map[string]string) {
	record, err := configfiles.ReadResult(r.name)
	if err != nil {
		if len(u.Files.Problems) == 0 {
			r.add(configUnknown, "", err.Error())
		}
		return
	}
	for _, file := range record.Files {
		path := file.Destination
		if slices.Contains(u.Files.Matches, path) {
			continue
		}
		current, err := configfiles.CopyState(file)
		switch {
		case err != nil:
			r.add(configUnknown, path, fmt.Sprintf("Cannot compare %s: %v", path, err))
		case current == "missing":
			r.add(ConfigMissing, path, "Configuration file "+path+" is missing")
		case current == "modified":
			owner, ok := owners[path]
			if !ok {
				owner = copyOwner(repo, path)
				owners[path] = owner
			}
			detail := "Configuration file " + path + editedSuffix
			if owner != "" && owner != r.name {
				detail = path + " contains the copy installed by " + owner
			}
			r.add(configEdited, path, detail)
		}
	}
}

func copyOwner(repo types.Repository, path string) string {
	tracked, err := repo.ListApps()
	if err != nil {
		return ""
	}
	for _, app := range tracked {
		record, err := configfiles.ReadResult(app.Name)
		if err != nil {
			continue
		}
		for _, file := range record.Files {
			if file.Destination == path {
				if current, err := configfiles.CopyState(file); err == nil && current == "unchanged" {
					return app.Name
				}
			}
		}
	}
	return ""
}

func (r *driftReport) startup(ctx context.Context) {
	actions, err := shellrc.Current(r.name)
	if err == nil {
		err = actions.Inspect(ctx, func(path, line string, edited bool, err error) {
			switch {
			case err != nil:
				r.add(configUnknown, path, err.Error())
			case edited:
				r.add(configEdited, path, "An alias in "+path+editedSuffix)
			default:
				r.add(ConfigMissing, path, "Missing startup line in "+path+": "+line)
			}
		})
	}
	if err != nil {
		r.add(configUnknown, "", err.Error())
	}
}
