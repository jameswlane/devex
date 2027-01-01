package shellrc

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"

	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/state/records"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

const recordKind = "shell-lines"

// record is what the installs of one application did to the startup files.
type record struct {
	// Added holds the lines they put in the DevEx block. A line that was there
	// already, such as one from devex setup, isn't theirs.
	Added Actions `json:"added"`
	// Retired holds the added lines that a later install took out or handed
	// over. If one is in the block again, the user, an undo or devex setup put it
	// there: a reinstall leaves it, only uninstall removes it.
	Retired Actions `json:"retired,omitzero"`
	// Registered is set once an install that keeps this record is complete.
	Registered bool `json:"registered"`
}

// loadRecord returns app's record and a function that saves it.
func loadRecord(app string) (record, bool, func(record) error, error) {
	var rec record
	home, err := userHome()
	if err != nil {
		return rec, false, nil, err
	}
	dir := records.Dir(home, recordKind)
	found, err := records.Load(home, dir, app, &rec)
	if err != nil {
		return rec, false, nil, fmt.Errorf("read the recorded startup lines of %s: %w", app, err)
	}
	return rec, found, func(rec record) error {
		if err := records.Save(home, dir, app, rec); err != nil {
			return fmt.Errorf("record the startup lines of %s: %w", app, err)
		}
		return nil
	}, nil
}

// userHome returns the home whose startup files ApplyHook changes.
func userHome() (string, error) {
	user, err := homeowner.InvokingUser()
	if err != nil {
		return "", err
	}
	if user != nil {
		return user.HomeDir, nil
	}
	return os.UserHomeDir()
}

// Declared returns the shell_init and alias lines and PATH directories in hooks.
func Declared(hooks []types.InstallCommand) Actions {
	var actions Actions
	for _, hook := range hooks {
		init := map[string][]string{}
		for shell, line := range hook.ShellInit {
			init[shell] = []string{line}
		}
		for _, name := range slices.Sorted(maps.Keys(hook.Alias)) {
			for _, shell := range shells {
				init[shell] = append(init[shell], aliasEntry(shell, name, hook.Alias[name]))
			}
		}
		actions.Add(Actions{Init: init, Dirs: hook.Path})
	}
	return actions
}

// Install is InstallHook for shell_init lines and PATH directories.
func Install(ctx context.Context, app string, init map[string]string, dirs []string) error {
	return InstallHook(ctx, app, types.InstallCommand{ShellInit: init, Path: dirs})
}

// InstallHook is ApplyHook for an application: it also records the lines it
// adds, so that uninstall can remove them once app no longer declares them. The
// record comes first, so that an interrupted install leaves no unrecorded line.
func InstallHook(ctx context.Context, app string, hook types.InstallCommand) error {
	rec, _, save, err := loadRecord(app)
	if err != nil {
		return err
	}
	plan, err := PreviewHook(ctx, hook)
	if err != nil {
		return err
	}
	if err := rec.own(plan.added()); err != nil {
		return err
	}
	if err := save(rec); err != nil {
		return err
	}
	_, err = ApplyHook(ctx, hook)
	return err
}

// Register completes an install of app that replaces an earlier definition. If
// that one was installed before DevEx kept records, its lines count as added.
func Register(app string, earlier Actions) error {
	rec, found, save, err := loadRecord(app)
	if err != nil || rec.Registered || (!found && earlier.Empty()) {
		return err
	}
	rec.Added.Add(earlier)
	rec.Registered = true
	return save(rec)
}

// own adds lines that are app's from now on.
func (r *record) own(lines Actions) error {
	home, err := userHome()
	if err != nil {
		return err
	}
	r.Added.Add(lines)
	r.Retired = r.Retired.without(lines, home)
	return nil
}

// retire marks lines as no longer app's own.
func retire(app string, lines Actions) error {
	rec, _, save, err := loadRecord(app)
	if err != nil {
		return err
	}
	rec.Retired.Add(lines)
	return save(rec)
}

