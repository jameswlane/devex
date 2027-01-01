package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// InstalledUpdate is the result of checking one otherwise skipped app.
type InstalledUpdate struct {
	Name      string
	Lines     []string
	Updated   bool
	Restart   bool
	needsSave bool
	Files     configfiles.Update `json:"-" yaml:"-"`
	Steps     []HookStep         `json:"-" yaml:"-"`
	Err       error
}

// Pending includes ownership handovers and finishing a previously interrupted save.
func (u InstalledUpdate) Pending() bool { return u.Updated || u.needsSave }

func (u InstalledUpdate) Status() string {
	if u.Outcome() == OutcomeCanceled {
		return "canceled " + u.Name
	}
	if u.Err != nil {
		return fmt.Sprintf("failed %s: %v", u.Name, u.Err)
	}
	if u.Restart {
		return RestartMessage(u.Name)
	}
	if u.Updated {
		return fmt.Sprintf("updated %s (already installed)", u.Name)
	}
	return fmt.Sprintf("skipped %s (already installed)", u.Name)
}

func (u InstalledUpdate) Outcome() AppOutcome {
	if errors.Is(u.Err, context.Canceled) || errors.Is(u.Err, context.DeadlineExceeded) {
		return OutcomeCanceled
	}
	if u.Err != nil {
		return OutcomeFailed
	}
	if u.Restart {
		return OutcomeRestartNeeded
	}
	if u.Updated {
		return OutcomeUpdated
	}
	return OutcomeSkipped
}

type installedChange struct {
	InstalledUpdate
	saved          types.CrossPlatformApp
	earlier        shellrc.Actions
	startupChanged bool
	unitsChanged   bool
	redact         func(string) string
}

func (c *installedChange) emit(line string) {
	c.Lines = append(c.Lines, c.redact(line))
}

// UpdateInstalled runs after the package work has settled. Add all new lines
// before removing any old ones, so ownership can move between apps without
// removing a shared line. A non-nil preview simulates the same operations.
func UpdateInstalled(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, preview *HookPreview) []InstalledUpdate {
	changes := make([]installedChange, len(apps))
	planned := map[string]shellrc.Actions{}
	dry := preview != nil
	if !dry {
		preview = &HookPreview{}
	}
	for _, app := range preview.installing {
		planned[normalizeLookup(app.Name)] = AppShellActions(app)
	}
	for i, app := range apps {
		c := &changes[i]
		c.Name = app.Name
		c.Err = ctx.Err()
		if c.Err == nil {
			added := preview
			if !dry {
				// A real run reads the lines from the file. Those of an app
				// that failed must not count as added.
				added = &HookPreview{}
			}
			c.Err = c.prepare(ctx, repo, settings, app, added, dry)
		}
		if c.Err == nil && c.startupChanged {
			planned[normalizeLookup(app.Name)] = AppShellActions(c.saved)
			preview.updated = append(preview.updated, c.saved)
		}
	}
	resolve := func(name string) (shellrc.Actions, error) {
		if lines, ok := planned[normalizeLookup(name)]; ok {
			return lines, nil
		}
		other, err := ResolveUninstallApp(repo, settings, name)
		if err != nil {
			return shellrc.Actions{}, err
		}
		return configShellActions(other), nil
	}
	results := make([]InstalledUpdate, len(apps))
	for i := range changes {
		c := &changes[i]
		if c.Err == nil {
			c.Err = ctx.Err()
		}
		if c.Err == nil && (c.Updated || c.needsSave) {
			c.Err = c.finish(ctx, repo, resolve, preview, dry)
		}
		results[i] = c.InstalledUpdate
		if !dry && apps[i].SelectedOption().IsVisualStudio() {
			results[i].Restart = installers.TakeRestartRequired(c.Name)
		}
	}
	return results
}

// CheckInstalledDefinition explains why a tracked app cannot be updated on its own.
func CheckInstalledDefinition(repo types.Repository, app types.CrossPlatformApp) error {
	_, _, err := readInstalledDefinition(repo, app)
	return err
}

