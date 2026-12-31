package shellrc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"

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

// userHome returns the home whose startup files ApplyActions changes.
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

// Declared returns the shell_init lines and PATH directories in hooks.
func Declared(hooks []types.InstallCommand) Actions {
	var actions Actions
	for _, hook := range hooks {
		init := map[string][]string{}
		for shell, line := range hook.ShellInit {
			init[shell] = []string{line}
		}
		actions.Add(Actions{Init: init, Dirs: hook.Path})
	}
	return actions
}

// Install is ApplyActions for an application: it also records the lines it
// adds, so that uninstall can remove them once app no longer declares them. The
// record comes first, so that an interrupted install leaves no unrecorded line.
func Install(ctx context.Context, app string, init map[string]string, dirs []string) error {
	rec, _, save, err := loadRecord(app)
	if err != nil {
		return err
	}
	plan, err := PreviewActions(ctx, init, dirs)
	if err != nil {
		return err
	}
	rec.Added.Add(plan.added())
	if err := save(rec); err != nil {
		return err
	}
	_, err = ApplyActions(ctx, init, dirs)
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

// Recorded returns the lines that app's installs added.
func Recorded(app string) (Actions, error) {
	rec, _, _, err := loadRecord(app)
	return rec.Added, err
}

// RecordedForPreview returns the lines Recorded would return after Register
// completes for app, without modifying the record on disk.
func RecordedForPreview(app string, earlier Actions) (Actions, error) {
	rec, _, _, err := loadRecord(app)
	if err != nil {
		return Actions{}, err
	}
	if !rec.Registered && !earlier.Empty() {
		rec.Added.Add(earlier)
	}
	return rec.Added, nil
}

// HandOver records the lines that from added and to declares as to's own, for
// when from is uninstalled and leaves them for to.
func HandOver(from, to string, declared Actions) error {
	added, err := Recorded(from)
	if err != nil {
		return err
	}
	home, err := userHome()
	if err != nil {
		return err
	}
	return handOverLines(added, to, declared, home)
}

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
	rec.Added.Add(lines)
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
	var out Actions
	for _, shell := range shells {
		for _, line := range a.Init[shell] {
			if one := (Actions{Init: map[string][]string{shell: {line}}}); has(one, shell) {
				out.Add(one)
			}
		}
	}
	for _, dir := range a.Dirs {
		if one := (Actions{Dirs: []string{dir}}); slices.ContainsFunc(shells, func(shell string) bool { return has(one, shell) }) {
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
	var out Actions
	for _, shell := range shells {
		for _, line := range a.Init[shell] {
			if one := (Actions{Init: map[string][]string{shell: {line}}}); actionMatches(one, b, shell, home) {
				out.Add(one)
			}
		}
		for _, dir := range a.Dirs {
			if one := (Actions{Dirs: []string{dir}}); actionMatches(one, b, shell, home) {
				out.Add(one)
			}
		}
	}
	return out
}

// without returns a's actions that b does not write.
func (a Actions) without(b Actions, home string) Actions {
	if b.Empty() {
		return a
	}
	var out Actions
	for _, shell := range shells {
		for _, line := range a.Init[shell] {
			if one := (Actions{Init: map[string][]string{shell: {line}}}); !actionMatches(one, b, shell, home) {
				out.Add(one)
			}
		}
	}
	for _, dir := range a.Dirs {
		if one := (Actions{Dirs: []string{dir}}); !allShellsMatch(one, b, home) {
			out.Add(one)
		}
	}
	return out
}

func allShellsMatch(one, target Actions, home string) bool {
	for _, shell := range shells {
		if !actionMatches(one, target, shell, home) {
			return false
		}
	}
	return true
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
