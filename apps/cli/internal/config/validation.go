package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

// ValidationError represents a configuration validation error
type ValidationError struct {
	File    string
	Field   string
	Message string
	Err     error
}

func (e ValidationError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s in %s.%s: %v", e.Message, e.File, e.Field, e.Err)
	}
	return fmt.Sprintf("%s in %s.%s", e.Message, e.File, e.Field)
}

// ConfigValidator handles validation of directory-based configuration files
type ConfigValidator struct {
	homeDir  string
	strict   bool
	errors   []ValidationError
	warnings []ValidationError
	// loadProviders, when set, reads the provider index within the
	// validation's context before the first app looks providers up.
	loadProviders func() error
}

// NewConfigValidator creates a new configuration validator
func NewConfigValidator(homeDir string, strict bool) *ConfigValidator {
	return &ConfigValidator{
		homeDir:  homeDir,
		strict:   strict,
		errors:   make([]ValidationError, 0),
		warnings: make([]ValidationError, 0),
	}
}

// ValidateDirectoryStructure validates the entire directory-based configuration
func (v *ConfigValidator) ValidateDirectoryStructure(configPath string) error {
	log.Info("Validating directory-based configuration", "path", configPath)

	_ = v.validateEffectiveDirectory(configPath, map[string]string{})
	// Report results
	if len(v.errors) > 0 {
		return fmt.Errorf("configuration validation failed with %d error(s)", len(v.errors))
	}

	if len(v.warnings) > 0 {
		log.Warn("Configuration validation completed with warnings", "warnings", len(v.warnings))
	} else {
		log.Info("Configuration validation passed")
	}

	return nil
}

// validateCrossPlatformApp validates a cross-platform application structure
func (v *ConfigValidator) validateCrossPlatformApp(app types.CrossPlatformApp, filename string) {
	if err := app.Hooks.Validate(); err != nil {
		v.addError(filename, "hooks", err.Error(), nil)
	}
	if len(app.Install) == 0 {
		v.addError(filename, "install", "No install options found", nil)
		return
	}
	if v.loadProviders != nil && v.loadProviders() != nil {
		// The validation's context ended: its result is discarded.
		return
	}
	for i, opt := range app.Install {
		v.validateInstallOption(app, opt, fmt.Sprintf("install[%d]", i), filename)
	}
	v.validateOptionIDs(app.Install, filename)
	v.validateProviderToolDependencies(app, filename)
}

// validateProviderToolDependencies rejects depends_on entries that name a tool
// the option's provider already requires (mise for a mise option): DevEx
// plans that tool by itself. An app-level entry is rejected only when every
// option's provider requires it.
func (v *ConfigValidator) validateProviderToolDependencies(app types.CrossPlatformApp, filename string) {
	providerTool := func(opt types.InstallOption, name string) bool {
		for _, tool := range types.ProviderRequirements(opt.Provider) {
			if strings.EqualFold(strings.TrimSpace(tool), strings.TrimSpace(name)) {
				return true
			}
		}
		return false
	}
	for i, name := range app.DependsOn {
		everyOption := len(app.Install) > 0
		for _, opt := range app.Install {
			everyOption = everyOption && providerTool(opt, name)
		}
		if everyOption {
			v.addError(filename, fmt.Sprintf("depends_on[%d]", i), fmt.Sprintf("Remove %q: the %s provider requires it, so DevEx installs it first by itself", name, app.Install[0].Provider), nil)
		}
	}
	for i, opt := range app.Install {
		for j, name := range opt.DependsOn {
			if providerTool(opt, name) {
				v.addError(filename, fmt.Sprintf("install[%d].depends_on[%d]", i, j), fmt.Sprintf("Remove %q: the %s provider requires it, so DevEx installs it first by itself", name, opt.Provider), nil)
			}
		}
	}
}

