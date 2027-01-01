package setup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/gitplugin"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// foregroundInstallation lets Bubble Tea release its terminal while the nested installer runs.
type foregroundInstallation struct{ run func() }

func (f *foregroundInstallation) Run() error        { f.run(); return nil }
func (*foregroundInstallation) SetStdin(io.Reader)  {}
func (*foregroundInstallation) SetStdout(io.Writer) {}
func (*foregroundInstallation) SetStderr(io.Writer) {}

func (m *SetupModel) startInstallation() tea.Cmd {
	return tea.Exec(&foregroundInstallation{run: func() { m.installSelectedApps() }}, func(error) tea.Msg { return InstallCompleteMsg{} })
}

// runAppInstallation runs the wizard's app installation; tests replace it.
var runAppInstallation = tui.StartInstallationWithPreparation

func (m *SetupModel) installSelectedApps() {
	m.installation.refused = nil
	m.installation.deferredApps = nil
	m.installation.deferredReasons = nil
	preflightCtx := m.ctx
	if preflightCtx == nil {
		preflightCtx = context.Background()
	}
	if err := m.preflightOhMyZsh(preflightCtx); err != nil {
		m.installation.addError("Oh My Zsh configuration: " + err.Error())
		return
	}

	// Validate channel selections and refuse channel switches before installing anything.
	plan := m.installPlan()
	if err := m.selections.conflicts.err; err != nil {
		m.installation.addError(err.Error())
		return
	}
	if errs := planChannelErrors(plan); len(errs) > 0 {
		for _, err := range errs {
			m.installation.addError(err.Error())
		}
		return
	}

	if err := m.preflightGitPlugins(preflightCtx); err != nil {
		m.installation.addError(err.Error())
		return
	}

	if err := m.saveChoices(plan); err != nil {
		m.installation.addError(err.Error())
		return
	}

	// The installer applies the saved theme, so save it first.
	if theme := m.getSelectedTheme(); theme != "" {
		if err := m.saveThemePreference(); err != nil {
			m.installation.addError(err.Error())
			return
		}
		m.installation.addChange("Theme preference saved: " + theme)
	}

	// Convert selections to CrossPlatformApp objects
	apps := planApps(plan)

	log.Info("Starting streaming installer with selected apps", "appCount", len(apps))

	// Add debug logging for each app being installed
	for i, app := range apps {
		log.Info("App to install", "index", i, "name", app.Name, "description", app.Description)
	}

	fmt.Printf("\n🚀 Starting installation of %d applications...\n", len(apps))

	// Start streaming installation with enhanced panic protection
	log.Info("Starting streaming installer with enhanced panic protection")

	// Use synchronous execution to prevent race conditions
	defer func() {
		// Ensure any panics in the installation are recovered
		if r := recover(); r != nil {
			log.Error("Panic in installation process", fmt.Errorf("panic: %v", r))
			m.installation.addError(fmt.Sprintf("installation failed: %v", r))
			fmt.Printf("\n❌ Installation failed due to an unexpected error.\n")
			fmt.Printf("Please check the logs for details: %s\n", log.GetLogFile())
			fmt.Printf("Error: %v\n", r)
			// Cannot return from defer function - the panic recovery is for logging only
		}
	}()

	// Use the command context while Bubble Tea has released the terminal.
	ctx := m.ctx
	if ctx == nil {
		ctx = context.Background()
	}

	ctx = shellrc.WithShell(ctx, m.getSelectedShell())
	ctx = tui.WithOutcomeRecorder(ctx, m.installation.outcomeRecorder())
	// Snapshot before install hooks can write shell rc files, and record the
	// undo operation however this run ends.
	m.beginSystemUndo(ctx)
	defer m.finishSystemUndo()
	// Bubble Tea redraws the terminal after installation. Keep the handoff
	// commands for the completion report printed outside the wizard.
	var remaining strings.Builder
	err := runAppInstallation(ctx, apps, m.repo, m.settings, &remaining, nil, nil)
	m.installation.terminalReport = remaining.String()
	m.installation.pendingInstalls = errors.Is(err, tui.ErrPendingInstalls)
	// The printed command only installs the apps left for another terminal, so
	// the rest of setup still runs here.
	if err != nil && !errors.Is(err, tui.ErrPendingInstalls) {
		log.Error("Streaming installer failed", err)
		m.recordInstallationErrors(err)
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, tui.ErrSudoAuthorization) {
			return
		}
	}

	log.Info("Running setup configuration finalization")

	// Run shell finalization (same as automated setup)
	if err := m.finalizeSetup(ctx); err != nil {
		log.Warn("Shell setup had issues during TUI installation", "error", err)
		m.installation.addError(fmt.Sprintf("Setup finalization: %v", err))
		// Don't fail the entire setup for shell config issues
	}
}

