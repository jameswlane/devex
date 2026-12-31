package inventory

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/errors"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConfigKey records which file listed the application when it was installed.
func ConfigKey(name string) string {
	return "installed-app-config:" + strings.ToLower(strings.TrimSpace(name))
}

// ApplicationList reads names from the loaded list before any platform filters
// or dependency expansion. A file with no list still identifies a configuration.
func ApplicationList() (string, map[string]bool) {
	file := viper.ConfigFileUsed()
	if file == "" {
		return "", nil
	}
	path, err := filepath.Abs(file)
	if err != nil {
		return "", nil
	}
	listed := map[string]bool{}
	const key = "applications"
	entries, mixed := viper.Get(key).([]any)
	if !mixed {
		for _, name := range viper.GetStringSlice(key) {
			listed[strings.ToLower(strings.TrimSpace(name))] = true
		}
		return path, listed
	}
	for _, entry := range entries {
		name, _ := entry.(string)
		if def, ok := entry.(map[string]any); ok {
			name, _ = def["name"].(string)
		}
		listed[strings.ToLower(strings.TrimSpace(name))] = true
	}
	return path, listed
}

func recordConfig(repo types.Repository, name string) error {
	path, listed := ApplicationList()
	if !listed[strings.ToLower(strings.TrimSpace(name))] {
		return ClearConfig(repo, name)
	}
	return repo.Set(ConfigKey(name), path)
}

// ReadConfig returns an empty path for an application with no source.
func ReadConfig(repo ReceiptGetter, name string) (string, error) {
	source, err := repo.Get(ConfigKey(name))
	if errors.Is(err, errors.ErrKeyNotFound) || (err != nil && strings.HasPrefix(err.Error(), "key not found:")) {
		return "", nil
	}
	return source, err
}

// ClearConfig avoids creating an empty record for an unlisted application.
func ClearConfig(repo types.Repository, name string) error {
	if source, err := ReadConfig(repo, name); err == nil && source == "" {
		return nil
	}
	return repo.Set(ConfigKey(name), "")
}

// Untrack also clears the source on paths that undo only the tracking row.
func Untrack(repo types.Repository, name string) error {
	if err := repo.DeleteApp(name); err != nil {
		return fmt.Errorf("failed to remove installation record: %w", err)
	}
	if err := ClearConfig(repo, name); err != nil {
		return fmt.Errorf("failed to clear installation source: %w", err)
	}
	return nil
}
