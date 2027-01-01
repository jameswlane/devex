package config

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
)

// ApplicationsList returns the applications list of the CLI config file.
// Viper lower-cases every key it loads. That is harmless for the fields of a
// definition, but the keys below alias are names that someone types, so they
// are taken from the file as written. Everything else stays as Viper has it.
func ApplicationsList() any {
	listed := viper.Get("applications")
	if written, ok := valueOf(writtenSettings(viper.ConfigFileUsed()), "applications"); ok {
		return withWrittenAliases(listed, written)
	}
	return listed
}

// writtenSettings reads a config file without Viper. It is nil when the file
// can't be read: Viper, which loads it too, reports that.
func writtenSettings(file string) map[string]any {
	if file == "" {
		return nil
	}
	data, err := configoverlay.ReadFile(file)
	if err != nil {
		return nil
	}
	var values map[string]any
	if strings.EqualFold(filepath.Ext(file), ".toml") {
		err = toml.Unmarshal(data, &values)
	} else {
		err = yaml.Unmarshal(data, &values) // JSON is YAML too
	}
	if err != nil {
		return nil
	}
	return values
}

// valueOf finds key in any case. It reports false when the file has it twice.
func valueOf(values map[string]any, key string) (any, bool) {
	var found any
	count := 0
	for name, value := range values {
		if strings.EqualFold(name, key) {
			found = value
			count++
		}
	}
	return found, count == 1
}

// withWrittenAliases returns loaded with the aliases that written has in the
// same place. It doesn't change loaded, which belongs to Viper.
func withWrittenAliases(loaded, written any) any {
	switch value := loaded.(type) {
	case []any:
		original, ok := written.([]any)
		if !ok || len(original) != len(value) {
			return loaded
		}
		result := make([]any, len(value))
		for i := range value {
			result[i] = withWrittenAliases(value[i], original[i])
		}
		return result
	case map[string]any:
		original, ok := stringKeys(written)
		if !ok {
			return loaded
		}
		result := make(map[string]any, len(value))
		for key, item := range value {
			result[key] = item
			from, ok := valueOf(original, key)
			if !ok {
				continue
			}
			if key != "alias" {
				result[key] = withWrittenAliases(item, from)
			} else if aliases, ok := stringKeys(from); ok && sameAliases(item, aliases) {
				result[key] = aliases
			}
		}
		return result
	}
	return loaded
}

// sameAliases reports whether loaded is what Viper makes of written. It isn't
// when the file changed after it was loaded, or a setting replaces the list.
func sameAliases(loaded any, written map[string]any) bool {
	lowered, ok := loaded.(map[string]any)
	if !ok {
		return false
	}
	matched := map[string]bool{}
	names := map[string]bool{}
	for name, value := range written {
		key := strings.ToLower(name)
		names[key] = true
		// Of names that differ only in case, Viper keeps one.
		if kept, ok := lowered[key]; ok && fmt.Sprint(kept) == fmt.Sprint(value) {
			matched[key] = true
		}
	}
	return len(matched) == len(lowered) && len(names) == len(lowered)
}

// stringKeys returns a mapping with its keys as text. YAML gives one with a
// key such as 1 or true as map[any]any.
func stringKeys(value any) (map[string]any, bool) {
	switch mapping := value.(type) {
	case map[string]any:
		return mapping, true
	case map[any]any:
		result := make(map[string]any, len(mapping))
		for key, item := range mapping {
			result[fmt.Sprint(key)] = item // as Viper does
		}
		return result, true
	}
	return nil, false
}