// waitForActivity polls for installation progress updates
func (m *SetupModel) waitForActivity() tea.Cmd {
	return func() tea.Msg {
		time.Sleep(time.Millisecond * WaitActivityInterval)
		return InstallProgressMsg{Status: m.installation.getStatus(), Progress: m.installation.getProgress()}
	}
}

// finalizeSetup performs post-installation configuration using plugins
func (m *SetupModel) finalizeSetup(ctx context.Context) error {
	selectedShell := m.getSelectedShell()
	log.Info("Finalizing setup", "selectedShell", selectedShell)

	// Reuse the plugin step's bootstrap so finalization never downloads again.
	pluginBootstrap, err := m.initializePlugins(ctx)
	if err != nil {
		return fmt.Errorf("initialize plugins for setup finalization: %w", err)
	}
	pluginBootstrap.SetSilent(true)

	// 1. Shell configuration using tool-shell plugin (conditional on shell selection or config)
	if err := m.handleShellConfiguration(ctx, pluginBootstrap, selectedShell); err != nil {
		log.Warn("Shell configuration failed", "error", err)
		m.recordShellConfigurationFailure(selectedShell, err)
		// Don't fail the entire setup for shell config issues
	} else {
		m.installation.addChange(fmt.Sprintf("Shell configuration applied for %s", selectedShell))
	}

	// 2. Desktop theme configuration using desktop plugin based on detected environment
	if err := m.handleDesktopConfiguration(ctx, pluginBootstrap); err != nil {
		log.Warn("Desktop configuration failed", "error", err)
		m.installation.addError(fmt.Sprintf("Desktop configuration: %v", err))
		// Don't fail the entire setup for desktop config issues
	} else if m.selections.desktopSettings && m.selections.desktopPreview != "" {
		m.installation.addChange("Desktop settings applied, as listed on the Confirmation screen")
	}

	// 3. Git configuration using tool-git plugin (conditional on git config presence)
	if err := m.handleGitConfiguration(ctx, pluginBootstrap); err != nil {
		log.Warn("Git configuration failed", "error", err)
		m.installation.addError(fmt.Sprintf("Git configuration: %v", err))
		// Don't fail the entire setup for git config issues
	}

	// 4. AI coding agents configuration and diagnostics (scoped so apply failures
	// are reported as warnings in the summary rather than failing setup).
	m.handleAIAgentsConfiguration(ctx, pluginBootstrap)

	return nil
}

// handleShellConfiguration configures the selected shell using tool-shell plugin
func (m *SetupModel) handleShellConfiguration(ctx context.Context, pluginBootstrap *bootstrap.PluginBootstrap, selectedShell string) error {
	// For now, we'll always run shell configuration since we can't easily detect existing config
	// TODO: Add detection of existing shell configuration files to check if config is needed
	// Currently assuming shell configuration is always needed for proper setup
	log.Debug("Shell configuration needed", "shell", selectedShell)

	// Check if tool-shell plugin is available
	manager := pluginBootstrap.GetManager()
	installedPlugins := manager.ListPluginsWithContext(ctx)

	_, exists := installedPlugins[shellPlugin]
	if !exists && selectedShell != shellrc.PowerShell {
		return fmt.Errorf("tool-shell plugin is not installed; rerun 'devex setup' to install required plugins, then retry shell configuration")
	}

	log.Info("Configuring shell using tool-shell plugin", "shell", selectedShell)

	if err := runShellSetup(ctx, pluginBootstrap, selectedShell); err != nil {
		return err
	}
	if err := m.applyOhMyZsh(ctx, pluginBootstrap); err != nil {
		return err
	}

	log.Info("Shell configuration completed successfully", "shell", selectedShell)
	return nil
}

