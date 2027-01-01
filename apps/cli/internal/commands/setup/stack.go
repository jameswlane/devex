package setup

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// stackRow is one role the Stack step asks about, with the selectors a user
// can pick for it here. The first choice, "", leaves the role out of the
// stack so stack.default and catalog order decide.
type stackRow struct {
	role    string
	choices []string
}

// stackRows lists the starter roles that catalog apps on this platform can
// be installed for through more than the catalog default: for each role,
// official, native (except for system-packages, where native means the same
// providers) and every provider that declares the role and that some app of
// that role offers here.
func stackRows(settings config.CrossPlatformSettings) []stackRow {
	offered := map[string]map[string]bool{}
	for _, app := range settings.GetAllApps() {
		role := strings.ToLower(strings.TrimSpace(app.Role))
		if role == "" {
			continue
		}
		for _, ch := range app.Channels() {
			if !ch.Available || !types.ProviderHasRole(ch.InstallMethod, role) {
				continue
			}
			if offered[role] == nil {
				offered[role] = map[string]bool{}
			}
			offered[role][strings.ToLower(ch.InstallMethod)] = true
		}
	}
	var rows []stackRow
	for _, role := range types.StarterRoles {
		if role == "vcs-host" {
			if hosts := types.ProvidersWithRole(role); len(hosts) > 0 {
				rows = append(rows, stackRow{role: role, choices: append([]string{""}, hosts...)})
			}
			continue
		}
		if len(offered[role]) == 0 {
			continue
		}
		choices := []string{"", channels.SelectorOfficial}
		if role != "system-packages" {
			choices = append(choices, channels.SelectorNative)
		}
		choices = append(choices, slices.Sorted(maps.Keys(offered[role]))...)
		rows = append(rows, stackRow{role: role, choices: choices})
	}
	return rows
}

// configuredStack returns a copy of the stack in the loaded configuration.
func configuredStack() channels.Stack {
	stack := channels.PreferencesFromViper().Stack
	return channels.Stack{Roles: maps.Clone(stack.Roles), Default: slices.Clone(stack.Default)}
}

// cycleStackRole moves the role under the cursor to its next choice and
// applies the stack to this run's configuration, so plans and channel tags
// follow it at once.
func (m *SetupModel) cycleStackRole() {
	if m.cursor < 0 || m.cursor >= len(m.system.stackRows) {
		return
	}
	row := m.system.stackRows[m.cursor]
	current := m.selections.stack.Roles[row.role]
	next := row.choices[0]
	if idx := slices.Index(row.choices, current); idx >= 0 {
		next = row.choices[(idx+1)%len(row.choices)]
	}
	if next == "" {
		delete(m.selections.stack.Roles, row.role)
	} else {
		if m.selections.stack.Roles == nil {
			m.selections.stack.Roles = map[string]string{}
		}
		m.selections.stack.Roles[row.role] = next
	}
	m.selections.stackChanged = true
	viper.Set("stack", stackConfigValue(m.selections.stack))
}

// stackConfigValue renders stack the way `stack:` reads from config.yaml.
func stackConfigValue(stack channels.Stack) map[string]any {
	value := make(map[string]any, len(stack.Roles)+1)
	for role, selector := range stack.Roles {
		value[role] = selector
	}
	if len(stack.Default) > 0 {
		defaults := make([]any, 0, len(stack.Default))
		for _, selector := range stack.Default {
			defaults = append(defaults, selector)
		}
		value["default"] = defaults
	}
	return value
}

// saveChoices writes a stack the user changed on the Stack step and the
// channels they switched for dependencies to the config file in use, in one
// step, so later runs follow them too. Dry runs write nothing.
func (m *SetupModel) saveChoices(plan []planItem) error {
	if viper.GetBool("dry-run") {
		return nil
	}
	var stack *channels.Stack
	if m.selections.stackChanged {
		stack = &m.selections.stack
	}
	dependencies := m.dependencyChoices(plan)
	path, label := m.choicesPath()
	update, dependencies := m.choiceUpdate(plan, dependencies)
	if err := channels.SaveChoices(m.settings.HomeDir, path, stack, dependencies, update); err != nil {
		return fmt.Errorf("save choices to %s: %w", path, err)
	}
	if len(update.Backends) > 0 {
		m.installation.addChange("Docker backend saved to " + label)
	}
	if len(update.Conflicts) > 0 {
		m.installation.addChange("Conflict choices saved to " + label)
	}
	if stack != nil {
		m.installation.addChange("Stack saved to " + label)
	}
	if len(dependencies) > 0 {
		m.installation.addChange("Dependency channels saved to " + label)
	}
	return nil
}

// choicesPath returns the file that choices are saved in and how to name it: a
// config file in another format stays as it is, so runs with it miss them.
func (m *SetupModel) choicesPath() (path, label string) {
	path, readNext := channels.ChoicesPath(m.settings.HomeDir)
	if readNext {
		return path, path
	}
	return path, fmt.Sprintf("%s (runs with %s don't read it)", path, viper.ConfigFileUsed())
}

// stackChoiceLabel describes a selector on the Stack step.
func stackChoiceLabel(selector string) string {
	switch selector {
	case "":
		return "catalog default"
	case channels.SelectorOfficial:
		return "official (vendor-documented install)"
	case channels.SelectorNative:
		return "native (system package manager)"
	default:
		return selector
	}
}

func (m *SetupModel) renderStack() string {
	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true).Margin(1, 0)
	subtitleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280")).Margin(0, 0, 1, 0)
	selectedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#10B981")).Bold(true)
	cursorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true)

	s := titleStyle.Render("🧱 Choose Your Stack")
	s += "\n\n"
	s += subtitleStyle.Render("Pick which provider installs each kind of app. Apps without an option for it fall back to the stack's default list.")
	s += "\n\n"
	for i, row := range m.system.stackRows {
		cursor := " "
		if m.cursor == i {
			cursor = cursorMark + cursorStyle.Render(">")
		}
		choice := stackChoiceLabel(m.selections.stack.Roles[row.role])
		if row.role == "vcs-host" && m.selections.stack.Roles[row.role] == "" {
			choice = "skip host setup"
		}
		s += fmt.Sprintf("%s %-16s %s\n", cursor, row.role, selectedStyle.Render(choice))
	}
	if len(m.selections.stack.Default) > 0 {
		s += fmt.Sprintf("\n  default: %s\n", strings.Join(m.selections.stack.Default, ", "))
	}
	s += "\n\n"
	s += "Use ↑/↓ to navigate, Space to change the provider, Enter to continue"
	return s
}