// checkPluginCommands reports the commands of a plugin step that can't be parsed.
func (v *ConfigValidator) checkPluginCommands(opt types.InstallOption, filename, field string) {
	if _, _, err := types.ParsePluginCommand(opt.InstallCommand()); err != nil {
		v.addError(filename, field+".plugin.packages", err.Error(), err)
	}
	for _, command := range []struct{ option, value string }{
		{"uninstall_command", opt.UninstallCommand()},
		{"upgrade_command", opt.UpgradeCommand()},
	} {
		if strings.TrimSpace(command.value) == "" {
			continue
		}
		if _, _, err := types.ParsePluginCommand(command.value); err != nil {
			v.addError(filename, field+".plugin.options."+command.option, err.Error(), err)
		}
	}
}

// validateInstallOption validates one install option.
func (v *ConfigValidator) validateInstallOption(app types.CrossPlatformApp, opt types.InstallOption, field, filename string) {
	if err := opt.ValidateShellActions(); err != nil {
		v.addError(filename, field+".hooks", err.Error(), nil)
	}
	if strings.EqualFold(strings.TrimSpace(opt.ID), types.ChannelOfficial) {
		v.addError(filename, field+".id", fmt.Sprintf("Option id %q is reserved", types.ChannelOfficial), nil)
	}
	if strings.TrimSpace(opt.Provider) == "" {
		v.addError(filename, field+".provider", "Provider is required", nil)
		return
	}
	for j, rawPlatform := range opt.Platforms {
		if _, err := types.ParsePlatformSpec(rawPlatform); err != nil {
			v.addError(filename, fmt.Sprintf("%s.platforms[%d]", field, j), err.Error(), err)
		}
	}
	policy := providers.PolicyForScope(opt.Provider, opt.Scope)
	supportsSystem := policy.ScopeOption != "" && slices.Contains(policy.Choices[policy.ScopeOption], "system")
	if opt.Scope != "" && opt.Scope != "user" && (opt.Scope != "system" || !supportsSystem) {
		v.addError(filename, field+".scope", fmt.Sprintf("Unsupported scope %q for %s", opt.Scope, opt.Provider), nil)
	}
	if !policy.Known {
		if providers.InstalledSkipped() && !IsBuiltinInstallMethod(opt.Provider) {
			if _, ok := providers.Lookup(opt.Provider); !ok {
				return
			}
		}
		// No verdict on provider fields or hook-only options is possible until
		// the provider declares its safety requirements.
		v.addWarning(filename, field+".provider", providers.MissingPolicyError(opt.Provider).Error(), nil)
		return
	}
	if policy.ScriptDownload {
		v.validateDownloadPlatforms(opt.Provider, opt.Platforms, field, filename)
	}
	if len(opt.Packages()) > 0 || len(opt.Flags()) > 0 {
		if _, err := opt.ResolvePackages(); err != nil {
			v.addError(filename, field+"."+opt.Provider+".packages", err.Error(), err)
		}
	}
	if opt.Provider == types.InstallMethodPlugin {
		v.checkPluginCommands(opt, filename, field)
		return
	}
	resolved := app.ResolvedOption(opt)
	if opt.HookVersion() != "" && !resolved.IsHookDrivenCurlpipe() {
		v.addError(filename, field+"."+opt.Provider+".options.version", "version is only for an entry its hooks install; this one is upgraded from its url and verification", nil)
	}
	if opt.Provider == "script" {
		if strings.TrimSpace(opt.InstallCommand()) == "" && len(opt.Packages()) == 0 {
			v.addError(filename, field+"."+opt.Provider, "Script command or packages is required", nil)
		}
		return
	}
	// A package identifies the installed binary. It cannot supply the download URL.
	if policy.RequireURL && !resolved.IsHookDrivenCurlpipe() {
		if strings.TrimSpace(opt.DownloadURL()) == "" {
			v.addError(filename, field+"."+opt.Provider+".url", opt.Provider+" download URL is required", nil)
		}
		return
	}
	// A section with provider-owned fields (mise tools, say) is checked by the
	// provider plugin's item schema instead.
	if len(opt.Packages()) == 0 && !types.HasStructuredProviderFields(opt.Config) && !resolved.IsHookDrivenCurlpipe() {
		v.addError(filename, field+"."+opt.Provider, "Packages or download URL is required", nil)
	}
}

