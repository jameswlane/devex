package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/commands/status"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type StatusRequest struct {
	Names    []string
	Category string
	// Diagnose, when set, adds health and integrity checks to an installed
	// application's result. It must not repair anything.
	Diagnose StatusDiagnose
}

// StatusDiagnose inspects an installed application and records its issues. It
// also gets one whose installed state can't be checked, with Installed unset.
// It receives the settings with --config applications merged in.
type StatusDiagnose func(context.Context, config.CrossPlatformSettings, types.AppConfig, *status.AppStatus)
type StatusReader interface {
	ListApps() ([]types.AppConfig, error)
	GetApp(string) (*types.AppConfig, error)
}
type StatusProbe func(context.Context, types.AppConfig) (bool, error)

// SplitNames splits comma-separated application names and drops blank ones, as
// install does. When every name is blank it returns one blank name, so a request
// that named nothing is not mistaken for a request without names.
func SplitNames(inputs []string) []string {
	var names []string
	for _, input := range inputs {
		for _, name := range strings.Split(input, ",") {
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, name)
			}
		}
	}
	if names == nil && len(inputs) > 0 {
		return []string{""}
	}
	return names
}

// CanonicalAppName maps a name the user typed, in any case or in its
// kebab-case form (claude-code), to the application it names: a tracked
// application first, then the catalog. Status and uninstall share it, so both
// accept the same names.
func CanonicalAppName(repo StatusReader, settings config.CrossPlatformSettings, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("application name is empty")
	}
	tracked, err := repo.ListApps()
	if err != nil {
		return "", fmt.Errorf("failed to list installed applications: %w", err)
	}
	for _, app := range tracked {
		if normalizeInstallLookup(app.Name) == normalizeInstallLookup(name) {
			return app.Name, nil
		}
	}
	// A saved definition under the exact name wins over the catalog, so a retry
	// after a partial uninstall keeps acting on the record it started with.
	saved, err := savedDefinitionName(repo, name)
	if err != nil {
		return "", err
	}
	if saved != "" {
		return saved, nil
	}
	for _, app := range settings.GetAllApps() {
		if normalizeInstallLookup(app.Name) == normalizeInstallLookup(name) {
			return app.Name, nil
		}
	}
	if slug := types.AppSlug(name); slug != "" {
		for _, app := range tracked {
			if types.AppSlug(app.Name) == slug {
				return app.Name, nil
			}
		}
	}
	return settings.CanonicalAppName(name), nil
}

// savedDefinitionName returns the application name in the definition saved
// under name, name itself when the definition is damaged, or "" without one.
func savedDefinitionName(repo StatusReader, name string) (string, error) {
	records, ok := repo.(channels.RecordReader)
	if !ok {
		return "", nil
	}
	data, err := records.Get("installed-app-definition:" + normalizeInstallLookup(name))
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return "", fmt.Errorf("failed to read installed definition for %s: %w", name, err)
	}
	if err != nil || data == "" {
		return "", nil //nolint:nilerr // only "not found" is left here: the app has no saved definition
	}
	var definition types.CrossPlatformApp
	if json.Unmarshal([]byte(data), &definition) == nil && definition.Name != "" {
		return definition.Name, nil
	}
	return name, nil
}

// RequestedApplication returns the application a status request names: its
// tracking record, its catalog entry, or only its name when just a saved
// definition is left. It returns nil when DevEx does not know the name.
func RequestedApplication(repo StatusReader, settings config.CrossPlatformSettings, name string) (*types.AppConfig, error) {
	if strings.TrimSpace(name) == "" {
		return nil, nil
	}
	if repo == nil {
		app, _ := settings.GetApplicationByName(name)
		return app, nil
	}
	name, err := CanonicalAppName(repo, settings, name)
	if err != nil {
		return nil, err
	}
	app, err := repo.GetApp(name)
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return nil, fmt.Errorf("failed to read installation record for %s: %w", name, err)
	}
	if err == nil && app != nil {
		return app, nil
	}
	if app, err := settings.GetApplicationByName(name); err == nil {
		return app, nil
	}
	saved, err := savedDefinitionName(repo, name)
	if err != nil || saved == "" {
		return nil, err
	}
	return &types.AppConfig{BaseConfig: types.BaseConfig{Name: saved}}, nil
}

// ProbeInstalled asks probe whether app is installed. An app with a config option
// has nothing on the host to ask about: it is installed once DevEx tracks it.
func ProbeInstalled(ctx context.Context, repo StatusReader, app types.AppConfig, probe StatusProbe) (bool, error) {
	if app.InstallMethod != types.InstallMethodConfig || repo == nil {
		return probe(ctx, app)
	}
	tracked, err := repo.GetApp(app.Name)
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return false, fmt.Errorf("failed to read installation record for %s: %w", app.Name, err)
	}
	return err == nil && tracked != nil, nil
}

