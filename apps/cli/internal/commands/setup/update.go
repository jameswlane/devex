package setup

import (
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/spinner"
	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// Update handles Bubble Tea messages and state updates
func (m *SetupModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		return m, nil

	case tea.KeyPressMsg:
		// A field being edited takes every key except Ctrl+C.
		if m.step == StepGitConfig && m.git.gitInputActive && msg.String() != "ctrl+c" {
			return m.handleGitInput(msg)
		}

		switch msg.String() {
		case "ctrl+c", "q":
			if m.step == StepPluginInstall && m.plugins.pluginCancel != nil {
				m.plugins.pluginCancel()
			}
			m.cancelConfirmationRefresh()
			return m, tea.Quit

		case "enter":
			return m.handleEnter()

		case "up", "k":
			// While the highlighted item is off screen, the arrows scroll
			// instead of jumping back to it.
			if m.cursor > 0 && m.scroll.cursorVisible() {
				m.cursor--
				m.scroll.showCursor()
			} else {
				m.scroll.scroll(-1)
			}

		case "down", "j":
			previous := m.cursor
			if m.scroll.cursorVisible() {
				m.handleDown()
			}
			if m.cursor != previous {
				m.scroll.showCursor()
			} else {
				m.scroll.scroll(1)
			}

		case "pgup", "pgdown", "home", "end":
			m.scroll.handleKey(msg.String())

		case "space":
			if !m.scroll.showCursor() {
				return m, nil
			}
			return m.handleSpace()

		case "n":
			if m.step == StepConfirmation {
				// Only Enter's checks may start the installation.
				return m.handleEnter()
			}
			return m.nextStep()

		case "s":
			if m.step == StepConfirmation && m.selections.desktopPreview != "" {
				m.selections.desktopSettings = !m.selections.desktopSettings
			}

		case "d":
			if m.step == StepConfirmation {
				row := m.confirmationRow(m.installPlan())
				m.selections.skipDefaultApps = !m.selections.skipDefaultApps
				return m, m.refreshAt(row)
			}

		case "c":
			if !m.scroll.showCursor() {
				return m, nil
			}
			switch m.step {
			case StepDesktopApps:
				apps := m.desktopAppEntries()
				if m.cursor >= 0 && m.cursor < len(apps) {
					m.cycleAppChannel(apps[m.cursor])
				}
			case StepAIAgents:
				apps := m.aiAgentEntries()
				if m.cursor >= 0 && m.cursor < len(apps) {
					m.cycleAppChannel(apps[m.cursor])
				}
			case StepConfirmation:
				return m, m.cycleConfirmationChannel()
			}

		case "p":
			return m.prevStep()
		}

	case tea.PasteMsg:
		if m.step == StepGitConfig && m.git.gitInputActive {
			m.git.addInput(msg.Content)
		}
		return m, nil

	case ConfirmationPlanMsg:
		if m.step != StepConfirmation || msg.generation != m.selections.planGeneration {
			return m, nil
		}
		plan := m.installPlan()
		row := m.confirmationRow(plan)
		m.selections.planChecking = false
		m.selections.alreadyInstalled = msg.alreadyInstalled
		m.selections.checkWarnings = msg.checkWarnings
		m.installation.failedRequirements = msg.failedRequirements
		m.selections.pluginPreviews = msg.pluginPreviews
		m.selections.installedChanges = msg.installedChanges
		m.selections.backend.options, m.selections.backend.reason = msg.backends, msg.noBackend
		if m.backendUnanswered() && len(msg.backends) == 0 {
			// Nothing works on this PC, so there is nothing to choose.
			m.selections.backend.answer = types.BackendNone
			return m, m.refreshAt(row)
		}
		m.installation.refused = msg.terminalPlan.Refused
		m.installation.deferredApps = msg.terminalPlan.DeferredApps()
		m.installation.deferredReasons = deferredReasons(msg.terminalPlan)
		m.installation.waitingForDocker = len(msg.terminalPlan.Waiting) > 0
		m.restoreConfirmationCursor(plan, row)
		return m, nil

	case PluginInstallMsg:
		for i := range m.plugins.pluginStatuses {
			status := &m.plugins.pluginStatuses[i]
			if status.Name != msg.PluginName {
				continue
			}
			status.Status = msg.Status
			if msg.Status == "downloading" {
				status.BytesDownloaded = msg.BytesDownloaded
				status.TotalBytes = msg.TotalBytes
			}
			status.Error = ""
			if msg.Error != nil {
				status.Error = msg.Error.Error()
			}
			break
		}
		return m, m.waitForNextPluginEvent()

	case PluginInstallCompleteMsg:
		if m.plugins.pluginCancel != nil {
			m.plugins.pluginCancel()
			m.plugins.pluginCancel = nil
		}
		m.plugins.pluginEvents = nil
		// Update model state based on installation results using atomic operations
		atomic.StoreInt32(&m.plugins.pluginsInstalling, 0)  // Mark installation complete
		m.plugins.successfulPlugins = msg.SuccessfulPlugins // Store successful plugins

		switch {
		case len(msg.Errors) > 0:
			m.installation.hasErrors = true
			for _, err := range msg.Errors {
				m.installation.installErrors = addErrorStringSafe(m.installation.installErrors, err.Error())
			}
			log.Warn("Plugin installation completed with errors", "errors", len(msg.Errors), "successCount", msg.SuccessCount, "totalCount", msg.TotalCount)
			// Check if these are just registry unavailability errors (not critical)
			allRegistryErrors := true
			for _, err := range msg.Errors {
				errStr := err.Error()
				if !strings.Contains(errStr, "registry") && !strings.Contains(errStr, "404") {
					allRegistryErrors = false
					break
				}
			}
			if allRegistryErrors {
				// Registry is unavailable but that's OK for development
				atomic.StoreInt32(&m.plugins.pluginsInstalled, 1)
				log.Info("Plugin system initialized (registry unavailable)")
			}
		// With no plugin to install there is nothing to wait for either.
		case msg.SuccessCount > 0 || msg.TotalCount == 0:
			atomic.StoreInt32(&m.plugins.pluginsInstalled, 1) // Mark installation successful
			log.Info("All plugins installed successfully", "successCount", msg.SuccessCount, "totalCount", msg.TotalCount)
		default:
			// No errors but also no successes - this means 0 plugins were actually installed
			log.Warn("Plugin installation completed but no plugins were installed", "successCount", msg.SuccessCount, "totalCount", msg.TotalCount)
			// Don't mark as installed since nothing was actually installed
		}
		// Clear progress
		m.installation.progress = 1.0
		return m, nil

	case InstallProgressMsg:
		m.installation.setStatus(msg.Status)
		m.installation.setProgress(msg.Progress)
		if msg.Progress >= 1.0 {
			m.step = StepComplete
		}
		return m, m.waitForActivity()

	case InstallCompleteMsg:
		m.step = StepComplete
		m.logCompletion()
		// Brief delay to show completion message, then quit automatically
		return m, tea.Sequence(
			tea.Tick(time.Millisecond*500, func(t time.Time) tea.Msg {
				return InstallQuitMsg{}
			}),
		)
	case InstallQuitMsg:
		return m, tea.Quit

	case PluginStatusUpdateMsg:
		// Update individual plugin status
		for i, status := range m.plugins.pluginStatuses {
			if status.Name == msg.PluginName {
				m.plugins.pluginStatuses[i].Status = msg.Status
				m.plugins.pluginStatuses[i].Error = msg.Error
				break
			}
		}
		return m, nil

	case spinner.TickMsg:
		if atomic.LoadInt32(&m.plugins.pluginsInstalling) == 1 {
			var cmd tea.Cmd
			m.plugins.spinner, cmd = m.plugins.spinner.Update(msg)
			return m, cmd
		}
	}

	return m, nil
}