// validateDownloadPlatforms ensures every script install option targets
// either Windows or POSIX platforms explicitly, never both and never unbounded,
// so a POSIX script is never handed to PowerShell or vice versa.
func (v *ConfigValidator) validateDownloadPlatforms(provider string, platforms []string, field, filename string) {
	if len(platforms) == 0 {
		v.addError(filename, field+".platforms", provider+" options must declare platforms so POSIX and Windows scripts never cross interpreters", nil)
		return
	}
	var hasWindows, hasPOSIX bool
	for _, raw := range platforms {
		spec, err := types.ParsePlatformSpec(raw)
		if err != nil {
			continue
		}
		if spec.OSFamily() == "windows" {
			hasWindows = true
		} else {
			hasPOSIX = true
		}
	}
	if hasWindows && hasPOSIX {
		v.addError(filename, field+".platforms", provider+" options cannot mix windows with POSIX platforms; split into separate install options", nil)
	}
}

// validateOptionIDs enforces unique option ids within an application.
// Two options may share an id only when they use the same provider and target
// disjoint OS families or disjoint explicit architectures (per-platform/arch
// variants of one option).
func (v *ConfigValidator) validateOptionIDs(options []types.InstallOption, filename string) {
	seen := map[string]string{}
	seenOptions := map[string][]types.InstallOption{}

	for i, opt := range options {
		field := fmt.Sprintf("install[%d]", i)
		id := strings.ToLower(opt.OptionID())
		if id == "" {
			continue
		}
		prev, duplicate := seen[id]
		if !duplicate {
			seen[id] = field
			seenOptions[id] = []types.InstallOption{opt}
			continue
		}
		disjoint := true
		for _, earlier := range seenOptions[id] {
			if !types.OptionsDisjointOnPlatforms(earlier, opt) {
				disjoint = false
				break
			}
		}
		if disjoint {
			seenOptions[id] = append(seenOptions[id], opt)
			continue
		}
		v.addError(filename, field+".id", fmt.Sprintf("Duplicate option id %q (already used by %s); add an explicit id to distinguish options sharing a provider", opt.OptionID(), prev), nil)
	}
}

// addError adds a validation error
func (v *ConfigValidator) addError(file, field, message string, err error) {
	v.errors = append(v.errors, ValidationError{
		File:    file,
		Field:   field,
		Message: message,
		Err:     err,
	})
}

// addWarning adds a validation warning
func (v *ConfigValidator) addWarning(file, field, message string, err error) {
	v.warnings = append(v.warnings, ValidationError{
		File:    file,
		Field:   field,
		Message: message,
		Err:     err,
	})
}

// GetErrors returns all validation errors
func (v *ConfigValidator) GetErrors() []ValidationError {
	return v.errors
}

// GetWarnings returns all validation warnings
func (v *ConfigValidator) GetWarnings() []ValidationError {
	return v.warnings
}

// GetErrorCount returns the number of validation errors
func (v *ConfigValidator) GetErrorCount() int {
	return len(v.errors)
}

// GetWarningCount returns the number of validation warnings
func (v *ConfigValidator) GetWarningCount() int {
	return len(v.warnings)
}

// ValidateDirectoryBasedConfig is a convenience function for validating directory-based configs
func ValidateDirectoryBasedConfig(homeDir string, strict bool) error {
	configPath := devexpaths.ForHome(homeDir).Defaults()

	validator := NewConfigValidator(homeDir, strict)
	return validator.ValidateDirectoryStructure(configPath)
}
