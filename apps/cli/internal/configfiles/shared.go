package configfiles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// SharedDestination describes a config_files destination written by more than
// one application.
type SharedDestination struct {
	Destination string
	Apps        []string
}

// AppDestinations pairs an application name with the destination paths it can
// write.
type AppDestinations struct {
	Name         string
	Destinations []string
}

// AppDestinationsFromApp extracts the config_files destinations of app's
// install option for the current platform.
func AppDestinationsFromApp(app types.CrossPlatformApp) AppDestinations {
	files := app.SelectedOption().ConfigFiles
	destinations := make([]string, 0, len(files))
	for _, file := range files {
		destinations = append(destinations, file.Destination)
	}
	return AppDestinations{Name: app.Name, Destinations: destinations}
}

// SharedDestinations returns every config_files destination written by more
// than one application on the current platform, with destinations and
// application names in a stable order. It never modifies the filesystem.
func SharedDestinations(apps []types.CrossPlatformApp) []SharedDestination {
	entries := make([]AppDestinations, 0, len(apps))
	for _, app := range apps {
		entries = append(entries, AppDestinationsFromApp(app))
	}
	return SharedBetween(entries, nil)
}

// SharedBetween returns every destination written by more than one application
// across planned and installed, keeping only destinations that at least one
// planned application writes. When an application appears in both slices, its
// planned destinations replace its installed ones. It never modifies the
// filesystem.
func SharedBetween(planned, installed []AppDestinations) []SharedDestination {
	resolved := newDestinationResolver()
	defer resolved.close()

	plannedSet := make(map[string]bool, len(planned))
	var groups []*destinationGroup
	for _, entry := range planned {
		key := normalizeAppKey(entry.Name)
		if key == "" {
			continue
		}
		plannedSet[key] = true
		groups = resolved.addApp(groups, entry, true)
	}
	for _, entry := range installed {
		key := normalizeAppKey(entry.Name)
		if key == "" || plannedSet[key] {
			continue
		}
		groups = resolved.addApp(groups, entry, false)
	}
	return collectSharedDestinations(groups)
}

// Warning formats s as a single-line warning describing why shared config_files
// destinations conflict and how to avoid restoring the wrong backup.
func (s SharedDestination) Warning() string {
	apps := s.Apps
	if len(apps) < 2 {
		return ""
	}
	subject := apps[0] + " and " + apps[1]
	verb := "can both write"
	if len(apps) > 2 {
		subject = strings.Join(apps[:len(apps)-1], ", ") + " and " + apps[len(apps)-1]
		verb = "can all write"
	}
	return fmt.Sprintf("%s %s %s. Each later install backs up the previous copy, so uninstalling them in the wrong order brings back the wrong file. Give them separate destinations, or uninstall them in reverse install order.", subject, verb, s.Destination)
}

type canonicalDest struct {
	display   string
	resolved  string
	existing  fs.FileInfo
	missing   string
	foldsCase bool
}

type destinationGroup struct {
	canon      canonicalDest
	display    string
	apps       map[string]string // normalized app key -> display name
	hasPlanned bool
}

type destinationResolver struct {
	home      string
	realHome  string
	root      *os.Root
	caseCache map[string]bool
}

func newDestinationResolver() *destinationResolver {
	r := &destinationResolver{caseCache: make(map[string]bool)}
	home, err := utils.GetHomeDir()
	if err != nil || home == "" {
		return r
	}
	r.home = filepath.Clean(home)
	r.realHome = realPath(r.home)
	if root, err := os.OpenRoot(r.home); err == nil {
		r.root = root
	}
	return r
}

func (r *destinationResolver) close() {
	if r.root != nil {
		_ = r.root.Close()
	}
}

