package setup

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
)

// View shows the rendered screen in the terminal's alternate buffer.
func (m *SetupModel) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

// render returns the current setup step as a string for display
func (m *SetupModel) render() string {
	var s, footer string

	// Define styles
	titleStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#7C3AED")).
		Bold(true).
		Margin(1, 0)

	subtitleStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#6B7280")).
		Margin(0, 0, 1, 0)

	selectedStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#10B981")).
		Bold(true)

	cursorStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#7C3AED")).
		Bold(true)

	errorStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#EF4444"))

	switch m.step {
	case StepSystemOverview:
		s = titleStyle.Render("🚀 Welcome to DevEx Setup!")
		s += "\n\n"
		s += subtitleStyle.Render("Let's set up your development environment.")
		s += "\n\n"
		s += "System Information:\n"
		s += fmt.Sprintf("  • OS: %s\n", m.system.detectedPlatform.OS)
		if m.system.detectedPlatform.Distribution != "" {
			s += fmt.Sprintf("  • Distribution: %s\n", m.system.detectedPlatform.Distribution)
		}
		// Always show desktop info, but handle cases where it's not detected
		desktop := m.system.detectedPlatform.DesktopEnv
		if desktop == "unknown" || desktop == "" || desktop == "none" {
			desktop = "not detected"
		}
		s += fmt.Sprintf("  • Desktop: %s\n", desktop)
		s += fmt.Sprintf("  • Architecture: %s\n", m.system.detectedPlatform.Architecture)
		s += "\n"
		s += "Required DevEx plugins:\n"
		for _, plugin := range m.plugins.requiredPlugins {
			s += fmt.Sprintf("  • %s\n", plugin)
		}
		s += "\n"
		if !m.plugins.confirmPlugins {
			s += "Press Enter to download and install plugins, or 'q' to quit."
		} else {
			s += selectedStyle.Render("✓ Ready to proceed")
			s += "\n\nPress Enter to continue."
		}

	case StepPluginInstall:
		s = titleStyle.Render("📦 Installing DevEx Plugins")
		s += "\n\n"
		completed := 0
		for _, status := range m.plugins.pluginStatuses {
			if status.Status == "success" || status.Status == "error" {
				completed++
			}
			s += m.renderPluginStatus(status) + "\n"
		}
		s += fmt.Sprintf("\n%d/%d plugins\n", completed, len(m.plugins.pluginStatuses))
		switch {
		case atomic.LoadInt32(&m.plugins.pluginsInstalling) == 1:
			s += "\nThis may take a moment. Please wait..."
		case m.installation.hasErrors:
			s += "\n" + errorStyle.Render("⚠️  Some plugins could not be installed")
			s += "\nDevEx will continue with core functionality."
			s += "\n\nPress Enter to continue setup, or 'q' to quit."
		case atomic.LoadInt32(&m.plugins.pluginsInstalled) == 1:
			s += "\nPress Enter to continue with setup."
		}

	case StepStack:
		s = m.renderStack()

	case StepDesktopApps:
		if len(m.system.desktopApps) == 0 {
			// Skip desktop apps if none available, go to next step
			newModel, _ := m.nextStep()
			return newModel.render()
		}
		s = m.renderDesktopApps()

	case StepLanguages:
		s = titleStyle.Render("📝 Select Programming Languages")
		s += "\n\n"
		s += subtitleStyle.Render("Choose the programming languages you want to install:")
		s += "\n"
		infoStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280")).Italic(true)
		s += infoStyle.Render("ℹ️  Anything a language needs, such as its version manager, is installed first")
		s += "\n"
		s += infoStyle.Render("   The Confirmation screen lists it")
		s += "\n\n"

		for i, lang := range m.system.languages {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + cursorStyle.Render(">")
			}

			checked := " "
			if m.selections.selectedLangs[i] {
				checked = selectedStyle.Render("✓")
			}

			s += fmt.Sprintf("%s [%s] %s\n", cursor, checked, lang)
		}

		s += "\n\n"
		s += "Use ↑/↓ to navigate, Space to select/deselect, Enter to continue"

	case StepDatabases:
		s = titleStyle.Render("🗄️  Select Databases")
		s += "\n\n"
		s += subtitleStyle.Render("Choose the databases you want to install:")
		s += "\n"
		infoStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280")).Italic(true)
		s += infoStyle.Render("ℹ️  Anything a database needs, such as a container engine, is installed first")
		s += "\n"
		s += infoStyle.Render("   The Confirmation screen lists it")
		s += "\n\n"

		for i, db := range m.system.databases {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + cursorStyle.Render(">")
			}

			checked := " "
			if m.selections.selectedDBs[i] {
				checked = selectedStyle.Render("✓")
			}

			s += fmt.Sprintf("%s [%s] %s\n", cursor, checked, db)
		}

		s += "\n\n"
		s += "Use ↑/↓ to navigate, Space to select/deselect, Enter to continue"

	case StepAIAgents:
		if len(m.system.aiAgentApps) == 0 {
			newModel, _ := m.nextStep()
			return newModel.render()
		}
		if m.cursor == 0 && m.aiAgentsOffset == 1 {
			m.aiAgentsOffset = 0
		}
		s = m.renderAIAgents()

	case StepAIAgentPreset:
		if !m.hasSelectedHarnessAgent() {
			newModel, _ := m.nextStep()
			return newModel.render()
		}
		s = m.renderAIAgentPreset()

	case StepShell:
		s = titleStyle.Render("🐚 Select Your Shell")
		s += "\n\n"
		prompt := "Choose your preferred shell (zsh is recommended):"
		if m.system.detectedPlatform.OS == "windows" {
			prompt = "Choose the shell to configure:"
		}
		s += subtitleStyle.Render(prompt)
		s += "\n\n"

		currentShell := DetectCurrentShell()
		for i, shell := range m.system.shells {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + cursorStyle.Render(">")
			}

			selected := " "
			if m.selections.selectedShell == i {
				selected = selectedStyle.Render("●")
			}

			description := ""
			switch shell {
			case "zsh":
				description = " (recommended - modern features, plugins, themes)"
			case "bash":
				description = " (classic - widely compatible)"
			case "fish":
				description = " (user-friendly - smart completions)"
			case shellrc.PowerShell:
				description = " (PowerShell 7 and Windows PowerShell 5.1)"
			}

			if shell == currentShell {
				description = " (current)" + description
			}

			s += fmt.Sprintf("%s [%s] %s%s\n", cursor, selected, shell, description)
		}

		s += "\n\n"
		s += "Use ↑/↓ to navigate, Space to select, Enter to continue"

	case StepOhMyZsh:
		s = titleStyle.Render("🐚 Optional Oh My Zsh Setup")
		s += "\n\n"
		s += subtitleStyle.Render("Install or reuse Oh My Zsh and deploy the bundled DevEx Zsh defaults.")
		s += "\n"
		s += "Choosing yes runs the tool-shell plugin's Oh My Zsh setup. It can clone a pinned\n"
		s += "Oh My Zsh into your home, add bundled Zsh defaults where they are missing, and\n"
		s += "update the DevEx block in ~/.zshrc. The Confirmation screen lists every file it\n"
		s += "will create or change before anything runs.\n"
		s += "It never changes your login shell.\n\n"
		for i, label := range []string{"No (default)", "Yes, set up Oh My Zsh"} {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + cursorStyle.Render(">")
			}
			selected := " "
			if (i == 1) == m.selections.ohMyZsh.enabled {
				selected = selectedStyle.Render("●")
			}
			s += fmt.Sprintf("%s [%s] %s\n", cursor, selected, label)
		}
		s += fmt.Sprintf("\nTheme: %s; plugins: %s\n", m.selections.ohMyZsh.theme, strings.Join(m.selections.ohMyZsh.plugins, ", "))
		s += "\nUse ↑/↓ to navigate, Space to select, Enter to continue"

	case StepTheme:
		s = titleStyle.Render("🎨 Select Your Theme")
		s += "\n\n"
		s += subtitleStyle.Render("Choose a theme for your applications:")
		s += "\n\n"

		for i, theme := range m.system.themes {
			cursor := " "
			if m.cursor == i {
				cursor = cursorMark + cursorStyle.Render(">")
			}

			selected := " "
			if m.selections.selectedTheme == i {
				selected = selectedStyle.Render("●")
			}

			themeName := theme
			if len(themeName) > 30 {
				themeName = themeName[:27] + "..."
			}

			s += fmt.Sprintf("%s %s %s\n", cursor, selected, themeName)
		}

		s += "\n\n"
		s += "Use ↑/↓ to navigate, Space to select, 'n' to continue"

	case StepGitConfig:
		s = titleStyle.Render("🔧 Git Configuration")
		s += "\n\n"
		s += subtitleStyle.Render("Enter your git configuration details:")
		s += "\n\n"

		// Full Name field
		cursor := " "
		if m.cursor == 0 {
			cursor = cursorMark + cursorStyle.Render(">")
		}
		nameValue := m.git.gitFullName
		if m.git.gitInputActive && m.git.gitInputField == 0 {
			nameValue += "_" // Show cursor
		}
		s += fmt.Sprintf("%s Full Name: %s\n", cursor, nameValue)

		// Email field
		cursor = " "
		if m.cursor == 1 {
			cursor = cursorMark + cursorStyle.Render(">")
		}
		emailValue := m.git.gitEmail
		if m.git.gitInputActive && m.git.gitInputField == 1 {
			emailValue += "_" // Show cursor
		}
		s += fmt.Sprintf("%s Email: %s\n", cursor, emailValue)

		sshMode := m.git.sshMode
		if sshMode == "" {
			sshMode = "skip (default)"
		}
		marker := " "
		if m.cursor == 2 {
			marker = cursorMark + ">"
		}
		s += fmt.Sprintf("%s SSH: %s (Enter to cycle)\n", marker, sshMode)
		marker = " "
		if m.cursor == 3 {
			marker = cursorMark + ">"
		}
		pathValue := m.git.sshPath
		if m.git.gitInputActive && m.git.gitInputField == 3 {
			pathValue += "_" // Show cursor
		}
		s += fmt.Sprintf("%s SSH private key path (absolute): %s\n", marker, pathValue)
		s += "SSH generation creates an UNENCRYPTED key; existing keys are read only.\nCreate the parent directory with mode 0700 first. No agent/config changes.\n"

		// Show email validation feedback
		if m.git.gitEmail != "" && !isValidEmail(m.git.gitEmail) {
			s += errorStyle.Render("   ⚠️  Email must contain @ and . characters") + "\n"
		}

		s += "\n"
		if m.git.gitInputActive {
			s += "Type your information and press Enter or Esc to leave the field"
		} else {
			fullName := strings.TrimSpace(m.git.gitFullName)
			email := strings.TrimSpace(m.git.gitEmail)
			if fullName != "" && email != "" && isValidEmail(email) {
				s += "Use ↑/↓ to navigate, Enter to edit field, 'n' to continue"
			} else {
				s += "Use ↑/↓ to navigate, Enter to edit field, 'n' to continue when both fields are filled with valid email"
			}
		}

	case StepConfirmation:
		body, summary := m.renderInstallPlanParts()
		s = titleStyle.Render("✅ Confirm Installation") + "\n\n" + body
		footer = summary + "\n" + m.confirmationKeyHelp()

	case StepInstalling:
		s = titleStyle.Render("⚙️  Installing...")
		s += "\n\n"
		s += fmt.Sprintf("Status: %s\n", m.installation.getStatus())
		s += "\n"
		s += m.renderProgressBar()
		s += "\n\n"
		s += "Please wait while we set up your development environment..."

	case StepComplete:
		s = m.renderCompletion()
	}

	return m.scroll.fit(strconv.Itoa(m.step), s, footer, m.width, m.height)
}

