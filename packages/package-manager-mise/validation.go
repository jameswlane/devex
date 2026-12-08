package main

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	// MaxToolNameLength defines the maximum allowed tool specification length.
	MaxToolNameLength = 100
)

var (
	supportedMiseBackends = map[string]bool{
		"aqua":   true,
		"github": true,
		"npm":    true,
		"pipx":   true,
		"ubi":    true,
		"cargo":  true,
		"go":     true,
	}
	toolNameRegex       = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
	backendSegmentRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	optionKeyRegex      = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
	optionValueRegex    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	aliasRegex          = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]{0,31}$`)
	versionRegex        = regexp.MustCompile(`^[~^]?v?[0-9]{1,3}(?:\.[0-9]{1,3}){0,3}(?:[a-zA-Z0-9_.-]{0,20})?$`)
)

func validateMiseToolSpec(spec MiseToolSpec) error {
	if spec.Tool == "" {
		return fmt.Errorf("tool name cannot be empty")
	}
	if len(spec.Tool) > MaxToolNameLength {
		return fmt.Errorf("tool name too long")
	}
	if strings.ContainsAny(spec.Tool, " \t\n\r") || strings.Contains(spec.Tool, "..") {
		return fmt.Errorf("tool name contains disallowed characters")
	}
	if err := checkNoDangerousChars(spec.Tool); err != nil {
		return err
	}
	if spec.Backend != "" {
		if !supportedMiseBackends[spec.Backend] {
			return fmt.Errorf("unsupported mise backend: %s", spec.Backend)
		}
		if strings.Contains(spec.Tool, ":") {
			return fmt.Errorf("tool %q must not include backend prefix when backend %q is set", spec.Tool, spec.Backend)
		}
		if err := validateBackendToolID(spec.Backend, spec.Tool); err != nil {
			return err
		}
	} else {
		if strings.Contains(spec.Tool, ":") {
			return fmt.Errorf("tool %q must use the structured backend field instead of a colon prefix", spec.Tool)
		}
		if strings.Contains(spec.Tool, "@") {
			return fmt.Errorf("tool %q must use the structured version field instead of '@'", spec.Tool)
		}
		if !toolNameRegex.MatchString(spec.Tool) {
			return fmt.Errorf("tool name must start with a letter and contain only alphanumeric, hyphens, and underscores")
		}
	}
	for k, v := range spec.BackendOptions {
		if !optionKeyRegex.MatchString(k) || !optionValueRegex.MatchString(v) {
			return fmt.Errorf("invalid backend option %q=%q", k, v)
		}
	}
	if spec.Version != "" {
		if err := checkNoDangerousChars(spec.Version); err != nil {
			return err
		}
		if err := validateToolVersion(spec.Version); err != nil {
			return err
		}
	}
	return nil
}

func checkNoDangerousChars(s string) error {
	for _, r := range s {
		if r == 0 {
			return fmt.Errorf("tool specification contains null bytes")
		}
		if r < 32 && r != 9 && r != 10 && r != 13 {
			return fmt.Errorf("tool specification contains invalid control characters")
		}
	}
	dangerousChars := []string{";", "&", "|", "$", "`", "(", ")", "{", "}", "<", ">", "*", "?", "~", "\\n", "\\r"}
	for _, char := range dangerousChars {
		if strings.Contains(s, char) {
			return fmt.Errorf("tool specification contains potentially dangerous character: %s", char)
		}
	}
	return nil
}