// Current returns the lines that app's installs added and that a reinstall
// hasn't taken out since.
func Current(app string) (Actions, error) { return RecordedForPreview(app, Actions{}) }

// Recorded returns all lines that app's installs ever added.
func Recorded(app string) (Actions, error) {
	rec, _, _, err := loadRecord(app)
	return rec.Added, err
}

// RecordedForPreview returns the lines Current would return after Register
// completes for app, without modifying the record on disk.
func RecordedForPreview(app string, earlier Actions) (Actions, error) {
	rec, _, _, err := loadRecord(app)
	if err != nil {
		return Actions{}, err
	}
	if !rec.Registered && !earlier.Empty() {
		rec.Added.Add(earlier)
	}
	home, err := userHome()
	if err != nil {
		return Actions{}, err
	}
	return rec.Added.without(rec.Retired, home), nil
}

// handOverLines records the lines that to declares too as to's own, for when
// another application leaves them.
func handOverLines(lines Actions, to string, declared Actions, home string) error {
	shared := declared.in(lines, home)
	if shared.Empty() {
		return nil
	}
	return Assign(to, shared)
}

// Assign records lines that are in the startup files as app's own.
func Assign(app string, lines Actions) error {
	rec, _, save, err := loadRecord(app)
	if err != nil {
		return err
	}
	if err := rec.own(lines); err != nil {
		return err
	}
	return save(rec)
}

// Forget removes app's record, but no lines.
func Forget(app string) error {
	home, err := userHome()
	if err != nil {
		return err
	}
	return records.Remove(home, records.Dir(home, recordKind), app)
}

// Matching returns the subset of a whose entries appear in removed.
func (a Actions) Matching(removed []Removed) Actions {
	if len(removed) == 0 {
		return Actions{}
	}
	home, err := userHome()
	if err != nil {
		return Actions{}
	}
	present := map[string]bool{}
	for _, file := range removed {
		for _, entry := range file.Entries {
			present[filepath.Base(file.Path)+"\x00"+EntryKey(entry)] = true
		}
	}
	has := func(one Actions, shell string) bool {
		base := filepath.Base(startupFile("", shell))
		return slices.ContainsFunc(actionEntries(one, shell, home), func(entry string) bool {
			return present[base+"\x00"+EntryKey(entry)]
		})
	}
	return a.filter(has, func(one Actions) bool {
		return slices.ContainsFunc(shells, func(shell string) bool { return has(one, shell) })
	})
}

// filter returns the lines for which line and the directories for which dir
// report true. Both get an Actions with only that entry.
func (a Actions) filter(line func(one Actions, shell string) bool, dir func(one Actions) bool) Actions {
	var out Actions
	for _, shell := range shells {
		for _, entry := range a.Init[shell] {
			if one := (Actions{Init: map[string][]string{shell: {entry}}}); line(one, shell) {
				out.Add(one)
			}
		}
	}
	for _, entry := range a.Dirs {
		if one := (Actions{Dirs: []string{entry}}); dir(one) {
			out.Add(one)
		}
	}
	return out
}

func actionMatches(one, target Actions, shell, home string) bool {
	written := actionEntries(target, shell, home)
	return slices.ContainsFunc(actionEntries(one, shell, home), func(entry string) bool {
		return slices.ContainsFunc(written, func(other string) bool { return EntryKey(entry) == EntryKey(other) })
	})
}

// in returns a's actions that write a line which b's actions write too.
func (a Actions) in(b Actions, home string) Actions {
	matches := func(one Actions, shell string) bool { return actionMatches(one, b, shell, home) }
	return a.filter(matches, func(one Actions) bool {
		return slices.ContainsFunc(shells, func(shell string) bool { return matches(one, shell) })
	})
}

// without returns a's actions that b does not write.
func (a Actions) without(b Actions, home string) Actions {
	missing := func(one Actions, shell string) bool { return !actionMatches(one, b, shell, home) }
	return a.filter(missing, func(one Actions) bool {
		return slices.ContainsFunc(shells, func(shell string) bool { return missing(one, shell) })
	})
}

