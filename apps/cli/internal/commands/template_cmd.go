package commands

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/templateexec"
	"github.com/jameswlane/devex/apps/cli/internal/templates"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type pluginBootstrapProvider func() *bootstrap.PluginBootstrap

func newTemplatePlanner(manager *templates.TemplateManager, settings config.CrossPlatformSettings, repo types.Repository, provider pluginBootstrapProvider) templates.TemplatePlanner {
	// Dry runs and resume can plan before the plugin runtime starts.
	plugins := &localPlugins{provider: provider}
	planner := templates.TemplatePlanner{
		Manager:           manager,
		AppResolver:       templates.NewAppResolver(settings.GetApplicationByName),
		DependencyAliases: types.DependencyAliases(settings.GetAllApps()),
		AppBinaries:       func(name, declared string) []string { return catalogAppBinaries(settings, name, declared) },
		AppPresent: func(name, declared string, commandFound bool) bool {
			return catalogAppPresent(settings, repo, name, declared, commandFound)
		},
		HasItemSchema: func(ctx context.Context, provider string) bool {
			return installers.ProviderHasItemSchema(ctx, plugins.resolve(), provider)
		},
		Schemas: pluginschema.NewStore(settings.HomeDir, plugins),
	}
	if provider != nil {
		if pb := provider(); pb != nil {
			planner.PluginAvailable = pb.IsPluginAvailable
		}
	}
	return planner
}

// newTemplateRuntime returns a runtime whose app steps check hook and script
// commands against the user's security settings, as `devex install` does.
func newTemplateRuntime(store state.StateStore, executor templateexec.PluginExecutor, settings config.CrossPlatformSettings) (*templateexec.ExecutionRuntime, error) {
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return nil, err
	}
	runtime := templateexec.NewExecutionRuntime(store, executor)
	runtime.Executors[templates.StepTypeApp] = templateexec.PluginStepExecutor{PluginExecutor: executor, CommandValidator: validator}
	return runtime, nil
}

// catalogAppBinaries returns the executable names that show the catalog app
// name is already installed on this host (its installed_binary, verify.binary,
// and agentapi.DependencyCommands), or nil when no app matches or it has no
// install option on this host.
func catalogAppBinaries(settings config.CrossPlatformSettings, name, declared string) []string {
	resolved, err := settings.GetApplicationByName(name)
	if err != nil || resolved == nil {
		return nil
	}
	for _, app := range settings.GetAllApps() {
		if app.Name == resolved.Name {
			opt := app.SelectedOption()
			if strings.TrimSpace(opt.Provider) == "" || opt.Provider == types.InstallMethodConfig {
				return nil
			}
			var binaries []string
			add := func(cmd string) {
				cmd = strings.TrimSpace(cmd)
				if cmd != "" && !slices.Contains(binaries, cmd) {
					binaries = append(binaries, cmd)
				}
			}
			add(opt.InstalledBinary())
			add(opt.Verify.Binary)
			for _, cmd := range agentapi.DependencyCommands(app.Name, opt, declared) {
				add(cmd)
			}
			return binaries
		}
	}
	return nil
}

// catalogAppPresent reports whether the catalog app name counts as installed,
// as it does for devex install (agentapi.DependencyPresent). A command that was
// found is enough unless DevEx's own install of the app didn't finish; on Linux
// that keeps a Docker engine the user installed from being replaced.
func catalogAppPresent(settings config.CrossPlatformSettings, repo types.Repository, name, declared string, commandFound bool) bool {
	if repo == nil {
		return commandFound
	}
	for _, app := range settings.GetAllApps() {
		if app.Name != name {
			continue
		}
		if commandFound && !tui.InstallUnfinished(repo, app) {
			return true
		}
		return agentapi.DependencyPresent(repo, app, declared)
	}
	return commandFound
}

