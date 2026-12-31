// Package agentapi provides typed read-only services for CLI and agent adapters.
package agentapi

import (
	"context"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type Severity = config.Severity
type Category = config.Category
type Diagnostic = config.Diagnostic
type ValidationResult = config.ValidationResult

const (
	SeverityError                = config.SeverityError
	SeverityWarning              = config.SeverityWarning
	SeverityInfo                 = config.SeverityInfo
	CategoryFileMissing          = config.CategoryFileMissing
	CategoryFileInvalidYAML      = config.CategoryFileInvalidYAML
	CategorySchema               = config.CategorySchema
	CategoryInstallMethodUnknown = config.CategoryInstallMethodUnknown
	CategoryProviderUnchecked    = config.CategoryProviderUnchecked
	CategoryDependencyCycle      = config.CategoryDependencyCycle
	CategoryDependencyNative     = config.CategoryDependencyNative
	CategoryPluginSchema         = config.CategoryPluginSchema
	CategoryPluginUnvalidated    = config.CategoryPluginUnvalidated
)

// ValidateConfig validates loaded settings: the configuration directories, with
// the validator shared with configuration loading, and the applications list in
// the CLI config file. Freshly read configuration directories win over any
// startup snapshot (catalog or previously loaded tier files) in settings.
func ValidateConfig(ctx context.Context, settings config.CrossPlatformSettings, strict bool) (ValidationResult, error) {
	var catalogApps []types.CrossPlatformApp
	if settings.Catalog != nil {
		catalogApps = settings.Catalog.Apps
	}
	fresh := config.CrossPlatformSettings{
		HomeDir:       settings.HomeDir,
		Verbose:       settings.Verbose,
		DebugMode:     settings.DebugMode,
		Config:        settings.Config,
		PluginSchemas: settings.PluginSchemas,
	}
	if settings.Catalog == nil && len(settings.ApplicationOverrides) > 0 && !hasExistingConfigDir(fresh) {
		fresh.ApplicationOverrides = settings.ApplicationOverrides
	}
	result, err := ValidateConfigFiles(ctx, fresh, catalogApps, strict)
	if err != nil {
		return result, err
	}
	if !viper.IsSet("applications") {
		return result, nil
	}
	resolvedSettings := fresh
	resolvedSettings.Catalog = settings.Catalog
	if loaded, loadErr := config.LoadCrossPlatformSettingsContext(ctx, fresh.HomeDir); loadErr == nil {
		loaded.HomeDir = fresh.HomeDir
		loaded.Verbose = fresh.Verbose
		loaded.DebugMode = fresh.DebugMode
		loaded.Config = fresh.Config
		loaded.PluginSchemas = fresh.PluginSchemas
		loaded.Catalog = settings.Catalog
		if len(fresh.ApplicationOverrides) > 0 {
			loaded.ApplicationOverrides = fresh.ApplicationOverrides
		}
		resolvedSettings = loaded
	} else if ctx.Err() != nil {
		return result, ctx.Err()
	}
	_, _, _, listErr := ConfiguredApplications(ctx, resolvedSettings)
	err = AddApplicationsError(ctx, &result, listErr)
	return result, err
}

func hasExistingConfigDir(settings config.CrossPlatformSettings) bool {
	for _, dir := range config.EffectiveConfigDirs(settings) {
		if dir == "" {
			continue
		}
		if info, err := configoverlay.Stat(dir); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// ValidateConfigFiles is ValidateConfig for settings that are not loaded, so
// names in the applications list are not looked up. catalogApps answer the
// other names a configuration refers to.
func ValidateConfigFiles(ctx context.Context, settings config.CrossPlatformSettings, catalogApps []types.CrossPlatformApp, strict bool) (ValidationResult, error) {
	entries, _, listErr := listedEntries()
	if listErr == nil {
		listErr = rejectMissingApplications()
	}
	listed := config.ListedApplications{File: configFileName()}
	for _, entry := range entries {
		if entry.definition != nil {
			listed.Apps = append(listed.Apps, *entry.definition)
		}
	}
	result, err := config.ValidateConfigWithCatalog(ctx, settings, listed, catalogApps, strict)
	if err != nil {
		return result, err
	}
	err = AddApplicationsError(ctx, &result, listErr)
	return result, err
}

// AddApplicationsError records why an install can't use the applications list,
// in the words the install uses. It returns err only when ctx ended.
func AddApplicationsError(ctx context.Context, result *ValidationResult, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, d := range result.Diagnostics {
		// An install stops at the first problem validation lists.
		if d.Severity == SeverityError && d.Message != "" && strings.HasSuffix(message, WithoutYAMLValues(d.Message)) {
			return nil
		}
	}
	result.Add(Diagnostic{Severity: SeverityError, Category: CategorySchema, File: configFileName(), Field: "applications", Message: message})
	return nil
}

func configFileName() string {
	if file := viper.ConfigFileUsed(); file != "" {
		return file
	}
	return "config.yaml"
}