// added returns the actions that write a line.
func (p Preview) added() Actions {
	var actions Actions
	for _, action := range p.Actions {
		switch {
		case action.Present:
		case action.Dir != "":
			actions.Add(Actions{Dirs: []string{action.Dir}})
		default:
			for _, shell := range shells {
				if filepath.Base(startupFile("", shell)) == filepath.Base(p.File) {
					actions.Add(Actions{Init: map[string][]string{shell: {action.Entry}}})
				}
			}
		}
	}
	return actions
}

// NewHook returns only startup entries that weren't declared before. Compare
// the shell's actual entries so changing the spelling of HOME isn't an addition.
func NewHook(hook types.InstallCommand, earlier Actions) (types.InstallCommand, error) {
	home, err := userHome()
	if err != nil {
		return types.InstallCommand{}, err
	}
	added := Declared([]types.InstallCommand{{ShellInit: hook.ShellInit, Path: hook.Path}}).without(earlier, home)
	result := types.InstallCommand{Path: added.Dirs}
	if len(added.Init) > 0 {
		result.ShellInit = make(map[string]string, len(added.Init))
		for shell, lines := range added.Init {
			result.ShellInit[shell] = lines[0]
		}
	}
	for name, value := range hook.Alias {
		one := types.InstallCommand{Alias: map[string]string{name: value}}
		if Declared([]types.InstallCommand{one}).without(earlier, home).Empty() {
			continue
		}
		if result.Alias == nil {
			result.Alias = map[string]string{}
		}
		result.Alias[name] = value
	}
	return result, nil
}

// DropsEntries compares the lines a shell sees, including expanded PATH entries.
func (a Actions) DropsEntries(next Actions) (bool, error) {
	home, err := userHome()
	if err != nil {
		return false, err
	}
	return !a.without(next, home).Empty(), nil
}

// Inspect compares only lines DevEx owns. Directory records predate per-shell
// ownership, so a guard in any supported startup file accounts for a directory.
func (a Actions) Inspect(ctx context.Context, report func(path, entry string, edited bool, err error)) error {
	home, err := userHome()
	if err != nil {
		return err
	}
	found := map[string]bool{}
	selected := SelectedShell(ctx)
	declared, used := 0, slices.Contains(shells, selected)
	for _, shell := range shells {
		if len(a.Init[shell]) == 0 {
			continue
		}
		declared++
		_, entries, err := managed.Read(startupFile(home, shell))
		used = used || (err == nil && len(entries) > 0)
	}
	for _, shell := range shells {
		if len(a.Init[shell])+len(a.Dirs) == 0 {
			continue
		}
		path := startupFile(home, shell)
		_, entries, err := managed.Read(path)
		if err != nil {
			report(path, "", false, err)
			continue
		}
		// An older install is recorded for every shell its hook supports, used or
		// not. When nothing tells which shell is in use, the lines are gone from all.
		if used && declared > 1 && shell != selected && len(entries) == 0 {
			continue
		}
		for _, entry := range a.Init[shell] {
			if !hasEntry(entries, entry) {
				alias := strings.HasPrefix(entry, "alias ") || strings.HasPrefix(entry, "abbr ")
				report(path, entry, alias && managed.Conflicts(strings.Join(entries, "\n"), entry), nil)
			}
		}
		for _, dir := range a.Dirs {
			forms := actionEntries(Actions{Dirs: []string{dir}}, shell, home)
			found[dir] = found[dir] || slices.ContainsFunc(forms, func(line string) bool { return hasEntry(entries, line) })
		}
	}
	for _, dir := range a.Dirs {
		if !found[dir] {
			report(startupFile(home, selected), "PATH "+dir, false, nil)
		}
	}
	return nil
}

func hasEntry(entries []string, want string) bool {
	return slices.ContainsFunc(entries, func(line string) bool { return EntryKey(line) == EntryKey(want) })
}
