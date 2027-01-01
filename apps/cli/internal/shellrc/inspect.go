package shellrc

import (
	"context"
	"slices"
	"strings"

	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

// startup is the DevEx block of one startup file.
type startup struct {
	shell, path string
	entries     []string
	err         error
}

func readStartup(shell, path string) startup {
	_, entries, err := managed.Read(path)
	return startup{shell: shell, path: path, entries: entries, err: err}
}

func (s startup) has(want string) bool {
	return slices.ContainsFunc(s.entries, func(line string) bool { return EntryKey(s.path, line) == EntryKey(s.path, want) })
}

func (s startup) hasDir(dir, home string) bool {
	return slices.ContainsFunc(actionEntries(Actions{Dirs: []string{dir}}, s.shell, home), s.has)
}

// Inspect compares only lines DevEx owns. Directory records predate per-shell
// ownership, so a guard in any supported startup file accounts for a directory.
func (a Actions) Inspect(ctx context.Context, report func(path, entry string, edited bool, err error)) error {
	home, err := userHome()
	if err != nil {
		return err
	}
	var files []startup
	for _, shell := range unixShells {
		if len(a.Init[shell])+len(a.Dirs) > 0 {
			files = append(files, readStartup(shell, startupFile(home, shell)))
		}
	}
	gone := missingDirs(a.Dirs, files, home)
	// Asking PowerShell takes a moment, so only do it for lines it may hold.
	current, old, profileErr := a.startupProfiles(ctx, home, gone)
	if profileErr != nil {
		report("", "", false, profileErr)
	}
	files = append(files, current...)
	a.inspectLines(SelectedShell(ctx), files, report)
	if profileErr != nil {
		return nil // The directories may be in a profile.
	}
	for _, dir := range missingDirs(gone, append(current, old...), home) {
		for _, path := range selectedFiles(SelectedShell(ctx), home, current) {
			report(path, "PATH "+dir, false, nil)
		}
	}
	return nil
}

// startupProfiles reads the profiles that may hold a's lines or dirs: those
// PowerShell loads now, and those from before its profile folder moved.
func (a Actions) startupProfiles(ctx context.Context, home string, dirs []string) (current, old []startup, err error) {
	paths, err := removalProfiles(ctx, home, Actions{Init: map[string][]string{PowerShell: a.Init[PowerShell]}, Dirs: dirs, profileAliases: a.profileAliases})
	if err != nil || len(paths) == 0 {
		return nil, nil, err
	}
	editions, err := installedEditions(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, path := range paths {
		file := readStartup(PowerShell, path)
		if slices.ContainsFunc(editions, func(e powershell.Edition) bool { return e.Profile == path }) {
			current = append(current, file)
		} else {
			old = append(old, file)
		}
	}
	return current, old, nil
}

func missingDirs(dirs []string, files []startup, home string) []string {
	var missing []string
	for _, dir := range dirs {
		if !slices.ContainsFunc(files, func(file startup) bool { return file.hasDir(dir, home) }) {
			missing = append(missing, dir)
		}
	}
	return missing
}

// selectedFiles returns where a directory for the selected shell belongs, or an
// empty path when that isn't known.
func selectedFiles(selected, home string, profiles []startup) []string {
	if selected != PowerShell || len(profiles) == 0 {
		return []string{startupFile(home, selected)}
	}
	var paths []string
	for _, file := range profiles {
		paths = append(paths, file.path)
	}
	return paths
}

func (a Actions) inspectLines(selected string, files []startup, report func(path, entry string, edited bool, err error)) {
	// PowerShell has two profiles: a block in either means that it is in use.
	inUse := map[string]bool{}
	for _, file := range files {
		inUse[file.shell] = inUse[file.shell] || len(file.entries) > 0
	}
	declared, used := 0, slices.Contains(shells(), selected)
	for shell, lines := range a.Init {
		if len(lines) > 0 {
			declared++
			used = used || inUse[shell]
		}
	}
	for _, file := range files {
		if file.err != nil {
			report(file.path, "", false, file.err)
			continue
		}
		// An older install is recorded for every shell its hook supports, used or
		// not. When nothing tells which shell is in use, the lines are gone from all.
		if used && declared > 1 && file.shell != selected && !inUse[file.shell] {
			continue
		}
		dialect := managed.ForPath(file.path)
		for _, entry := range a.Init[file.shell] {
			if !file.has(entry) {
				report(file.path, entry, dialect.IsAlias(entry) && dialect.Conflicts(strings.Join(file.entries, "\n"), entry), nil)
			}
		}
	}
}
