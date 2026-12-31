package inventory

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	deverrors "github.com/jameswlane/devex/apps/cli/internal/errors"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConfigKey records which file listed the application when it was installed.
func ConfigKey(name string) string {
	return "installed-app-config:" + strings.ToLower(strings.TrimSpace(name))
}

// ConfigSource records the loaded file and the applications it names before
// platform filters and dependency expansion.
type ConfigSource struct {
	Path   string
	Listed map[string]bool
}

func ApplicationList(settings config.CrossPlatformSettings) ConfigSource {
	file := viper.ConfigFileUsed()
	if file == "" {
		return ConfigSource{}
	}
	path, err := filepath.Abs(file)
	if err != nil {
		return ConfigSource{}
	}
	source := ConfigSource{Path: path, Listed: map[string]bool{}}
	const key = "applications"
	if !viper.IsSet(key) {
		return source
	}
	lookup := types.InstallLookup(settings.GetAllApps())
	add := func(name string) {
		if app, ok := lookup(name); ok {
			name = app.Name
		}
		source.Listed[strings.ToLower(strings.TrimSpace(name))] = true
	}
	entries, mixed := viper.Get(key).([]any)
	if !mixed {
		for _, name := range viper.GetStringSlice(key) {
			add(name)
		}
		return source
	}
	for _, entry := range entries {
		name, _ := entry.(string)
		if def, ok := entry.(map[string]any); ok {
			name = definitionName(def)
		}
		add(name)
	}
	return source
}

// definitionName reads a name as the selection does, where 0123 is "83".
func definitionName(def map[string]any) string {
	var name string
	if data, err := yaml.Marshal(def["name"]); err == nil {
		if err := yaml.Unmarshal(data, &name); err != nil {
			return ""
		}
	}
	return name
}

// Register records a new install. Upgrades and backup restores refresh the
// installed definition directly, preserving the original configuration.
func (s ConfigSource) Register(ctx context.Context, repo types.Repository, app types.CrossPlatformApp, onReceiptError func(error)) error {
	if err := RegisterInstalled(ctx, repo, app, onReceiptError); err != nil || repo == nil {
		return err
	}
	var err error
	if s.Listed[strings.ToLower(strings.TrimSpace(app.Name))] {
		err = repo.Set(ConfigKey(app.Name), s.Path)
	} else {
		err = ClearConfig(repo, app.Name)
	}
	if err != nil {
		log.Warn("Could not record installation source", "app", app.Name, "error", err)
	}
	return nil
}

// ReadConfig returns an empty path for an application with no source.
func ReadConfig(repo ReceiptGetter, name string) (string, error) {
	source, err := repo.Get(ConfigKey(name))
	if errors.Is(err, deverrors.ErrKeyNotFound) || (err != nil && strings.HasPrefix(err.Error(), "key not found:")) {
		return "", nil
	}
	return source, err
}

// RestoreConfig puts back the source that a backup holds, which may be empty.
func RestoreConfig(repo types.Repository, name, source string) error {
	if source == "" {
		return ClearConfig(repo, name)
	}
	return repo.Set(ConfigKey(name), source)
}

// ClearConfig avoids creating an empty record for an unlisted application.
func ClearConfig(repo types.Repository, name string) error {
	if source, err := ReadConfig(repo, name); err != nil || source == "" {
		return err
	}
	return repo.Set(ConfigKey(name), "")
}

// Untrack removes the tracking row first. If it fails, keep the other records
// intact for a retry. A failure clearing the source must not block cleanup.
func Untrack(repo types.Repository, name string, clearRecords func() error) error {
	if err := repo.DeleteApp(name); err != nil {
		return fmt.Errorf("failed to remove installation record: %w", err)
	}
	var cleanupErr error
	if clearRecords != nil {
		cleanupErr = clearRecords()
	}
	if err := ClearConfig(repo, name); err != nil {
		return errors.Join(cleanupErr, fmt.Errorf("failed to clear installation source: %w", err))
	}
	return cleanupErr
}