func installedDefinition(repo types.Repository, app types.CrossPlatformApp) (types.CrossPlatformApp, error) {
	saved, skip, err := readInstalledDefinition(repo, app)
	if skip {
		return saved, nil
	}
	return saved, err
}

// The second result tells install to skip an ineligible app. Config apply reports the error.
func readInstalledDefinition(repo types.Repository, app types.CrossPlatformApp) (types.CrossPlatformApp, bool, error) {
	var saved types.CrossPlatformApp
	if repo == nil {
		return saved, true, errors.New("datastore unavailable")
	}
	tracked, err := repo.GetApp(app.Name)
	if err != nil && !strings.Contains(err.Error(), notFoundSubstr) {
		return saved, false, err
	}
	if tracked == nil {
		return saved, true, errors.New("not installed by DevEx")
	}
	lifecycle, err := repo.Get(lifecycleKey(app.Name))
	if err != nil && !strings.Contains(err.Error(), notFoundSubstr) {
		return saved, false, err
	}
	if lifecycle != lifecycleComplete {
		return saved, true, errors.New("last install did not finish")
	}
	if err := channels.CheckRefusedChannelSwitch(repo, app); err != nil {
		return saved, true, err
	}
	return savedForChannel(repo, app)
}

func savedForChannel(repo types.Repository, app types.CrossPlatformApp) (types.CrossPlatformApp, bool, error) {
	var saved types.CrossPlatformApp
	data, err := repo.Get(installedDefPrefix + normalizeLookup(app.Name))
	if err != nil && !strings.Contains(err.Error(), notFoundSubstr) {
		return saved, false, err
	}
	if data == "" {
		return saved, true, errors.New("no saved definition")
	}
	if err := json.Unmarshal([]byte(data), &saved); err != nil {
		return types.CrossPlatformApp{}, false, fmt.Errorf("read installed definition: %w", err)
	}
	if !strings.EqualFold(saved.Name, app.Name) || !saved.IsSupported() || !strings.EqualFold(saved.SelectedChannel(), app.SelectedChannel()) {
		return types.CrossPlatformApp{}, true, errors.New("saved definition does not match the installed channel or platform")
	}
	return saved, false, nil
}

func (c *installedChange) prepare(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.CrossPlatformApp, preview *HookPreview, dry bool) error {
	if err := checkUpdatePolicy(ctx, settings.HomeDir, app, dry); err != nil {
		return c.refuse(ctx, repo, settings, app, err)
	}
	return c.compare(ctx, repo, settings, app, preview, dry)
}

// UpdateRedactor covers values in both the old and the new configuration.
func UpdateRedactor(settings config.CrossPlatformSettings, saved, app types.CrossPlatformApp) func(string) string {
	return state.AuditRedactor(struct {
		Apps    []types.CrossPlatformApp
		Plugins map[string]map[string]any
	}{[]types.CrossPlatformApp{saved, app}, settings.Plugins})
}

// compare applies the changes of app, or only lists them in a dry run.
func (c *installedChange) compare(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.CrossPlatformApp, preview *HookPreview, dry bool) error {
	saved, err := installedDefinition(repo, app)
	if err != nil || saved.Name == "" {
		return err
	}
	c.redact = UpdateRedactor(settings, saved, app)
	old, next := saved.SelectedOption(), app.SelectedOption()
	files := configfiles.Update{Previous: old.ConfigFiles}
	result := configfiles.ApplyWithOptions(ctx, app.Name, next.ConfigFiles, dry, c.emit, configfiles.Options{Update: &files, Protected: dotfiles.ProtectedDirs(settings.HomeDir)})
	c.Files = files
	if err := errors.Join(result.Changed, files.Err, ctx.Err()); err != nil {
		return err
	}
	// As in an install, its files are all there is to such an app.
	if next.Provider == types.InstallMethodConfig && len(result.Warnings) > 0 {
		return errors.New(c.redact("apply configuration files: " + strings.Join(result.Warnings, "; ")))
	}
	c.earlier = AppShellActions(saved)
	c.Updated = files.Changed
	c.needsSave = files.Recovered
	if !reflect.DeepEqual(c.earlier, AppShellActions(app)) {
		if err := c.changeStartup(ctx, app, next.Hooks, preview, dry); err != nil {
			return err
		}
	}
	if err := c.changeUnits(ctx, old.Hooks, next.Hooks, preview, dry); err != nil {
		return err
	}
	if c.Updated || c.needsSave {
		c.saved = updatedDefinition(saved, next.Hooks, files.Mappings(next.ConfigFiles), c.startupChanged || c.unitsChanged)
	}
	return nil
}

