package agentapi

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Resolution is either one saved conflict choice or one channel preference.
type Resolution struct {
	Choice       channels.ConflictChoice
	App, Channel string
	Effect       string
}

func (a Resolution) YAML() string {
	if a.Channel != "" {
		return fmt.Sprintf("channels: {%q: %q}", a.App, a.Channel)
	}
	if a.Choice.File != "" {
		return fmt.Sprintf("conflict_choices: [{file: %q, keep: %q}]", a.Choice.File, a.Choice.Keep)
	}
	return fmt.Sprintf("conflict_choices: [{keep: %q, leave_out: %q}]", a.Choice.Keep, a.Choice.LeaveOut)
}

func (r PlanRequest) WithResolution(a Resolution) PlanRequest {
	if a.Channel == "" {
		r.Choices = append(slices.Clone(r.Choices), a.Choice)
	} else {
		next := make(map[string]string, len(r.AppChannels)+1)
		maps.Copy(next, r.AppChannels)
		next[a.App] = a.Channel
		r.AppChannels = next
	}
	return r
}

type Conflict struct {
	Apps    []string
	File    string
	Options []Resolution
}

func (c Conflict) Title() string {
	if c.File != "" {
		return fmt.Sprintf("%s write different copies of %s", strings.Join(c.Apps, ", "), c.File)
	}
	return fmt.Sprintf("%s conflicts with %s", c.Apps[0], c.Apps[1])
}

func (c Conflict) Warning() string {
	return fmt.Sprintf("%s. The last copy (%s) wins. Set conflict_choices to choose a copy.", c.Title(), c.Apps[len(c.Apps)-1])
}

func (c Conflict) Refusal(home string) error {
	msg := c.Title()
	if len(c.Options) == 0 {
		msg += ". No valid choice: required applications cannot be left out and no compatible channel is available."
	} else {
		msg += ". Choose one in " + channels.ActiveConfigPath(home) + ":"
		for _, a := range c.Options {
			msg += "\n  " + a.Effect + "\n    " + a.YAML()
		}
	}
	return &Error{Category: "invalid_config", Message: msg}
}

func includes(apps []types.CrossPlatformApp, name string) bool {
	return slices.ContainsFunc(apps, func(app types.CrossPlatformApp) bool { return strings.EqualFold(app.Name, name) })
}

func conflictsWith(a, b types.CrossPlatformApp) bool {
	for _, id := range a.Conflicts {
		if strings.EqualFold(strings.TrimSpace(id), b.Name) {
			return true
		}
		for _, pkg := range types.DependencyIdentifiers(b.SelectedOption()) {
			if strings.EqualFold(strings.TrimSpace(id), pkg) {
				return true
			}
		}
	}
	return false
}

func DetectConflicts(apps []types.CrossPlatformApp) []Conflict {
	var found []Conflict
	for i, a := range apps {
		for _, b := range apps[i+1:] {
			if !strings.EqualFold(a.Name, b.Name) && (conflictsWith(a, b) || conflictsWith(b, a)) {
				found = append(found, Conflict{Apps: []string{a.Name, b.Name}})
			}
		}
	}
	for _, claim := range fileClaims(apps) {
		if len(claim.apps) > 1 && len(claim.sources) > 1 {
			found = append(found, Conflict{Apps: claim.apps, File: claim.path})
		}
	}
	return found
}

// ResolveSelection rebuilds from requested roots, never from the expanded
// graph, so removing a root also removes its otherwise unused prerequisites.
func ResolveSelection(before []types.CrossPlatformApp, choices []channels.ConflictChoice, rebuild func(map[string]bool) ([]types.CrossPlatformApp, error)) ([]types.CrossPlatformApp, []string, error) {
	omitted := map[string]bool{}
	var active []channels.ConflictChoice
	for _, c := range choices {
		if c.LeaveOut != "" && includes(before, c.Keep) && includes(before, c.LeaveOut) {
			omitted[normalizeInstallLookup(c.LeaveOut)] = true
			active = append(active, c)
		}
	}
	if len(active) == 0 {
		return before, nil, nil
	}
	after, err := rebuild(omitted)
	if err != nil {
		return nil, nil, err
	}
	var warnings []string
	for _, c := range active {
		if includes(after, c.LeaveOut) || !includes(after, c.Keep) {
			return nil, nil, ConfigError(fmt.Errorf("cannot keep %s and leave out %s: a required dependency or another conflict choice prevents it", c.Keep, c.LeaveOut))
		}
		warnings = append(warnings, fmt.Sprintf("Left out %s: conflict_choices keeps %s.", c.LeaveOut, c.Keep))
	}
	return after, warnings, nil
}

func (c Conflict) candidates(apps []types.CrossPlatformApp) []Resolution {
	var answers []Resolution
	for i, name := range c.Apps {
		choice := channels.ConflictChoice{Keep: name, File: c.File}
		if c.File == "" {
			choice.LeaveOut = c.Apps[1-i]
		}
		answers = append(answers, Resolution{Choice: choice})
	}
	if c.File != "" {
		return answers
	}
	for _, app := range apps {
		if !slices.Contains(c.Apps, app.Name) {
			continue
		}
		for _, ch := range availablePlanChannels(app) {
			if ch.Name != app.SelectedChannel() {
				answers = append(answers, Resolution{App: app.Name, Channel: ch.Name})
			}
		}
	}
	return answers
}

func (c Conflict) persists(other Conflict) bool {
	if c.File != "" {
		return other.File != "" && configfiles.FileKey(c.File) == configfiles.FileKey(other.File)
	}
	return other.File == "" && slices.Contains(other.Apps, c.Apps[0]) && slices.Contains(other.Apps, c.Apps[1])
}

func (c Conflict) WithOptions(apps []types.CrossPlatformApp, replan func(Resolution) ([]types.CrossPlatformApp, error)) Conflict {
	for _, a := range c.candidates(apps) {
		next, err := replan(a)
		if err != nil || slices.ContainsFunc(DetectConflicts(next), c.persists) {
			continue
		}
		a.Effect = effects(apps, next, a)
		c.Options = append(c.Options, a)
	}
	return c
}

func effects(before, after []types.CrossPlatformApp, a Resolution) string {
	var changes []string
	if a.Choice.File != "" {
		changes = append(changes, fmt.Sprintf("Use %s's copy of %s only", a.Choice.Keep, a.Choice.File))
	}
	if a.Choice.Keep != "" && a.Choice.File == "" {
		changes = append(changes, "Keep "+a.Choice.Keep, "leave out "+a.Choice.LeaveOut)
	}
	for _, app := range before {
		if !includes(after, app.Name) && app.Name != a.Choice.LeaveOut {
			changes = append(changes, "leave out "+app.Name)
		}
	}
	for _, app := range after {
		i := slices.IndexFunc(before, func(old types.CrossPlatformApp) bool { return old.Name == app.Name })
		if i < 0 {
			changes = append(changes, "add "+app.Name)
			continue
		}
		if old := before[i].SelectedChannel(); old != app.SelectedChannel() {
			changes = append(changes, fmt.Sprintf("switch %s from %s to %s", app.Name, old, app.SelectedChannel()))
		}
	}
	if a.Choice.File == "" {
		changes = append(changes, changedCopies(before, after)...)
	}
	return strings.Join(changes, ", ")
}
