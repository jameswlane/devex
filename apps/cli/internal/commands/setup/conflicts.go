package setup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type conflictRow struct {
	conflict agentapi.Conflict
	selected int
}

type conflictPlan struct {
	rows     []conflictRow
	answers  []agentapi.Resolution
	warnings []string
	err      error
}

func (m *SetupModel) planningCopy() *SetupModel {
	if m.dependencyPresent == nil {
		m.dependencyPresent = map[string]bool{}
	}
	return &SetupModel{ctx: m.ctx, repo: m.repo, settings: m.settings, system: m.system, git: m.git,
		freshSystem: m.freshSystem, selections: m.selections, dependencyPresent: m.dependencyPresent, pluginBootstrap: m.pluginBootstrap}
}

// themedRecords reads the theme selected in the wizard as the saved one,
// because setup saves it before it installs the applications.
type themedRecords struct {
	channels.RecordReader
	theme string
}

func (r themedRecords) Get(key string) (string, error) {
	if key == "global_theme" {
		return r.theme, nil
	}
	return r.RecordReader.Get(key)
}

func (m *SetupModel) records() channels.RecordReader {
	theme := m.getSelectedTheme()
	if m.repo == nil || theme == "" {
		return m.repo
	}
	return themedRecords{m.repo, theme}
}

func (m *SetupModel) resolvedPlan(choices []channels.ConflictChoice) ([]planItem, []string, error) {
	plan := m.unfilteredPlan()
	apps, notes, err := agentapi.ResolveSelection(planApps(plan), choices, m.settings.GetAllApps(), m.records(), func(omit map[string]bool) ([]types.CrossPlatformApp, error) {
		reduced := m.planningCopy()
		reduced.selections.omitted = omit
		plan = reduced.unfilteredPlan()
		return planApps(plan), joinPlanChannelErrors(plan)
	})
	if err != nil {
		return plan, nil, err
	}
	if len(apps) != len(plan) {
		plan = slices.DeleteFunc(plan, func(item planItem) bool {
			return !slices.ContainsFunc(apps, func(app types.CrossPlatformApp) bool { return app.Name == item.app.Name })
		})
	}
	for i := range apps {
		plan[i].app = apps[i]
	}
	return plan, notes, nil
}

func (m *SetupModel) tryAnswer(a agentapi.Resolution, choices []channels.ConflictChoice) (*SetupModel, []channels.ConflictChoice) {
	next := m.planningCopy()
	if a.Channel != "" {
		next.selections.selectedChannels = map[string]string{}
		maps.Copy(next.selections.selectedChannels, m.selections.selectedChannels)
		next.selections.selectedChannels[a.App] = a.Channel
	} else {
		choices = append(slices.Clone(choices), a.Choice)
	}
	return next, choices
}

func (m *SetupModel) options(plan []planItem, c agentapi.Conflict, choices []channels.ConflictChoice) agentapi.Conflict {
	return c.WithOptions(planApps(m.installable(plan)), func(a agentapi.Resolution) ([]types.CrossPlatformApp, error) {
		if a.Channel != "" && channels.PreferencesFromViper().Channel != "" && slices.ContainsFunc(plan, func(item planItem) bool {
			return item.app.Name == a.App && m.isChosen(item.app)
		}) {
			return nil, errors.New("the explicit channel takes precedence")
		}
		next, saved := m.tryAnswer(a, choices)
		items, _, err := next.resolvedPlan(saved)
		items = next.installable(items)
		return planApps(items), errors.Join(err, joinPlanChannelErrors(items))
	})
}

// installable leaves out what the answers about Docker and prerequisites drop, so
// that nothing conflicts with an application that isn't installed.
func (m *SetupModel) installable(plan []planItem) []planItem {
	return m.planningCopy().settlePrerequisites(withoutDeclined(plan))
}

// Replay only answers that still apply. A switch can change the prerequisites,
// so an old answer may no longer describe a question on the screen.
func (m *SetupModel) installPlan() []planItem {
	choices, err := channels.ConflictChoices(viper.GetViper())
	state := conflictPlan{err: err}
	working := m
	plan, notes, planErr := working.resolvedPlan(choices)
	state.err = errors.Join(err, planErr)
	for _, answer := range m.selections.conflicts.answers {
		if state.err != nil {
			break
		}
		row, ok := working.answeredRow(plan, choices, answer)
		if !ok {
			continue
		}
		state.rows = append(state.rows, row)
		state.answers = append(state.answers, answer)
		working, choices = working.tryAnswer(answer, choices)
		plan, notes, state.err = working.resolvedPlan(choices)
	}
	state.warnings = notes
	for _, c := range agentapi.DetectConflicts(planApps(working.installable(plan)), m.records()) {
		c = working.options(plan, c, choices)
		selected := -1
		if c.File != "" {
			selected = len(c.Options) - 1
			state.warnings = append(state.warnings, c.Warning())
		}
		state.rows = append(state.rows, conflictRow{c, selected})
		if selected < 0 && state.err == nil {
			state.err = c.Refusal(m.settings.HomeDir)
		}
	}
	plan = m.settleBackend(plan)
	if m.backendUnanswered() {
		state.err = errors.Join(state.err, errChooseBackend)
	}
	plan = m.settlePrerequisites(plan)
	if name := m.unansweredPrerequisite(); name != "" {
		state.err = errors.Join(state.err, fmt.Errorf("choose whether to install %s", name))
	}
	m.selections.conflicts = state
	return plan
}

