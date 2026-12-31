// Package agentapi provides typed read-only services for CLI and agent adapters.
package agentapi

import (
	"context"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/config"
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
// the CLI config file.
func ValidateConfig(ctx context.Context, settings config.CrossPlatformSettings, strict bool) (ValidationResult, error) {
	var catalogApps []types.CrossPlatformApp
	if settings.Catalog != nil {
		catalogApps = settings.Catalog.Apps
	}
	result, err := ValidateConfigFiles(ctx, settings, catalogApps, strict)
	if err != nil {
		return result, err
	}
	_, _, _, listErr := ConfiguredApplications(ctx, settings)
	err = AddApplicationsError(ctx, &result, listErr)
	return result, err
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
