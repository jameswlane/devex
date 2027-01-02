package setup

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Keep the cursor in display order, including excluded defaults. The plan
// itself is in installation order and omits excluded defaults.
func (m *SetupModel) confirmationRows(plan []planItem) []planItem {
	var rows []planItem
	if !m.selections.skipDefaultApps {
		for _, app := range m.getDefaultApps() {
			rows = append(rows, planItem{app: app, group: planDefault})
		}
	}
	for _, item := range plan {
		if m.switchableDependency(item) {
			rows = append(rows, item)
		}
	}
	for i, row := range m.selections.conflicts.rows {
		rows = append(rows, planItem{group: planConflict, conflictIndex: i, app: types.CrossPlatformApp{Name: row.conflict.Title()}})
	}
	if m.selections.backend.asked {
		rows = append(rows, planItem{group: planBackend, app: types.CrossPlatformApp{Name: dockerdesktop.BackendQuestion}})
	}
	for _, choice := range m.selections.prerequisites {
		if choice.need.Planned {
			rows = append(rows, planItem{group: planPrerequisite, app: types.CrossPlatformApp{Name: choice.need.Name}})
		}
	}
	return rows
}

// switchableDependency leaves out installed dependencies, but not one that only
// counts as installed through the channel the user switched to: they can switch
// back. Another channel can also help a dependency that can't install here.
func (m *SetupModel) switchableDependency(item planItem) bool {
	name := item.app.Name
	if item.group != planDependency || m.selections.alreadyInstalled[name] && !m.selections.dependencyChannels[name] {
		return false
	}
	count := 0
	for _, ch := range item.app.Channels() {
		if ch.Available {
			count++
		}
	}
	return count > 1
}

func (m *SetupModel) confirmationRow(plan []planItem) planItem {
	rows := m.confirmationRows(plan)
	if m.cursor < 0 || m.cursor >= len(rows) {
		return planItem{}
	}
	return rows[m.cursor]
}

func (m *SetupModel) restoreConfirmationCursor(plan []planItem, previous planItem) {
	if m.step != StepConfirmation {
		return
	}
	rows := m.confirmationRows(plan)
	m.cursor = max(0, min(m.cursor, len(rows)-1))
	for i, row := range rows {
		if row.app.Name != previous.app.Name {
			continue
		}
		// A skipped default can still be required by another selection.
		m.cursor = i
		if row.group == previous.group {
			return
		}
	}
}

// showQuestion highlights the question that still needs an answer.
func (m *SetupModel) showQuestion() {
	name := m.unansweredPrerequisite()
	group := planPrerequisite
	switch {
	case m.backendUnanswered():
		group = planBackend
	case name == "":
		return
	}
	for i, row := range m.confirmationRows(m.installPlan()) {
		if row.group == group && (group != planPrerequisite || row.app.Name == name) {
			m.cursor = i
			m.scroll.showCursor()
			return
		}
	}
}

func (m *SetupModel) refreshAt(row planItem) tea.Cmd {
	cmd := m.refreshConfirmation()
	m.restoreConfirmationCursor(m.installPlan(), row)
	m.scroll.showCursor()
	return cmd
}

func (m *SetupModel) cycleConfirmationChannel() tea.Cmd {
	row := m.confirmationRow(m.installPlan())
	if row.group == planConflict {
		return m.cycleConflict(row)
	}
	if row.group == planBackend {
		return m.cycleBackend(row)
	}
	if row.group == planPrerequisite {
		return m.cyclePrerequisite(row)
	}
	if row.app.Name == "" {
		return nil
	}
	if row.group == planDefault {
		if m.selections.excludedDefaults[row.app.Name] || !m.cycleAppChannel(row.app) {
			return nil
		}
	} else {
		// The plan already stripped the run-level --channel for dependencies.
		if !m.cycleFrom(row.app, row.app.SelectedChannel()) {
			return nil
		}
		if m.selections.dependencyChannels == nil {
			m.selections.dependencyChannels = make(map[string]bool)
		}
		m.selections.dependencyChannels[row.app.Name] = true
	}
	return m.refreshAt(row)
}

func (m *SetupModel) dependencyChoices(plan []planItem) []types.CrossPlatformApp {
	var choices []types.CrossPlatformApp
	for _, item := range plan {
		if item.group == planDependency && m.selections.dependencyChannels[item.app.Name] && !m.isChosen(item.app) {
			choices = append(choices, item.app)
		}
	}
	return choices
}

func (m *SetupModel) renderDependencyChoices(b *strings.Builder, plan []planItem) {
	if viper.GetBool("dry-run") {
		return
	}
	_, label := m.choicesPath()
	for _, app := range m.dependencyChoices(plan) {
		fmt.Fprintf(b, "  • Save %s = %s to %s\n", displayText(app.Name), displayText(app.SelectedChannel()), displayText(label))
	}
}
