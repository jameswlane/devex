package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const (
	installedDefPrefix = "installed-app-definition:"
	notFoundSubstr     = "not found"
	unknownManager     = "unknown"
	postInstallStage   = "post_install"
	shellRemoveAction  = "shell_remove"
	channelGoneFmt     = "cannot uninstall %s: recorded channel %q is no longer offered in the catalog and no matching saved definition is available; remove it manually and run 'devex uninstall --forget %q' to clear the record"
)

// AppShellActions returns the shell_init lines and PATH directories app declares.
func AppShellActions(app types.CrossPlatformApp) shellrc.Actions {
	cfg := app.ToLegacyAppConfig()
	return shellrc.Declared(slices.Concat(cfg.PreInstall, cfg.PostInstall))
}

func configShellActions(cfg types.AppConfig) shellrc.Actions {
	return shellrc.Declared(slices.Concat(cfg.PreInstall, cfg.PostInstall))
}

// RemoveOldStartupLines removes startup lines that the installed apps' earlier
// installs added and their saved definitions no longer declare. Run it once
// after all installs in a run have settled; lines declared by any tracked app
// stay and are handed over to it. It does the same with systemd user units.
func RemoveOldStartupLines(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, emit func(string)) error {
	if len(apps) == 0 {
		return nil
	}
	ctx = context.WithoutCancel(ctx)
	redact := state.AuditRedactor(struct {
		Apps    []types.CrossPlatformApp
		Plugins map[string]map[string]any
	}{apps, settings.Plugins})
	seen := map[string]bool{}
	dedupEmit := func(line string) {
		if emit == nil || seen[line] {
			return
		}
		seen[line] = true
		emit(line)
	}
	resolve := func(other string) (shellrc.Actions, error) {
		resolved, err := ResolveUninstallApp(repo, settings, other)
		if err != nil {
			return shellrc.Actions{}, err
		}
		return configShellActions(resolved), nil
	}
	var failures []error
	for _, app := range apps {
		steps, err := retireOldUnits(ctx, app, &HookPreview{}, false)
		for _, step := range steps {
			dedupEmit(redact(step.unitStep().Line(false)))
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
		}
		recorded, err := shellrc.Current(app.Name)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
			continue
		}
		if recorded.Empty() {
			continue
		}
		if _, err := shellrc.Take(ctx, repo, shellrc.TakeOptions{
			Name:    app.Name,
			Remove:  recorded,
			Keep:    AppShellActions(app),
			Resolve: resolve,
			Redact:  redact,
			Emit:    dedupEmit,
		}); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", app.Name, err))
		}
	}
	return errors.Join(failures...)
}

// PreviewOldStartupLines previews the old startup lines that installing apps
// would remove once every app in apps is registered. Each removed line is
// emitted and returned at most once, attributed to the app whose record holds
// it, skipping lines already listed in the preview. Errors are returned as
// warnings rather than failing the preview.
func PreviewOldStartupLines(ctx context.Context, repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp, preview *HookPreview, emit func(string)) (map[string][]HookStep, []string) {
	if len(apps) == 0 {
		return nil, nil
	}
	if preview == nil {
		preview = &HookPreview{}
	}
	keepAll, unknown, err := previewKeepSet(repo, settings, slices.Concat(apps, preview.updated))
	if err != nil {
		return nil, []string{fmt.Sprintf("Warning: old startup lines could not be previewed: %v", err)}
	}
	seen := preview.RemovedKeys()
	redact := state.AuditRedactor(struct {
		Apps    []types.CrossPlatformApp
		Plugins map[string]map[string]any
	}{apps, settings.Plugins})
	byApp := map[string][]HookStep{}
	var warnings []string
	for _, app := range apps {
		units, err := retireOldUnits(ctx, app, preview, true)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Warning: old systemd user units of %s could not be previewed: %v", app.Name, err))
		}
		for _, step := range units {
			step.Stage, step.Scope = postInstallStage, string(sdk.ScopeUser)
			byApp[app.Name] = append(byApp[app.Name], step)
			if emit != nil {
				emit(redact(step.Lines()[0]))
			}
		}
		recorded, err := shellrc.RecordedForPreview(app.Name, savedDeclaredShellLines(repo, app.Name))
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("Warning: old startup lines of %s could not be previewed: %v", app.Name, err))
			continue
		}
		if recorded.Empty() {
			continue
		}
		removed, err := shellrc.RemoveActions(ctx, recorded, keepAll, true)
		if err != nil {
			// One damaged startup file doesn't stop the run from changing the others.
			warnings = append(warnings, fmt.Sprintf("Warning: old startup lines of %s could not be previewed: %v", app.Name, err))
		}
		steps := collectPreviewSteps(removed, unknown, seen, redact, emit)
		if len(steps) > 0 {
			byApp[app.Name] = append(byApp[app.Name], steps...)
		}
	}
	return byApp, warnings
}

