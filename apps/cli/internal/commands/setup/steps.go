package setup

import (
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// nextStep advances to the next step in the setup wizard
func (m *SetupModel) nextStep() (*SetupModel, tea.Cmd) {
	m.cursor = 0
	switch m.step {
	case StepSystemOverview:
		m.step = StepPluginInstall
		// Initialize plugin statuses and spinners before starting installation
		m.plugins.pluginStatuses = make([]PluginStatus, len(m.plugins.requiredPlugins))
		m.plugins.pluginSpinners = make([]spinner.Model, len(m.plugins.requiredPlugins))
		for i, pluginName := range m.plugins.requiredPlugins {
			m.plugins.pluginStatuses[i] = PluginStatus{
				Name:   pluginName,
				Status: "pending",
				Error:  "",
			}
			// Create individual spinner for each plugin
			m.plugins.pluginSpinners[i] = spinner.New()
			m.plugins.pluginSpinners[i].Spinner = spinner.Dot
			m.plugins.pluginSpinners[i].Style = lipgloss.NewStyle().Foreground(lipgloss.Color("205"))
		}
		// Start plugin installation
		return m, m.startPluginInstallation()
	case StepPluginInstall:
		if len(m.system.stackRows) > 0 {
			m.step = StepStack
			break
		}
		m.step = m.stepAfterStack()
	case StepStack:
		m.step = m.stepAfterStack()
	case StepDesktopApps:
		m.step = StepLanguages
	case StepLanguages:
		m.step = StepDatabases
	case StepDatabases:
		switch {
		case len(m.system.aiAgentApps) > 0:
			m.step = StepAIAgents
		case m.system.detectedPlatform.OS != "windows":
			// Only show shell selection on compatible systems
			m.step = StepShell
			m.cursor = m.selections.selectedShell
		default:
			m.step = StepTheme // Windows gets theme selection without shell
		}
	case StepAIAgents:
		switch {
		case m.hasSelectedHarnessAgent():
			m.step = StepAIAgentPreset
			m.cursor = m.aiAgentPresetCursorIndex()
		case m.system.detectedPlatform.OS != "windows":
			m.step = StepShell
			m.cursor = m.selections.selectedShell
		default:
			m.step = StepTheme
		}
	case StepAIAgentPreset:
		if m.system.detectedPlatform.OS != "windows" {
			m.step = StepShell
			m.cursor = m.selections.selectedShell
		} else {
			m.step = StepTheme
		}
	case StepShell:
		if m.getSelectedShell() == "zsh" {
			m.step = StepOhMyZsh
		} else {
			m.step = StepTheme
		}
	case StepOhMyZsh:
		m.step = StepTheme
	case StepTheme:
		// Skip the Git step when git already has a global name and email;
		// 'p' from Confirmation still opens it, pre-filled, to change them.
		m.loadExistingGitIdentity()
		// The host step opens the Git screen for its SSH key, which is Linux-only.
		if m.hasCompleteExistingIdentity() && (m.vcsHostName() == "" || m.system.detectedPlatform.OS != "linux") {
			m.step = StepConfirmation
		} else {
			m.step = StepGitConfig
		}
	case StepGitConfig:
		// Only proceed if both fields are filled and email is valid
		fullName := strings.TrimSpace(m.git.gitFullName)
		email := strings.TrimSpace(m.git.gitEmail)
		if fullName != "" && email != "" && isValidEmail(email) {
			m.step = StepConfirmation
		}
		// If fields are empty or email is invalid, stay on git config step
	case StepConfirmation:
		m.step = StepInstalling
	case StepInstalling:
		m.step = StepComplete
	case StepComplete:
		// Already at final step, no next step
		return m, nil
	default:
		// Unknown step, stay at current step
		return m, nil
	}
	if m.step == StepConfirmation {
		return m, m.refreshConfirmation()
	}
	return m, nil
}

// prevStep goes back to the previous step in the setup wizard
func (m *SetupModel) prevStep() (*SetupModel, tea.Cmd) {
	m.cursor = 0
	switch m.step {
	case StepPluginInstall:
		m.step = StepSystemOverview
		m.plugins.confirmPlugins = false
	case StepStack:
		m.step = StepPluginInstall
	case StepDesktopApps:
		m.step = m.stepBeforeStackFollowers()
	case StepLanguages:
		if m.system.hasDesktop && len(m.system.desktopApps) > 0 {
			m.step = StepDesktopApps
		} else {
			m.step = m.stepBeforeStackFollowers()
		}
	case StepDatabases:
		m.step = StepLanguages
	case StepAIAgents:
		m.step = StepDatabases
	case StepAIAgentPreset:
		m.step = StepAIAgents
	case StepShell:
		if len(m.system.aiAgentApps) > 0 {
			if m.hasSelectedHarnessAgent() {
				m.step = StepAIAgentPreset
				m.cursor = m.aiAgentPresetCursorIndex()
			} else {
				m.step = StepAIAgents
			}
		} else {
			m.step = StepDatabases
		}
	case StepOhMyZsh:
		m.step = StepShell
		m.cursor = m.selections.selectedShell
	case StepTheme:
		switch {
		case m.system.detectedPlatform.OS != "windows":
			if m.getSelectedShell() == "zsh" {
				m.step = StepOhMyZsh
			} else {
				m.step = StepShell
				m.cursor = m.selections.selectedShell
			}
		case len(m.system.aiAgentApps) > 0:
			if m.hasSelectedHarnessAgent() {
				m.step = StepAIAgentPreset
				m.cursor = m.aiAgentPresetCursorIndex()
			} else {
				m.step = StepAIAgents
			}
		default:
			m.step = StepDatabases
		}
	case StepGitConfig:
		m.step = StepTheme
	case StepConfirmation:
		m.step = StepGitConfig
		m.cancelConfirmationRefresh()
	case StepInstalling:
		// During installation, don't allow going back
		return m, nil
	case StepComplete:
		// After completion, don't allow going back
		return m, nil
	default:
		// Unknown step, stay at current step
		return m, nil
	}
	return m, nil
}

// stepAfterStack is the step after the Stack step: desktop apps when there
// are any to offer, else languages.
func (m *SetupModel) stepAfterStack() int {
	if m.system.hasDesktop && len(m.system.desktopApps) > 0 {
		return StepDesktopApps
	}
	return StepLanguages
}

// stepBeforeStackFollowers is the step before the one stepAfterStack chose:
// the Stack step when it is shown, else plugin installation.
func (m *SetupModel) stepBeforeStackFollowers() int {
	if len(m.system.stackRows) > 0 {
		return StepStack
	}
	return StepPluginInstall
}
