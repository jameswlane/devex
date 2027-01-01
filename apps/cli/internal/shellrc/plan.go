package shellrc

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

func applyActionsInProcess(ctx context.Context, hook types.InstallCommand) (bool, error) {
	_, changed, err := runActions(ctx, hook, false)
	return changed, err
}

func previewActionsInProcess(ctx context.Context, hook types.InstallCommand) (Preview, error) {
	plan, _, err := runActions(ctx, hook, true)
	return plan, err
}

func runActions(ctx context.Context, hook types.InstallCommand, dry bool) (Preview, bool, error) {
	shell := SelectedShell(ctx)
	plan := Preview{Shell: shell}
	if !slices.Contains(shells(), shell) {
		return plan, false, fmt.Errorf("cannot apply shell actions: unsupported or unset shell %q", shell)
	}
	entries, err := hookEntries(hook, shell)
	if err != nil || len(entries) == 0 {
		return plan, false, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return plan, false, err
	}
	if shell != PowerShell {
		actions, changed, err := editFile(startupFile(home, shell), shell, home, entries, dry)
		plan.Actions = actions
		return plan, changed, err
	}
	return plan.runProfiles(ctx, home, entries, dry)
}

func hookEntries(hook types.InstallCommand, shell string) ([]Action, error) {
	if err := (types.InstallCommand{Alias: hook.Alias}).Validate(); err != nil {
		return nil, err
	}
	var entries []Action
	if line := hook.ShellInit[shell]; line != "" {
		entries = append(entries, Action{Entry: line})
	}
	for _, name := range slices.Sorted(maps.Keys(hook.Alias)) {
		entry, err := aliasEntry(shell, name, hook.Alias[name])
		if err != nil {
			return nil, err
		}
		entries = append(entries, Action{Entry: entry, Alias: name})
	}
	for _, dir := range hook.Path {
		entry, err := managed.PathEntry(shell, dir)
		if err != nil {
			return nil, err
		}
		entries = append(entries, Action{Entry: entry, Dir: dir})
	}
	return entries, nil
}

func (p Preview) runProfiles(ctx context.Context, home string, entries []Action, dry bool) (Preview, bool, error) {
	editions, err := installedEditions(ctx)
	if err != nil {
		return p, false, err
	}
	// A directory on the PATH because of one edition's profile is missing in the other.
	for i, action := range entries {
		entries[i].fromProfile = action.Dir != "" && slices.ContainsFunc(editions, func(e powershell.Edition) bool { return profileHasPath(e.Profile, action) })
	}
	var changed bool
	var failures []error
	for _, edition := range editions {
		actions, wrote, err := editProfile(ctx, edition, home, entries, dry)
		changed = changed || wrote
		if err != nil {
			failure := fmt.Errorf("%s (%s): %w", edition.Name, edition.Profile, err)
			if dry {
				p.Failures = append(p.Failures, failure.Error())
			} else {
				failures = append(failures, failure)
			}
			continue
		}
		p.Actions = append(p.Actions, actions...)
	}
	return p, changed, errors.Join(failures...)
}

func editProfile(ctx context.Context, e powershell.Edition, home string, entries []Action, dry bool) ([]Action, bool, error) {
	if e.Blocked != "" {
		return nil, false, errors.New(e.Blocked)
	}
	actions, changed, err := editFile(e.Profile, PowerShell, home, entries, dry)
	if err != nil || dry || !changed {
		return actions, changed, err
	}
	after, err := powershell.Recheck(ctx, e)
	if err != nil {
		return nil, true, err
	}
	if after.Blocked != "" {
		return nil, true, errors.New(after.Blocked)
	}
	if after.Profile != e.Profile {
		return nil, true, fmt.Errorf("profile moved to %s during installation", after.Profile)
	}
	return actions, true, nil
}

func editFile(path, shell, home string, entries []Action, dry bool) ([]Action, bool, error) {
	content, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, false, err
	}
	actions := slices.Clone(entries)
	var lines []string
	for i, action := range actions {
		actions[i].File = path
		if action.Dir != "" && hasPath(shell, home, string(content), action) {
			actions[i].Present = true
			continue
		}
		lines = append(lines, action.Entry)
	}
	if len(lines) == 0 {
		return actions, false, nil
	}
	if dry {
		// Plan against the actual filename so the SDK applies its profile dialect
		// and encoding rules without writing a scratch copy or its metadata.
		added, err := managed.PlanMergeLegacy(path, lines, nil)
		for i, action := range actions {
			actions[i].Present = action.Present || !slices.Contains(added, strings.TrimSpace(action.Entry))
		}
		return actions, false, err
	}
	if shell == PowerShell {
		if err := rememberProfile(home, path); err != nil {
			return nil, false, err
		}
	}
	changed, err := managed.Merge(path, lines)
	return actions, changed, err
}

// profileHome matches the spellings of the home directory that the SDK accepts
// for PowerShell.
var profileHome = regexp.MustCompile(`(?i)^(?:~|\$home|\$\{home\}|\$env:userprofile)(/|$)`)

func hasPath(shell, home, content string, action Action) bool {
	dir := action.Dir
	if shell != PowerShell {
		return managed.HasPath(content, dir) || (!strings.Contains(content, action.Entry) && slices.Contains(filepath.SplitList(os.Getenv("PATH")), expandHome(dir, home)))
	}
	if managed.ForPath(ProfileName).HasPath(content, dir) {
		return true
	}
	if action.fromProfile {
		return false
	}
	expanded := strings.ReplaceAll(dir, "\\", "/")
	if at := profileHome.FindStringSubmatchIndex(expanded); at != nil {
		expanded = home + expanded[at[2]:]
	}
	normalize := func(value string) string { return strings.TrimRight(strings.ReplaceAll(value, "\\", "/"), "/") }
	return slices.ContainsFunc(strings.Split(os.Getenv("PATH"), ";"), func(part string) bool {
		return strings.EqualFold(normalize(strings.Trim(part, "\"")), normalize(expanded))
	})
}

// profileHasPath asks the SDK, which also decodes UTF-16 profiles. Installing
// reports a profile that can't be read.
func profileHasPath(path string, action Action) bool {
	_, entries, err := managed.Read(path)
	if err != nil {
		return false
	}
	profile := managed.ForPath(ProfileName)
	if slices.ContainsFunc(entries, func(entry string) bool { return profile.Key(entry) == profile.Key(action.Entry) }) {
		return true
	}
	content, err := os.ReadFile(path)
	return err == nil && profile.HasPath(string(content), action.Dir)
}