// NewTemplateCmd creates a new template command with versioning support
func NewTemplateCmd(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "template",
		Short: "Manage DevEx templates and their versions",
		Long: `Manage DevEx templates including built-in and user templates.

This command provides comprehensive template management including:
  • List available templates and their versions
  • Check for template updates
  • Update specific templates or all at once
  • View detailed template information
  • Manage template versioning and history

Templates are versioned using semantic versioning and support automatic updates
for built-in templates while preserving user customizations.

Examples:
  # List all templates with version information
  devex template list
  
  # Check for available template updates
  devex template check-updates
  
  # Update a specific template
  devex template update full-stack
  
  # Update all templates
  devex template update --all
  
  # Show detailed template information
  devex template info backend
  
  # Show template version summary
  devex template status`,
	}

	// Add subcommands
	cmd.AddCommand(newTemplateListCmd())
	cmd.AddCommand(newTemplateCheckUpdatesCmd())
	cmd.AddCommand(newTemplateUpdateCmd())
	cmd.AddCommand(newTemplateInfoCmd())
	cmd.AddCommand(newTemplateStatusCmd())
	cmd.AddCommand(newTemplateInitCmd())
	cmd.AddCommand(newTemplateValidateCmd())
	cmd.AddCommand(newTemplatePlanCmd(repo, settings, getPluginBootstrap))
	cmd.AddCommand(NewTemplateCustomCmd(repo, settings))

	return cmd
}

func newTemplateValidateCmd() *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "validate <id-or-path>",
		Short: "Validate a template schema",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			homeDir, err := devexHomeDir()
			if err != nil {
				return fmt.Errorf("failed to determine user home directory: %w", err)
			}
			manager := templates.NewTemplateManager(homeDir)
			spec, err := manager.GetTemplateSpecByIDOrPath(args[0])
			if err != nil {
				return err
			}
			if err := manager.ValidateTemplateSpec(*spec); err != nil {
				return err
			}

			result := map[string]any{
				"valid":    true,
				"id":       spec.ID,
				"name":     spec.Name,
				"version":  spec.Version,
				"template": args[0],
			}
			if len(spec.Diagnostics) > 0 {
				result["diagnostics"] = spec.Diagnostics
			}
			switch format {
			case "json":
				data, err := json.MarshalIndent(result, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
			case "yaml":
				data, err := yaml.Marshal(result)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
			default:
				if !viper.GetBool("quiet") {
					for _, d := range spec.Diagnostics {
						cmd.PrintErrf("Warning: %s in %s\n", d.Message, d.Field)
					}
				}
				green := color.New(color.FgGreen).SprintFunc()
				fmt.Printf("%s Template %s is valid\n", green("✓"), spec.ID)
			}
			return nil
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	return cmd
}

func newTemplatePlanCmd(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		format         string
		action         string
		answers        []string
		answerFiles    []string
		nonInteractive bool
	)

	cmd := &cobra.Command{
		Use:   "plan <id-or-path>",
		Short: "Build and display a template execution plan",
		// Template steps name catalog applications.
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		Args:        cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			homeDir, err := devexHomeDir()
			if err != nil {
				return fmt.Errorf("failed to determine user home directory: %w", err)
			}
			manager := templates.NewTemplateManager(homeDir)
			planner := newTemplatePlanner(manager, settings, repo, getPluginBootstrap)

			spec, plan, err := planner.PlanWithSpec(cmd.Context(), args[0], templates.PlanOptions{
				Action: templates.LifecycleAction(action),
				InputOptions: templates.InputResolverOptions{
					Answers:        answers,
					AnswerFiles:    answerFiles,
					NonInteractive: nonInteractive,
				},
				ValidatePlugins: planner.PluginAvailable != nil && !viper.GetBool("skip-plugin-download") && !viper.GetBool("offline"),
			})
			if err != nil {
				return err
			}
			if err := templateexec.CheckOrgPolicy(cmd.Context(), *plan, nil, templateexec.ExecuteOptions{DryRun: true, PluginSettings: settings.Plugins}); err != nil {
				return err
			}
			redactedPlan := templates.RedactPlan(*spec, *plan)
			return displayExecutionPlan(cmd.Context(), cmd.OutOrStdout(), &redactedPlan, format, settings.Plugins)
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	cmd.Flags().StringVar(&action, "action", string(templates.LifecycleInstall), "Lifecycle action to plan (install, maintain, status, remove)")
	cmd.Flags().StringArrayVar(&answers, "answer", nil, "Template input answer in key=value form")
	cmd.Flags().StringArrayVar(&answerFiles, "answers", nil, "YAML file containing template input answers")
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "Fail instead of prompting for missing required inputs")
	return cmd
}

