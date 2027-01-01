package shellrc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

// ProfileName is the CurrentUserCurrentHost profile of both console editions.
// Only PowerShell knows its directory.
const ProfileName = "Microsoft.PowerShell_profile.ps1"
const profileKind = "shell-profiles"

type restoreProfileKey struct{}

// WithProfile limits rollback to one profile, verified against the current
// host answers. A backup must never supply an arbitrary write destination.
func WithProfile(ctx context.Context, path string) context.Context {
	return context.WithValue(WithShell(ctx, PowerShell), restoreProfileKey{}, path)
}

func installedEditions(ctx context.Context) ([]powershell.Edition, error) {
	editions, err := powershell.Editions(ctx)
	if err == nil && len(editions) == 0 {
		err = fmt.Errorf("no installed PowerShell edition could be queried")
	}
	if path, ok := ctx.Value(restoreProfileKey{}).(string); ok && err == nil {
		for _, edition := range editions {
			if edition.Profile == path {
				return []powershell.Edition{edition}, nil
			}
		}
		return nil, fmt.Errorf("refusing to restore %q: not a current PowerShell profile", path)
	}
	return editions, err
}

// HasProfileHistory lets setup snapshot profiles even after the user switches
// shells: a changed application can retire a previously installed line.
func HasProfileHistory(home string) bool {
	if !windows {
		return false
	}
	var paths []string
	found, _ := records.Load(home, records.Dir(home, profileKind), PowerShell, &paths)
	return found
}

// Remember paths before the write, just like the application's line record.
// All applications share the list so handing a line over preserves its history.
func rememberProfile(home, path string) error {
	dir := records.Dir(home, profileKind)
	paths := make([]string, 0, 1)
	_, err := records.Load(home, dir, PowerShell, &paths)
	if err != nil || slices.Contains(paths, path) {
		return err
	}
	return records.Save(home, dir, PowerShell, append(paths, path))
}

func removalProfiles(ctx context.Context, home string, remove Actions) ([]string, error) {
	if !windows || (len(remove.Init[PowerShell]) == 0 && len(remove.Dirs) == 0) {
		return nil, nil
	}
	var recorded []string
	found, err := records.Load(home, records.Dir(home, profileKind), PowerShell, &recorded)
	if err != nil {
		return nil, err
	}
	if !found && !slices.ContainsFunc(remove.Init[PowerShell], func(line string) bool {
		return !slices.Contains(remove.profileAliases, line)
	}) {
		return nil, nil
	}
	return profiles(ctx, recorded)
}

// Profiles returns every profile that may hold DevEx lines: the current ones,
// then those that DevEx wrote before PowerShell's profile folder moved.
// With an error, it returns the profiles it could confirm.
func Profiles(ctx context.Context, home string) ([]string, error) {
	var recorded []string
	_, loadErr := records.Load(home, records.Dir(home, profileKind), PowerShell, &recorded)
	paths, err := profiles(ctx, recorded)
	return paths, errors.Join(loadErr, err)
}

func profiles(ctx context.Context, recorded []string) ([]string, error) {
	editions, err := installedEditions(ctx)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range editions {
		paths = append(paths, e.Profile)
	}
	for _, path := range recorded {
		if slices.Contains(paths, path) {
			continue
		}
		ok, err := oldProfile(path)
		if err != nil {
			return paths, err
		}
		if ok {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func oldProfile(path string) (bool, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || !strings.EqualFold(filepath.Base(path), ProfileName) {
		return false, fmt.Errorf("refusing invalid recorded PowerShell profile %q", path)
	}
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("recorded PowerShell profile %q is not a regular file", path)
	}
	return true, nil
}
