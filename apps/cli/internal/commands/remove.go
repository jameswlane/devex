package commands

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"

	"charm.land/bubbles/v2/list"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/types"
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

// NewRemoveModel creates a new remove command TUI model
func NewRemoveModel(settings config.CrossPlatformSettings) *RemoveModel {
	configuredApps, _ := configuredEditableApplications(settings)
	definitions, _ := inlineDefinitions()

	// Create dependency map
	catalog, _ := removalCatalog(settings)
	dependencyMap := removableApps(configuredApps, definitions).dependencyMap(catalog)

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
	l.Styles = appListStyles(true, removeStyle)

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
	return tea.RequestBackgroundColor
}

func (m RemoveModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.list.SetWidth(msg.Width)
		m.list.SetHeight(msg.Height - 2)
		return m, nil

	case tea.BackgroundColorMsg:
		m.list.Styles = appListStyles(msg.IsDark(), removeStyle)
		return m, nil

	case tea.KeyPressMsg:
		switch appListKey(&m.list, msg) {
		case appListQuit:
			m.quitting = true
			return m, tea.Quit

		case appListPick:
			if item, ok := m.list.SelectedItem().(RemoveAppItem); ok {
				m.selected = item.app.Name
				m.choice = fmt.Sprintf("Removing application '%s'", item.app.Name)
				if m.dryRun {
					m.choice = fmt.Sprintf("Would remove application '%s'", item.app.Name)
				}
				return m, tea.Quit
			}
		}
	}

	var cmd tea.Cmd
	m.list, cmd = m.list.Update(msg)
	return m, cmd
}

// View shows the rendered screen in the terminal's alternate buffer.
func (m RemoveModel) View() tea.View {
	view := tea.NewView(m.render())
	view.AltScreen = true
	return view
}

