package setup

import (
	"strings"
	"sync/atomic"
	"unicode"

	tea "charm.land/bubbletea/v2"
)

// handleEnter processes Enter key presses across different setup steps
func (m *SetupModel) handleEnter() (*SetupModel, tea.Cmd) {
	switch m.step {
	case StepSystemOverview:
		if !m.plugins.confirmPlugins {
			m.plugins.confirmPlugins = true
			return m, nil
		}
		return m.nextStep()
	case StepPluginInstall:
		if atomic.LoadInt32(&m.plugins.pluginsInstalled) == 1 || m.installation.hasInstallErrors() {
			return m.nextStep()
		}
		return m, nil
	case StepStack, StepDesktopApps, StepLanguages, StepDatabases, StepAIAgents, StepAIAgentPreset, StepShell, StepOhMyZsh:
		return m.nextStep()
	case StepTheme:
		// Theme step: Enter should not continue, only 'n' continues
		return m, nil
	case StepGitConfig:
		if !m.scroll.showCursor() {
			return m, nil
		}
		if m.cursor == 2 {
			if m.system.detectedPlatform.OS != "linux" {
				return m, nil
			}
			switch m.git.sshMode {
			case "":
				m.git.sshMode = "existing"
			case "existing":
				m.git.sshMode = "generate"
			default:
				m.git.sshMode = ""
			}
			return m, nil
		}
		if !m.git.gitInputActive {
			// Start editing the selected field
			m.git.gitInputActive = true
			m.git.gitInputField = m.cursor
		}
		return m, nil
	case StepConfirmation:
		if m.selections.planChecking {
			return m, nil
		}
		if m.ohMyZshPreviewFailed() {
			return m, nil
		}
		if err := m.validatePlanChannels(); err != nil {
			return m, nil
		}
		m.step = StepInstalling
		m.installation.setInstalling(true)
		return m, m.startInstallation()
	case StepInstalling:
		// During installation, Enter key should not do anything
		return m, nil
	case StepComplete:
		// Installation complete, automatic exit already handled
		return m, nil
	default:
		// Log unhandled case instead of panicking
		return m, nil
	}
}

// handleGitInput handles text input for git configuration fields
func (m *SetupModel) handleGitInput(msg tea.KeyPressMsg) (*SetupModel, tea.Cmd) {
	switch msg.String() {
	case "enter":
		// Finish editing current field
		m.git.gitInputActive = false
		return m, nil
	case "escape":
		// Cancel editing
		m.git.gitInputActive = false
		return m, nil
	case "backspace":
		// Remove last character
		if m.git.gitInputField == 0 && len(m.git.gitFullName) > 0 {
			m.git.gitFullName = m.git.gitFullName[:len(m.git.gitFullName)-1]
		} else if m.git.gitInputField == 1 && len(m.git.gitEmail) > 0 {
			m.git.gitEmail = m.git.gitEmail[:len(m.git.gitEmail)-1]
		}
		if m.git.gitInputField == 3 && len(m.git.sshPath) > 0 {
			m.git.sshPath = m.git.sshPath[:len(m.git.sshPath)-1]
		}
		return m, nil
	default:
		// Add character to current field
		m.git.addInput(msg.Text)
		return m, nil
	}
}

// addInput appends typed or pasted text to the field being edited, without the
// line breaks and other control characters a paste can contain.
func (g *GitConfiguration) addInput(text string) {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
	switch g.gitInputField {
	case 0:
		g.gitFullName += text
	case 1:
		g.gitEmail += text
	case 3:
		g.sshPath += text
	}
}

// handleDown moves the cursor down in list-based steps
func (m *SetupModel) handleDown() (*SetupModel, tea.Cmd) {
	var maxItems int
	switch m.step {
	case StepStack:
		maxItems = len(m.system.stackRows)
	case StepDesktopApps:
		maxItems = len(m.desktopAppEntries())
	case StepLanguages:
		maxItems = len(m.system.languages)
	case StepDatabases:
		maxItems = len(m.system.databases)
	case StepAIAgents:
		maxItems = len(m.aiAgentEntries())
	case StepAIAgentPreset:
		maxItems = len(aiAgentPresetOptions)
	case StepShell:
		maxItems = len(m.system.shells)
	case StepOhMyZsh:
		maxItems = 2
	case StepTheme:
		maxItems = len(m.system.themes)
	case StepGitConfig:
		maxItems = 4 // Identity, SSH choice and key path
	case StepConfirmation:
		if !m.selections.skipDefaultApps {
			maxItems = len(m.getDefaultApps())
		}
	default:
		return m, nil // No navigation needed for other steps
	}

	if m.cursor < maxItems-1 {
		m.cursor++
	}
	return m, nil
}

// handleSpace toggles selections or sets radio button options
func (m *SetupModel) handleSpace() (*SetupModel, tea.Cmd) {
	switch m.step {
	case StepStack:
		m.cycleStackRole()
	case StepDesktopApps:
		apps := m.desktopAppEntries()
		if m.cursor < 0 || m.cursor >= len(apps) {
			return m, nil
		}
		if m.selections.selectedDesktopApps == nil {
			m.selections.selectedDesktopApps = make(map[string]bool)
		}
		name := apps[m.cursor].Name
		m.selections.selectedDesktopApps[name] = !m.selections.selectedDesktopApps[name]
	case StepLanguages:
		m.selections.selectedLangs[m.cursor] = !m.selections.selectedLangs[m.cursor]
	case StepDatabases:
		m.selections.selectedDBs[m.cursor] = !m.selections.selectedDBs[m.cursor]
	case StepAIAgents:
		apps := m.aiAgentEntries()
		if m.cursor < 0 || m.cursor >= len(apps) {
			return m, nil
		}
		if m.selections.selectedAIAgents == nil {
			m.selections.selectedAIAgents = make(map[string]bool)
		}
		name := apps[m.cursor].Name
		m.selections.selectedAIAgents[name] = !m.selections.selectedAIAgents[name]
	case StepAIAgentPreset:
		if m.cursor >= 0 && m.cursor < len(aiAgentPresetOptions) {
			m.selections.aiAgentPreset = aiAgentPresetOptions[m.cursor].Value
		}
	case StepShell:
		m.selections.selectedShell = m.cursor
	case StepOhMyZsh:
		m.selections.ohMyZsh.enabled = m.cursor == 1
	case StepTheme:
		m.selections.selectedTheme = m.cursor
	case StepConfirmation:
		apps := m.getDefaultApps()
		if m.selections.skipDefaultApps || m.cursor < 0 || m.cursor >= len(apps) {
			return m, nil
		}
		if m.selections.excludedDefaults == nil {
			m.selections.excludedDefaults = make(map[string]bool)
		}
		name := apps[m.cursor].Name
		m.selections.excludedDefaults[name] = !m.selections.excludedDefaults[name]
		return m, m.refreshConfirmation()
	default:
		return m, nil // No selection needed for other steps
	}
	return m, nil
}
