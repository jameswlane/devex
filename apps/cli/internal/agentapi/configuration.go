package agentapi

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// configuredApplications resolves the config read by initializeConfig after Cobra
// parses flags. Inline definitions override bundled definitions by name.
func ConfiguredApplications(ctx context.Context, settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, config.CrossPlatformSettings, bool, error) {
	entries, present, err := listedEntries()
	if err != nil || !present {
		return nil, settings, present, err
	}
	known := settings.GetAllApps()
	requested := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.definition == nil {
			requested = append(requested, entry.name)
			continue
		}
		app := *entry.definition
		replaced := false
		for i := range known {
			if normalizeInstallLookup(known[i].Name) == normalizeInstallLookup(app.Name) {
				known[i] = app
				replaced = true
			}
		}
		if !replaced {
			known = append(known, app)
		}
		requested = append(requested, app.Name)
	}
	// Flatten a copy so every selection path uses the same merged lookup, without
	// mutating the caller's settings slices.
	merged := config.CrossPlatformSettings{Terminal: config.TerminalApplicationsConfig{Utilities: known}}
	resolved, err := ResolveAppsByName(merged, requested)
	if err != nil {
		return nil, settings, true, err
	}
	// Keep runtime and non-application settings for the installers.
	settings.ApplicationOverrides = known
	if err := config.RequireValidConfig(ctx, settings); err != nil {
		return nil, settings, true, ConfigError(err)
	}
	return resolved, settings, true, nil
}

// listedEntry is one entry of the applications list: a definition, or the name
// of a known application.
type listedEntry struct {
	name       string
	definition *types.CrossPlatformApp
}

// listedEntries decodes the applications list of the CLI config file, and
// reports whether there is one.
func listedEntries() ([]listedEntry, bool, error) {
	if !viper.IsSet("applications") {
		return nil, false, nil
	}
	data, err := yaml.Marshal(viper.Get("applications"))
	if err != nil {
		return nil, true, fmt.Errorf("invalid applications: %w", err)
	}
	var nodes []yaml.Node
	if err := yaml.Unmarshal(data, &nodes); err != nil {
		return nil, true, ConfigError(fmt.Errorf("applications must be a list: %w", err))
	}
	entries := make([]listedEntry, 0, len(nodes))
	for _, node := range nodes {
		if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
			entries = append(entries, listedEntry{name: node.Value})
			continue
		}
		if node.Kind != yaml.MappingNode {
			return nil, true, ConfigError(errors.New("applications entries must be app names or definitions"))
		}
		var app types.CrossPlatformApp
		if err := node.Decode(&app); err != nil {
			return nil, true, ConfigError(fmt.Errorf("invalid application definition: %w", err))
		}
		if err := app.Validate(); err != nil {
			category := "invalid_config"
			if app.Name != "" && !app.IsSupported() {
				category = "unsupported_platform"
			}
			return nil, true, showable(category, fmt.Errorf("invalid application %q: %w", app.Name, err))
		}
		entries = append(entries, listedEntry{definition: &app})
	}
	return entries, true, nil
}
