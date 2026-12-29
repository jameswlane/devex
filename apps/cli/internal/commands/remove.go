package commands

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/charmbracelet/bubbles/list"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

// RemoveAppItem represents an application item for removal
type RemoveAppItem struct {
	app           types.AppConfig
	hasDependents bool
	dependentApps []string
	canRemove     bool
	removalRisks  []string
}

func (i RemoveAppItem) FilterValue() string { return i.app.Name }
func (i RemoveAppItem) Title() string       { return i.app.Name }
func (i RemoveAppItem) Description() string {
	desc := i.app.Description
	if i.hasDependents {
		desc += fmt.Sprintf(" (Required by: %s)", strings.Join(i.dependentApps, ", "))
	}
	if !i.canRemove {
		desc += " ⚠️ Cannot remove safely"
	}
	return desc
}

// RemoveModel represents the TUI state for the remove command
type RemoveModel struct {
	list     list.Model
	choice   string
	quitting bool
	settings config.CrossPlatformSettings
	dryRun   bool
	width    int
	height   int
}

// BackupInfo contains information about a configuration backup
type BackupInfo struct {
	Timestamp time.Time `yaml:"timestamp"`
	Apps      []string  `yaml:"apps"`
	FilePath  string    `yaml:"file_path"`
}

// NewRemoveModel creates a new remove command TUI model
func NewRemoveModel(settings config.CrossPlatformSettings) *RemoveModel {
	configuredApps, _ := configuredEditableApplications(settings)

	// Create dependency map
	dependencyMap := buildDependencyMap(configuredApps)

	// Create list items
	items := make([]list.Item, 0, len(configuredApps))
	for _, app := range configuredApps {
		dependentApps := getDependentApps(app.Name, dependencyMap)
		risks := calculateRemovalRisks(app, dependentApps)

		items = append(items, RemoveAppItem{
			app:           app,
			hasDependents: len(dependentApps) > 0,
			dependentApps: dependentApps,
			canRemove:     len(dependentApps) == 0 || isOptionalDependency(app),
			removalRisks:  risks,
		})
	}

	// Sort items by name
	sort.Slice(items, func(i, j int) bool {
		itemI, okI := items[i].(RemoveAppItem)
		itemJ, okJ := items[j].(RemoveAppItem)
		if !okI || !okJ {
			return false
		}
		return itemI.app.Name < itemJ.app.Name
	})

	l := list.New(items, RemoveItemDelegate{}, 80, 14)
	l.Title = "Select Applications to Remove"
	l.SetShowStatusBar(false)
	l.SetFilteringEnabled(true)
	l.Styles.Title = removeStyle
	l.Styles.PaginationStyle = paginationStyle
	l.Styles.HelpStyle = helpStyle

	return &RemoveModel{
		list:     l,
		settings: settings,
	}
}

// RemoveItemDelegate renders list items for removal
type RemoveItemDelegate struct{}

func (d RemoveItemDelegate) Height() int                             { return 2 }
func (d RemoveItemDelegate) Spacing() int                            { return 1 }
func (d RemoveItemDelegate) Update(_ tea.Msg, _ *list.Model) tea.Cmd { return nil }
func (d RemoveItemDelegate) Render(w io.Writer, m list.Model, index int, listItem list.Item) {
	i, ok := listItem.(RemoveAppItem)
	if !ok {
		return
	}

	str := fmt.Sprintf("📦 %s", i.app.Name)

	if i.hasDependents {
		str += " ⚠️"
	}

	var style lipgloss.Style
	if index == m.Index() {
		if i.canRemove {
			style = selectedRemovableStyle
		} else {
			style = selectedBlockedStyle
		}
	} else {
		if i.canRemove {
			style = removableStyle
		} else {
			style = blockedStyle
		}
	}

	fmt.Fprint(w, style.Render(str))

	// Add warning line if needed
	if i.hasDependents {
		warningText := fmt.Sprintf("  Dependencies: %s", strings.Join(i.dependentApps, ", "))
		if index == m.Index() {
			fmt.Fprint(w, "\n"+warningStyle.Render(warningText))
		} else {
			fmt.Fprint(w, "\n"+mutedStyle.Render(warningText))
		}
	}
}

var (
	removeStyle = lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color("#FAFAFA")).
			Background(lipgloss.Color("#FF6B6B")).
			Padding(0, 1)

	removableStyle = lipgloss.NewStyle().
			PaddingLeft(4).
			Foreground(lipgloss.Color("#90EE90"))

	blockedStyle = lipgloss.NewStyle().
			PaddingLeft(4).
			Foreground(lipgloss.Color("#FFB6C1"))

	selectedRemovableStyle = lipgloss.NewStyle().
				PaddingLeft(2).
				Foreground(lipgloss.Color("#00FF00")).
				Bold(true)

	selectedBlockedStyle = lipgloss.NewStyle().
				PaddingLeft(2).
				Foreground(lipgloss.Color("#FF4444")).
				Bold(true)

	warningStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#FFA500")).
			Italic(true)

	mutedStyle = lipgloss.NewStyle().
			Foreground(lipgloss.Color("#808080")).
			Italic(true)
)

