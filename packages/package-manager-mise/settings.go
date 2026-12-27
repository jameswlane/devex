package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var miseSettingKeyRegex = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*(\.[a-zA-Z][a-zA-Z0-9_]*)*$`)

func validateMiseSettings(settings MiseSettings) error {
	for key, val := range settings.Settings {
		if !miseSettingKeyRegex.MatchString(key) {
			return fmt.Errorf("invalid mise setting key %q: must contain only letters, digits, underscores, and dots", key)
		}
		if _, err := formatMiseSettingValue(key, val); err != nil {
			return err
		}
	}
	if settings.WriteTargets != nil && settings.WriteTargets.Tools != "" {
		if err := validateMisePath("write_targets.tools", settings.WriteTargets.Tools); err != nil {
			return err
		}
	}
	for _, p := range settings.TrustedConfigPaths {
		if err := validateMisePath("trusted_config_paths", p); err != nil {
			return err
		}
	}
	return nil
}

func validateMisePath(field, raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("invalid %s: path cannot be empty", field)
	}
	if strings.TrimSpace(raw) != raw {
		return fmt.Errorf("invalid %s path %q: must not have leading or trailing whitespace", field, raw)
	}
	for _, r := range raw {
		if r == 0 || r < 32 {
			return fmt.Errorf("invalid %s path %q: contains control characters", field, raw)
		}
	}
	if hasPathTraversal(raw) {
		return fmt.Errorf("invalid %s path %q: path traversal ('..') is forbidden", field, raw)
	}
	return nil
}

func hasPathTraversal(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func expandHomePath(raw string) string {
	if raw == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			return home
		}
		return raw
	}
	if strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, raw[2:])
		}
	}
	return raw
}

func resolveWriteTargetTools(settings MiseSettings) string {
	if settings.WriteTargets == nil || strings.TrimSpace(settings.WriteTargets.Tools) == "" {
		return ""
	}
	return fromMiseDir(settings, expandHomePath(settings.WriteTargets.Tools))
}

func shellActivationEnabled(settings MiseSettings) bool {
	return settings.ShellActivation == nil || *settings.ShellActivation
}

func formatMiseSettingValue(key string, val any) (string, error) {
	if val == nil {
		return "", fmt.Errorf("invalid mise setting %q: value cannot be null", key)
	}
	switch v := val.(type) {
	case bool:
		return strconv.FormatBool(v), nil
	case string:
		for _, r := range v {
			if r == 0 || r < 32 {
				return "", fmt.Errorf("invalid mise setting %q: string value contains control characters", key)
			}
		}
		return v, nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("invalid mise setting %q: non-finite number", key)
		}
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case []string:
		for _, s := range v {
			for _, r := range s {
				if r == 0 || r < 32 {
					return "", fmt.Errorf("invalid mise setting %q: list value contains control characters", key)
				}
			}
		}
		return strings.Join(v, ","), nil
	case []any:
		parts := make([]string, 0, len(v))
		for _, elem := range v {
			s, err := formatMiseSettingScalar(key, elem)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return strings.Join(parts, ","), nil
	default:
		return "", fmt.Errorf("invalid mise setting %q: unsupported value type %T", key, val)
	}
}

func formatMiseSettingScalar(key string, val any) (string, error) {
	switch v := val.(type) {
	case bool:
		return strconv.FormatBool(v), nil
	case string:
		for _, r := range v {
			if r == 0 || r < 32 {
				return "", fmt.Errorf("invalid mise setting %q: list element contains control characters", key)
			}
		}
		return v, nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", fmt.Errorf("invalid mise setting %q: non-finite number", key)
		}
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	default:
		return "", fmt.Errorf("invalid mise setting %q: list elements must be strings, numbers, or booleans", key)
	}
}

// miseEnv builds the MISE_* environment variables derived from MiseSettings.
// Using MISE_* env vars keeps settings declarative, reversible, and scoped to
// each mise invocation without mutating the user's global config file.
func miseEnv(settings MiseSettings) ([]string, error) {
	if err := validateMiseSettings(settings); err != nil {
		return nil, err
	}
	var env []string
	if len(settings.Settings) > 0 {
		keys := make([]string, 0, len(settings.Settings))
		for k := range settings.Settings {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			val, err := formatMiseSettingValue(k, settings.Settings[k])
			if err != nil {
				return nil, err
			}
			envKey := "MISE_" + strings.ToUpper(strings.ReplaceAll(k, ".", "_"))
			env = append(env, envKey+"="+val)
		}
	}
	if len(settings.TrustedConfigPaths) > 0 {
		seen := make(map[string]bool)
		var paths []string
		addPath := func(p string) {
			if p == "" || seen[p] {
				return
			}
			seen[p] = true
			paths = append(paths, p)
		}
		if existing := os.Getenv("MISE_TRUSTED_CONFIG_PATHS"); existing != "" {
			for _, p := range filepath.SplitList(existing) {
				addPath(p)
			}
		}
		for _, raw := range settings.TrustedConfigPaths {
			addPath(expandHomePath(raw))
		}
		if len(paths) > 0 {
			env = append(env, "MISE_TRUSTED_CONFIG_PATHS="+strings.Join(paths, string(os.PathListSeparator)))
		}
	}
	return env, nil
}

// mergeEnv returns base with overrides applied (replacing any existing entry
// with the same key).
func mergeEnv(base, overrides []string) []string {
	if len(overrides) == 0 {
		return base
	}
	overrideKeys := make(map[string]bool, len(overrides))
	for _, entry := range overrides {
		if k, _, ok := strings.Cut(entry, "="); ok {
			overrideKeys[k] = true
		}
	}
	merged := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		if k, _, ok := strings.Cut(entry, "="); ok && overrideKeys[k] {
			continue
		}
		merged = append(merged, entry)
	}
	return append(merged, overrides...)
}
