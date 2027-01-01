package types

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// InstallMethodPlugin installs an app by running a plugin command, such as
// `package-manager-mise ensure-installed`. Its install_command (and optional
// uninstall_command) is "<plugin> <command> [args...]".
const InstallMethodPlugin = "plugin"

var pluginNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// Only identify the step in diagnostics. Its arguments can contain secrets,
// including when broken quoting makes the command impossible to redact.
var pluginCommandLabel = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.+/-]*(?:[ \t]+[a-zA-Z0-9_][a-zA-Z0-9_-]*)?`)

// pluginFlagPattern matches a valueless long flag in a plugin step's command.
var pluginFlagPattern = regexp.MustCompile(`^--[a-z][a-z0-9-]*$`)

// ParsePluginCommand splits a plugin install method command into the plugin
// name and the arguments to run it with. The plugin may carry a minimum
// version, as in `package-manager-docker@0.1.9 ensure-installed`; see
// PluginCommandMinVersion.
func ParsePluginCommand(command string) (plugin string, args []string, err error) {
	plugin, _, args, err = parsePluginCommand(command)
	return plugin, args, err
}

// PluginCommandError is a command of a plugin step that can't be parsed.
type PluginCommandError struct {
	// Field is the command's place in the install option.
	Field string
	Err   error
}

// PluginCommandErrors returns the commands of a plugin step that can't be
// parsed. Other providers have none.
func (opt InstallOption) PluginCommandErrors() []PluginCommandError {
	if opt.Provider != InstallMethodPlugin {
		return nil
	}
	var problems []PluginCommandError
	for _, command := range []struct {
		field, value string
		optional     bool
	}{
		{field: "plugin.packages", value: opt.InstallCommand()},
		{field: "plugin.options.uninstall_command", value: opt.UninstallCommand(), optional: true},
		{field: "plugin.options.upgrade_command", value: opt.UpgradeCommand(), optional: true},
	} {
		if command.optional && strings.TrimSpace(command.value) == "" {
			continue
		}
		if _, _, err := ParsePluginCommand(command.value); err != nil {
			problems = append(problems, PluginCommandError{Field: command.field, Err: err})
		}
	}
	return problems
}

// PluginCommandMinVersion returns the oldest plugin release a plugin step
// needs, or "" when the step names none. An older installed plugin is updated
// before the step runs.
func PluginCommandMinVersion(command string) string {
	_, minVersion, _, err := parsePluginCommand(command)
	if err != nil {
		return ""
	}
	return minVersion
}

func parsePluginCommand(command string) (plugin, minVersion string, args []string, err error) {
	label := pluginCommandLabel.FindString(strings.TrimSpace(command))
	fields, err := SplitInstallCommand(InstallMethodPlugin, command)
	if err != nil {
		return "", "", nil, fmt.Errorf("plugin command %q: %w; use literal arguments with matching quotes", label, err)
	}
	if len(fields) < 2 || fields[1] == "" {
		return "", "", nil, fmt.Errorf("plugin command %q must name a plugin and a command, such as \"package-manager-mise ensure-installed\"", label)
	}
	plugin, minVersion, versioned := strings.Cut(fields[0], "@")
	if !pluginNamePattern.MatchString(plugin) {
		return "", "", nil, fmt.Errorf("plugin command %q has an invalid plugin name (use lowercase letters, digits and dashes)", label)
	}
	if versioned {
		if _, err := semver.StrictNewVersion(minVersion); err != nil {
			return "", "", nil, fmt.Errorf("plugin command %q has an invalid minimum version (use a semantic version such as 1.2.3)", label)
		}
	}
	if strings.HasPrefix(fields[1], "-") {
		return "", "", nil, fmt.Errorf("plugin command %q must name a command before any flags", label)
	}
	return plugin, minVersion, fields[1:], nil
}

// InstallPluginName returns the plugin that installs an app with this method
// and install command: the named plugin for the plugin method (empty when the
// command is malformed), none for config, and package-manager-<method> otherwise.
func InstallPluginName(method, command string) string {
	if method == InstallMethodConfig {
		return ""
	}
	if method == InstallMethodPlugin {
		plugin, _, err := ParsePluginCommand(command)
		if err != nil {
			return ""
		}
		return plugin
	}
	return "package-manager-" + method
}