// changeUnits brings the declared systemd user units up to date. finish retires
// those that only the saved definition has.
func (c *installedChange) changeUnits(ctx context.Context, old, next types.Hooks, preview *HookPreview, dry bool) error {
	for i, hooks := range [][]types.InstallCommand{next.PreInstall, next.PostInstall} {
		stage := []string{"pre_install", postInstallStage}[i]
		for _, hook := range hooks {
			// The dry run comes first in a real run too: it fails before the
			// first change, and its lines are in the form of the preview.
			if err := c.describeStage(stage, preview.unitSteps(ctx, c.Name, hook)); err != nil {
				return err
			}
			if dry || hook.SystemdUser == nil {
				continue
			}
			if _, err := utils.ApplySystemdUnit(ctx, c.Name, *hook.SystemdUser, systemduser.Options{}); err != nil {
				return err
			}
		}
	}
	units := func(hooks types.Hooks) []types.SystemdUserUnit {
		var units []types.SystemdUserUnit
		for _, hook := range slices.Concat(hooks.PreInstall, hooks.PostInstall) {
			if hook.SystemdUser != nil {
				units = append(units, *hook.SystemdUser)
			}
		}
		return units
	}
	c.unitsChanged = !reflect.DeepEqual(units(old), units(next))
	c.needsSave = c.needsSave || c.unitsChanged
	return nil
}

func (c *installedChange) changeStartup(ctx context.Context, app types.CrossPlatformApp, hooks types.Hooks, preview *HookPreview, dry bool) error {
	drops, err := c.earlier.DropsEntries(AppShellActions(app))
	if err != nil {
		return err
	}
	c.startupChanged = drops
	if err := c.addStage(ctx, preview, hooks.PreInstall, "pre_install", dry); err != nil {
		return err
	}
	if err := c.addStage(ctx, preview, hooks.PostInstall, postInstallStage, dry); err != nil {
		return err
	}
	c.needsSave = c.needsSave || c.startupChanged
	if c.startupChanged && !dry {
		return shellrc.Register(app.Name, c.earlier)
	}
	return nil
}

// refuse fails an update that the policy denies. An application that has nothing
// to change is skipped as before, whatever the policy says about it.
func (c *installedChange) refuse(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, app types.CrossPlatformApp, cause error) error {
	probe := installedChange{InstalledUpdate: InstalledUpdate{Name: app.Name}}
	if err := probe.compare(ctx, repo, settings, app, &HookPreview{}, true); err != nil {
		return err
	}
	if probe.Updated || probe.needsSave {
		return cause
	}
	c.Lines, c.Files = probe.Lines, probe.Files
	return nil
}

func (c *installedChange) addStage(ctx context.Context, preview *HookPreview, hooks []types.InstallCommand, stage string, dry bool) error {
	for _, hook := range hooks {
		addition, err := shellrc.NewHook(hook, c.earlier)
		if err != nil {
			return err
		}
		steps := preview.shellActions(ctx, addition)
		// A blocked edition must not stop the other edition's update.
		blocked := c.describeStage(stage, steps)
		if !dry && slices.ContainsFunc(steps, func(step HookStep) bool { return !step.Unchanged && step.Error == "" }) {
			if err := utils.ApplyShellActions(ctx, c.Name, addition); err != nil {
				return err
			}
		}
		if blocked != nil {
			return blocked
		}
		if len(steps) > 0 {
			c.startupChanged = true
		}
	}
	return nil
}