func (m RemoveModel) Init() tea.Cmd {
	return nil
}

func (m RemoveModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetWidth(msg.Width)
		m.list.SetHeight(msg.Height - 2)
		return m, nil

	case tea.KeyMsg:
		switch msg.String() {
		case "ctrl+c", "q", "esc":
			m.quitting = true
			return m, tea.Quit

		case "enter":
			item, ok := m.list.SelectedItem().(RemoveAppItem)
			if ok {
				switch {
				case !item.canRemove:
					m.choice = fmt.Sprintf("Cannot remove '%s': required by %s",
						item.app.Name, strings.Join(item.dependentApps, ", "))
				case m.dryRun:
					m.choice = fmt.Sprintf("Would remove application '%s'", item.app.Name)
				default:
					// Remove the application from user config
					if err := m.removeAppFromConfig(item.app, true); err != nil {
						m.choice = fmt.Sprintf("Error removing %s: %v", item.app.Name, err)
					} else {
						m.choice = fmt.Sprintf("Successfully removed %s from your configuration", item.app.Name)
					}
				}
			}
			return m, tea.Quit
		}
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

func (m RemoveModel) View() string {
	if m.choice != "" {
		return quitTextStyle.Render(m.choice + "\n")
	}
	if m.quitting {
		return quitTextStyle.Render("Cancelled removing applications.\n")
	}

	instructions := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#888888")).
		Render("Green = Safe to remove, Red = Has dependencies, ⚠️ = Warning")

	return instructions + "\n\n" + m.list.View()
}

// removeAppFromConfig removes an application from the user's configuration
func (m *RemoveModel) removeAppFromConfig(app types.AppConfig, createBackup bool) error {
	// Create undo operation before modification
	baseDir := devexpaths.ForHome(m.settings.HomeDir).Config
	undoManager := undo.NewUndoManager(baseDir)

	metadata := map[string]interface{}{
		"app_name":        app.Name,
		"app_category":    app.Category,
		"app_description": app.Description,
		"create_backup":   createBackup,
	}

	undoOp, err := undoManager.RecordOperation("remove",
		fmt.Sprintf("Removed application: %s", app.Name),
		app.Name,
		metadata)
	if err != nil {
		// Log warning but don't block the operation
		fmt.Fprintf(os.Stderr, "Warning: Failed to record undo operation: %v\n", err)
	}

	if err := deleteApplicationConfig(m.settings.GetConfigDir(), app.Name); err != nil {
		return err
	}

	// Create new version after successful configuration change
	vm := version.NewVersionManager(baseDir)
	_, versionErr := vm.UpdateVersion(
		fmt.Sprintf("Removed application: %s", app.Name),
		[]string{fmt.Sprintf("Removed %s from applications configuration", app.Name)},
	)
	if versionErr != nil {
		// Log warning but don't fail the operation
		fmt.Fprintf(os.Stderr, "Warning: Failed to create version: %v\n", versionErr)
	}

	// Update undo operation with completion info
	if undoOp != nil {
		if updateErr := undoManager.UpdateOperation(undoOp.ID); updateErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: Failed to update undo operation: %v\n", updateErr)
		}
	}

	return nil
}

// createBackup creates a backup of the current configuration
func (m *RemoveModel) createBackup(apps []types.AppConfig) error {
	userConfigDir := m.settings.GetConfigDir()
	backupDir := filepath.Join(userConfigDir, "backups")

	// Create backup directory if it doesn't exist
	if err := os.MkdirAll(backupDir, 0750); err != nil {
		return fmt.Errorf("failed to create backup directory: %w", err)
	}

	// Create backup filename with timestamp
	timestamp := time.Now().Format("20060102_150405")
	backupFile := filepath.Join(backupDir, fmt.Sprintf("applications_%s.yaml", timestamp))

	// Create backup data
	backupData := struct {
		Applications []types.AppConfig `yaml:"applications"`
		BackupInfo   BackupInfo        `yaml:"backup_info"`
	}{
		Applications: apps,
		BackupInfo: BackupInfo{
			Timestamp: time.Now(),
			Apps:      getAppNames(apps),
			FilePath:  backupFile,
		},
	}

	data, err := yaml.Marshal(backupData)
	if err != nil {
		return fmt.Errorf("failed to marshal backup data: %w", err)
	}

	if err := os.WriteFile(backupFile, data, 0600); err != nil {
		return fmt.Errorf("failed to write backup file: %w", err)
	}

	return nil
}

