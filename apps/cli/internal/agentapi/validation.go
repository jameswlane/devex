// Package agentapi provides typed read-only services for CLI and agent adapters.
package agentapi

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type Diagnostic = config.Diagnostic
type ValidationResult = config.ValidationResult

const (
	SeverityError               = config.SeverityError
	SeverityWarning             = config.SeverityWarning
	SeverityInfo                = config.SeverityInfo
	CategorySchema              = config.CategorySchema
	CategoryProviderUnchecked   = config.CategoryProviderUnchecked
	CategoryApplicationConflict = config.CategoryApplicationConflict
	CategoryDependencyNative    = config.CategoryDependencyNative
	CategoryPluginSchema        = config.CategoryPluginSchema
	CategoryPluginUnvalidated   = config.CategoryPluginUnvalidated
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
	result, err := ValidateConfigFiles(ctx, fresh, catalogApps, strict)
	if err != nil {
		return result, err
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
		resolvedSettings = loaded
	} else if ctx.Err() != nil {
		return result, ctx.Err()
	}
	listErr := CheckConfiguredSelection(ctx, resolvedSettings)
	err = AddApplicationsError(ctx, &result, listErr)
	return result, err
}

// ValidateConfigFiles is ValidateConfig for settings that are not loaded, so
// names in the applications list are not looked up. catalogApps answer the
// other names a configuration refers to.
func ValidateConfigFiles(ctx context.Context, settings config.CrossPlatformSettings, catalogApps []types.CrossPlatformApp, strict bool) (ValidationResult, error) {
	entries, present, listErrs := listedEntries(settings)
	malformed := len(listErrs) > 0
	if !malformed {
		listErrs = []error{rejectMissingApplications()}
	}
	listed := config.ListedApplications{File: configFileName(), Malformed: malformed}
	for _, entry := range entries {
		if entry.definition != nil {
			listed.Apps = append(listed.Apps, *entry.definition)
		}
	}
	result, err := config.ValidateConfigWithCatalog(ctx, settings, listed, catalogApps, strict)
	if err != nil {
		return result, err
	}
	if _, choiceErr := channels.ConflictChoices(viper.GetViper()); choiceErr != nil {
		result.Add(Diagnostic{Severity: SeverityError, Category: CategorySchema, File: configFileName(), Field: channels.ConflictKey, Message: choiceErr.Error()})
	}
	for _, warning := range IgnoredSections(settings) {
		result.Add(warning)
	}
	for _, listErr := range listErrs {
		if err := AddApplicationsError(ctx, &result, listErr); err != nil {
			return result, err
		}
	}
	for _, warning := range sharedDestinationDiagnostics(settings, catalogApps, entries, present) {
		result.Add(warning)
	}
	return result, nil
}

// unknownFieldPosition finds where an install option has a key DevEx doesn't know.
var unknownFieldPosition = regexp.MustCompile(`unknown field "(?:[^"\\]|\\.)*" in install option .*(\(line \d+, column \d+\))$`)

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
	unknownField := unknownFieldPosition.FindStringSubmatch(message)
	for i, d := range result.Diagnostics {
		// An install stops at the first problem validation lists.
		if d.Severity == SeverityError && d.Message != "" && strings.HasSuffix(message, WithoutYAMLValues(d.Message)) {
			return nil
		}
		// The check of the list's keys names the same key by its path: keep that
		// path, with the install's words.
		if unknownField != nil && d.Severity == SeverityError && d.File == configFileName() && strings.HasPrefix(d.Field, "applications[") && d.Message == "Unknown field "+unknownField[1] {
			result.Diagnostics[i].Message = message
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

// IgnoredSections reports settings read only from the configuration tiers.
// Check file keys, never environment overrides or the contents of a block.
func IgnoredSections(settings config.CrossPlatformSettings) []Diagnostic {
	file := viper.ConfigFileUsed()
	if file == "" {
		return nil
	}
	dir := settings.GetUserConfigDir()
	keys := viper.AllKeys()
	var warnings []Diagnostic
	for _, section := range []struct{ key, file string }{
		{"plugins", "plugins.yaml"}, {"agents", "agents.yaml"},
		{"git", "dotfiles.yaml"}, {"ssh", "dotfiles.yaml"},
		{"terminal", "dotfiles.yaml"}, {"global_theme", "dotfiles.yaml"},
		{"terminal_applications", "terminal.yaml"}, {"terminal_optional_applications", "terminal-optional.yaml"},
		{"desktop_applications", "desktop.yaml"}, {"desktop_optional_applications", "desktop-optional.yaml"},
		{"database_applications", "databases.yaml"}, {"programming_languages", "programming-languages.yaml"},
		{"fonts", "fonts.yaml"}, {"shell", "shell.yaml"}, {"security", "security.yaml"},
		{"gnome", "desktop/gnome/settings/settings.yaml"}, {"kde", "desktop/kde/settings/settings.yaml"},
		{"macos", "desktop/macos/settings/settings.yaml"}, {"windows", "desktop/windows/settings/settings.yaml"},
	} {
		if !viper.InConfig(section.key) {
			// InConfig misses null values. AllKeys also includes command flags,
			// so confirm a bare key in the file before warning.
			if !slices.Contains(keys, section.key) {
				continue
			}
			if _, present := sectionNodeFromConfigFile(section.key); !present {
				continue
			}
		}
		path := filepath.Join(dir, filepath.FromSlash(section.file))
		if section.key == "security" {
			path = security.UserSecurityConfigPath(settings.HomeDir)
		}
		warnings = append(warnings, Diagnostic{
			Severity: SeverityWarning, Category: CategorySchema, File: file, Field: section.key,
			Message: fmt.Sprintf("The %q section is ignored in the CLI config file. Configure it in %s", section.key, path),
		})
	}
	return warnings
}

// CheckConfiguredSelection reports an invalid `applications:` list, and the
// conflicts that would stop an install of that list or of the default apps.
// An install reports every other problem itself.
func CheckConfiguredSelection(ctx context.Context, s config.CrossPlatformSettings) error {
	if _, merged, present, err := ConfiguredApplications(ctx, s); err != nil {
		return err
	} else if present {
		// Explicit validation still checks the entire merged catalog.
		if err := config.RequireValidConfig(ctx, merged); err != nil {
			return ConfigError(err)
		}
	}
	_, err := SelectApplicationsWithWarnings(ctx, s, PlanRequest{})
	if errors.Is(err, ErrConflict) {
		return err
	}
	return ctx.Err()
}