func (m RemoveModel) render() string {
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

// removableApp is an app that remove can act on: an inline app, which it
// uninstalls, or an entry in the application configuration, which it deletes.
type removableApp struct {
	name         string
	inline       *types.CrossPlatformApp
	dependencies []string
}

// removableAppSet holds the apps by normalized name.
type removableAppSet map[string]removableApp

// removableApps combines the configured apps with the inline ones, which win
// over a configured app of the same name.
func removableApps(configured []types.AppConfig, inline []types.CrossPlatformApp) removableAppSet {
	apps := removableAppSet{}
	for _, entry := range configured {
		apps[normalizeInstallLookup(entry.Name)] = removableApp{name: entry.Name, dependencies: entry.Dependencies}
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

// removalCatalog returns the applications that a dependency can name: the
// catalog's, and those in the application configuration, which win.
func removalCatalog(settings config.CrossPlatformSettings) ([]types.CrossPlatformApp, error) {
	configured, err := config.LoadApplicationConfigs(settings.GetConfigDir())
	if err != nil {
		return nil, fmt.Errorf("read configured applications: %w", err)
	}
	return overrideApplications(settings.GetAllApps(), configured), nil
}

// overrideApplications replaces the apps in catalog that have the name of an
// override, and adds the other overrides.
func overrideApplications(catalog, overrides []types.CrossPlatformApp) []types.CrossPlatformApp {
	result := slices.Clone(catalog)
	index := make(map[string]int, len(result))
	for i, app := range result {
		index[normalizeInstallLookup(app.Name)] = i
	}
	for _, app := range overrides {
		key := normalizeInstallLookup(app.Name)
		if i, known := index[key]; known {
			result[i] = app
			continue
		}
		index[key] = len(result)
		result = append(result, app)
	}
	return result
}

// dependencyMap maps each app's name to its dependencies. As for install, a
// dependency can be the name of an app in catalog or s, or a package or command
// that one installs. A name that no app answers to stays as it is.
func (s removableAppSet) dependencyMap(catalog []types.CrossPlatformApp) map[string][]string {
	var inline []types.CrossPlatformApp
	for _, key := range slices.Sorted(maps.Keys(s)) {
		if app := s[key].inline; app != nil {
			inline = append(inline, *app)
		}
	}
	aliases := types.DependencyAliases(overrideApplications(catalog, inline))
	depMap := make(map[string][]string, len(s))
	for _, app := range s {
		dependencies := make([]string, 0, len(app.dependencies))
		for _, name := range app.dependencies {
			if target, known := aliases[normalizeInstallLookup(name)]; known {
				name = target
			}
			dependencies = append(dependencies, name)
		}
		depMap[app.name] = dependencies
	}
	return depMap
}

// removalOrder returns the named apps, and with cascade every app that depends
// on them directly or not. Each app comes before the apps it depends on.
func (s removableAppSet) removalOrder(names []string, dependencyMap map[string][]string, cascade bool) ([]removableApp, error) {
	named := map[string]bool{}
	for _, name := range names {
		named[normalizeInstallLookup(name)] = true
	}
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

var removeHasTerminal = hasInteractiveTerminal

func checkRemoveTerminal(cmd *cobra.Command, args []string) error {
	templateID, _ := cmd.Flags().GetString("template")
	if templateID != "" || len(args) > 0 {
		return nil
	}
	if !interaction.IsInteractiveMode() || !removeHasTerminal(cmd) {
		return fmt.Errorf("interactive removal requires an interactive terminal; specify one or more application names (for example 'devex remove <app>')")
	}
	return nil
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
  • Create a backup before making changes, so that 'devex undo' can put them back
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
					Out:            cmd.OutOrStdout(),
					Answers:        answers,
					AnswerFiles:    answerFiles,
					NonInteractive: nonInteractive || !removeHasTerminal(cmd),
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

			if err := checkRemoveTerminal(cmd, args); err != nil {
				return err
			}

			// Interactive mode
			model := NewRemoveModel(settings)
			model.dryRun = dryRun

			programOptions := []tea.ProgramOption{tea.WithOutput(cmd.OutOrStdout())}
			if in := cmd.InOrStdin(); in != os.Stdin {
				programOptions = append(programOptions, tea.WithInput(in))
			}
			finalModel, err := interaction.NewProgram(model, programOptions...).Run()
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
	cmd.Flags().BoolVar(&noBackup, "no-backup", false, "Don't create a backup before removal; 'devex undo' then can't undo it")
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

	catalog, err := removalCatalog(settings)
	if err != nil {
		return err
	}
	dependencyMap := apps.dependencyMap(catalog)
	planned, err := apps.removalOrder(resolved, dependencyMap, opts.cascade)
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

	// otherDependents lists the apps that need name and that this run doesn't remove.
	otherDependents := func(name string) []string {
		return slices.DeleteFunc(getDependentApps(name, dependencyMap), func(app string) bool { return removing[normalizeInstallLookup(app)] })
	}
	hasInline := false
	for _, app := range order {
		if app.inline == nil {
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
		previewed := map[string]bool{}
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
			if app.inline != nil {
				if err := previewUserFiles(cmd.Context(), repo, settings, app.inline.ToLegacyAppConfig(), previewed, false, out); err != nil {
					return fmt.Errorf("%s: %w", app.name, err)
				}
				previewed[strings.ToLower(app.name)] = true
			}
		}
		return nil
	}

	for len(order) > 0 {
		if app := order[0]; app.inline != nil {
			if err := removeInlineApplication(cmd, *app.inline, settings, repo); err != nil {
				return err
			}
			order = order[1:]
			continue
		}
		// Entries up to the next uninstall, which can take long, are one change:
		// it is backed up right before it is made, and undone as a whole.
		count := slices.IndexFunc(order, func(app removableApp) bool { return app.inline != nil })
		if count < 0 {
			count = len(order)
		}
		if err := removeEntries(out, settings, order[:count], named, opts.noBackup); err != nil {
			return err
		}
		order = order[count:]
	}
	return nil
}

// removeEntries deletes apps from the application configuration. named holds
// the normalized names of those that the user asked for.
func removeEntries(out io.Writer, settings config.CrossPlatformSettings, apps []removableApp, named map[string]bool, noBackup bool) error {
	names := make([]string, 0, len(apps))
	detail := make([]string, 0, len(apps))
	for _, app := range apps {
		names = append(names, app.name)
		detail = append(detail, fmt.Sprintf("Removed %s from applications configuration", app.name))
	}
	description := "Removed application: "
	if len(apps) > 1 {
		description = "Removed applications: "
	}
	change := configChange{
		operation:   "remove",
		description: description + strings.Join(names, ", "),
		target:      strings.Join(names, " "),
		detail:      detail,
		metadata:    map[string]interface{}{"app_names": names},
		noBackup:    noBackup,
	}
	return change.run(settings, func() error {
		if !noBackup {
			fmt.Fprintln(out, "✅ Backup created successfully")
		}
		for _, app := range apps {
			if err := deleteApplicationConfig(settings.GetConfigDir(), app.name); err != nil {
				return fmt.Errorf("failed to remove application '%s': %w", app.name, err)
			}
			if named[normalizeInstallLookup(app.name)] {
				fmt.Fprintf(out, "✅ Successfully removed '%s' from your configuration\n", app.name)
			} else {
				fmt.Fprintf(out, "✅ Removed dependent app '%s'\n", app.name)
			}
		}
		return nil
	})
}