func (c *installedChange) describeStage(stage string, steps []HookStep) error {
	var failures []error
	for _, step := range steps {
		step.Stage = stage
		c.Steps = append(c.Steps, step)
		if step.Unchanged {
			continue
		}
		if step.Error != "" {
			failures = append(failures, errors.New(c.redact(step.Error)))
		} else {
			c.Updated = true
		}
		for _, line := range step.Lines() {
			c.emit(line)
		}
	}
	return errors.Join(failures...)
}

func (c *installedChange) finish(ctx context.Context, repo types.Repository, resolve func(string) (shellrc.Actions, error), preview *HookPreview, dry bool) error {
	if c.startupChanged && !c.earlier.Empty() {
		if err := c.removeOld(ctx, repo, resolve, preview, dry); err != nil {
			return err
		}
	}
	if c.unitsChanged {
		steps, err := retireOldUnits(ctx, c.saved, preview, dry)
		c.Steps = append(c.Steps, steps...)
		for _, step := range steps {
			c.Updated = true
			c.emit(step.unitStep().Line(dry))
		}
		if err != nil {
			return err
		}
	}
	if dry {
		return nil
	}
	data, err := json.Marshal(c.saved)
	if err != nil {
		return err
	}
	key := installedDefPrefix + normalizeLookup(c.Name)
	current, err := repo.Get(key)
	if err != nil || current == string(data) {
		return err
	}
	return repo.Set(key, string(data))
}

func (c *installedChange) removeOld(ctx context.Context, repo types.Repository, resolve func(string) (shellrc.Actions, error), preview *HookPreview, dry bool) error {
	owned, err := shellrc.RecordedForPreview(c.Name, c.earlier)
	if err != nil {
		return err
	}
	emit := c.emit
	if dry {
		// Removals are deduplicated below. Take alone knows which lines
		// are kept because another application's definition is unavailable.
		emit = func(line string) {
			if strings.HasPrefix(line, "  Keep in ") {
				c.emit(line)
			}
		}
	}
	keep := AppShellActions(c.saved)
	for _, app := range preview.installing {
		keep.Add(AppShellActions(app))
	}
	removed, err := shellrc.Take(ctx, repo, shellrc.TakeOptions{Name: c.Name, Remove: owned, Keep: keep, Resolve: resolve, DryRun: dry, Emit: emit})
	if err != nil {
		return err
	}
	if dry {
		steps := collectPreviewSteps(removed, nil, preview.RemovedKeys(), c.redact, c.emit)
		c.Steps = append(c.Steps, steps...)
		c.Updated = c.Updated || len(steps) > 0
		preview.Remove(removed)
	} else {
		c.Updated = c.Updated || len(removed) > 0
	}
	return nil
}

// Preserve the location of the installed option's overrides, even when the
// new catalog moves the declarations between the app and the option.
func updatedDefinition(saved types.CrossPlatformApp, next types.Hooks, files []types.ConfigFile, startup bool) types.CrossPlatformApp {
	selected := saved.SelectedOption()
	index := slices.IndexFunc(saved.Install, func(opt types.InstallOption) bool { return reflect.DeepEqual(saved.ResolvedOption(opt), selected) })
	opt := &saved.Install[index]
	if len(opt.ConfigFiles) > 0 {
		opt.ConfigFiles = files
	}
	if len(opt.ConfigFiles) == 0 {
		saved.ConfigFiles = files
	}
	if startup {
		hooks := &opt.Hooks
		if hooks.IsEmpty() {
			hooks = &saved.Hooks
		}
		hooks.PreInstall = mergeStartup(hooks.PreInstall, next.PreInstall)
		hooks.PostInstall = mergeStartup(hooks.PostInstall, next.PostInstall)
		if hooks.IsEmpty() {
			// Removing an override must not revive previously shadowed lines.
			saved.Hooks = types.Hooks{}
		}
	}
	return saved
}