func previewKeepSet(repo types.Repository, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp) (shellrc.Actions, []string, error) {
	var keep shellrc.Actions
	planned := make(map[string]bool, len(apps))
	for _, app := range apps {
		planned[normalizeLookup(app.Name)] = true
		keep.Add(AppShellActions(app))
	}
	if repo == nil {
		return keep, nil, nil
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return shellrc.Actions{}, nil, fmt.Errorf("cannot check which applications share its shell startup lines: %w", err)
	}
	var unknown []string
	for _, other := range tracked {
		if planned[normalizeLookup(other.Name)] {
			continue
		}
		resolved, err := ResolveUninstallApp(repo, settings, other.Name)
		if err != nil {
			unknown = append(unknown, other.Name)
			continue
		}
		keep.Add(configShellActions(resolved))
	}
	slices.Sort(unknown)
	return keep, unknown, nil
}

func collectPreviewSteps(removed []shellrc.Removed, unknown []string, seen map[string]bool, redact func(string) string, emit func(string)) []HookStep {
	var steps []HookStep
	for _, file := range removed {
		path := redact(file.Path)
		for _, entry := range file.Entries {
			key := lineKey(file.Path, entry)
			if seen[key] {
				continue
			}
			seen[key] = true
			line := redact(entry)
			if len(unknown) > 0 {
				if emit != nil {
					emit(fmt.Sprintf("  Keep in %s, because the definition of %s is unavailable and it may need this line: %s", path, strings.Join(unknown, ", "), line))
				}
				continue
			}
			if emit != nil {
				emit(fmt.Sprintf("  Would remove from %s: %s", path, line))
			}
			steps = append(steps, HookStep{
				Stage:  postInstallStage,
				Action: shellRemoveAction,
				Scope:  string(sdk.ScopeUser),
				Line:   line,
				File:   path,
			})
		}
	}
	return steps
}

// ResolveUninstallApp resolves the installed or catalog definition of name for
// uninstall and startup-line ownership checks.
func ResolveUninstallApp(repo types.Repository, settings config.CrossPlatformSettings, name string) (types.AppConfig, error) {
	receipt, hasReceipt := inventory.ReadReceipt(repo, name)
	if cfg, ok, err := savedUninstallDef(repo, name, &receipt, &hasReceipt); err != nil || ok {
		return cfg, err
	}
	installedApp, err := repo.GetApp(name)
	if err != nil && !strings.Contains(err.Error(), notFoundSubstr) {
		return types.AppConfig{}, fmt.Errorf("failed to read installation record for %s: %w", name, err)
	}
	if installedApp != nil && !hasReceipt {
		receipt, hasReceipt = inventory.ReadReceipt(repo, installedApp.Name)
	}
	if installedApp != nil && installedApp.InstallMethod != "" && (!hasReceipt || AppConfigMatchesReceipt(*installedApp, receipt)) {
		return *installedApp, nil
	}
	if cfg, ok, err := catalogUninstallDef(repo, settings, name, receipt, hasReceipt); err != nil || ok {
		return cfg, err
	}
	if installedApp != nil {
		return types.AppConfig{}, fmt.Errorf("application %q is tracked but its installed definition is unavailable", name)
	}
	return types.AppConfig{}, fmt.Errorf("application %q is not tracked by DevEx and was not found in configuration", name)
}

