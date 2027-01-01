package commands

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// planAddition resolves catalog references without changing configuration or history.
// Unknown dependencies remain native packages, matching the shared validator.
func planAddition(ctx context.Context, settings config.CrossPlatformSettings, name string) ([]types.CrossPlatformApp, error) {
	configured, err := config.LoadApplicationConfigs(settings.GetConfigDir())
	if err != nil {
		return nil, err
	}
	catalog := append(settings.GetAllApps(), configured...)
	index := map[string]types.CrossPlatformApp{}
	present := map[string]bool{}
	for _, app := range catalog {
		index[strings.ToLower(app.Name)] = app
	}
	for _, app := range catalog {
		for _, opt := range app.Install {
			cmd := opt.InstallCommand()
			if len(strings.Fields(cmd)) == 1 {
				key := strings.ToLower(cmd)
				if _, exists := index[key]; !exists {
					index[key] = app
				}
			}
		}
	}
	for _, app := range configured {
		present[strings.ToLower(app.Name)] = true
	}
	target, found := index[strings.ToLower(name)]
	if !found {
		return nil, fmt.Errorf("application %q not found in catalog", name)
	}
	if present[strings.ToLower(target.Name)] {
		return nil, fmt.Errorf("application %q is already in your configuration", name)
	}
	depAliases := types.DependencyAliases(catalog)
	var plan []types.CrossPlatformApp
	visited := map[string]bool{}
	var visit func(types.CrossPlatformApp) error
	visit = func(app types.CrossPlatformApp) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		key := strings.ToLower(app.Name)
		if visited[key] {
			return nil
		}
		visited[key] = true
		visitDeps := func(deps []string) error {
			for _, dep := range deps {
				depKey := strings.ToLower(strings.TrimSpace(dep))
				candidate, ok := index[depKey]
				if !ok {
					if canonical, aliased := depAliases[depKey]; aliased {
						candidate, ok = index[strings.ToLower(canonical)]
					}
				}
				if ok && !strings.EqualFold(candidate.Name, app.Name) {
					if err := visit(candidate); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if err := visitDeps(app.DependsOn); err != nil {
			return err
		}
		for _, opt := range app.Install {
			if err := visitDeps(opt.DependsOn); err != nil {
				return err
			}
		}
		if !present[key] {
			plan = append(plan, app)
		}
		return nil
	}
	if err := visit(target); err != nil {
		return nil, err
	}
	if err := checkPlanCollisions(settings, configured, plan, nil); err != nil {
		return nil, err
	}
	if err := validatePlan(ctx, settings, configured, plan, false); err != nil {
		return nil, err
	}
	return plan, nil
}

// checkPlanCollisions preflights destination collisions before backup/undo state
// is created. Applications named in replacing may overwrite their own files.
func checkPlanCollisions(settings config.CrossPlatformSettings, configured, plan []types.CrossPlatformApp, replacing map[string]bool) error {
	claims := configPathClaims{}
	for _, app := range plan {
		path, err := applicationConfigPath(settings.GetConfigDir(), "applications", app.Category, app.Name)
		if err != nil {
			return err
		}
		if err := claims.claim(settings.GetConfigDir(), path, app.Name); err != nil {
			return err
		}
		if _, err := configoverlay.Stat(path); err == nil {
			if replacing[strings.ToLower(app.Name)] {
				if owned, ownedErr := fileDefinesApplication(path, app.Name); ownedErr == nil && owned {
					continue
				}
			}
			return fmt.Errorf("configuration path %s already exists; rename the existing file or change the application's name or category, then retry", path)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	// Also check for collisions with legacy files that migration will materialize.
	for _, app := range configured {
		if replacing[strings.ToLower(app.Name)] {
			continue
		}
		oldPath, _ := applicationConfigPath(settings.GetConfigDir(), "applications", app.Category, app.Name)
		for _, added := range plan {
			newPath, _ := applicationConfigPath(settings.GetConfigDir(), "applications", added.Category, added.Name)
			if filepath.Clean(oldPath) == filepath.Clean(newPath) {
				return fmt.Errorf("configuration path %s already exists; rename the existing file before adding %q", newPath, added.Name)
			}
		}
	}
	return nil
}

// validatePlan serializes candidates so required-field checks use the same
// schema path as disk config, then validates their effective merge. Replacements
// take the highest precedence so the old definition cannot shadow the candidate.
func validatePlan(ctx context.Context, settings config.CrossPlatformSettings, configured, plan []types.CrossPlatformApp, replacing bool) error {
	staged, err := os.MkdirTemp("", "devex-add-validation-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staged)
	sources := map[string]string{}
	for i, app := range append(append([]types.CrossPlatformApp{}, configured...), plan...) {
		path, err := applicationConfigPath(staged, "applications", app.Category, app.Name)
		if err != nil {
			return err
		}
		// Configured files can have any name, so two applications whose names
		// give the same path may both be there already.
		realPath := strings.Replace(path, staged, settings.GetConfigDir(), 1)
		path = filepath.Join(filepath.Dir(path), fmt.Sprintf("%04d-%s", i, filepath.Base(path)))
		sources[path] = realPath
		if err := writeNewApplicationConfig(app, path); err != nil {
			return err
		}
	}
	candidate := config.CrossPlatformSettings{HomeDir: settings.HomeDir, ApplicationOverrides: []types.CrossPlatformApp{}}
	dirs := config.EffectiveConfigDirs(settings)
	if replacing {
		dirs = append(dirs, staged)
	} else {
		dirs = append([]string{dirs[0], staged}, dirs[1:]...)
	}
	// Validate the serialized selection independently, then its effective merge.
	result, err := config.ValidateConfigDirs(ctx, candidate, []string{staged}, false)
	if err == nil && result.Valid {
		result, err = config.ValidateConfigDirs(ctx, candidate, dirs, false)
	}
	if err != nil {
		return err
	}
	if !result.Valid {
		var messages []string
		for _, diagnostic := range result.Diagnostics {
			if diagnostic.Severity == config.SeverityError {
				if source, ok := sources[diagnostic.File]; ok {
					diagnostic.File = source
				}
				messages = append(messages, fmt.Sprintf("%s: %s: %s", diagnostic.File, diagnostic.Field, diagnostic.Message))
			}
		}
		return fmt.Errorf("configuration validation failed: %s", strings.Join(messages, "; "))
	}
	return nil
}