func (m *SetupModel) answeredRow(plan []planItem, choices []channels.ConflictChoice, a agentapi.Resolution) (conflictRow, bool) {
	for _, c := range agentapi.DetectConflicts(planApps(m.installable(plan)), m.records()) {
		c = m.options(plan, c, choices)
		for i, opt := range c.Options {
			if opt.YAML() == a.YAML() {
				return conflictRow{c, i}, true
			}
		}
	}
	return conflictRow{}, false
}

func (m *SetupModel) cycleConflict(row planItem) tea.Cmd {
	state := &m.selections.conflicts
	i := row.conflictIndex
	current := state.rows[i]
	opts := current.conflict.Options
	if len(opts) == 0 {
		return nil
	}
	index := (current.selected + 1) % len(opts)
	if i < len(state.answers) {
		state.answers = slices.Delete(state.answers, i, i+1)
	}
	if current.conflict.File == "" || index != len(opts)-1 {
		state.answers = slices.Insert(state.answers, min(i, len(state.answers)), opts[index])
	}
	return m.refreshAt(row)
}

func (m *SetupModel) renderConflicts(b *strings.Builder, highlighted planItem) {
	state := m.selections.conflicts
	if len(state.rows) > 0 {
		b.WriteString("Conflicts (Space or c to change)\n")
	}
	for i, row := range state.rows {
		prefix := "  "
		if highlighted.group == planConflict && highlighted.conflictIndex == i {
			prefix = cursorMark + "> "
		}
		fmt.Fprintln(b, prefix+displayText(row.conflict.Title()))
		for j, a := range row.conflict.Options {
			mark := " "
			if j == row.selected {
				mark = "x"
			}
			fmt.Fprintf(b, "    [%s] %s\n", mark, displayText(a.Effect))
		}
	}
	for _, note := range state.warnings {
		fmt.Fprintln(b, "  "+displayText(note))
	}
	if state.err != nil {
		fmt.Fprintln(b, "Cannot start: "+displayText(state.err.Error()))
	}
	if len(state.answers) > 0 && !viper.GetBool("dry-run") {
		fmt.Fprintln(b, "  Back up the configuration before saving.")
		_, label := m.choicesPath()
		for _, a := range state.answers {
			fmt.Fprintf(b, "  Save %s to %s\n", displayText(a.YAML()), displayText(label))
		}
	}
}

func (m *SetupModel) choiceUpdate(plan []planItem, save []types.CrossPlatformApp) (channels.ChoiceUpdate, []types.CrossPlatformApp) {
	update := channels.ChoiceUpdate{
		Backends: m.backendsToSave(),
		Backup:   func(location string) { m.installation.addChange("Backup: " + location) },
		Validate: func(candidate channels.Candidate) error {
			return m.validateChoices(plan, save, candidate)
		},
	}
	for _, a := range m.selections.conflicts.answers {
		if a.Channel == "" {
			update.Conflicts = append(update.Conflicts, a.Choice)
			continue
		}
		for _, item := range plan {
			if item.app.Name == a.App {
				save = append(save, item.app)
			}
		}
	}
	return update, save
}

func (m *SetupModel) validateChoices(plan []planItem, save []types.CrossPlatformApp, candidate channels.Candidate) error {
	next := m.planningCopy()
	next.selections.preferences = &candidate.Preferences
	next.selections.selectedChannels = maps.Clone(m.selections.selectedChannels)
	for _, app := range save {
		delete(next.selections.selectedChannels, app.Name)
	}
	if len(m.backendsToSave()) > 0 {
		next.selections.backend.answer = "" // the saved file has to give the same one
	}
	check, _, err := next.resolvedPlan(candidate.Conflicts)
	if err != nil {
		return err
	}
	check = next.settlePrerequisites(withoutDeclined(check))
	if err := joinPlanChannelErrors(check); err != nil {
		return err
	}
	if !reflect.DeepEqual(planApps(plan), planApps(check)) {
		return errors.New("saved choices do not reproduce the setup plan")
	}
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return config.RequireValidConfig(ctx, m.settings)
}