// buildDependencyMap creates a map of applications and their dependencies
func buildDependencyMap(apps []types.AppConfig) map[string][]string {
	depMap := make(map[string][]string)
	for _, app := range apps {
		depMap[app.Name] = app.Dependencies
	}
	return depMap
}

// getDependentApps finds applications that depend on the given app
func getDependentApps(appName string, dependencyMap map[string][]string) []string {
	var dependents []string
	for app, deps := range dependencyMap {
		for _, dep := range deps {
			if strings.EqualFold(dep, appName) {
				dependents = append(dependents, app)
				break
			}
		}
	}
	sort.Strings(dependents)
	return dependents
}

// calculateRemovalRisks assesses the risks of removing an application
func calculateRemovalRisks(app types.AppConfig, dependentApps []string) []string {
	var risks []string

	if len(dependentApps) > 0 {
		risks = append(risks, "Has dependent applications")
	}

	// Check for system-critical apps
	criticalApps := []string{"git", "curl", "wget", "ssh"}
	for _, critical := range criticalApps {
		if app.Name == critical {
			risks = append(risks, "System-critical application")
			break
		}
	}

	return risks
}

// isOptionalDependency checks if the app is marked as optional
func isOptionalDependency(app types.AppConfig) bool {
	// This could be extended to check for optional dependency markers
	return !app.Default
}

// getAppNames extracts app names from a slice of AppConfig
func getAppNames(apps []types.AppConfig) []string {
	names := make([]string, len(apps))
	for i, app := range apps {
		names[i] = app.Name
	}
	return names
}

// NewRemoveCmd creates a new remove command
func NewRemoveCmd(repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	return NewRemoveCmdWithPluginProvider(repo, settings, nil)
}

func NewRemoveCmdWithPluginProvider(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		force          bool
		noBackup       bool
		cascade        bool
		dryRun         bool
		templateID     string
		answers        []string
		answerFiles    []string
		nonInteractive bool
		format         string
		runRef         string
	)

	cmd := &cobra.Command{
		Use:   "remove [application-name...]",
		Short: "Remove applications from your DevEx configuration",
		Args:  cobra.ArbitraryArgs,
		Long: `Remove applications from your DevEx configuration safely.

This command allows you to:
  • Browse and select configured applications for removal
  • Check for dependency conflicts before removal
  • Create automatic backups before making changes
  • Force removal of applications with dependencies
  • Cascade removal of dependent applications

Examples:
  # Interactive application removal browser
  devex remove
  
  # Remove a specific application by name
  devex remove git

  # Remove multiple applications at once
  devex remove ripgrep fzf
  
  # Remove without creating backup
  devex remove git --no-backup
  
  # Force removal even if dependencies exist
  devex remove git --force
  
  # Remove with cascade (remove dependents too)
  devex remove docker --cascade`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if templateID != "" {
				if len(args) > 0 {
					return fmt.Errorf("--template cannot be combined with application removal arguments")
				}
				return executeTemplateLifecycle(cmd.Context(), templateID, templates.LifecycleRemove, templateLifecycleOptions{
					Answers:        answers,
					AnswerFiles:    answerFiles,
					NonInteractive: nonInteractive,
					DryRun:         dryRun,
					Force:          force,
					Format:         format,
					Run:            runRef,
				}, settings, getPluginBootstrap)
			}

			if len(args) > 0 {
				return removeApplications(cmd, args, settings, repo, removeOptions{force: force, noBackup: noBackup, cascade: cascade, dryRun: dryRun}, getPluginBootstrap)
			}

			// Interactive mode
			model := NewRemoveModel(settings)
			model.dryRun = dryRun

			p := tea.NewProgram(model, tea.WithAltScreen())
			finalModel, err := p.Run()
			if err != nil {
				return fmt.Errorf("failed to run TUI: %w", err)
			}

			// Handle the result
			if removeModel, ok := finalModel.(RemoveModel); ok && removeModel.choice != "" {
				fmt.Println(removeModel.choice)
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force removal even if dependencies exist")
	cmd.Flags().BoolVar(&noBackup, "no-backup", false, "Don't create backup before removal")
	cmd.Flags().BoolVar(&cascade, "cascade", false, "Remove dependent applications as well")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be removed without making changes")
	cmd.Flags().StringVar(&templateID, "template", "", "Remove resources created by a DevEx lifecycle template")
	cmd.Flags().StringArrayVar(&answers, "answer", nil, "Template input answer in key=value form")
	cmd.Flags().StringArrayVar(&answerFiles, "answers", nil, "YAML file containing template input answers")
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "Fail instead of prompting for missing template inputs")
	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	cmd.Flags().StringVar(&runRef, "run", "latest", "Template install run to remove (latest or run ID)")
	cmd.MarkFlagsMutuallyExclusive("template", "no-backup")
	cmd.MarkFlagsMutuallyExclusive("template", "cascade")

	return cmd
}