func savedUninstallDef(repo types.Repository, name string, receipt *inventory.Receipt, hasReceipt *bool) (types.AppConfig, bool, error) {
	data, err := repo.Get(installedDefPrefix + normalizeLookup(name))
	if err != nil && !strings.Contains(err.Error(), notFoundSubstr) {
		return types.AppConfig{}, false, fmt.Errorf("failed to read installed definition for %s: %w", name, err)
	}
	if err != nil || data == "" {
		return types.AppConfig{}, false, nil //nolint:nilerr // only "not found" gets here
	}
	var def types.CrossPlatformApp
	if err := json.Unmarshal([]byte(data), &def); err != nil {
		return types.AppConfig{}, false, fmt.Errorf("invalid installed definition for %s: %w", name, err)
	}
	if def.Name == "" {
		return types.AppConfig{}, false, fmt.Errorf("invalid installed definition for %s: application name is empty", name)
	}
	if len(def.Install) == 0 {
		return types.AppConfig{}, false, nil
	}
	if !*hasReceipt {
		*receipt, *hasReceipt = inventory.ReadReceipt(repo, def.Name)
	}
	if !*hasReceipt {
		return def.ToLegacyAppConfig(), true, nil
	}
	if matched, ok := MatchAppToReceipt(def, *receipt); ok {
		return matched.ToLegacyAppConfig(), true, nil
	}
	return types.AppConfig{}, false, nil
}

func catalogUninstallDef(repo types.Repository, settings config.CrossPlatformSettings, name string, receipt inventory.Receipt, hasReceipt bool) (types.AppConfig, bool, error) {
	if entry, ok := CatalogEntry(settings, name); ok {
		entryReceipt, hasEntryReceipt := receipt, hasReceipt
		if !hasEntryReceipt {
			entryReceipt, hasEntryReceipt = inventory.ReadReceipt(repo, entry.Name)
		}
		if hasEntryReceipt {
			if label := receiptChannelLabel(entryReceipt, entry); label != "" {
				switched, _, err := channels.Resolve(entry, channels.Preferences{}, label)
				if err != nil {
					return types.AppConfig{}, false, fmt.Errorf(channelGoneFmt, entry.Name, label, entry.Name)
				}
				return switched.ToLegacyAppConfig(), true, nil
			}
		}
		if chosen, _, err := channels.Resolve(entry, channels.PreferencesFromViper(), ""); err == nil {
			return chosen.ToLegacyAppConfig(), true, nil
		}
		return entry.ToLegacyAppConfig(), true, nil
	}
	if hasReceipt {
		recLabel := strings.TrimSpace(receipt.Channel)
		if recLabel == "" && receipt.Manager != "" && receipt.Manager != unknownManager {
			recLabel = strings.TrimSpace(receipt.Manager)
		}
		if recLabel != "" {
			return types.AppConfig{}, false, fmt.Errorf(channelGoneFmt, name, recLabel, name)
		}
	}
	if catalogApp, err := settings.GetApplicationByName(name); err == nil && catalogApp != nil {
		return *catalogApp, true, nil
	}
	return types.AppConfig{}, false, nil
}

func receiptChannelLabel(receipt inventory.Receipt, entry types.CrossPlatformApp) string {
	label := channels.InferRecordedChannel(receipt, entry)
	if label == "" && receipt.Manager != "" && receipt.Manager != unknownManager {
		label = strings.TrimSpace(receipt.Manager)
	}
	return label
}