// Status checks installation, plus the caller's Diagnose checks for installed
// applications. Status itself never repairs, runs lifecycle health hooks,
// creates backup managers, or initializes/downloads plugins.
func Status(ctx context.Context, s config.CrossPlatformSettings, repo StatusReader, r StatusRequest, probe StatusProbe) ([]status.AppStatus, error) {
	results := []status.AppStatus{}
	if err := ctx.Err(); err != nil {
		return results, APIError(err)
	}
	_, s, _, err := ConfiguredApplications(ctx, s)
	if err != nil {
		return results, APIError(err)
	}
	apps := []types.AppConfig{}
	unknown := 0
	if len(r.Names) > 0 {
		for _, name := range SplitNames(r.Names) {
			app, err := RequestedApplication(repo, s, name)
			if err != nil {
				return results, &Error{Category: "unavailable", Retryable: true, Message: "cannot read tracked applications", cause: err}
			}
			if app == nil {
				unknown++
				continue
			}
			apps = append(apps, *app)
		}
	} else if repo != nil {
		apps, err = repo.ListApps()
		if err != nil {
			return results, &Error{Category: "unavailable", Retryable: true, Message: "cannot read tracked applications", cause: err}
		}
	}
	recordReader, _ := repo.(channels.RecordReader)
	catalogByName := map[string]types.CrossPlatformApp{}
	for _, entry := range s.GetAllApps() {
		catalogByName[normalizeInstallLookup(entry.Name)] = entry
		if cmd := strings.TrimSpace(entry.SelectedOption().InstallCommand()); cmd != "" {
			key := normalizeInstallLookup(cmd)
			if _, exists := catalogByName[key]; !exists {
				catalogByName[key] = entry
			}
		}
	}
	unresolved := map[string]string{}
	resolveStatusApp := func(app types.AppConfig) types.AppConfig {
		// The installed definition wins over configured channel preferences
		// so status probes the channel that was actually installed.
		catalogApp, inCatalog := catalogByName[normalizeInstallLookup(app.Name)]
		if definition, found, err := channels.StatusDefinition(recordReader, catalogApp, inCatalog, app.Name); err != nil {
			// No install method: reported as unknown, never probed.
			unresolved[app.Name] = err.Error()
			// Keep the category for filtering; leave the install method empty.
			var bare types.AppConfig
			bare.Name = app.Name
			bare.Category = app.Category
			if bare.Category == "" && inCatalog {
				bare.Category = catalogApp.Category
			}
			return bare
		} else if found {
			resolved := definition.ToLegacyAppConfig()
			resolved.Name = app.Name
			return resolved
		}
		if inCatalog {
			if app.InstallMethod == "" {
				if chosen, _, err := channels.Resolve(catalogApp, channels.PreferencesFromViper(), ""); err == nil {
					return chosen.ToLegacyAppConfig()
				}
				return catalogApp.ToLegacyAppConfig()
			}
		}
		if resolved, e := s.GetApplicationByName(app.Name); e == nil && app.InstallMethod == "" {
			return *resolved
		}
		return app
	}
	// The datastore doesn't keep the category, so resolve before filtering.
	apps = slices.Clone(apps)
	for i, app := range apps {
		if err := ctx.Err(); err != nil {
			return results, APIError(err)
		}
		apps[i] = resolveStatusApp(app)
	}
	apps = slices.DeleteFunc(apps, func(app types.AppConfig) bool {
		return r.Category != "" && !strings.EqualFold(app.Category, r.Category)
	})
	drift := ConfigDrift(ctx, s, repo, apps)
	failed := false
	for _, app := range apps {
		if err := ctx.Err(); err != nil {
			return results, APIError(err)
		}
		result := status.AppStatus{ConfigDrift: drift[app.Name], Name: app.Name, InstallMethod: app.InstallMethod, Channel: app.Channel, Status: "unknown", Issues: []string{}}
		if reason, ok := unresolved[app.Name]; ok {
			result.Issues = append(result.Issues, "Recorded install channel cannot be resolved: "+reason)
		} else if catalogApp, inCatalog := catalogByName[normalizeInstallLookup(app.Name)]; inCatalog && recordReader != nil {
			if note := channels.DriftNote(recordReader, catalogApp, channels.PreferencesFromViper()); note != "" {
				result.Issues = append(result.Issues, note)
			}
		} else if app.InstallMethod == "" {
			result.Issues = append(result.Issues, "Install method unknown: the application is not in the DevEx configuration")
		}
		if probe != nil && app.InstallMethod != "" {
			installed, e := ProbeInstalled(ctx, repo, app, probe)
			if ctx.Err() != nil {
				return results, APIError(ctx.Err())
			}
			if e != nil {
				category := APIError(e).Category
				if category != "unsupported" {
					result.Status = "error"
					failed = true
				}
				result.Issues = append(result.Issues, category)
				if category == "unsupported" && r.Diagnose != nil {
					r.Diagnose(ctx, s, app, &result)
				}
			} else {
				result.Installed = installed
				if installed {
					result.Status = "healthy"
					if r.Diagnose != nil {
						r.Diagnose(ctx, s, app, &result)
						if ctx.Err() != nil {
							return results, APIError(ctx.Err())
						}
						if result.Status == "error" {
							failed = true
						}
					}
				} else {
					result.Status = "not_installed"
					failed = true
				}
			}
		}
		results = append(results, result)
	}
	if unknown > 0 {
		return results, &Error{Category: "not_found", Message: fmt.Sprintf("%d requested application(s) are not known to DevEx", unknown)}
	}
	if failed {
		return results, &Error{Category: "partial_failure", Message: "some applications are missing or could not be checked"}
	}
	return results, nil
}
