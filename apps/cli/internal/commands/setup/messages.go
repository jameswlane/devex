package setup

import (
	"fmt"
	"github.com/jameswlane/devex/apps/cli/internal/commands/setup/dockerdesktop"

	"github.com/jameswlane/devex/apps/cli/internal/tui"
)

// ConfirmationPlanMsg carries the asynchronous installed-app and terminal-split
// check for the Confirmation screen so a slow check does not block the UI.
type ConfirmationPlanMsg struct {
	generation         int
	alreadyInstalled   map[string]bool
	checkWarnings      map[string]string
	failedRequirements map[string]bool
	pluginPreviews     map[string]pluginPreview
	installedChanges   map[string][]string
	terminalPlan       tui.TerminalPlan
	backends           []dockerdesktop.Backend
	noBackend          string
}

// InstallProgressMsg Installation process and progress tracking
type InstallProgressMsg struct {
	Status   string
	Progress float64
}

type InstallCompleteMsg struct{}

// InstallQuitMsg signals that the setup should exit after installation
type InstallQuitMsg struct{}

// PluginInstallMsg represents a plugin installation progress update
type PluginInstallMsg struct {
	PluginName      string
	Status          string
	Progress        float64
	Error           error
	BytesDownloaded int64
	TotalBytes      int64
}

// PluginStatusUpdateMsg represents a status update for an individual plugin
type PluginStatusUpdateMsg struct {
	PluginName string
	Status     string // "pending", "downloading", "verifying", "installing", "success", "error"
	Error      string
}

// PluginInstallCompleteMsg indicates plugin installation is complete
type PluginInstallCompleteMsg struct {
	Errors            []error
	SuccessCount      int
	TotalCount        int
	SuccessfulPlugins []string
}

// addErrorSafe safely adds an error to the slice with bounds checking to prevent unbounded memory growth
func addErrorSafe(errors []error, newError error) []error {
	if len(errors) >= MaxErrorMessages {
		// Replace the last error with a truncation notice
		errors[MaxErrorMessages-1] = fmt.Errorf("error collection truncated at %d errors (last: %w)", MaxErrorMessages, newError)
		return errors
	}
	return append(errors, newError)
}

// addErrorStringSafe safely adds an error string to the slice with bounds checking
func addErrorStringSafe(errors []string, newError string) []string {
	if len(errors) >= MaxErrorMessages {
		// Replace the last error with a truncation notice
		errors[MaxErrorMessages-1] = fmt.Sprintf("error collection truncated at %d errors (last: %s)", MaxErrorMessages, newError)
		return errors
	}
	return append(errors, newError)
}
