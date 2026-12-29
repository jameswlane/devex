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
	selected string // the app to remove once the list has closed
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
	definitions, _ := inlineDefinitions()

	// Create dependency map
	dependencyMap := removableApps(configuredApps, definitions).dependencyMap()

	// Create list items
	items := make([]list.Item, 0, len(configuredApps))
	for _, app := range configuredApps {
		dependentApps := getDependentApps(app.Name, dependencyMap)
		risks := calculateRemovalRisks(app, dependentApps)

		items = append(items, RemoveAppItem{
			app:           app,
			hasDependents: len(dependentApps) > 0,
			dependentApps: dependentApps,
			canRemove:     len(dependentApps) == 0,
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
				m.selected = item.app.Name
				m.choice = fmt.Sprintf("Removing application '%s'", item.app.Name)
				if m.dryRun {
					m.choice = fmt.Sprintf("Would remove application '%s'", item.app.Name)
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

// removableApp is an app that remove can act on: an inline app, which it
// uninstalls, or an entry in the application configuration, which it deletes.
type removableApp struct {
	name         string
	inline       *types.CrossPlatformApp
	entry        types.AppConfig
	dependencies []string
}

// removableAppSet holds the apps by normalized name.
type removableAppSet map[string]removableApp

// removableApps combines the configured apps with the inline ones, which win
// over a configured app of the same name.
func removableApps(configured []types.AppConfig, inline []types.CrossPlatformApp) removableAppSet {
	apps := removableAppSet{}
	for _, entry := range configured {
		apps[normalizeInstallLookup(entry.Name)] = removableApp{name: entry.Name, entry: entry, dependencies: entry.Dependencies}
	}
	for _, app := range inline {
		apps.addInline(app)
	}
	return apps
}

func (s removableAppSet) addInline(app types.CrossPlatformApp) {
	// As for configured apps, a dependency on any platform counts.
	dependencies := slices.Concat(app.ToLegacyAppConfig().Dependencies, app.DependsOn)
	for _, opt := range app.Install {
		dependencies = append(dependencies, opt.DependsOn...)
	}
	s[normalizeInstallLookup(app.Name)] = removableApp{name: app.Name, inline: &app, dependencies: dependencies}
}

// dependencyMap maps each app's name to its dependencies.
func (s removableAppSet) dependencyMap() map[string][]string {
	depMap := make(map[string][]string, len(s))
	for _, app := range s {
		depMap[app.name] = app.dependencies
	}
	return depMap
}

// removalOrder returns the named apps, and with cascade every app that depends
// on them directly or not. Each app comes before the apps it depends on.
func (s removableAppSet) removalOrder(names []string, cascade bool) ([]removableApp, error) {
	named := map[string]bool{}
	for _, name := range names {
		named[normalizeInstallLookup(name)] = true
	}
	dependencyMap := s.dependencyMap()
	var order []removableApp
	done := map[string]bool{}
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		if i := slices.Index(path, name); i >= 0 {
			if !cascade {
				return nil // only named apps are removed, so any order will do
			}
			loop := append(slices.Clone(path[i:]), name)
			slices.Reverse(loop)
			return fmt.Errorf("cannot remove '%s' with --cascade: dependency loop: %s; remove one of these dependencies, then run the command again", path[0], strings.Join(loop, " -> "))
		}
		key := normalizeInstallLookup(name)
		if done[key] {
			return nil
		}
		for _, dependent := range getDependentApps(name, dependencyMap) {
			if err := visit(dependent, append(path, name)); err != nil {
				return err
			}
		}
		done[key] = true
		if cascade || named[key] {
			order = append(order, s[key])
		}
		return nil
	}
	for _, name := range names {
		if err := visit(s[normalizeInstallLookup(name)].name, nil); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// getDependentApps finds the other applications that depend on the given app
func getDependentApps(appName string, dependencyMap map[string][]string) []string {
	var dependents []string
	for app, deps := range dependencyMap {
		for _, dep := range deps {
			if strings.EqualFold(dep, appName) && !strings.EqualFold(app, appName) {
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
  • Cascade removal of dependent applications, direct or indirect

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

			opts := removeOptions{force: force, noBackup: noBackup, cascade: cascade, dryRun: dryRun}
			if len(args) > 0 {
				return removeApplications(cmd, args, settings, repo, opts, getPluginBootstrap)
			}

			// Interactive mode
			model := NewRemoveModel(settings)
			model.dryRun = dryRun

			programOptions := []tea.ProgramOption{tea.WithAltScreen(), tea.WithOutput(cmd.OutOrStdout())}
			if in := cmd.InOrStdin(); in != os.Stdin {
				programOptions = append(programOptions, tea.WithInput(in))
			}
			finalModel, err := tea.NewProgram(model, programOptions...).Run()
			if err != nil {
				return fmt.Errorf("failed to run TUI: %w", err)
			}

			if removeModel, ok := finalModel.(RemoveModel); ok && removeModel.selected != "" {
				return removeApplications(cmd, []string{removeModel.selected}, settings, repo, opts, getPluginBootstrap)
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force removal even if dependencies exist")
	cmd.Flags().BoolVar(&noBackup, "no-backup", false, "Don't create backup before removal")
	cmd.Flags().BoolVar(&cascade, "cascade", false, "Also remove every application that depends on the named ones, directly or indirectly")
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

// removeApplications removes every named application, and its dependents with
// --cascade. It checks all of them before it changes anything, so a bad name or
// a blocked app removes nothing.
func removeApplications(cmd *cobra.Command, names []string, settings config.CrossPlatformSettings, repo types.Repository, opts removeOptions, provider pluginBootstrapProvider) error {
	configured, err := configuredEditableApplications(settings)
	if err != nil {
		return err
	}
	definitions, err := inlineDefinitions()
	if err != nil {
		return err
	}
	apps := removableApps(configured, definitions)
	named := map[string]bool{} // normalized names
	resolved := make([]string, 0, len(names))
	for _, name := range names {
		app, found, err := findInlineApplication(cmd, name, settings, repo)
		if err != nil {
			return err
		}
		if found {
			apps.addInline(app)
			name = app.Name
		}
		if _, known := apps[normalizeInstallLookup(name)]; !known {
			return fmt.Errorf("application '%s' not found in configuration", name)
		}
		named[normalizeInstallLookup(name)] = true
		resolved = append(resolved, name)
	}

	planned, err := apps.removalOrder(resolved, opts.cascade)
	if err != nil {
		return err
	}
	order := make([]removableApp, 0, len(planned))
	removing := map[string]bool{} // normalized names
	var skipped []string
	for _, app := range planned {
		// Removing an inline app uninstalls it, so there is nothing to do for a
		// dependent that isn't installed.
		if app.inline != nil && !named[normalizeInstallLookup(app.name)] {
			installed, err := repo.GetApp(app.name)
			if err != nil && !strings.Contains(err.Error(), "not found") {
				return fmt.Errorf("failed to read installation record for %s: %w", app.name, err)
			}
			if installed == nil {
				skipped = append(skipped, app.name)
				continue
			}
		}
		if app.inline != nil {
			installed, err := installedInlineApplication(repo, *app.inline)
			if err != nil {
				return err
			}
			app.inline = &installed
		}
		order = append(order, app)
		removing[normalizeInstallLookup(app.name)] = true
	}

	dependencyMap := apps.dependencyMap()
	// otherDependents lists the apps that need name and that this run doesn't remove.
	otherDependents := func(name string) []string {
		return slices.DeleteFunc(getDependentApps(name, dependencyMap), func(app string) bool { return removing[normalizeInstallLookup(app)] })
	}
	hasInline, hasEntries := false, false
	for _, app := range order {
		if app.inline == nil {
			hasEntries = true
			continue
		}
		hasInline = true
		if !opts.dryRun && !opts.force {
			return fmt.Errorf("removing installed application %q requires --force", app.name)
		}
	}
	if !opts.dryRun && !opts.force && !opts.cascade {
		for _, app := range order {
			if dependents := otherDependents(app.name); len(dependents) > 0 {
				return fmt.Errorf("cannot remove '%s': required by %s (use --force or --cascade)", app.name, strings.Join(dependents, ", "))
			}
		}
	}
	if hasInline && !opts.dryRun {
		if err := prepareApplicationInstallers(cmd.Context(), provider); err != nil {
			return err
		}
	}
	for _, app := range order {
		if app.inline == nil {
			continue
		}
		if err := checkInlineRemoval(cmd.Context(), *app.inline, settings, opts.dryRun); err != nil {
			return err
		}
	}

	out := cmd.OutOrStdout()
	for _, name := range skipped {
		fmt.Fprintf(out, "Skipping dependent app '%s': it isn't installed, but your config file still defines it\n", name)
	}
	if opts.dryRun {
		for _, app := range order {
			if named[normalizeInstallLookup(app.name)] {
				fmt.Fprintf(out, "Would remove application '%s'\n", app.name)
			} else {
				fmt.Fprintf(out, "Would remove dependent app '%s'\n", app.name)
			}
			if app.inline != nil && !runsUninstallCommand(*app.inline) {
				fmt.Fprintf(out, "Not checked: whether the %s plugin is available, because a dry run doesn't load plugins\n", app.inline.SelectedOption().Provider)
			}
			if app.inline != nil && !opts.force {
				fmt.Fprintf(out, "Warning: '%s' is an installed application; removal requires --force\n", app.name)
			}
			if dependents := otherDependents(app.name); len(dependents) > 0 && !opts.cascade {
				fmt.Fprintf(out, "Warning: Required by %s; removal requires --force or --cascade\n", strings.Join(dependents, ", "))
			}
		}
		return nil
	}

	// One backup of the full list: backup file names only have one-second
	// resolution, so a backup per app could overwrite the first one.
	model := &RemoveModel{settings: settings}
	if hasEntries && !opts.noBackup {
		if err := model.createBackup(configured); err != nil {
			return fmt.Errorf("failed to create backup: %w", err)
		}
		fmt.Fprintln(out, "✅ Backup created successfully")
	}
	for _, app := range order {
		if app.inline != nil {
			if err := removeInlineApplication(cmd, *app.inline, settings, repo); err != nil {
				return err
			}
			continue
		}
		if err := model.removeAppFromConfig(app.entry, !opts.noBackup); err != nil {
			return fmt.Errorf("failed to remove application '%s': %w", app.name, err)
		}
		if named[normalizeInstallLookup(app.name)] {
			fmt.Fprintf(out, "✅ Successfully removed '%s' from your configuration\n", app.name)
		} else {
			fmt.Fprintf(out, "✅ Removed dependent app '%s'\n", app.name)
		}
	}
	return nil
}