// parseToolOperand parses a single positional CLI operand (from `devex plugin
// run` or template plugin steps, such as "node@24", "kubectl@1.37", or
// "pipx:aider-chat[python=3.12]@latest") into a validated MiseToolSpec.
func parseToolOperand(toolSpec string) (MiseToolSpec, error) {
	if toolSpec == "" {
		return MiseToolSpec{}, fmt.Errorf("tool specification cannot be empty")
	}
	if len(toolSpec) > MaxToolNameLength {
		return MiseToolSpec{}, fmt.Errorf("tool specification too long")
	}
	if err := checkNoDangerousChars(toolSpec); err != nil {
		return MiseToolSpec{}, err
	}
	if strings.ContainsAny(toolSpec, " \t\n\r") {
		return MiseToolSpec{}, fmt.Errorf("tool specification cannot contain whitespace")
	}
	if strings.Contains(toolSpec, "..") {
		return MiseToolSpec{}, fmt.Errorf("tool specification cannot contain '..'")
	}

	var spec MiseToolSpec
	if backend, rest, hasBackend := strings.Cut(toolSpec, ":"); hasBackend {
		if !supportedMiseBackends[backend] {
			return MiseToolSpec{}, fmt.Errorf("unsupported mise backend: %s", backend)
		}
		if rest == "" {
			return MiseToolSpec{}, fmt.Errorf("backend tool identifier cannot be empty")
		}
		if strings.Contains(rest, ":") {
			return MiseToolSpec{}, fmt.Errorf("backend tool specification cannot contain multiple ':' characters")
		}
		spec.Backend = backend

		var idAndOpts, ver string
		hasVersion := false
		if backend == "npm" && strings.HasPrefix(rest, "@") {
			slashIdx := strings.Index(rest, "/")
			if slashIdx <= 1 || slashIdx == len(rest)-1 {
				return MiseToolSpec{}, fmt.Errorf("scoped npm package must match @scope/name")
			}
			afterScope := rest[slashIdx+1:]
			if strings.Count(afterScope, "@") > 1 {
				return MiseToolSpec{}, fmt.Errorf("tool specification can only contain one version '@' separator")
			}
			if nameAndOpts, v, ok := strings.Cut(afterScope, "@"); ok {
				idAndOpts = rest[:slashIdx+1] + nameAndOpts
				ver = v
				hasVersion = true
			} else {
				idAndOpts = rest
			}
		} else {
			parts := strings.Split(rest, "@")
			if len(parts) > 2 {
				return MiseToolSpec{}, fmt.Errorf("tool specification can only contain one '@' character")
			}
			idAndOpts = parts[0]
			if len(parts) == 2 {
				ver = parts[1]
				hasVersion = true
			}
		}

		id := idAndOpts
		if strings.ContainsAny(idAndOpts, "[]") {
			openIdx := strings.Index(idAndOpts, "[")
			if openIdx <= 0 || !strings.HasSuffix(idAndOpts, "]") || strings.Count(idAndOpts, "[") != 1 || strings.Count(idAndOpts, "]") != 1 {
				return MiseToolSpec{}, fmt.Errorf("invalid inline tool options syntax")
			}
			id = idAndOpts[:openIdx]
			rawOpts := idAndOpts[openIdx+1 : len(idAndOpts)-1]
			if rawOpts == "" {
				return MiseToolSpec{}, fmt.Errorf("inline tool options cannot be empty")
			}
			opts := make(map[string]string)
			for _, pair := range strings.Split(rawOpts, ",") {
				key, val, ok := strings.Cut(pair, "=")
				if !ok || !optionKeyRegex.MatchString(key) || !optionValueRegex.MatchString(val) {
					return MiseToolSpec{}, fmt.Errorf("invalid inline tool option %q", pair)
				}
				opts[key] = val
			}
			spec.BackendOptions = opts
		}
		if hasVersion && ver == "" {
			return MiseToolSpec{}, fmt.Errorf("version cannot be empty when '@' is used")
		}
		spec.Tool = id
		spec.Version = ver
	} else {
		parts := strings.Split(toolSpec, "@")
		if len(parts) > 2 {
			return MiseToolSpec{}, fmt.Errorf("tool specification can only contain one '@' character")
		}
		if parts[0] == "" {
			return MiseToolSpec{}, fmt.Errorf("tool name cannot be empty")
		}
		if len(parts) == 2 {
			if parts[1] == "" {
				return MiseToolSpec{}, fmt.Errorf("version cannot be empty when '@' is used")
			}
			spec.Version = parts[1]
		}
		spec.Tool = parts[0]
	}

	if err := validateMiseToolSpec(spec); err != nil {
		return MiseToolSpec{}, err
	}
	return spec, nil
}

// ValidateToolSpec validates a CLI tool specification string.
func (m *MisePlugin) ValidateToolSpec(toolSpec string) error {
	if _, err := parseToolOperand(toolSpec); err != nil {
		return fmt.Errorf("invalid tool specification format: %w", err)
	}
	return nil
}

func validateBackendToolID(backend, id string) error {
	if id == "" {
		return fmt.Errorf("backend tool identifier cannot be empty")
	}
	if strings.HasPrefix(id, "-") || strings.HasPrefix(id, "/") || strings.HasSuffix(id, "/") {
		return fmt.Errorf("invalid backend tool identifier: %s", id)
	}
	if backend == "npm" && strings.HasPrefix(id, "@") {
		scope, pkg, ok := strings.Cut(id[1:], "/")
		if !ok || strings.Contains(pkg, "/") || !backendSegmentRegex.MatchString(scope) || !backendSegmentRegex.MatchString(pkg) {
			return fmt.Errorf("invalid scoped npm package identifier: %s", id)
		}
		return nil
	}
	for _, seg := range strings.Split(id, "/") {
		if !backendSegmentRegex.MatchString(seg) {
			return fmt.Errorf("invalid backend tool identifier segment %q", seg)
		}
	}
	return nil
}

func validateToolVersion(version string) error {
	if version == "" {
		return fmt.Errorf("version cannot be empty when '@' is used")
	}
	// Version can be a named alias mise resolves itself, such as
	// "latest", "lts", "lts-iron", "stable" or "temurin-21".
	if aliasRegex.MatchString(version) {
		return nil
	}
	if !versionRegex.MatchString(version) {
		return fmt.Errorf("invalid version format")
	}
	return nil
}

// ValidateShellType validates shell type to ensure it's supported.
func (m *MisePlugin) ValidateShellType(shellType string) error {
	if shellType == "" {
		return fmt.Errorf("shell type cannot be empty")
	}
	if strings.ContainsAny(shellType, ";|&`$(){}[]<>\\") {
		return fmt.Errorf("shell type contains invalid characters")
	}
	switch shellType {
	case "bash", "zsh", "fish":
		return nil
	default:
		return fmt.Errorf("unsupported shell type: %s (supported: bash, zsh, fish)", shellType)
	}
}

// ValidateCommandArg validates individual command arguments.
func (m *MisePlugin) ValidateCommandArg(arg string) error {
	if arg == "" {
		return fmt.Errorf("argument cannot be empty")
	}
	for _, r := range arg {
		if r == 0 {
			return fmt.Errorf("argument contains null bytes")
		}
	}
	dangerousChars := []string{";", "&", "|", "`", "$", "(", ")", "<", ">"}
	for _, char := range dangerousChars {
		if strings.Contains(arg, char) {
			return fmt.Errorf("argument contains potentially dangerous character: %s", char)
		}
	}
	return nil
}

// ValidateEnvironmentVar validates environment variable names.
func (m *MisePlugin) ValidateEnvironmentVar(varName string) error {
	if varName == "" {
		return fmt.Errorf("environment variable name cannot be empty")
	}
	envVarRegex := regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	if !envVarRegex.MatchString(varName) {
		return fmt.Errorf("invalid environment variable name: must start with letter or underscore and contain only letters, numbers, and underscores")
	}
	return nil
}
