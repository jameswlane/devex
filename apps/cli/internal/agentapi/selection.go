package agentapi

import (
	"fmt"
	"sort"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// UnsupportedOSSkipMessage formats the user-facing skip notice emitted when an
// application has no install definition for the current operating system.
func UnsupportedOSSkipMessage(appName, currentOS string, supportedPlatforms []string) string {
	if len(supportedPlatforms) > 0 {
		return fmt.Sprintf("Skipped %s: not supported on %s (supported platforms: %s)", appName, currentOS, strings.Join(supportedPlatforms, ", "))
	}
	return fmt.Sprintf("Skipped %s: not supported on %s", appName, currentOS)
}

type selectionMode int

const (
	requireSupported selectionMode = iota
	skipUnsupported
	readApplicationsList
)

// SkippedPlatformWarnings explains unfamiliar targets only for apps omitted here.
func SkippedPlatformWarnings(apps []types.CrossPlatformApp) []string {
	var warnings []string
	for _, app := range dedupeApps(apps) {
		if message := unknownPlatformReason(app); message != "" {
			warnings = append(warnings, "Skipped "+message)
		}
	}
	return warnings
}

func unknownPlatformReason(app types.CrossPlatformApp) string {
	if app.IsSupported() {
		return ""
	}
	var parts []string
	for _, d := range config.PlatformWarnings(app) {
		parts = append(parts, d.Field+": "+strings.TrimPrefix(d.Message, app.Name+": "))
	}
	if len(parts) == 0 {
		return ""
	}
	return app.Name + ": " + strings.Join(parts, ", ")
}

func ResolveAppsByName(settings config.CrossPlatformSettings, requested []string) ([]types.CrossPlatformApp, error) {
	resolved, _, err := resolveAppsByName(settings, requested, requireSupported)
	return resolved, err
}

func resolveAppsByName(settings config.CrossPlatformSettings, requested []string, mode selectionMode) ([]types.CrossPlatformApp, []string, error) {
	lookup := types.InstallLookup(settings.GetAllApps())

	resolved := make([]types.CrossPlatformApp, 0, len(requested))
	var unknown []string
	var archUnsupported []string
	var osUnsupported []string
	var skipWarnings []string
	seenSkipped := make(map[string]bool)
	for _, name := range requested {
		app, ok := lookup(name)
		if !ok {
			unknown = append(unknown, name)
			continue
		}
		if app.IsSupported() {
			resolved = append(resolved, app)
			continue
		}
		// Keep an unrecognized target until selection so the list can be
		// validated and the install plan can explain the omission.
		if reason := unknownPlatformReason(app); reason != "" {
			if mode == requireSupported {
				osUnsupported = append(osUnsupported, reason)
			} else {
				resolved = append(resolved, app)
			}
			continue
		}
		if arches := unsupportedArchitecturesForOS(app, types.CatalogOS(), types.CatalogArch()); len(arches) > 0 {
			archUnsupported = append(archUnsupported, fmt.Sprintf("%s is not supported on %s/%s (supported architectures: %s)", app.Name, types.CatalogOS(), types.CatalogArch(), strings.Join(arches, ", ")))
			continue
		}
		platforms := GetSupportedPlatforms(app)
		switch {
		case mode == skipUnsupported:
			if !seenSkipped[normalizeInstallLookup(app.Name)] {
				seenSkipped[normalizeInstallLookup(app.Name)] = true
				skipWarnings = append(skipWarnings, UnsupportedOSSkipMessage(app.Name, types.CatalogOS(), platforms))
			}
		case len(platforms) > 0:
			osUnsupported = append(osUnsupported, fmt.Sprintf("%s is not supported on %s (supported platforms: %s)", app.Name, types.CatalogOS(), strings.Join(platforms, ", ")))
		default:
			osUnsupported = append(osUnsupported, fmt.Sprintf("%s is not supported on %s", app.Name, types.CatalogOS()))
		}
	}
	if err := unresolvedApplications(unknown, archUnsupported, osUnsupported); err != nil {
		return nil, nil, err
	}
	return dedupeApps(resolved), skipWarnings, nil
}

func unresolvedApplications(unknown, archUnsupported, osUnsupported []string) error {
	platformErrors := make([]string, 0, len(archUnsupported)+len(osUnsupported))
	platformErrors = append(platformErrors, archUnsupported...)
	platformErrors = append(platformErrors, osUnsupported...)
	if len(platformErrors) > 0 && len(unknown) == 0 {
		return &Error{Category: "unsupported_platform", Message: strings.Join(platformErrors, "; ")}
	}
	if len(unknown) > 0 {
		if len(platformErrors) > 0 {
			return &Error{Category: "invalid_request", Message: fmt.Sprintf("%s; applications not found: %s", strings.Join(platformErrors, "; "), strings.Join(unknown, ", "))}
		}
		return &Error{Category: "invalid_request", Message: "applications not found: " + strings.Join(unknown, ", ")}
	}
	return nil
}

func ResolveAppsByCategory(settings config.CrossPlatformSettings, categories []string) ([]types.CrossPlatformApp, error) {
	return resolveAppsByCategory(settings, categories, requireSupported)
}

func resolveAppsByCategory(settings config.CrossPlatformSettings, categories []string, mode selectionMode) ([]types.CrossPlatformApp, error) {
	requested := make(map[string]bool, len(categories))
	requestedLabels := make(map[string]string, len(categories))
	for _, category := range categories {
		normalized := normalizeInstallLookup(category)
		requested[normalized] = true
		requestedLabels[normalized] = category
	}

	var resolved []types.CrossPlatformApp
	available := make(map[string]bool)
	matched := make(map[string]bool, len(requested))
	for _, app := range settings.GetAllApps() {
		if app.Category != "" {
			available[app.Category] = true
		}
		normalizedCategory := normalizeInstallLookup(app.Category)
		if !requested[normalizedCategory] {
			continue
		}
		matched[normalizedCategory] = true
		if !app.IsSupported() {
			reason := unknownPlatformReason(app)
			if reason == "" {
				continue
			}
			if mode == requireSupported {
				return nil, &Error{Category: "unsupported_platform", Message: reason}
			}
		}
		resolved = append(resolved, app)
	}
	if len(matched) != len(requested) {
		unknown := make([]string, 0, len(requested)-len(matched))
		for category := range requested {
			if !matched[category] {
				unknown = append(unknown, requestedLabels[category])
			}
		}
		sort.Strings(unknown)
		return nil, &Error{Category: "invalid_request", Message: "unknown categories: " + strings.Join(unknown, ", ")}
	}
	if len(resolved) == 0 {
		categoryNames := make([]string, 0, len(available))
		for category := range available {
			categoryNames = append(categoryNames, category)
		}
		sort.Strings(categoryNames)
		return nil, &Error{Category: "invalid_request", Message: fmt.Sprintf("no supported applications found for categories %s; available categories: %s", strings.Join(categories, ","), strings.Join(categoryNames, ", "))}
	}
	return dedupeApps(resolved), nil
}

func dedupeApps(apps []types.CrossPlatformApp) []types.CrossPlatformApp {
	seen := make(map[string]bool, len(apps))
	deduped := make([]types.CrossPlatformApp, 0, len(apps))
	for _, app := range apps {
		key := normalizeInstallLookup(app.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		deduped = append(deduped, app)
	}
	return deduped
}

func normalizeInstallLookup(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// unsupportedArchitecturesForOS returns the architectures supported by app on
// goos when every option targeting goos rejects arch solely due to architecture.
func unsupportedArchitecturesForOS(app types.CrossPlatformApp, goos, arch string) []string {
	var arches []string
	seen := map[string]bool{}
	matchedOS := false
	for _, opt := range app.Install {
		if !opt.AppliesToOS(goos) {
			continue
		}
		matchedOS = true
		if opt.IsArchitectureSupported(arch) {
			return nil
		}
		for _, supported := range opt.SupportedArchitectures() {
			if !seen[supported] {
				seen[supported] = true
				arches = append(arches, supported)
			}
		}
	}
	if !matchedOS {
		return nil
	}
	return arches
}