func mergeStartup(old, next []types.InstallCommand) []types.InstallCommand {
	var merged []types.InstallCommand
	for _, hook := range old {
		hook.ShellInit, hook.Path, hook.Alias, hook.SystemdUser = nil, nil, nil, nil
		if hook.Shell != "" || hook.Copy != nil || hook.Sleep != 0 {
			merged = append(merged, hook)
		}
	}
	for _, hook := range next {
		if hook.HasShellActions() || hook.SystemdUser != nil {
			merged = append(merged, types.InstallCommand{ShellInit: hook.ShellInit, Path: hook.Path, Alias: hook.Alias, SystemdUser: hook.SystemdUser})
		}
	}
	return merged
}

// InstalledSubset preserves plan order, even when package checks ran in parallel.
func InstalledSubset(apps []types.CrossPlatformApp, installed map[string]bool) []types.CrossPlatformApp {
	return slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool { return !installed[app.Name] })
}

// UnchangedInstall avoids opening a run journal and writing audit records
// when every application is installed and there is no declarative work.
func UnchangedInstall(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, tracked func(context.Context, types.CrossPlatformApp) (bool, error)) []InstalledUpdate {
	if len(apps) == 0 || state.IsResuming(ctx) || ctx.Err() != nil {
		return nil
	}
	for _, app := range apps {
		if !CanUpdateInstalled(repo, app) {
			return nil
		}
	}
	if allowed, err := policyBatchable(ctx, apps, settings.HomeDir); err != nil || len(allowed) != len(apps) {
		return nil
	}
	results := UpdateInstalled(ctx, repo, settings, apps, &HookPreview{})
	for _, u := range results {
		if u.Updated || u.needsSave || u.Err != nil {
			return nil
		}
	}
	if allPresent(ctx, repo, apps, tracked) {
		for i, app := range apps {
			if app.SelectedOption().IsVisualStudio() {
				results[i].Restart = installers.TakeRestartRequired(app.Name)
			}
		}
		return results
	}
	return nil
}

func allPresent(ctx context.Context, repo types.Repository, apps []types.CrossPlatformApp, tracked func(context.Context, types.CrossPlatformApp) (bool, error)) bool {
	var check []types.CrossPlatformApp
	for _, app := range apps {
		opt := app.SelectedOption()
		if installers.IsLinuxDockerOption(opt) {
			if ready, known := installers.DockerReady(ctx); !known || !ready {
				return false
			}
		} else if !BinaryPresent(opt) {
			check = append(check, app)
		}
	}
	return len(check) == 0 || len(PreviewInstalledApps(ctx, repo, check, nil, tracked)) == len(check)
}

// PreviewInstalledChanges groups the messages under the corresponding app.
func PreviewInstalledChanges(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, installed map[string]bool, hooks *HookPreview) map[string][]string {
	lines := map[string][]string{}
	for _, update := range UpdateInstalled(ctx, repo, settings, InstalledSubset(apps, installed), hooks) {
		if update.Err != nil {
			update.Lines = append(update.Lines, update.Status())
		}
		lines[update.Name] = update.Lines
	}
	return lines
}

func CanUpdateInstalled(repo types.Repository, app types.CrossPlatformApp) bool {
	saved, err := installedDefinition(repo, app)
	return err == nil && saved.Name != ""
}

func checkUpdatePolicy(ctx context.Context, home string, app types.CrossPlatformApp, dry bool) error {
	policy, err := security.LoadOrgPolicy(home)
	if err != nil {
		return err
	}
	if !dry { // A preview is what gets approved.
		if err := policy.CheckApproval(ctx); err != nil {
			return err
		}
	}
	return policy.CheckApp(ctx, app)
}