const (
	defaultDesktopAppsHeight = 24
	desktopAppsViewOverhead  = 9
)

type desktopAppViewRow struct {
	appIndex int
	category string
}

func (m *SetupModel) renderDesktopApps() string {
	apps := m.desktopAppEntries()
	rows := make([]desktopAppViewRow, 0, len(apps))
	for i, app := range apps {
		category := desktopAppCategory(app)
		if i == 0 || !strings.EqualFold(category, desktopAppCategory(apps[i-1])) {
			rows = append(rows, desktopAppViewRow{appIndex: -1, category: category})
		}
		rows = append(rows, desktopAppViewRow{appIndex: i})
	}

	height := m.height
	if height <= 0 {
		height = defaultDesktopAppsHeight
	}
	visibleCount := height - desktopAppsViewOverhead
	if visibleCount < 1 {
		visibleCount = 1
	}
	if visibleCount > len(rows) {
		visibleCount = len(rows)
	}

	cursorRow := 0
	for i, row := range rows {
		if row.appIndex == m.cursor {
			cursorRow = i
			break
		}
	}
	maxOffset := len(rows) - visibleCount
	if m.desktopAppsOffset > maxOffset {
		m.desktopAppsOffset = maxOffset
	}
	if m.desktopAppsOffset < 0 {
		m.desktopAppsOffset = 0
	}
	if cursorRow < m.desktopAppsOffset {
		m.desktopAppsOffset = cursorRow
	}
	if m.cursor == 0 && m.desktopAppsOffset == 1 && len(rows) > 0 && rows[0].appIndex == -1 {
		m.desktopAppsOffset = 0
	}
	if cursorRow >= m.desktopAppsOffset+visibleCount {
		m.desktopAppsOffset = cursorRow - visibleCount + 1
	}

	end := m.desktopAppsOffset + visibleCount
	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true)
	subtitleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#6B7280"))
	selectedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#10B981")).Bold(true)
	cursorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true)
	categoryStyle := lipgloss.NewStyle().Bold(true)

	desktop := m.system.detectedPlatform.DesktopEnv
	if desktop == "" || desktop == "unknown" || desktop == "none" {
		desktop = "your desktop"
	} else {
		desktop = strings.ToUpper(desktop)
	}
	lines := []string{
		titleStyle.Render("🖥️  Select Desktop Applications"),
		"",
		subtitleStyle.Render(fmt.Sprintf("Optional GUI applications for %s. Default apps are installed automatically.", desktop)),
		"",
	}
	for _, row := range rows[m.desktopAppsOffset:end] {
		if row.appIndex == -1 {
			lines = append(lines, categoryStyle.Render(row.category))
			continue
		}
		app := apps[row.appIndex]
		cursor := " "
		if m.cursor == row.appIndex {
			cursor = cursorMark + cursorStyle.Render(">")
		}
		selected := " "
		if m.selections.selectedDesktopApps[app.Name] {
			selected = selectedStyle.Render("✓")
		}
		label := app.Name
		if tag := formatSetupChannelTag(m.appWithSelectedChannel(app)); tag != "" {
			label += " " + subtitleStyle.Render(tag)
		}
		lines = append(lines, fmt.Sprintf("%s [%s] %s", cursor, selected, label))
	}

	var scrollIndicators []string
	if m.desktopAppsOffset > 0 {
		scrollIndicators = append(scrollIndicators, "↑ more")
	}
	if end < len(rows) {
		scrollIndicators = append(scrollIndicators, "↓ more")
	}
	if len(scrollIndicators) > 0 {
		lines = append(lines, strings.Join(scrollIndicators, " "))
	}

	description := ""
	if m.cursor >= 0 && m.cursor < len(apps) {
		description = apps[m.cursor].Description
	}
	lines = append(lines,
		"",
		description,
		"",
		"Use ↑/↓ to navigate, Space to select/deselect, Enter to continue, 'c' to switch channel",
	)
	return strings.Join(lines, "\n")
}