// handleDesktopConfiguration applies only the desktop settings explicitly accepted
// on Confirmation. Theme preferences do not authorize additional plugin effects.
func (m *SetupModel) handleDesktopConfiguration(ctx context.Context, pluginBootstrap *bootstrap.PluginBootstrap) error {
	if !m.selections.desktopSettings || m.selections.desktopPreview == "" {
		return nil
	}
	return m.applyDesktopPreview(ctx, pluginBootstrap)
}

// handleGitConfiguration applies shared defaults independently of identity edits.
func (m *SetupModel) handleGitConfiguration(ctx context.Context, plugins *bootstrap.PluginBootstrap) error {
	if err := m.configureLocalGit(ctx, plugins); err != nil {
		return err
	}
	return m.configureVCSHost(ctx, plugins)
}

func (m *SetupModel) configureLocalGit(ctx context.Context, plugins *bootstrap.PluginBootstrap) error {
	name, email := strings.TrimSpace(m.git.gitFullName), strings.TrimSpace(m.git.gitEmail)
	configs := m.settings.Dotfiles.Git
	if len(configs) == 0 && m.git.sshMode == "" && ((name == "" && email == "") || m.gitIdentityUnchanged()) {
		if m.gitIdentityUnchanged() {
			m.installation.addChange(fmt.Sprintf("Git identity kept: %s <%s>", name, email))
		}
		return nil
	}
	if _, err := plugins.EnsurePluginVersionWithContext(ctx, gitplugin.Name, gitplugin.MinVersion); err != nil {
		return err
	}
	// Automation may have previewed before tool-git was installed. Never let a
	// missing preview turn into permission to replace the user's existing identity.
	if m.git.automated && m.git.identityUnknown {
		identity, err := readGlobalGitIdentity(ctx)
		if err != nil {
			return err
		}
		if identity.NameSet {
			name = ""
		}
		if identity.EmailSet {
			email = ""
		}
	}
	if err := m.applyGitConfiguration(ctx, plugins, name, email); err != nil {
		return fmt.Errorf("configure Git: %w", err)
	}
	for _, cfg := range configs {
		// Identity is handled exclusively by identity set, including its undo data.
		cfg.Name, cfg.Email = "", ""
		req := sdk.NewRequest("setup")
		// A plugins.yaml block fills in only absent keys. Send every key setup
		// covers, so nothing applies that Confirmation did not list.
		req.Settings, _ = sdk.MarshalSettings(struct {
			types.GitConfig
			Defaults bool `json:"defaults"`
		}{GitConfig: cfg})
		result, err := runPluginStep(ctx, plugins, gitplugin.Name, req)
		m.recordPluginStep(result)
		if err != nil {
			return err
		}
	}
	return nil
}

// getSelectedShell returns the currently selected shell or default
func (m *SetupModel) getSelectedShell() string {
	if m.selections.selectedShell >= 0 && m.selections.selectedShell < len(m.system.shells) {
		return m.system.shells[m.selections.selectedShell]
	}
	return DetectCurrentShell()
}

// getSelectedTheme returns the currently selected theme or empty string
func (m *SetupModel) getSelectedTheme() string {
	if m.selections.selectedTheme >= 0 && m.selections.selectedTheme < len(m.system.themes) {
		return m.system.themes[m.selections.selectedTheme]
	}
	return "" // No theme selected
}

// saveThemePreference saves the user's theme selection to the database
func (m *SetupModel) saveThemePreference() error {
	log.Info("Saving theme preference", "theme", m.system.themes[m.selections.selectedTheme])

	// Create theme repository using the system repository
	systemRepo, ok := m.repo.(types.SystemRepository)
	if !ok {
		return fmt.Errorf("repository does not implement SystemRepository interface")
	}
	themeRepo := repository.NewThemeRepository(systemRepo)

	// Save the selected theme as global preference
	selectedTheme := m.system.themes[m.selections.selectedTheme]
	if err := themeRepo.SetGlobalTheme(selectedTheme); err != nil {
		return fmt.Errorf("failed to save global theme preference: %w", err)
	}

	log.Info("Theme preference saved successfully", "theme", selectedTheme)
	return nil
}
