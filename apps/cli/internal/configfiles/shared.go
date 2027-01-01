package configfiles

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// planned application writes. An application in both slices also keeps the
// destinations that it already has. It never modifies the filesystem.
func SharedBetween(planned, installed []AppDestinations) []SharedDestination {
	resolved := newDestinationResolver()
	defer resolved.close()

	var groups []*destinationGroup
	for _, entry := range planned {
		groups = resolved.addApp(groups, entry, true)
	}
	for _, entry := range installed {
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
	return fmt.Sprintf("%s %s %s. A later install backs up the copy it replaces, so uninstalling them in the wrong order can bring back the wrong file. Give them separate destinations, keep one copy with conflict_choices, or uninstall them in reverse install order.", subject, verb, s.Destination)
}

// canonicalDest identifies a destination by its closest existing directory and
// the rest of its path. Comparing directories finds two paths to one folder.
// The file itself is compared by name only, because DevEx replaces that name:
// two hard links to one file are two destinations.
type canonicalDest struct {
	display   string
	existing  fs.FileInfo
	rest      string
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
	root      *os.Root
	caseCache map[string]bool
}

func newDestinationResolver() *destinationResolver {
	r := &destinationResolver{caseCache: make(map[string]bool)}
	home, err := utils.GetHomeDir()
	if err != nil || home == "" {
		return r
	}
	if root, err := os.OpenRoot(home); err == nil {
		r.home, r.root = home, root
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
	if appKey == "" {
		return groups
	}
	for _, raw := range entry.Destinations {
		canon, ok := r.canonicalize(raw)
		if !ok {
			continue
		}
		groups = mergeDestination(groups, canon, appKey, entry.Name, isPlanned)
	}
	return groups
}

// canonicalize resolves raw as a copy does. It reports false for a destination
// that a copy refuses, such as one outside HOME.
func (r *destinationResolver) canonicalize(raw string) (canonicalDest, bool) {
	expanded, err := Expand(raw)
	if err != nil || r.root == nil {
		return canonicalDest{}, false
	}
	rel, err := relativeDestination(r.home, expanded)
	if err != nil {
		return canonicalDest{}, false
	}
	dir, err := resolve(r.root, r.home, filepath.Dir(rel))
	if err != nil {
		return canonicalDest{}, false
	}
	path := filepath.Join(r.home, dir, filepath.Base(rel))
	info, parent, missing := closestExisting(filepath.Dir(path))
	if info == nil {
		return canonicalDest{}, false
	}
	return canonicalDest{
		display:   path,
		existing:  info,
		rest:      filepath.Join(missing, filepath.Base(path)),
		foldsCase: r.parentIgnoresCase(parent),
	}, true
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
	if !os.SameFile(a.existing, b.existing) {
		return false
	}
	return a.rest == b.rest || (a.foldsCase && strings.EqualFold(a.rest, b.rest))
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