func (r *destinationResolver) addApp(groups []*destinationGroup, entry AppDestinations, isPlanned bool) []*destinationGroup {
	appKey := normalizeAppKey(entry.Name)
	for _, raw := range entry.Destinations {
		canon, ok := r.canonicalize(raw)
		if !ok {
			continue
		}
		groups = mergeDestination(groups, canon, appKey, entry.Name, isPlanned)
	}
	return groups
}

func (r *destinationResolver) canonicalize(raw string) (canonicalDest, bool) {
	expanded, err := Expand(raw)
	if err != nil {
		return canonicalDest{}, false
	}
	resolved := r.resolvePath(expanded)
	display := r.displayPath(resolved)
	info, parent, missing := closestExisting(resolved)
	folds := false
	if info != nil && missing != "." {
		folds = r.parentIgnoresCase(parent)
	}
	return canonicalDest{
		display:   display,
		resolved:  resolved,
		existing:  info,
		missing:   missing,
		foldsCase: folds,
	}, true
}

func (r *destinationResolver) resolvePath(expanded string) string {
	resolved := expanded
	if r.root != nil {
		if inHome, ok := r.resolveInHome(expanded); ok {
			resolved = inHome
		}
	}
	return realPath(resolved)
}

func (r *destinationResolver) resolveInHome(expanded string) (string, bool) {
	for i, base := range []string{r.home, r.realHome} {
		if base == "" || (i > 0 && base == r.home) {
			continue
		}
		rel, err := filepath.Rel(base, expanded)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			continue
		}
		if target, err := resolve(r.root, base, rel); err == nil {
			return filepath.Join(base, target), true
		}
	}
	return "", false
}

func (r *destinationResolver) displayPath(resolved string) string {
	if r.home != "" && r.realHome != "" {
		if rel, err := filepath.Rel(r.realHome, resolved); err == nil && filepath.IsLocal(rel) && rel != "." {
			return filepath.Join(r.home, rel)
		}
	}
	return resolved
}

func (r *destinationResolver) parentIgnoresCase(parent string) bool {
	if folds, cached := r.caseCache[parent]; cached {
		return folds
	}
	folds := ignoresCase(parent)
	r.caseCache[parent] = folds
	return folds
}

func mergeDestination(groups []*destinationGroup, canon canonicalDest, appKey, appName string, isPlanned bool) []*destinationGroup {
	for _, g := range groups {
		if !sameCanonicalDest(g.canon, canon) {
			continue
		}
		if _, exists := g.apps[appKey]; !exists {
			g.apps[appKey] = appName
		}
		if canon.display < g.display {
			g.display = canon.display
		}
		if isPlanned {
			g.hasPlanned = true
		}
		return groups
	}
	return append(groups, &destinationGroup{
		canon:      canon,
		display:    canon.display,
		apps:       map[string]string{appKey: appName},
		hasPlanned: isPlanned,
	})
}

func sameCanonicalDest(a, b canonicalDest) bool {
	if a.existing != nil && b.existing != nil {
		if !os.SameFile(a.existing, b.existing) {
			return false
		}
		if a.missing == b.missing {
			return true
		}
		return (a.foldsCase || b.foldsCase) && strings.EqualFold(a.missing, b.missing)
	}
	if a.existing != nil || b.existing != nil {
		return false
	}
	if a.resolved == b.resolved {
		return true
	}
	return runtime.GOOS == "windows" && strings.EqualFold(a.resolved, b.resolved)
}

func collectSharedDestinations(groups []*destinationGroup) []SharedDestination {
	var out []SharedDestination
	for _, g := range groups {
		if !g.hasPlanned || len(g.apps) < 2 {
			continue
		}
		names := make([]string, 0, len(g.apps))
		for _, name := range g.apps {
			names = append(names, name)
		}
		slices.Sort(names)
		out = append(out, SharedDestination{
			Destination: g.display,
			Apps:        names,
		})
	}
	slices.SortFunc(out, func(a, b SharedDestination) int {
		return strings.Compare(a.Destination, b.Destination)
	})
	return out
}

func normalizeAppKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}