// CatalogEntry returns the application with this name, or else the one that
// installs a package with it.
func CatalogEntry(settings config.CrossPlatformSettings, name string) (types.CrossPlatformApp, bool) {
	normalized := normalizeLookup(name)
	apps := settings.GetAllApps()
	for _, entry := range apps {
		if normalizeLookup(entry.Name) == normalized {
			return entry, true
		}
	}
	for _, entry := range apps {
		if normalizeLookup(entry.SelectedOption().InstallCommand()) == normalized {
			return entry, true
		}
	}
	return types.CrossPlatformApp{}, false
}

// MatchAppToReceipt returns the channel-selected definition when def matches
// receipt's recorded channel (or legacy manager), and false otherwise.
func MatchAppToReceipt(def types.CrossPlatformApp, receipt inventory.Receipt) (types.CrossPlatformApp, bool) {
	if recCh := strings.TrimSpace(receipt.Channel); recCh != "" {
		if strings.EqualFold(def.SelectedChannel(), recCh) {
			return def, true
		}
		if switched, err := def.WithChannel(recCh); err == nil {
			return switched, true
		}
		return types.CrossPlatformApp{}, false
	}
	if recMgr := strings.TrimSpace(receipt.Manager); recMgr != "" && recMgr != unknownManager {
		if strings.EqualFold(def.SelectedOption().Provider, recMgr) {
			return def, true
		}
		if inferred := channels.InferRecordedChannel(receipt, def); inferred != "" {
			if switched, err := def.WithChannel(inferred); err == nil {
				return switched, true
			}
		}
		return types.CrossPlatformApp{}, false
	}
	return def, true
}

// AppConfigMatchesReceipt reports whether a legacy AppConfig matches receipt.
func AppConfigMatchesReceipt(cfg types.AppConfig, receipt inventory.Receipt) bool {
	if recCh := strings.TrimSpace(receipt.Channel); recCh != "" {
		cfgCh := strings.TrimSpace(cfg.Channel)
		if cfgCh == "" {
			cfgCh = strings.TrimSpace(cfg.InstallMethod)
		}
		return strings.EqualFold(cfgCh, recCh)
	}
	if recMgr := strings.TrimSpace(receipt.Manager); recMgr != "" && recMgr != unknownManager {
		return strings.EqualFold(strings.TrimSpace(cfg.InstallMethod), recMgr)
	}
	return true
}

func savedDeclaredShellLines(repo types.Repository, name string) shellrc.Actions {
	if repo == nil {
		return shellrc.Actions{}
	}
	var app types.CrossPlatformApp
	if data, err := repo.Get(installedDefPrefix + normalizeLookup(name)); err != nil || data == "" || json.Unmarshal([]byte(data), &app) != nil {
		return shellrc.Actions{}
	}
	return AppShellActions(app)
}

func normalizeLookup(value string) string { return strings.ToLower(strings.TrimSpace(value)) }

func (si *StreamingInstaller) noteRegistered(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings) {
	si.postInstallMutex.Lock()
	if si.inBatch {
		si.registered = append(si.registered, app)
		si.postInstallMutex.Unlock()
		return
	}
	si.postInstallMutex.Unlock()
	si.cleanupOldStartupLines(ctx, settings, []types.CrossPlatformApp{app})
}

func (si *StreamingInstaller) finishStartupCleanup(ctx context.Context, settings config.CrossPlatformSettings) {
	si.postInstallMutex.Lock()
	apps := si.registered
	si.registered = nil
	si.inBatch = false
	si.postInstallMutex.Unlock()
	si.cleanupOldStartupLines(ctx, settings, apps)
}

func (si *StreamingInstaller) cleanupOldStartupLines(ctx context.Context, settings config.CrossPlatformSettings, apps []types.CrossPlatformApp) {
	if err := RemoveOldStartupLines(ctx, si.repo, settings, apps, func(line string) {
		si.sendLog("INFO", line)
	}); err != nil {
		si.sendLog("WARN", fmt.Sprintf("Could not remove old startup lines: %v", err))
	}
}