type removeOptions struct {
	force, noBackup, cascade, dryRun bool
}

// removeApplications removes every named application. It checks all of them
// before it changes anything, so a bad name or a blocked app removes nothing.
func removeApplications(cmd *cobra.Command, names []string, settings config.CrossPlatformSettings, repo types.Repository, opts removeOptions, provider pluginBootstrapProvider) error {
	configured, err := configuredEditableApplications(settings)
	if err != nil {
		return err
	}
	findConfigured := func(name string) (types.AppConfig, bool) {
		i := slices.IndexFunc(configured, func(app types.AppConfig) bool { return strings.EqualFold(app.Name, name) })
		if i < 0 {
			return types.AppConfig{}, false
		}
		return configured[i], true
	}

	var inline []types.CrossPlatformApp
	var entries []types.AppConfig
	removing := map[string]bool{} // lowercase names this run removes
	for _, name := range names {
		app, found, err := findInlineApplication(cmd, name, settings, repo)
		if err != nil {
			return err
		}
		if found {
			if key := strings.ToLower(app.Name); !removing[key] {
				removing[key] = true
				inline = append(inline, app)
			}
			continue
		}
		entry, found := findConfigured(name)
		if !found {
			return fmt.Errorf("application '%s' not found in configuration", name)
		}
		if key := strings.ToLower(entry.Name); !removing[key] {
			removing[key] = true
			entries = append(entries, entry)
		}
	}

	dependencyMap := buildDependencyMap(configured)
	// otherDependents lists the apps that need name and that this run doesn't remove.
	otherDependents := func(name string) []string {
		return slices.DeleteFunc(getDependentApps(name, dependencyMap), func(app string) bool { return removing[strings.ToLower(app)] })
	}
	for _, app := range inline {
		if !opts.dryRun && !opts.force {
			return fmt.Errorf("removing installed application %q requires --force", app.Name)
		}
	}
	for _, entry := range entries {
		if dependents := otherDependents(entry.Name); len(dependents) > 0 && !opts.dryRun && !opts.force && !opts.cascade {
			return fmt.Errorf("cannot remove '%s': required by %s (use --force or --cascade)", entry.Name, strings.Join(dependents, ", "))
		}
	}
	if len(inline) > 0 && !opts.dryRun {
		if err := prepareApplicationInstallers(cmd.Context(), provider); err != nil {
			return err
		}
	}
	for _, app := range inline {
		// A dry run doesn't prepare the installers, so it can't check for them.
		check := checkInlineRemoval(cmd.Context(), app, settings)
		if opts.dryRun {
			check = validateExplicitRemoval(app.ToLegacyAppConfig())
		}
		if check != nil {
			return check
		}
	}

	out := cmd.OutOrStdout()
	if opts.dryRun {
		for _, app := range inline {
			fmt.Fprintf(out, "Would remove application '%s'\n", app.Name)
		}
		for _, entry := range entries {
			fmt.Fprintf(out, "Would remove application '%s'\n", entry.Name)
			if dependents := otherDependents(entry.Name); len(dependents) > 0 {
				if opts.cascade {
					fmt.Fprintf(out, "Would also remove dependent apps: %s\n", strings.Join(dependents, ", "))
				} else {
					fmt.Fprintf(out, "Warning: Required by %s; removal requires --force or --cascade\n", strings.Join(dependents, ", "))
				}
			}
		}
		return nil
	}

	// One backup of the full list: backup file names only have one-second
	// resolution, so a backup per app could overwrite the first one.
	model := &RemoveModel{settings: settings}
	if len(entries) > 0 && !opts.noBackup {
		if err := model.createBackup(configured); err != nil {
			return fmt.Errorf("failed to create backup: %w", err)
		}
		fmt.Fprintln(out, "✅ Backup created successfully")
	}
	for _, app := range inline {
		if err := removeInlineApplication(cmd, app, settings, repo); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if err := model.removeAppFromConfig(entry, false); err != nil {
			return fmt.Errorf("failed to remove application: %w", err)
		}
		fmt.Fprintf(out, "✅ Successfully removed '%s' from your configuration\n", entry.Name)
		if !opts.cascade {
			continue
		}
		for _, name := range otherDependents(entry.Name) {
			dependent, _ := findConfigured(name)
			if err := model.removeAppFromConfig(dependent, false); err != nil {
				return fmt.Errorf("failed to remove dependent application '%s': %w", name, err)
			}
			removing[strings.ToLower(name)] = true
			fmt.Fprintf(out, "✅ Removed dependent app '%s'\n", name)
		}
	}
	return nil
}