// renderProgressBar renders a terminal progress bar
func (m *SetupModel) renderProgressBar() string {
	width := ProgressBarWidth
	filled := int(m.installation.getProgress() * float64(width))
	bar := ""

	for i := 0; i < width; i++ {
		if i < filled {
			bar += "█"
		} else {
			bar += "░"
		}
	}

	return fmt.Sprintf("[%s] %.0f%%", bar, m.installation.getProgress()*100)
}

// renderCompletion reports what setup did and what is left to do.
func (m *SetupModel) renderCompletion() string {
	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#7C3AED")).Bold(true).Margin(1, 0)
	var s string
	selectedShell := m.getSelectedShell()

	switch {
	case m.installation.hasErrors:
		s = titleStyle.Render("⚠️  Setup Completed with Issues")
		s += "\n\n"
		s += fmt.Sprintf("Setup completed with %d errors:\n\n", len(m.installation.installErrors))

		errorStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#EF4444"))
		for _, err := range m.installation.installErrors {
			s += errorStyle.Render("  ❌ "+err) + "\n"
		}
		s += "\n"
	case m.installation.terminalReport != "":
		s = titleStyle.Render("Setup needs attention") + "\n\n"
	default:
		s = titleStyle.Render("🎉 Setup Complete!")
		s += "\n\n"
		s += "Your development environment has been successfully set up!\n\n"
	}

	s += m.renderChangeInventory()
	s += "\n"
	if agentSummary := m.renderAIAgentsSummary(); agentSummary != "" {
		s += agentSummary
		s += "\n"
	}

	if m.installation.terminalReport != "" {
		s += m.installation.terminalReport + "\n"
	}
	switch {
	case selectedShell == shellrc.PowerShell:
		if !m.installation.hasErrors {
			s += powerShellHint + "\n\n"
		}
		s += m.renderSetupHints()
	case !m.installation.hasErrors:
		if m.shellSwitched {
			s += fmt.Sprintf("Your shell has been switched to %s. Please restart your terminal\n", selectedShell)
			s += fmt.Sprintf("or run 'exec %s' to start using your new environment.\n\n", selectedShell)
		} else {
			s += fmt.Sprintf("Your environment is configured for %s.\n\n", selectedShell)
		}
		s += m.renderSetupHints()
	default:
		s += "Please review the issues above. You may need to manually complete\n"
		s += fmt.Sprintf("some installations. To activate %s: exec %s\n\n", selectedShell, selectedShell)
		s += m.renderSetupHints()
	}

	s += m.renderGnomeExtensionsLeft()

	if logFile := log.GetLogFile(); logFile != "" {
		s += fmt.Sprintf("📋 Installation logs: %s\n", logFile)
		s += "   (Submit this file for debugging if you encounter issues)\n\n"
	}
	return s
}

// CompletionReport returns the completion screen, which closes by itself, so
// it can be printed on the normal terminal. A wizard that ended earlier has
// only the AI agent summary to report.
func (m *SetupModel) CompletionReport() string {
	if m.step != StepComplete {
		return m.renderAIAgentsSummary()
	}
	return m.renderCompletion()
}