func newTemplateListCmd() *cobra.Command {
	var (
		format      string
		source      string
		showUpdates bool
		includeUser bool
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all available templates with version information",
		Args:  cobra.NoArgs,
		Long: `List all available templates including built-in and user templates.

Shows version information, update status, and template metadata for easy overview
of your template ecosystem.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			// Initialize and scan templates
			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			templateVersions, err := tvm.GetTemplateVersions()
			if err != nil {
				return fmt.Errorf("failed to get template versions: %w", err)
			}
			if err := mergeCanonicalTemplateVersions(templateVersions); err != nil {
				return err
			}

			// Filter templates
			filteredTemplates := make(map[string]*templates.TemplateVersion)
			for id, template := range templateVersions {
				if source != "" && template.Source != source {
					continue
				}
				if !includeUser && template.Source == "user" {
					continue
				}
				if showUpdates && !template.UpdateAvailable {
					continue
				}
				filteredTemplates[id] = template
			}

			return displayTemplateList(filteredTemplates, format)
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	cmd.Flags().StringVar(&source, "source", "", "Filter by source (builtin, user)")
	cmd.Flags().BoolVar(&showUpdates, "updates-only", false, "Show only templates with available updates")
	cmd.Flags().BoolVar(&includeUser, "include-user", false, "Include user templates in output")

	return cmd
}

func newTemplateCheckUpdatesCmd() *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "check-updates",
		Short: "Check for available template updates",
		Args:  cobra.NoArgs,
		Long: `Check if any built-in templates have updates available.

This command scans all registered templates and compares their current versions
with the latest available versions to identify update opportunities.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			// Initialize template versioning
			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			// Scan for templates first
			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			updates, err := tvm.CheckForUpdates()
			if err != nil {
				return fmt.Errorf("failed to check for updates: %w", err)
			}

			return displayUpdateCheck(updates, format, tvm)
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")

	return cmd
}

func newTemplateUpdateCmd() *cobra.Command {
	var (
		all    bool
		force  bool
		format string
	)

	cmd := &cobra.Command{
		Use:   "update [template-name]",
		Short: "Record the built-in template versions shipped with this release",
		Args:  cobra.MaximumNArgs(1),
		Long: `Record the built-in template versions shipped with this DevEx release.

Built-in templates are compiled into the DevEx binary, so they change only when
DevEx itself changes. Run 'devex self-update' to get newer built-in templates;
if DevEx was installed by a package manager, update it there instead.

This command never downloads or replaces template files. It checks that each
built-in template's manifest has a valid version and that every file it lists
is present, then records that version in the template registry. Custom
templates are managed with 'devex template custom'.`,
		Example: `  # Record the shipped version of one built-in template
  devex template update backend

  # Record every built-in template, even ones already recorded
  devex template update --all --force`,
		RunE: func(cmd *cobra.Command, args []string) error {
			var templateID string
			if len(args) > 0 {
				templateID = args[0]
			}

			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			// Initialize template versioning
			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			// Scan for templates
			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			if all {
				// Update all templates
				results, err := tvm.UpdateAllTemplates(force)
				if err != nil {
					return fmt.Errorf("failed to update templates: %w", err)
				}
				if err := displayUpdateResults(results, format); err != nil {
					return err
				}
				return failedTemplateUpdates(results)
			}

			if len(args) == 0 {
				return fmt.Errorf("template name required (use --all to update all templates)")
			}

			// Update specific template
			result, err := tvm.UpdateTemplate(templateID, force)
			if err != nil {
				return fmt.Errorf("failed to update template %s: %w", templateID, err)
			}

			return displayUpdateResults([]*templates.TemplateUpdateResult{result}, format)
		},
	}

	cmd.Flags().BoolVar(&all, "all", false, "Update all templates")
	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force update even if no update is available")
	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")
	cmd.Flags().Bool("no-tui", false, "Disable TUI progress display")
	_ = cmd.Flags().MarkDeprecated("no-tui", "template update always prints plain output")

	return cmd
}

func newTemplateInfoCmd() *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "info <template-name>",
		Short: "Show detailed information about a template",
		Long: `Display comprehensive information about a specific template including
version details, manifest data, and update status.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			templateID := args[0]
			// The version registry doesn't know the user's own templates, which
			// every other command uses before a built-in one with the same ID.
			homeDir, err := devexHomeDir()
			if err != nil {
				return fmt.Errorf("failed to determine user home directory: %w", err)
			}
			userSpec, err := templates.NewTemplateManager(homeDir).GetUserTemplateSpec(templateID)
			if err != nil {
				return err
			}
			if userSpec != nil {
				return displayTemplateSpecInfo(userSpec, format)
			}
			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			// Initialize template versioning
			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			templateVersion, manifest, err := tvm.GetTemplateInfo(templateID)
			if err != nil {
				spec, specErr := loadCanonicalTemplateSpecForInfo(templateID)
				if specErr != nil {
					return fmt.Errorf("failed to get template info: %w (fallback: %w)", err, specErr)
				}
				return displayTemplateSpecInfo(spec, format)
			}

			return displayTemplateInfo(templateVersion, manifest, format)
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")

	return cmd
}

func newTemplateStatusCmd() *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show template system status and summary",
		Args:  cobra.NoArgs,
		Long: `Display a summary of the template system including counts of templates,
update availability, and system health.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			// Initialize template versioning
			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			summary, err := tvm.GetTemplateVersionSummary()
			if err != nil {
				return fmt.Errorf("failed to get template summary: %w", err)
			}

			return displayTemplateSummary(summary, format)
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json, yaml)")

	return cmd
}

func newTemplateInitCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize template versioning system",
		Args:  cobra.NoArgs,
		Long: `Initialize the template versioning system and scan for existing templates.

This command sets up the template versioning infrastructure and registers
all discovered templates in the version tracking system.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir, err := templateVersionBaseDir()
			if err != nil {
				return err
			}
			tvm := newTemplateVersions(baseDir)

			fmt.Println("Initializing template versioning system...")

			if err := tvm.InitializeTemplateVersioning(); err != nil {
				return fmt.Errorf("failed to initialize template versioning: %w", err)
			}

			fmt.Println("Scanning for templates...")

			if err := tvm.ScanAndRegisterTemplates(); err != nil {
				return fmt.Errorf("failed to scan templates: %w", err)
			}

			summary, err := tvm.GetTemplateVersionSummary()
			if err != nil {
				return fmt.Errorf("failed to get summary: %w", err)
			}

			registered := "Registered"
			if dryRunRequested() {
				registered = "Would register"
			} else {
				green := color.New(color.FgGreen).SprintFunc()
				fmt.Printf("%s Template versioning initialized successfully!\n", green("✓"))
			}
			fmt.Printf("%s %d templates (%d builtin, %d user)\n", registered,
				summary.TotalTemplates, summary.BuiltinTemplates, summary.UserTemplates)

			if summary.UpdatesAvailable > 0 {
				yellow := color.New(color.FgYellow).SprintFunc()
				fmt.Printf("%s %d template updates available\n", yellow("⚠"), summary.UpdatesAvailable)
				fmt.Println("Run 'devex template check-updates' to see available updates")
			}

			return nil
		},
	}

	return cmd
}

// newTemplateVersions returns the manager of the recorded template versions. A
// dry run keeps them in memory.
func newTemplateVersions(baseDir string) *templates.TemplateVersionManager {
	manager := templates.NewTemplateVersionManager(baseDir)
	if dryRunRequested() {
		manager.Preview()
	}
	return manager
}

func templateVersionBaseDir() (string, error) {
	homeDir, err := devexHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to determine user home directory: %w", err)
	}
	return devexpaths.ForHome(homeDir).Config, nil
}

// Display functions

func mergeCanonicalTemplateVersions(templateVersions map[string]*templates.TemplateVersion) error {
	homeDir, err := devexHomeDir()
	if err != nil {
		return fmt.Errorf("failed to determine user home directory: %w", err)
	}
	manager := templates.NewTemplateManager(homeDir)
	specs, err := manager.GetAvailableTemplateSpecsWithSources()
	if err != nil {
		return fmt.Errorf("failed to load template specs: %w", err)
	}
	for _, spec := range specs {
		if _, exists := templateVersions[spec.Spec.ID]; exists && spec.Source != "user" {
			continue
		}
		templateVersions[spec.Spec.ID] = templateVersionFromSpec(spec.Spec, spec.Source)
	}
	return nil
}

func loadCanonicalTemplateSpecForInfo(idOrPath string) (*templates.TemplateSpec, error) {
	homeDir, err := devexHomeDir()
	if err != nil {
		return nil, fmt.Errorf("failed to determine user home directory: %w", err)
	}
	manager := templates.NewTemplateManager(homeDir)
	spec, err := manager.GetTemplateSpecByIDOrPath(idOrPath)
	if err != nil {
		return nil, err
	}
	if err := manager.ValidateTemplateSpec(*spec); err != nil {
		return nil, err
	}
	return spec, nil
}

func templateVersionFromSpec(spec templates.TemplateSpec, source string) *templates.TemplateVersion {
	if source == "" {
		source = "builtin"
	}
	return &templates.TemplateVersion{
		ID:          spec.ID,
		Name:        spec.Name,
		Version:     spec.Version,
		Description: spec.Description,
		Source:      source,
		Metadata: map[string]interface{}{
			"schema_version": spec.SchemaVersion,
			"lifecycle":      lifecycleActionNames(spec.Lifecycle),
		},
	}
}

func lifecycleActionNames(lifecycle map[templates.LifecycleAction][]templates.TemplateStepSpec) []string {
	actions := make([]string, 0, len(lifecycle))
	for action := range lifecycle {
		actions = append(actions, string(action))
	}
	sort.Strings(actions)
	return actions
}

func displayTemplateList(templateVersions map[string]*templates.TemplateVersion, format string) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(templateVersions, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(templateVersions)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		// Table format
		green := color.New(color.FgGreen).SprintFunc()
		yellow := color.New(color.FgYellow).SprintFunc()
		blue := color.New(color.FgBlue).SprintFunc()
		gray := color.New(color.FgHiBlack).SprintFunc()

		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "ID\tNAME\tVERSION\tSOURCE\tUPDATE\tDESCRIPTION")
		fmt.Fprintln(w, "---\t----\t-------\t------\t------\t-----------")

		ids := make([]string, 0, len(templateVersions))
		for id := range templateVersions {
			ids = append(ids, id)
		}
		sort.Strings(ids)

		for _, id := range ids {
			template := templateVersions[id]
			updateStatus := gray("-")
			if template.UpdateAvailable {
				updateStatus = yellow(fmt.Sprintf("v%s", template.LatestVersion))
			}

			sourceColor := blue
			if template.Source == "user" {
				sourceColor = green
			}

			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
				id,
				template.Name,
				template.Version,
				sourceColor(template.Source),
				updateStatus,
				template.Description)
		}
		return w.Flush()
	}

	return nil
}

func displayUpdateCheck(updates []string, format string, tvm *templates.TemplateVersionManager) error {
	if len(updates) == 0 {
		green := color.New(color.FgGreen).SprintFunc()
		fmt.Printf("%s All templates are up to date\n", green("✓"))
		return nil
	}

	switch format {
	case "json":
		data, err := json.MarshalIndent(updates, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(updates)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		// Table format
		yellow := color.New(color.FgYellow).SprintFunc()
		blue := color.New(color.FgBlue).SprintFunc()

		fmt.Printf("%s %d template updates available:\n\n", yellow("⚠"), len(updates))

		w := tabwriter.NewWriter(os.Stdout, 0, 0, 3, ' ', 0)
		fmt.Fprintln(w, "TEMPLATE\tCURRENT\tLATEST\tDESCRIPTION")
		fmt.Fprintln(w, "--------\t-------\t------\t-----------")

		templateVersions, err := tvm.GetTemplateVersions()
		if err != nil {
			return fmt.Errorf("failed to get template versions: %w", err)
		}

		sortedUpdates := append([]string(nil), updates...)
		sort.Strings(sortedUpdates)
		for _, templateID := range sortedUpdates {
			if template, exists := templateVersions[templateID]; exists {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\n",
					blue(templateID),
					template.Version,
					yellow(template.LatestVersion),
					template.Description)
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}

		fmt.Printf("\nRun 'devex template update --all' to update all templates\n")
	}

	return nil
}

func printSkippedSteps(out io.Writer, steps []templates.SkippedStep) {
	for _, skipped := range steps {
		fmt.Fprintf(out, "skipped %s: %s\n", skipped.ID, skipped.Reason)
	}
}

func displayExecutionPlan(ctx context.Context, out io.Writer, plan *templates.ExecutionPlan, format string, pluginSettings map[string]map[string]any) error {
	if format == "json" || format == "yaml" {
		return printStructured(out, plan, format)
	}
	blue := color.New(color.FgBlue).SprintFunc()
	gray := color.New(color.FgHiBlack).SprintFunc()

	fmt.Fprintf(out, "%s Template Plan\n\n", blue("●"))
	fmt.Fprintf(out, "Template: %s@%s\n", plan.TemplateID, plan.TemplateVersion)
	fmt.Fprintf(out, "Action: %s\n", plan.Action)
	fmt.Fprintf(out, "Steps: %d\n\n", len(plan.Steps))

	w := tabwriter.NewWriter(out, 0, 0, 3, ' ', 0)
	fmt.Fprintln(w, "ORDER\tID\tTYPE\tREQUEST")
	fmt.Fprintln(w, "-----\t--\t----\t-------")
	for _, step := range plan.Steps {
		request := step.Request.Command
		if step.Request.Plugin != "" {
			request = fmt.Sprintf("%s %s", step.Request.Plugin, step.Request.Command)
		}
		if len(step.Request.Args) > 0 {
			request = fmt.Sprintf("%s %s", request, strings.Join(step.Request.Args, " "))
		}
		if request == "" {
			request = gray("-")
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", step.Order, step.ID, step.Type, request)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	if len(plan.SkippedSteps) > 0 {
		fmt.Fprintln(out)
		printSkippedSteps(out, plan.SkippedSteps)
	}
	return printTemplateHooks(ctx, out, plan.Steps, pluginSettings)
}

// printStructured writes value as JSON, or as YAML with format "yaml".
func printStructured(out io.Writer, value any, format string) error {
	var data []byte
	var err error
	if format == "yaml" {
		data, err = yaml.Marshal(value)
	} else {
		data, err = json.MarshalIndent(value, "", "  ")
	}
	if err != nil {
		return fmt.Errorf("failed to marshal %s: %w", strings.ToUpper(format), err)
	}
	_, err = fmt.Fprintln(out, string(data))
	return err
}

// printTemplateHooks lists what the hooks and configuration files of the apps
// that steps install do, in the order a real run does it.
func printTemplateHooks(ctx context.Context, out io.Writer, steps []templates.PlannedStep, pluginSettings map[string]map[string]any) error {
	var hooks tui.HookPreview
	for _, step := range steps {
		app := step.App
		if app == nil || len(app.PreInstall)+len(app.PostInstall)+len(app.ConfigFiles) == 0 ||
			(step.Request.Command != sdk.CommandInstall && app.InstallMethod != types.InstallMethodPlugin) {
			continue
		}
		pre, post, err := hooks.TemplateSteps(ctx, *app, pluginSettings)
		if err != nil {
			return fmt.Errorf("preview %s hooks: %w", app.Name, err)
		}
		fmt.Fprintf(out, "\nHooks and configuration files of %s:\n", step.ID)
		printHookSteps(out, pre)
		configfiles.Apply(ctx, app.Name, app.ConfigFiles, true, func(message string) { fmt.Fprintln(out, message) })
		printHookSteps(out, post)
	}
	return nil
}

// runTemplateUpdateWithProgress runs template update with TUI progress tracking
// failedTemplateUpdates returns an error naming every template whose update
// failed, so the command exits non-zero when any of them did.
func failedTemplateUpdates(results []*templates.TemplateUpdateResult) error {
	var failed []string
	for _, result := range results {
		if !result.Success {
			failed = append(failed, result.TemplateID)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	sort.Strings(failed)
	return fmt.Errorf("failed to update %d template(s): %s", len(failed), strings.Join(failed, ", "))
}

func displayUpdateResults(results []*templates.TemplateUpdateResult, format string) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(results, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(results)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		// Table format
		green := color.New(color.FgGreen).SprintFunc()
		red := color.New(color.FgRed).SprintFunc()
		yellow := color.New(color.FgYellow).SprintFunc()

		for _, result := range results {
			if result.Success {
				fmt.Printf("%s %s\n", green("✓"), result.Message)
				if result.OldVersion != result.NewVersion {
					fmt.Printf("  Version: %s → %s\n", result.OldVersion, result.NewVersion)
				}
				if len(result.FilesVerified) > 0 {
					fmt.Printf("  Files verified: %d\n", len(result.FilesVerified))
				}
			} else {
				fmt.Printf("%s %s: %s\n", red("✗"), result.TemplateID, result.Message)
			}

			if len(result.Warnings) > 0 {
				for _, warning := range result.Warnings {
					fmt.Printf("  %s %s\n", yellow("⚠"), warning)
				}
			}

			fmt.Println()
		}
	}

	return nil
}

func displayTemplateInfo(templateVersion *templates.TemplateVersion, manifest *templates.VersionableTemplateManifest, format string) error {
	info := struct {
		Version  *templates.TemplateVersion             `json:"version" yaml:"version"`
		Manifest *templates.VersionableTemplateManifest `json:"manifest" yaml:"manifest"`
	}{
		Version:  templateVersion,
		Manifest: manifest,
	}

	switch format {
	case "json":
		data, err := json.MarshalIndent(info, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(info)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		// Formatted display
		blue := color.New(color.FgBlue).SprintFunc()
		green := color.New(color.FgGreen).SprintFunc()
		yellow := color.New(color.FgYellow).SprintFunc()
		gray := color.New(color.FgHiBlack).SprintFunc()

		fmt.Printf("%s Template Information\n\n", blue("●"))

		fmt.Printf("ID: %s\n", templateVersion.ID)
		fmt.Printf("Name: %s\n", templateVersion.Name)
		fmt.Printf("Version: %s", templateVersion.Version)
		if templateVersion.UpdateAvailable {
			fmt.Printf(" %s (Latest: %s)", yellow("(Update Available)"), templateVersion.LatestVersion)
		}
		fmt.Println()

		fmt.Printf("Source: %s\n", templateVersion.Source)
		fmt.Printf("Description: %s\n", templateVersion.Description)
		fmt.Printf("Last Updated: %s\n", templateVersion.LastUpdated.Format("2006-01-02 15:04:05"))

		if manifest.Author != "" {
			fmt.Printf("Author: %s\n", manifest.Author)
		}
		if manifest.License != "" {
			fmt.Printf("License: %s\n", manifest.License)
		}
		if manifest.Homepage != "" {
			fmt.Printf("Homepage: %s\n", manifest.Homepage)
		}

		if len(manifest.Categories) > 0 {
			fmt.Printf("Categories: %s\n", strings.Join(manifest.Categories, ", "))
		}
		if len(manifest.Tags) > 0 {
			fmt.Printf("Tags: %s\n", strings.Join(manifest.Tags, ", "))
		}

		fmt.Printf("Files: %d\n", len(manifest.Files))
		if len(manifest.Files) > 0 {
			for _, file := range manifest.Files {
				fmt.Printf("  • %s\n", gray(file))
			}
		}

		fmt.Printf("Checksum: %s\n", gray(templateVersion.Checksum))

		if templateVersion.UpdateAvailable {
			fmt.Printf("\n%s Update available! Run 'devex template update %s' to update.\n",
				green("✓"), templateVersion.ID)
		}
	}

	return nil
}

func displayTemplateSpecInfo(spec *templates.TemplateSpec, format string) error {
	switch format {
	case "json":
		return printJSON(spec)
	case "yaml":
		return printYAML(spec)
	case "table":
		blue := color.New(color.FgBlue).SprintFunc()
		fmt.Printf("%s Template Information\n\n", blue("●"))
		fmt.Printf("ID: %s\n", spec.ID)
		fmt.Printf("Name: %s\n", spec.Name)
		fmt.Printf("Version: %s\n", spec.Version)
		fmt.Printf("Schema: %s\n", spec.SchemaVersion)
		fmt.Printf("Description: %s\n", spec.Description)
		if spec.Author != "" {
			fmt.Printf("Author: %s\n", spec.Author)
		}
		if spec.Homepage != "" {
			fmt.Printf("Homepage: %s\n", spec.Homepage)
		}
		if len(spec.Categories) > 0 {
			fmt.Printf("Categories: %s\n", strings.Join(spec.Categories, ", "))
		}
		if len(spec.Tags) > 0 {
			fmt.Printf("Tags: %s\n", strings.Join(spec.Tags, ", "))
		}
		actions := lifecycleActionNames(spec.Lifecycle)
		fmt.Printf("Lifecycle: %s\n", strings.Join(actions, ", "))
		return nil
	default:
		return unsupportedFormat(format)
	}
}

func displayTemplateSummary(summary *templates.TemplateVersionSummary, format string) error {
	switch format {
	case "json":
		data, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return fmt.Errorf("failed to marshal JSON: %w", err)
		}
		fmt.Println(string(data))
	case "yaml":
		data, err := yaml.Marshal(summary)
		if err != nil {
			return fmt.Errorf("failed to marshal YAML: %w", err)
		}
		fmt.Println(string(data))
	default:
		// Formatted display
		blue := color.New(color.FgBlue).SprintFunc()
		green := color.New(color.FgGreen).SprintFunc()
		yellow := color.New(color.FgYellow).SprintFunc()

		fmt.Printf("%s Template System Status\n\n", blue("●"))

		fmt.Printf("Total Templates: %d\n", summary.TotalTemplates)
		fmt.Printf("  Built-in: %d\n", summary.BuiltinTemplates)
		fmt.Printf("  User: %d\n", summary.UserTemplates)

		if summary.UpdatesAvailable > 0 {
			fmt.Printf("Updates Available: %s\n", yellow(fmt.Sprintf("%d", summary.UpdatesAvailable)))
			if len(summary.TemplatesWithUpdates) > 0 {
				fmt.Printf("Templates with updates:\n")
				for _, templateID := range summary.TemplatesWithUpdates {
					fmt.Printf("  • %s\n", templateID)
				}
			}
		} else {
			fmt.Printf("Updates Available: %s\n", green("0"))
		}

		fmt.Printf("Last Checked: %s\n", summary.LastChecked)

		if summary.UpdatesAvailable > 0 {
			fmt.Printf("\nRun 'devex template update --all' to update all templates\n")
		}
	}

	return nil
}
