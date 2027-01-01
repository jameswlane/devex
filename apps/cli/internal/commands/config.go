package commands

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"github.com/fatih/color"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/backup"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/help"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/version"
)

// ConfigInfo represents configuration file information
type ConfigInfo struct {
	Path         string    `yaml:"path" json:"path"`
	Size         int64     `yaml:"size" json:"size"`
	ModTime      time.Time `yaml:"modified" json:"modified"`
	Exists       bool      `yaml:"exists" json:"exists"`
	Valid        bool      `yaml:"valid" json:"valid"`
	ErrorMessage string    `yaml:"error,omitempty" json:"error,omitempty"`
}

// ConfigSummary represents a summary of all configuration files
type ConfigSummary struct {
	ConfigDir        string     `yaml:"config_dir" json:"config_dir"`
	Applications     ConfigInfo `yaml:"applications" json:"applications"`
	Environment      ConfigInfo `yaml:"environment" json:"environment"`
	System           ConfigInfo `yaml:"system" json:"system"`
	Desktop          ConfigInfo `yaml:"desktop" json:"desktop"`
	Dotfiles         ConfigInfo `yaml:"dotfiles" json:"dotfiles"`
	Security         ConfigInfo `yaml:"security" json:"security"`
	InitMetadata     ConfigInfo `yaml:"init_metadata" json:"init_metadata"`
	Backups          []string   `yaml:"backups" json:"backups"`
	TotalSize        int64      `yaml:"total_size" json:"total_size"`
	LastModified     time.Time  `yaml:"last_modified" json:"last_modified"`
	ValidationErrors []string   `yaml:"validation_errors,omitempty" json:"validation_errors,omitempty"`
	// Plugins is the `plugins:` section as configured, with every value a
	// plugin marked x-devex-secret replaced.
	Plugins map[string]any `yaml:"plugins,omitempty" json:"plugins,omitempty"`
	// Machine says which folder in machines/ DevEx looks for.
	Machine config.MachineReport `yaml:"machine" json:"machine"`
	// ApplicationTiers lists the applications by the tier they come from, in
	// loading order.
	ApplicationTiers []ApplicationTier `yaml:"application_tiers" json:"application_tiers"`
}

// ApplicationTier holds the applications whose definition DevEx takes from one
// tier.
type ApplicationTier struct {
	Tier         string            `yaml:"tier" json:"tier"`
	Name         string            `yaml:"name" json:"name"`
	Applications []TierApplication `yaml:"applications" json:"applications"`
}

// TierApplication is an application, with the tiers it overrides.
type TierApplication struct {
	Name      string   `yaml:"name" json:"name"`
	Overrides []string `yaml:"overrides,omitempty" json:"overrides,omitempty"`
	described string
}

// NewConfigCmdWithPluginProvider creates the config command. The plugin system
// reads the config schemas plugins own, so `config validate` and `config show`
// can check and redact the sections those plugins define.
func NewConfigCmdWithPluginProvider(repo types.Repository, settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage DevEx configuration files",
		Long: `Manage and inspect DevEx configuration files.

This command provides utilities for:
  • Viewing current configuration status
  • Editing configuration files  
  • Validating configuration syntax and content
  • Comparing configurations
  • Managing configuration backups

Examples:
  # Show configuration summary
  devex config show
  
  # Edit applications configuration
  devex config edit applications
  
  # Validate all configuration files
  devex config validate
  
  # Compare your configuration with the latest backup
  devex config diff`,
		// AddContextualHelp below wraps RunE, so this group sets its own Args.
		Args: groupArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}

	// Add subcommands
	cmd.AddCommand(newConfigApplyCmd(repo, settings))
	cmd.AddCommand(newConfigShowCmd(settings, getPluginBootstrap))
	cmd.AddCommand(newConfigEffectiveCmd(settings))
	cmd.AddCommand(newConfigEditCmd(settings))
	cmd.AddCommand(newConfigValidateCmd(settings, getPluginBootstrap))
	cmd.AddCommand(newConfigDiffCmd(settings))
	cmd.AddCommand(newConfigInheritanceCmd(settings))
	cmd.AddCommand(newConfigTeamCmd(settings))
	cmd.AddCommand(newConfigEnvironmentCmd(settings))
	cmd.AddCommand(newConfigExportCmd(settings))
	cmd.AddCommand(newConfigImportCmd(settings))
	cmd.AddCommand(newConfigBackupCmd(settings))
	cmd.AddCommand(newConfigVersionCmd(settings))
	cmd.AddCommand(newConfigUndoCmd(settings))

	// Add contextual help integration
	AddContextualHelp(cmd, help.ContextConfiguration, "config")

	return cmd
}

// newConfigShowCmd creates the show subcommand
func newConfigShowCmd(settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		format   string
		detailed bool
	)

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show current configuration status",
		Args:  cobra.NoArgs,
		Long: `Display information about your DevEx configuration files.

Shows file status, sizes, modification times, and validation status
for all configuration files in your DevEx setup, the configuration tier that
each application comes from, and the machine name that DevEx looks for in
$DEVEX_CONFIG_DIR/config/machines/. --detailed also names the applications of
the default tier.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			summary, err := buildConfigSummary(settings)
			if err != nil {
				return fmt.Errorf("failed to build config summary: %w", err)
			}
			// Plugin settings are shown redacted: a value a plugin marked
			// x-devex-secret never reaches the terminal.
			summary.Plugins = redactedPluginSettings(cmd.Context(), settings, getPluginBootstrap)
			summarizeTiers(settings, summary)
			backups, err := backup.NewBackupManager(devexpaths.ForHome(settings.HomeDir).Config).ListBackups("", 0)
			if err != nil {
				return fmt.Errorf("failed to list backups: %w", err)
			}
			for _, b := range backups {
				summary.Backups = append(summary.Backups, b.ID)
			}

			switch format {
			case "json":
				return json.NewEncoder(cmd.OutOrStdout()).Encode(summary)
			case "yaml":
				return outputYAML(summary)
			default:
				return outputConfigTable(summary, detailed)
			}
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")
	cmd.Flags().BoolVarP(&detailed, "detailed", "d", false, "Show detailed information")

	return cmd
}

// newConfigEditCmd creates the edit subcommand
func newConfigEditCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var editor string

	cmd := &cobra.Command{
		Use:   "edit [config-type]",
		Short: "Edit configuration files",
		Args:  cobra.MaximumNArgs(1),
		Long: `Edit DevEx configuration files using your preferred editor.

Available configuration types:
  • applications - Application installations and settings
  • environment  - Programming languages and shell settings  
  • system       - Git, SSH, and terminal configurations
  • desktop      - Desktop environment and theme settings
  • all          - Open all configuration files

Examples:
  # Edit applications configuration
  devex config edit applications
  
  # Edit all configurations
  devex config edit all
  
  # Use specific editor
  devex config edit system --editor nano`,
		RunE: func(cmd *cobra.Command, args []string) error {
			configType := "all"
			if len(args) > 0 {
				configType = args[0]
			}

			return editConfiguration(cmd.Context(), settings, configType, editor)
		},
	}

	cmd.Flags().StringVarP(&editor, "editor", "e", "", "Editor to use (defaults to $EDITOR or vim)")

	return cmd
}

// newConfigValidateCmd creates the validate subcommand
func newConfigValidateCmd(settings config.CrossPlatformSettings, getPluginBootstrap pluginBootstrapProvider) *cobra.Command {
	var (
		strict bool
		format string
	)

	cmd := &cobra.Command{
		Use:   "validate",
		Short: "Validate configuration files",
		Long: `Validate DevEx configuration files for syntax and content errors.

Checks for:
  • YAML syntax errors
  • Required fields and structure
  • Valid application configurations
  • The applications list in the CLI config file (config.yaml, or the file
    --config names), as 'devex install' reads it
  • Unknown install methods (a method must be declared by a plugin manifest,
    or be the built-in plugin or script; plugins don't need to be downloaded)
  • Dependency cycles between applications, with the cycle path
  • Conflicts among selected applications and warnings for coexisting definitions
  • File permissions and accessibility

Exits non-zero when any error is found. With --format json, stdout is a JSON
object {valid, errors, warnings, infos, diagnostics[]} where each diagnostic
has a severity, a stable category (schema, install_method_unknown,
provider_unchecked, dependency_cycle, application_conflict,
dependency_native, plugin_schema, plugin_unvalidated) and a message, plus a file and field when they apply.

When no provider list is available (offline with nothing cached), provider
names cannot be checked. Validation then warns, and --strict fails with a
provider_unchecked error for each one.

A section only a plugin can check gets a plugin_unvalidated warning while that
plugin is not installed, and --strict fails. For the install options of an
application, that covers the ones you defined for this platform, not the
catalog DevEx ships.

Examples:
  # Basic validation
  devex config validate
  
  # Strict validation with detailed checks
  devex config validate --strict`,
		// validate checks the whole config directory; reject file arguments
		// instead of silently ignoring them.
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if format != "table" && format != "json" {
				return fmt.Errorf("unsupported output format %q: use table or json", format)
			}
			settings.PluginSchemas = pluginSchemaChecker(settings.HomeDir, getPluginBootstrap)
			return validateConfigurationFiles(cmd.Context(), cmd.OutOrStdout(), settings, strict, format)
		},
	}

	cmd.Flags().BoolVar(&strict, "strict", false, "Perform strict validation checks")
	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json)")
	// A failed validation is a result, not a usage error: keep stdout to the report
	// (and valid JSON with --format json).
	cmd.SilenceUsage = true

	return cmd
}

// newConfigDiffCmd creates the diff subcommand
func newConfigDiffCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		backupID string
		tool     string
	)

	cmd := &cobra.Command{
		Use:   "diff [backup-id]",
		Short: "Compare your configuration with a backup",
		Args:  cobra.MaximumNArgs(1),
		Long: `Compare your configuration with a backup, file by file.

Each file in the config folder of $DEVEX_CONFIG_DIR is compared with its own
copy in the backup, and files found on only one side are listed. Backups hold
nothing else, so config.yaml and the catalog in $DEVEX_DATA_DIR/config are not
compared. Without a backup ID, the latest backup is used.

--tool takes a program, with its arguments if it needs any. It gets the
backup's copy, then the current file. The copy is deleted when the tool exits,
so a graphical tool must wait until you close it; for VS Code, DevEx adds
--wait and --diff itself.

Examples:
  # Compare with the latest backup
  devex config diff
  
  # Compare with a specific backup (see 'devex config backup list')
  devex config diff backup-20240817-143022
  
  # Use a specific diff tool
  devex config diff --tool vimdiff
  devex config diff --tool "code --diff"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				if backupID != "" && backupID != args[0] {
					return fmt.Errorf("two backups named: %s and --backup %s; give one", args[0], backupID)
				}
				backupID = args[0]
			}
			// A failed comparison is not a usage error.
			cmd.SilenceUsage = true
			return compareConfigurations(cmd.Context(), settings, backupID, tool)
		},
	}

	cmd.Flags().StringVarP(&backupID, "backup", "b", "", "ID of the backup to compare with (default: the latest)")
	cmd.Flags().StringVarP(&tool, "tool", "t", "", "Diff tool to use, such as vimdiff or \"code --diff\" (default: diff, or fc on Windows)")

	return cmd
}

// buildConfigSummary creates a summary of all configuration files
func buildConfigSummary(settings config.CrossPlatformSettings) (*ConfigSummary, error) {
	configDir := settings.GetConfigDir()
	summary := &ConfigSummary{ConfigDir: configDir}

	configs := []struct {
		name     string
		info     *ConfigInfo
		required bool
	}{
		{"applications", &summary.Applications, true},
		{"environments", &summary.Environment, true},
		{"system", &summary.System, true},
		{"desktop", &summary.Desktop, false},
		{"dotfiles.yaml", &summary.Dotfiles, false},
		{"security.yaml", &summary.Security, false},
	}
	for _, cfg := range configs {
		validationErrors, err := inspectConfigPath(filepath.Join(configDir, cfg.name), cfg.info)
		if err != nil {
			return nil, err
		}
		if !cfg.info.Exists && !strings.HasSuffix(cfg.name, ".yaml") {
			legacyName := cfg.name
			if legacyName == "environments" {
				legacyName = "environment"
			}
			validationErrors, err = inspectConfigPath(filepath.Join(configDir, legacyName+".yaml"), cfg.info)
			if err != nil {
				return nil, err
			}
		}
		summary.ValidationErrors = append(summary.ValidationErrors, validationErrors...)
		if !cfg.info.Exists && cfg.required {
			summary.ValidationErrors = append(summary.ValidationErrors, fmt.Sprintf("%s: no configuration files found", cfg.name))
		}
		summary.TotalSize += cfg.info.Size
		if cfg.info.ModTime.After(summary.LastModified) {
			summary.LastModified = cfg.info.ModTime
		}
	}

	metadataErrors, err := inspectConfigPath(filepath.Join(configDir, "devex.yaml"), &summary.InitMetadata)
	if err != nil {
		return nil, err
	}
	summary.ValidationErrors = append(summary.ValidationErrors, metadataErrors...)
	summary.TotalSize += summary.InitMetadata.Size
	if summary.InitMetadata.ModTime.After(summary.LastModified) {
		summary.LastModified = summary.InitMetadata.ModTime
	}

	return summary, nil
}

// summarizeTiers adds the machine name and where the applications come from.
func summarizeTiers(settings config.CrossPlatformSettings, summary *ConfigSummary) {
	summary.Machine = settings.MachineReport()
	if err := settings.Machine().Err; err != nil {
		summary.ValidationErrors = append(summary.ValidationErrors, err.Error())
	}
	origins, err := config.LoadAppOrigins(settings)
	if err != nil {
		reported := slices.ContainsFunc(summary.ValidationErrors, func(problem string) bool {
			file, _, _ := strings.Cut(problem, ": ")
			return filepath.IsAbs(file) && strings.Contains(err.Error(), file)
		})
		if !reported {
			summary.ValidationErrors = append(summary.ValidationErrors, err.Error())
		}
		return
	}
	summary.ApplicationTiers = applicationTiers(origins)
}

func applicationTiers(origins *config.AppOrigins) []ApplicationTier {
	tiers := []ApplicationTier{}
	byTier := origins.ByTier()
	for _, key := range origins.Tiers() {
		if len(byTier[key]) == 0 {
			continue
		}
		tier := ApplicationTier{Tier: key, Name: origins.TierName(key)}
		for _, app := range byTier[key] {
			tier.Applications = append(tier.Applications, TierApplication{
				Name: app, Overrides: origins.Of(app).Overrides, described: origins.Describe(app),
			})
		}
		tiers = append(tiers, tier)
	}
	return tiers
}

// line names the applications of the tier, or only counts the many of the
// default tier.
func (t ApplicationTier) line(detailed bool) string {
	if t.Tier == config.TierDefault && !detailed {
		return fmt.Sprintf("%s: %d application(s)", t.Name, len(t.Applications))
	}
	names := make([]string, 0, len(t.Applications))
	for _, app := range t.Applications {
		names = append(names, app.described)
	}
	return fmt.Sprintf("%s: %s", t.Name, strings.Join(names, ", "))
}

func inspectConfigPath(path string, info *ConfigInfo) ([]string, error) {
	stat, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect config path %s: %w", path, err)
	}

	info.Path = path
	info.Valid = true
	var validationErrors []string
	inspectFile := func(filePath string, fileInfo os.FileInfo) {
		data, err := os.ReadFile(filePath)
		if err != nil {
			info.Valid = false
			info.ErrorMessage = err.Error()
			validationErrors = append(validationErrors, fmt.Sprintf("%s: %v", filePath, err))
			return
		}
		info.Exists = true
		info.Size += fileInfo.Size()
		if fileInfo.ModTime().After(info.ModTime) {
			info.ModTime = fileInfo.ModTime()
		}
		var content interface{}
		if err := yaml.Unmarshal(data, &content); err != nil {
			info.Valid = false
			info.ErrorMessage = err.Error()
			validationErrors = append(validationErrors, fmt.Sprintf("%s: %v", filePath, err))
		}
	}

	if !stat.IsDir() {
		inspectFile(path, stat)
		return validationErrors, nil
	}
	if err := filepath.WalkDir(path, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || (!strings.HasSuffix(entry.Name(), ".yaml") && !strings.HasSuffix(entry.Name(), ".yml")) {
			return nil
		}
		fileInfo, err := entry.Info()
		if err != nil {
			return err
		}
		inspectFile(filePath, fileInfo)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("inspect config directory %s: %w", path, err)
	}
	return validationErrors, nil
}

// outputConfigTable displays the configuration summary as a formatted table
func outputConfigTable(summary *ConfigSummary, detailed bool) error {
	green := color.New(color.FgGreen).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	fmt.Printf("%s DevEx Configuration Summary\n", cyan("📋"))
	fmt.Printf("Config Directory: %s\n\n", summary.ConfigDir)

	// Configuration files table
	fmt.Printf("%s Configuration Files:\n", cyan("📁"))
	fmt.Printf("%-15s %-8s %-10s %-20s %s\n", "FILE", "STATUS", "SIZE", "MODIFIED", "NOTES")
	fmt.Println(strings.Repeat("─", 80))

	configs := []struct {
		name string
		info ConfigInfo
	}{
		{"applications", summary.Applications},
		{"environment", summary.Environment},
		{"system", summary.System},
		{"desktop", summary.Desktop},
		{"dotfiles.yaml", summary.Dotfiles},
		{"security.yaml", summary.Security},
		{"init metadata", summary.InitMetadata},
	}

	for _, cfg := range configs {
		status := red("✗ Missing")
		size := "-"
		modified := "-"
		notes := ""

		if cfg.info.Exists {
			if cfg.info.Valid {
				status = green("✓ Valid")
			} else {
				status = yellow("⚠ Invalid")
				notes = cfg.info.ErrorMessage
			}
			size = formatSize(cfg.info.Size)
			modified = cfg.info.ModTime.Format("Jan 02 15:04")
		} else if cfg.name == "desktop" || cfg.name == "init metadata" || cfg.name == "dotfiles.yaml" || cfg.name == "security.yaml" {
			status = yellow("- Optional")
		}

		fmt.Printf("%-15s %-8s %-10s %-20s %s\n", cfg.name, status, size, modified, notes)
	}

	fmt.Println()

	// Plugin settings, with every value a plugin marked x-devex-secret
	// already replaced by the caller.
	if len(summary.Plugins) > 0 {
		fmt.Printf("%s Plugin Settings:\n", cyan("🔌"))
		for _, plugin := range slices.Sorted(maps.Keys(summary.Plugins)) {
			fmt.Printf("  %s: %v\n", plugin, summary.Plugins[plugin])
		}
		fmt.Println()
	}

	fmt.Printf("%s Machine:\n", cyan("💻"))
	for _, line := range summary.Machine.Lines() {
		fmt.Printf("  %s\n", line)
	}
	fmt.Println()

	if len(summary.ApplicationTiers) > 0 {
		fmt.Printf("%s Applications by Tier:\n", cyan("📦"))
		for _, tier := range summary.ApplicationTiers {
			fmt.Printf("  %s\n", tier.line(detailed))
		}
		fmt.Println()
	}

	// Summary statistics
	fmt.Printf("%s Statistics:\n", cyan("📊"))
	fmt.Printf("Total Size: %s\n", formatSize(summary.TotalSize))
	if !summary.LastModified.IsZero() {
		fmt.Printf("Last Modified: %s\n", summary.LastModified.Format("2006-01-02 15:04:05"))
	}
	fmt.Printf("Backups: %d\n", len(summary.Backups))

	// Validation errors
	if len(summary.ValidationErrors) > 0 {
		fmt.Printf("\n%s Validation Issues:\n", red("⚠️"))
		for _, err := range summary.ValidationErrors {
			fmt.Printf("  • %s\n", err)
		}
	} else {
		fmt.Printf("\n%s All configuration files are valid!\n", green("✅"))
	}

	// Backup information
	if detailed && len(summary.Backups) > 0 {
		fmt.Printf("\n%s Available Backups:\n", cyan("💾"))
		for _, backup := range summary.Backups {
			fmt.Printf("  • %s\n", backup)
		}
	}

	return nil
}

// outputYAML displays the configuration summary as YAML
func outputYAML(summary *ConfigSummary) error {
	data, err := yaml.Marshal(summary)
	if err != nil {
		return fmt.Errorf("failed to marshal summary: %w", err)
	}

	fmt.Print(string(data))
	return nil
}

// editConfiguration opens configuration files for editing
func editConfiguration(ctx context.Context, settings config.CrossPlatformSettings, configType, editor string) error {
	configDir := settings.GetConfigDir()
	if editor == "" {
		editor = os.Getenv("EDITOR")
		if editor == "" {
			editor = "vim"
		}
	}

	if dryRunRequested() {
		// A missing default is written first, so look at a copy.
		return previewTree(os.Stdout, configDir, func(dir string) error {
			files, err := editableConfigFiles(dir, configType)
			if err == nil {
				fmt.Printf("Would open %d file(s) in %s with %s\n", len(files), configDir, editor)
			}
			return err
		})
	}
	files, err := editableConfigFiles(configDir, configType)
	if err != nil {
		return err
	}
	// Run from the config directory with relative paths: Windows caps a .cmd
	// editor's command line (code.cmd, for example) at 8191 characters, and the
	// catalog has enough files to pass that with absolute paths.
	if strings.ContainsAny(editor, `/\`) && !filepath.IsAbs(editor) {
		if abs, absErr := filepath.Abs(editor); absErr == nil {
			editor = abs
		}
	}
	for i, file := range files {
		if rel, relErr := filepath.Rel(configDir, file); relErr == nil {
			files[i] = rel
		}
	}
	cmd := exec.CommandContext(ctx, editor, files...) // #nosec G702 -- opens the user's own $EDITOR by design
	cmd.Dir = configDir
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	fmt.Printf("Opening %d file(s) with %s...\n", len(files), editor)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("edit configuration with %s: %w", editor, err)
	}
	return nil
}

func editableConfigFiles(configDir, configType string) ([]string, error) {
	configTypes := []string{configType}
	if configType == "all" {
		configTypes = []string{"applications", "environment", "system", "desktop", "dotfiles", "security"}
	}
	var files []string
	for _, name := range configTypes {
		if name == "dotfiles" || name == "security" {
			path := filepath.Join(configDir, name+".yaml")
			if _, err := os.Stat(path); err == nil {
				files = append(files, path)
			} else if !os.IsNotExist(err) {
				return nil, fmt.Errorf("check config %s: %w", path, err)
			}
			continue
		}
		directoryName := name
		if directoryName == "environment" {
			directoryName = "environments"
		}
		if directoryName != "applications" && directoryName != "environments" && directoryName != "system" && directoryName != "desktop" {
			return nil, fmt.Errorf("unknown configuration type: %s (use applications, environment, system, desktop, or all)", name)
		}

		configFiles, err := yamlFilesInDirectory(filepath.Join(configDir, directoryName))
		if err != nil {
			return nil, err
		}
		if len(configFiles) == 0 {
			legacyPath := filepath.Join(configDir, name+".yaml")
			if _, err := os.Stat(legacyPath); err == nil {
				files = append(files, legacyPath)
				continue
			} else if !os.IsNotExist(err) {
				return nil, fmt.Errorf("check legacy config %s: %w", legacyPath, err)
			}
			if err := config.WriteDefaultConfig(configDir); err != nil {
				return nil, fmt.Errorf("create default configuration: %w", err)
			}
			configFiles, err = yamlFilesInDirectory(filepath.Join(configDir, directoryName))
			if err != nil {
				return nil, err
			}
		}
		files = append(files, configFiles...)
	}
	return files, nil
}

func yamlFilesInDirectory(dir string) ([]string, error) {
	var files []string
	if err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			if os.IsNotExist(walkErr) && path == dir {
				return nil
			}
			return walkErr
		}
		if !entry.IsDir() && (strings.HasSuffix(entry.Name(), ".yaml") || strings.HasSuffix(entry.Name(), ".yml")) {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("find configuration files in %s: %w", dir, err)
	}
	return files, nil
}

// validateConfigurationFiles validates all configuration files
func validateConfigurationFiles(ctx context.Context, out io.Writer, settings config.CrossPlatformSettings, strict bool, format string) error {
	// The shipped catalog answers dependency names even before devex init. It
	// stays out of settings, because its apps aren't part of the configuration.
	known := settings
	known.Catalog = &catalog.Result{}
	if err := config.LoadCatalogOffline(ctx, known); err != nil {
		return fmt.Errorf("failed to load offline catalog: %w", err)
	}
	summary, err := buildConfigSummary(settings)
	if err != nil {
		return fmt.Errorf("failed to build config summary: %w", err)
	}

	// Summary is presentation only; diagnostics come from the shared validator.
	configs := []struct {
		name     string
		info     ConfigInfo
		required bool
	}{
		{"applications/", summary.Applications, false},
		{"environments/", summary.Environment, false},
		{"system/", summary.System, false},
		{"desktop/", summary.Desktop, false},
		{"dotfiles.yaml", summary.Dotfiles, false},
		{"security.yaml", summary.Security, false},
		{"devex.yaml", summary.InitMetadata, false},
	}

	// Schema, install methods and dependency cycles, then the applications list
	// in the CLI config file.
	result, err := agentapi.ValidateConfigFiles(ctx, settings, known.Catalog.Apps, strict)
	if err != nil {
		return err
	}
	if err := checkApplicationsList(ctx, known, &result); err != nil {
		return err
	}
	// Startup accepts a stack provider it has no provider list to check.
	stack, err := channels.StackFromViper()
	if err != nil {
		return fmt.Errorf("invalid stack config: %w", err)
	}
	severity := agentapi.SeverityWarning
	if strict {
		severity = agentapi.SeverityError
	}
	for _, role := range stack.Unchecked() {
		message := providers.Unchecked(stack.Roles[role]).Error()
		if providers.Known() {
			// There is a list, but nothing in it declares this role.
			message = fmt.Sprintf("provider %q could not be checked: no available plugin manifest declares the %q role; run this again while online", stack.Roles[role], role)
		}
		result.Add(agentapi.Diagnostic{
			Severity: severity,
			Category: agentapi.CategoryProviderUnchecked,
			File:     "config.yaml",
			Field:    "stack." + role,
			Message:  message,
		})
	}

	if format == "json" {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(result); err != nil {
			return fmt.Errorf("failed to encode validation result: %w", err)
		}
	} else {
		renderValidationTable(out, configs, result)
	}

	if result.Errors > 0 {
		return fmt.Errorf("validation failed with %d errors", result.Errors)
	}
	return nil
}

// checkApplicationsList adds the error 'devex install' reports for the
// applications list in the CLI config file, if any. settings hold the catalog
// but are not loaded: the names in the list are looked up in both.
func checkApplicationsList(ctx context.Context, settings config.CrossPlatformSettings, result *agentapi.ValidationResult) error {
	loaded, err := config.LoadCrossPlatformSettingsContext(ctx, settings.HomeDir)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		// An install stops at the configuration directories, before the list.
		if result.Errors == 0 {
			result.Add(agentapi.Diagnostic{Severity: agentapi.SeverityError, Category: agentapi.CategorySchema, Message: err.Error()})
		}
		return nil
	}
	loaded.HomeDir = settings.HomeDir
	loaded.PluginSchemas = settings.PluginSchemas
	loaded.Catalog = settings.Catalog
	err = agentapi.CheckConfiguredSelection(ctx, loaded)
	var unknown *agentapi.Error
	if errors.As(err, &unknown) && unknown.Category == "invalid_request" && config.RefreshCatalog(ctx, loaded) == nil {
		// Only the registry may know the name: look again as an install does.
		err = agentapi.CheckConfiguredSelection(ctx, loaded)
	}
	return agentapi.AddApplicationsError(ctx, result, err)
}

// renderValidationTable prints the human-readable validation report.
func renderValidationTable(out io.Writer, configs []struct {
	name     string
	info     ConfigInfo
	required bool
}, result agentapi.ValidationResult) {
	green := color.New(color.FgGreen).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()

	_, _ = fmt.Fprintf(out, "%s Validating DevEx Configuration...\n\n", yellow("🔍"))
	for _, cfg := range configs {
		_, _ = fmt.Fprintf(out, "Checking %s... ", cfg.name)
		switch {
		case !cfg.info.Exists && cfg.required:
			_, _ = fmt.Fprintf(out, "%s\n", red("❌ Missing (required)"))
		case !cfg.info.Exists:
			_, _ = fmt.Fprintf(out, "%s\n", yellow("⚠️ Missing (optional)"))
		case !cfg.info.Valid:
			_, _ = fmt.Fprintf(out, "%s\n", red("❌ Invalid YAML"))
			_, _ = fmt.Fprintf(out, "  Error: %s\n", cfg.info.ErrorMessage)
		default:
			_, _ = fmt.Fprintf(out, "%s\n", green("✅ Valid YAML"))
		}
	}

	var graph []agentapi.Diagnostic
	var notes []agentapi.Diagnostic
	var plugins []agentapi.Diagnostic
	for _, d := range result.Diagnostics {
		switch d.Category {
		case agentapi.CategorySchema:
			label := "Error"
			if d.Severity == agentapi.SeverityWarning {
				label = "Warning"
			}
			_, _ = fmt.Fprintf(out, "  %s: %s in %s.%s\n", label, d.Message, d.File, d.Field)
		case agentapi.CategoryPluginSchema, agentapi.CategoryPluginUnvalidated:
			plugins = append(plugins, d)
		case agentapi.CategoryDependencyNative:
			if d.Severity == agentapi.SeverityInfo {
				notes = append(notes, d)
			} else {
				graph = append(graph, d)
			}
		default:
			if d.Severity != agentapi.SeverityInfo {
				graph = append(graph, d)
			}
		}
	}

	_, _ = fmt.Fprintf(out, "Checking application references... ")
	if len(graph) == 0 {
		_, _ = fmt.Fprintf(out, "%s\n", green("✅ No unknown install methods, dependency cycles or conflicts"))
	} else {
		_, _ = fmt.Fprintf(out, "%s\n", red(fmt.Sprintf("❌ %d problem(s)", len(graph))))
		for _, d := range graph {
			label := "Error"
			if d.Severity == agentapi.SeverityWarning {
				label = "Warning"
			}
			_, _ = fmt.Fprintf(out, "  %s: %s in %s.%s\n", label, d.Message, d.File, d.Field)
		}
	}
	for _, d := range notes {
		_, _ = fmt.Fprintf(out, "  Note: %s in %s.%s\n", d.Message, d.File, d.Field)
	}

	_, _ = fmt.Fprintf(out, "Checking plugin configuration... ")
	if len(plugins) == 0 {
		_, _ = fmt.Fprintf(out, "%s\n", green("✅ Every section a plugin owns matches its schema"))
	} else {
		_, _ = fmt.Fprintf(out, "%s\n", yellow(fmt.Sprintf("%d finding(s)", len(plugins))))
		for _, d := range plugins {
			label, where := "Error", d.Field
			if d.Severity != agentapi.SeverityError {
				label = "Warning"
			}
			if d.File != "" {
				where = d.File + ": " + where
			}
			_, _ = fmt.Fprintf(out, "  %s: %s: %s\n", label, where, d.Message)
		}
	}

	_, _ = fmt.Fprintln(out)
	if result.Errors == 0 && result.Warnings == 0 {
		_, _ = fmt.Fprintf(out, "%s All configuration files are valid!\n", green("🎉"))
		return
	}
	if result.Errors > 0 {
		_, _ = fmt.Fprintf(out, "%s Found %d error(s)\n", red("❌"), result.Errors)
	}
	if result.Warnings > 0 {
		_, _ = fmt.Fprintf(out, "%s Found %d warning(s)\n", yellow("⚠️"), result.Warnings)
	}
}

// compareConfigurations compares each file of the user configuration with its
// copy in a backup: the one with backupID, or the latest.
func compareConfigurations(ctx context.Context, settings config.CrossPlatformSettings, backupID, tool string) error {
	command, err := parseDiffTool(tool)
	if err != nil {
		return err
	}
	manager := backup.NewBackupManager(devexpaths.ForHome(settings.HomeDir).Config)
	if backupID == "" {
		backups, err := manager.ListBackups("", 0)
		if err != nil {
			return fmt.Errorf("failed to list backups: %w", err)
		}
		latest := slices.IndexFunc(backups, func(b *backup.BackupMetadata) bool { return b.Holds(backup.PartUser) })
		if latest < 0 {
			return errors.New("no backups found; create one with 'devex config backup create'")
		}
		backupID = backups[latest].ID
	}
	if _, err := manager.BackupDir(backupID); err != nil {
		return fmt.Errorf("%w; 'devex config backup list' shows the backup IDs", err)
	}

	// The diff tool needs files: unpack the backup where only this user can
	// read it. The directory is named after the backup, for the tool's output.
	temp, err := os.MkdirTemp("", "devex-diff-*")
	if err != nil {
		return fmt.Errorf("failed to create a directory for the backup: %w", err)
	}
	defer func() { _ = os.RemoveAll(temp) }()
	backupDir := filepath.Join(temp, backupID)
	if err := manager.ExtractBackup(backupID, backupDir); err != nil {
		return fmt.Errorf("failed to read backup %s: %w", backupID, err)
	}

	currentDir := manager.ConfigDir()
	inBackup, err := filesBelow(backupDir)
	if err != nil {
		return err
	}
	current, err := filesBelow(currentDir)
	if err != nil {
		return err
	}
	all := maps.Clone(current)
	maps.Copy(all, inBackup)

	fmt.Printf("Comparing %s with backup %s\n", currentDir, backupID)
	different := false
	for _, name := range slices.Sorted(maps.Keys(all)) {
		backupFile, currentFile := filepath.Join(backupDir, name), filepath.Join(currentDir, name)
		switch {
		case !current[name]:
			different = true
			fmt.Printf("\n📄 %s: only in the backup\n", name)
			continue
		case !inBackup[name]:
			different = true
			fmt.Printf("\n📄 %s: not in the backup\n", name)
			continue
		}
		same, err := sameContent(backupFile, currentFile)
		if err != nil {
			return fmt.Errorf("compare configuration %s: %w", currentFile, err)
		}
		if same {
			continue
		}
		different = true
		fmt.Printf("\n📄 Comparing %s:\n", name)
		if err := command.run(ctx, backupFile, currentFile); err != nil {
			return fmt.Errorf("compare configuration %s using %s: %w", currentFile, command.path, err)
		}
	}
	if !different {
		fmt.Println("No differences found")
	}
	fmt.Printf("\nOnly the files in %s were compared.\n", currentDir)
	return nil
}

// filesBelow lists the files in dir by relative path, or none when dir does
// not exist.
func filesBelow(dir string) (map[string]bool, error) {
	files := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			if path == dir && os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() {
			return nil
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[name] = true
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list configuration files in %s: %w", dir, err)
	}
	return files, nil
}

func sameContent(a, b string) (bool, error) {
	first, err := os.ReadFile(a)
	if err != nil {
		return false, err
	}
	second, err := os.ReadFile(b)
	if err != nil {
		return false, err
	}
	return bytes.Equal(first, second), nil
}

// diffTool is the command that shows how two files differ.
type diffTool struct {
	path string
	args []string
	// editor marks a tool that shows differences itself, so exit status 1 is
	// a failure rather than "the files differ".
	editor bool
}

// parseDiffTool reads --tool: a program, or a program with its arguments.
func parseDiffTool(tool string) (diffTool, error) {
	fields, splitErr := splitQuoted(tool)
	if len(fields) == 0 {
		fields = []string{"diff"}
		if runtime.GOOS == "windows" {
			fields = []string{"fc"}
		}
	} else if _, err := exec.LookPath(tool); err == nil {
		fields = []string{tool} // one path, which may contain spaces
	} else if splitErr != nil {
		return diffTool{}, fmt.Errorf("invalid --tool: %w", splitErr)
	}
	path, err := exec.LookPath(fields[0])
	if err != nil {
		return diffTool{}, fmt.Errorf("diff tool not found: %w; choose another with --tool", err)
	}
	parsed := diffTool{path: path, args: fields[1:]}
	name := strings.ToLower(filepath.Base(fields[0]))
	switch strings.TrimSuffix(name, filepath.Ext(name)) {
	case "diff":
		if len(parsed.args) == 0 {
			parsed.args = []string{"-u"}
		}
	case "vimdiff":
		parsed.editor = true
	case "code", "code-insiders", "codium", "cursor":
		parsed.editor = true
		if !slices.Contains(parsed.args, "--diff") && !slices.Contains(parsed.args, "-d") {
			parsed.args = append(parsed.args, "--diff")
		}
		// The backup's copy is deleted once the tool returns. --diff takes
		// the two files that follow it, so --wait goes first.
		if !slices.Contains(parsed.args, "--wait") && !slices.Contains(parsed.args, "-w") {
			parsed.args = append([]string{"--wait"}, parsed.args...)
		}
	}
	return parsed, nil
}

// splitQuoted splits a command at spaces outside single or double quotes. A
// backslash is an ordinary character, because Windows paths contain them.
func splitQuoted(command string) ([]string, error) {
	var fields []string
	var field strings.Builder
	var quote rune
	started := false
	for _, r := range command {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			field.WriteRune(r)
		case r == '"' || r == '\'':
			quote, started = r, true
		case unicode.IsSpace(r):
			if started {
				fields = append(fields, field.String())
				field.Reset()
				started = false
			}
		default:
			field.WriteRune(r)
			started = true
		}
	}
	if started {
		fields = append(fields, field.String())
	}
	if quote != 0 {
		return fields, fmt.Errorf("unclosed quote in %q", command)
	}
	return fields, nil
}

func (t diffTool) run(ctx context.Context, backupFile, currentFile string) error {
	args := append(slices.Clone(t.args), backupFile, currentFile)
	cmd := exec.CommandContext(ctx, t.path, args...) // #nosec G204 -- the user's own --tool
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var exitErr *exec.ExitError
	if !t.editor && errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
		return nil // the files differ
	}
	return err
}

// formatSize formats a file size in bytes to a human-readable string
func formatSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}

// newConfigInheritanceCmd creates the inheritance subcommand
func newConfigInheritanceCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "inheritance",
		Short: "Show configuration inheritance hierarchy",
		Args:  cobra.NoArgs,
		Long: `Display how configuration files are inherited from defaults to user overrides.

This shows the environment-aware configuration inheritance system where:
- Default configs are loaded from $DEVEX_DATA_DIR/config/
- Default environment configs from $DEVEX_DATA_DIR/config/environments/{env}/
- Team configs are applied from $DEVEX_CONFIG_DIR/team/ (or $DEVEX_TEAM_CONFIG_DIR)
- Team environment configs from $DEVEX_CONFIG_DIR/team/environments/{env}/
- User configs are applied from $DEVEX_CONFIG_DIR/config/
- User environment configs from $DEVEX_CONFIG_DIR/config/environments/{env}/
- Machine configs from $DEVEX_CONFIG_DIR/config/machines/{host name}/
- Each tier overrides the previous one

The machine tier is the folder with the name of this machine: its host name up
to the first dot, in any letter case. On macOS that is the local host name
('scutil --get LocalHostName'), which is the same on every network. The output
shows the name that DevEx looks for, the folders for other machines, which it
doesn't use, and the tier that each application comes from.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return showConfigInheritance(settings)
		},
	}

	return cmd
}

// showConfigInheritance displays the configuration inheritance hierarchy
func showConfigInheritance(settings config.CrossPlatformSettings) error {
	defaultDir, teamDir, userDir, envDirs := settings.GetConfigDirsWithEnvironment()
	currentEnv := settings.GetEnvironment()

	fmt.Printf("📁 Environment-Aware Configuration Inheritance\n\n")
	fmt.Printf("Current Environment: %s\n\n", currentEnv)

	fmt.Printf("1. Default Configs (loaded first - lowest priority):\n")
	fmt.Printf("   📂 %s\n", defaultDir)

	// List default config files
	showConfigTier(defaultDir, "📄", false)

	fmt.Printf("\n2. Default Environment Configs (%s):\n", currentEnv)
	fmt.Printf("   📂 %s\n", envDirs["default"])
	showConfigTier(envDirs["default"], "🌍", true)

	fmt.Printf("\n3. Team Configs:\n")
	fmt.Printf("   📂 %s\n", teamDir)
	if teamConfigEnv := os.Getenv("DEVEX_TEAM_CONFIG_DIR"); teamConfigEnv != "" {
		fmt.Printf("   ℹ️  Using custom team config from DEVEX_TEAM_CONFIG_DIR\n")
	}
	showConfigTier(teamDir, "🏢", true)

	fmt.Printf("\n4. Team Environment Configs (%s):\n", currentEnv)
	fmt.Printf("   📂 %s\n", envDirs["team"])
	showConfigTier(envDirs["team"], "🏢🌍", true)

	fmt.Printf("\n5. User Configs:\n")
	fmt.Printf("   📂 %s\n", userDir)
	showConfigTier(userDir, "👤", true)

	fmt.Printf("\n6. User Environment Configs (%s):\n", currentEnv)
	fmt.Printf("   📂 %s\n", envDirs["user"])
	showConfigTier(envDirs["user"], "👤🌍", true)

	machine := settings.MachineReport()
	fmt.Printf("\n7. Machine Configs (%s - highest priority):\n", cmp.Or(machine.Name, "unknown name"))
	for _, line := range machine.Lines() {
		fmt.Printf("   💻 %s\n", line)
	}
	if machine.Used {
		showConfigTier(machine.Folder, "💻", true)
	}

	fmt.Printf("\n📦 Applications by Tier:\n")
	if origins, err := config.LoadAppOrigins(settings); err != nil {
		fmt.Printf("   ⚠️  %v\n", err)
	} else {
		for _, tier := range applicationTiers(origins) {
			fmt.Printf("   %s\n", tier.line(false))
		}
		for _, line := range origins.TurnedOffLines() {
			fmt.Printf("   %s\n", line)
		}
	}

	fmt.Printf("\n💡 Tips:\n")
	fmt.Printf("• Set DEVEX_ENV, ENVIRONMENT, or NODE_ENV to change environment (current: %s)\n", currentEnv)
	fmt.Printf("• Create environment-specific configs in environments/{env}/ subdirectories\n")
	fmt.Printf("• Environment configs override base configs in the same tier\n")
	fmt.Printf("• Put what belongs to one machine in machines/{host name}/ of your user configs\n")
	fmt.Printf("• Set DEVEX_TEAM_CONFIG_DIR to use a shared team configuration location\n")
	fmt.Printf("• Use 'devex config diff' to compare your user configs with a backup\n")

	return nil
}

// showConfigTier displays the configuration files that a tier loads. The default
// tier, without showEmpty, has hundreds: its folders are only counted.
func showConfigTier(dir, icon string, showEmpty bool) {
	if _, err := os.Stat(dir); err == nil {
		files, err := config.TierFiles(dir)
		if err != nil {
			fmt.Printf("   ⚠️  %v\n", err)
			return
		}
		inFolder := map[string]int{}
		for _, file := range files {
			if folder, _, nested := strings.Cut(file, "/"); nested && !showEmpty {
				inFolder[folder]++
				continue
			}
			size := "unreadable"
			if info, err := os.Stat(filepath.Join(dir, file)); err == nil {
				size = formatSize(info.Size())
			}
			fmt.Printf("   %s %s (%s)\n", icon, file, size)
		}
		for _, folder := range slices.Sorted(maps.Keys(inFolder)) {
			fmt.Printf("   %s %s/ (%d files)\n", icon, folder, inFolder[folder])
		}
		if len(files) == 0 && showEmpty {
			fmt.Printf("   📭 No configs found\n")
		}
	} else {
		if showEmpty {
			fmt.Printf("   📭 Directory not found\n")
		} else {
			fmt.Printf("   ⚠️  Directory not found\n")
		}
	}
}

// newConfigTeamCmd creates the team subcommand
func newConfigTeamCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "team",
		Short: "Manage team/organization configurations",
		Long: `Manage team or organization-wide configuration files.

Team configurations provide a middle layer in the inheritance hierarchy:
- Default configs (lowest priority)
- Team configs (middle priority) - shared across team/organization
- User configs (highest priority) - personal overrides

Team configs can be stored in:
- $DEVEX_CONFIG_DIR/team/ (default)
- Custom location via DEVEX_TEAM_CONFIG_DIR environment variable

Examples:
  # Show team config status
  devex config team status
  
  # Initialize team configs from current user configs
  devex config team init
  
  # Sync team configs from a shared repository
  devex config team sync https://github.com/company/devex-team-config.git`,
	}

	// Add team subcommands
	cmd.AddCommand(newConfigTeamStatusCmd(settings))
	cmd.AddCommand(newConfigTeamInitCmd(settings))
	cmd.AddCommand(newConfigTeamSyncCmd(settings))

	return cmd
}

// newConfigTeamStatusCmd creates the team status subcommand
func newConfigTeamStatusCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show team configuration status",
		Args:  cobra.NoArgs,
		Long:  `Display information about team configuration files and their status.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return showTeamConfigStatus(settings)
		},
	}

	return cmd
}

// newConfigTeamInitCmd creates the team init subcommand
func newConfigTeamInitCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		fromUser bool
		force    bool
	)

	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize team configuration",
		Args:  cobra.NoArgs,
		Long: `Initialize team configuration files.

This creates team configuration files that can be shared across your organization.
You can initialize from your current user configs or start with minimal defaults.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return initTeamConfig(settings, fromUser, force)
		},
	}

	cmd.Flags().BoolVar(&fromUser, "from-user", false, "Initialize team config from current user config")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite existing team config")

	return cmd
}

// newConfigTeamSyncCmd creates the team sync subcommand
func newConfigTeamSyncCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		branch string
		force  bool
	)

	cmd := &cobra.Command{
		Use:   "sync [repository-url]",
		Short: "Sync team configuration from repository",
		Args:  cobra.MaximumNArgs(1),
		Long: `Synchronize team configuration from a Git repository.

This allows teams to maintain shared configurations in version control
and sync them across team members' development environments.

With a repository URL, DevEx first clones it next to the team folder. It replaces
the team folder only when the clone is complete, and --force keeps the previous
folder beside it as a backup. Without a URL, DevEx pulls into the existing clone.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			repoURL := ""
			if len(args) > 0 {
				repoURL = args[0]
			}
			return syncTeamConfig(cmd.Context(), settings, repoURL, branch, force)
		},
	}

	cmd.Flags().StringVar(&branch, "branch", "main", "Git branch to sync from")
	cmd.Flags().BoolVar(&force, "force", false, "Replace a team folder that is not empty; the previous one is kept as a backup")

	return cmd
}

// showTeamConfigStatus displays team configuration status
func showTeamConfigStatus(settings config.CrossPlatformSettings) error {
	green := color.New(color.FgGreen).SprintFunc()
	red := color.New(color.FgRed).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	teamDir := settings.GetTeamConfigDir()

	fmt.Printf("%s Team Configuration Status\n\n", cyan("🏢"))
	fmt.Printf("Team Config Directory: %s\n", teamDir)

	if teamConfigEnv := os.Getenv("DEVEX_TEAM_CONFIG_DIR"); teamConfigEnv != "" {
		fmt.Printf("Source: DEVEX_TEAM_CONFIG_DIR environment variable\n")
	} else {
		fmt.Printf("Source: Default location\n")
	}

	// Check if directory exists
	if _, err := os.Stat(teamDir); os.IsNotExist(err) {
		fmt.Printf("Status: %s\n\n", red("❌ Not initialized"))
		fmt.Printf("%s To get started:\n", yellow("💡"))
		fmt.Printf("  • Run 'devex config team init' to create team configs\n")
		fmt.Printf("  • Or run 'devex config team init --from-user' to copy from your current setup\n")
		fmt.Printf("  • Or run 'devex config team sync <repo-url>' to sync from a repository\n")
		return nil
	}

	fmt.Printf("Status: %s\n\n", green("✅ Initialized"))

	// List team config files
	configFiles, err := config.ConfigurationFiles(teamDir)
	if err != nil {
		return err
	}
	fmt.Printf("%s Team Configuration Files:\n", cyan("📁"))
	fmt.Printf("%-15s %-8s %-10s %-20s\n", "FILE", "STATUS", "SIZE", "MODIFIED")
	fmt.Println(strings.Repeat("─", 60))

	hasConfigs := false
	for _, configFile := range configFiles {
		path := filepath.Join(teamDir, configFile)
		if stat, err := os.Stat(path); err == nil {
			hasConfigs = true
			status := green("✓ Present")
			size := formatSize(stat.Size())
			modified := stat.ModTime().Format("Jan 02 15:04")
			fmt.Printf("%-15s %-8s %-10s %-20s\n", configFile, status, size, modified)
		} else {
			status := yellow("- Missing")
			fmt.Printf("%-15s %-8s %-10s %-20s\n", configFile, status, "-", "-")
		}
	}

	if !hasConfigs {
		fmt.Printf("\n%s No team configuration files found\n", yellow("⚠️"))
	}

	// Check for Git repository
	gitDir := filepath.Join(teamDir, ".git")
	if _, err := os.Stat(gitDir); err == nil {
		fmt.Printf("\n%s Git repository detected\n", green("🔗"))
		fmt.Printf("Team configs are version controlled\n")
	}

	return nil
}

// initTeamConfig initializes team configuration
func initTeamConfig(settings config.CrossPlatformSettings, fromUser, force bool) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	teamDir := settings.GetTeamConfigDir()

	fmt.Printf("%s Initializing Team Configuration\n\n", cyan("🏢"))
	fmt.Printf("Team directory: %s\n", teamDir)

	// Check if already exists
	if _, err := os.Stat(teamDir); !os.IsNotExist(err) && !force {
		fmt.Printf("%s Team configuration already exists\n", yellow("⚠️"))
		fmt.Printf("Use --force to overwrite existing configuration\n")
		return nil
	}

	write := func(dir string) error {
		if fromUser {
			return copyConfigurationTree(settings.GetUserConfigDir(), dir)
		}
		return initializeConfigTree(dir, true)
	}
	if dryRunRequested() {
		return previewTree(os.Stdout, teamDir, write)
	}
	if err := os.MkdirAll(teamDir, 0750); err != nil {
		return fmt.Errorf("failed to create team directory: %w", err)
	}
	if err := write(teamDir); err != nil {
		return err
	}

	fmt.Printf("\n%s Team configuration initialized successfully!\n", green("🎉"))
	fmt.Printf("\nNext steps:\n")
	fmt.Printf("  1. Edit team configs: devex config edit\n")
	fmt.Printf("  2. Version control: git init && git add . && git commit\n")
	fmt.Printf("  3. Share with team: git remote add origin <repo-url> && git push\n")
	fmt.Printf("  4. Team members sync: devex config team sync <repo-url>\n")

	return nil
}

// newConfigEnvironmentCmd creates the environment subcommand
func newConfigEnvironmentCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "environment",
		Aliases: []string{"env"},
		Short:   "Manage environment-specific configurations",
		Long: `Manage environment-specific configuration files (dev, staging, prod, etc.).

Environment-specific configurations provide targeted overrides for different deployment environments:
- Development (dev) - Local development settings
- Staging (staging) - Pre-production testing environment
- Production (prod) - Live production environment
- Custom environments (test, integration, etc.)

Environment configs are stored in environments/{env}/ subdirectories within each tier:
- $DEVEX_DATA_DIR/config/environments/{env}/
- $DEVEX_CONFIG_DIR/team/environments/{env}/
- $DEVEX_CONFIG_DIR/config/environments/{env}/

Examples:
  # Show current environment and configs
  devex config env status
  
  # Create environment-specific configs
  devex config env init staging
  
  # List available environments
  devex config env list`,
	}

	// Add environment subcommands
	cmd.AddCommand(newConfigEnvStatusCmd(settings))
	cmd.AddCommand(newConfigEnvInitCmd(settings))
	cmd.AddCommand(newConfigEnvListCmd(settings))

	return cmd
}

// newConfigEnvStatusCmd creates the environment status subcommand
func newConfigEnvStatusCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show current environment configuration status",
		Args:  cobra.NoArgs,
		Long:  `Display information about the current environment and its configuration files.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return showEnvironmentStatus(settings)
		},
	}

	return cmd
}

// newConfigEnvInitCmd creates the environment init subcommand
func newConfigEnvInitCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		tier     string
		copyFrom string
		force    bool
	)

	cmd := &cobra.Command{
		Use:   "init [environment]",
		Short: "Initialize environment-specific configuration",
		Args:  cobra.MaximumNArgs(1),
		Long: `Initialize configuration files for a specific environment.

This creates environment-specific configuration files that override base configs
for the specified environment (dev, staging, prod, etc.).`,
		RunE: func(cmd *cobra.Command, args []string) error {
			env := "dev"
			if len(args) > 0 {
				env = args[0]
			}
			return initEnvironmentConfig(settings, env, tier, copyFrom, force)
		},
	}

	cmd.Flags().StringVar(&tier, "tier", "user", "Configuration tier (user, team)")
	cmd.Flags().StringVar(&copyFrom, "copy-from", "", "Copy from another environment")
	cmd.Flags().BoolVar(&force, "force", false, "Overwrite existing environment config")

	return cmd
}

// newConfigEnvListCmd creates the environment list subcommand
func newConfigEnvListCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List available environment configurations",
		Args:  cobra.NoArgs,
		Long:  `List all available environment configurations across all tiers.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return listEnvironmentConfigs(settings)
		},
	}

	return cmd
}

// showEnvironmentStatus displays current environment status
func showEnvironmentStatus(settings config.CrossPlatformSettings) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	currentEnv := settings.GetEnvironment()
	_, _, _, envDirs := settings.GetConfigDirsWithEnvironment()

	fmt.Printf("%s Environment Configuration Status\n\n", cyan("🌍"))
	fmt.Printf("Current Environment: %s\n", green(currentEnv))

	// Show environment variable sources
	fmt.Printf("\nEnvironment Detection:\n")
	if devexEnv := os.Getenv("DEVEX_ENV"); devexEnv != "" {
		fmt.Printf("  DEVEX_ENV: %s (primary)\n", devexEnv)
	}
	if env := os.Getenv("ENVIRONMENT"); env != "" {
		fmt.Printf("  ENVIRONMENT: %s\n", env)
	}
	if nodeEnv := os.Getenv("NODE_ENV"); nodeEnv != "" {
		fmt.Printf("  NODE_ENV: %s\n", nodeEnv)
	}
	if currentEnv == "dev" {
		fmt.Printf("  Default: dev (no environment variables set)\n")
	}

	// Show environment-specific config directories
	fmt.Printf("\n%s Environment Configuration Directories:\n", cyan("📁"))

	tiers := []struct {
		name  string
		path  string
		label string
	}{
		{"Default", envDirs["default"], "🌍"},
		{"Team", envDirs["team"], "🏢🌍"},
		{"User", envDirs["user"], "👤🌍"},
	}

	for _, tier := range tiers {
		fmt.Printf("\n%s %s Environment (%s):\n", tier.label, tier.name, currentEnv)
		fmt.Printf("   📂 %s\n", tier.path)

		if _, err := os.Stat(tier.path); os.IsNotExist(err) {
			fmt.Printf("   📭 Directory not found\n")
			continue
		}

		configFiles, err := config.ConfigurationFiles(tier.path)
		if err != nil {
			return err
		}
		hasConfigs := false

		for _, configFile := range configFiles {
			path := filepath.Join(tier.path, configFile)
			if stat, err := os.Stat(path); err == nil {
				hasConfigs = true
				size := formatSize(stat.Size())
				modified := stat.ModTime().Format("Jan 02 15:04")
				fmt.Printf("   %s %s (%s) - %s\n", tier.label, configFile, size, modified)
			}
		}

		if !hasConfigs {
			fmt.Printf("   📭 No environment configs found\n")
		}
	}

	fmt.Printf("\n%s Quick Actions:\n", yellow("💡"))
	fmt.Printf("  • Change environment: export DEVEX_ENV=staging\n")
	fmt.Printf("  • Create environment configs: devex config env init %s\n", currentEnv)
	fmt.Printf("  • View full hierarchy: devex config inheritance\n")

	return nil
}

var environmentNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// validateEnvironmentName ensures an environment name is a single, safe path component
func validateEnvironmentName(name string) error {
	if !environmentNamePattern.MatchString(name) || strings.Contains(name, "..") {
		return fmt.Errorf("invalid environment name %q: use letters, digits, '.', '_' or '-'", name)
	}
	return nil
}

// initEnvironmentConfig initializes environment-specific configuration
func initEnvironmentConfig(settings config.CrossPlatformSettings, env, tier, copyFrom string, force bool) error {
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()
	cyan := color.New(color.FgCyan).SprintFunc()

	// Determine target directory based on tier
	var baseDir string
	switch tier {
	case "user":
		baseDir = settings.GetUserConfigDir()
	case "team":
		baseDir = settings.GetTeamConfigDir()
	default:
		return fmt.Errorf("invalid tier '%s'. Use 'user' or 'team'", tier)
	}

	if err := validateEnvironmentName(env); err != nil {
		return err
	}
	if copyFrom != "" {
		if err := validateEnvironmentName(copyFrom); err != nil {
			return fmt.Errorf("invalid --copy-from: %w", err)
		}
	}

	envDir := filepath.Join(baseDir, "environments", env)

	fmt.Printf("%s Initializing Environment Configuration\n\n", cyan("🌍"))
	fmt.Printf("Environment: %s\n", env)
	fmt.Printf("Tier: %s\n", tier)
	fmt.Printf("Directory: %s\n", envDir)

	// Check if already exists
	if _, err := os.Stat(envDir); !os.IsNotExist(err) && !force {
		fmt.Printf("%s Environment configuration already exists\n", yellow("⚠️"))
		fmt.Printf("Use --force to overwrite existing configuration\n")
		return nil
	}

	write := func(dir string) error {
		if copyFrom != "" {
			return copyConfigurationTree(filepath.Join(baseDir, "environments", copyFrom), dir)
		}
		return initializeConfigTree(dir, false)
	}
	if dryRunRequested() {
		return previewTree(os.Stdout, envDir, write)
	}
	if err := os.MkdirAll(envDir, 0750); err != nil {
		return fmt.Errorf("failed to create environment directory: %w", err)
	}
	if err := write(envDir); err != nil {
		return err
	}

	fmt.Printf("\n%s Environment configuration initialized successfully!\n", green("🎉"))
	fmt.Printf("\nNext steps:\n")
	fmt.Printf("  1. Edit environment configs: devex config edit\n")
	fmt.Printf("  2. Set environment: export DEVEX_ENV=%s\n", env)
	fmt.Printf("  3. Test configuration: devex config inheritance\n")

	return nil
}

// listEnvironmentConfigs lists all available environment configurations
func listEnvironmentConfigs(settings config.CrossPlatformSettings) error {
	cyan := color.New(color.FgCyan).SprintFunc()
	green := color.New(color.FgGreen).SprintFunc()
	yellow := color.New(color.FgYellow).SprintFunc()

	currentEnv := settings.GetEnvironment()
	defaultDir, teamDir, userDir, _ := settings.GetConfigDirsWithEnvironment()

	fmt.Printf("%s Available Environment Configurations\n\n", cyan("🌍"))
	fmt.Printf("Current Environment: %s\n\n", green(currentEnv))

	// Collect all environments from all tiers
	envMap := make(map[string]map[string]bool) // env -> tier -> hasConfigs

	tiers := []struct {
		name string
		path string
	}{
		{"Default", defaultDir},
		{"Team", teamDir},
		{"User", userDir},
	}

	for _, tier := range tiers {
		envPath := filepath.Join(tier.path, "environments")
		if entries, err := os.ReadDir(envPath); err == nil {
			for _, entry := range entries {
				// DevEx keeps languages, shells and fonts here too.
				if entry.IsDir() && !config.IsReservedProfile(entry.Name()) {
					envName := entry.Name()
					if envMap[envName] == nil {
						envMap[envName] = make(map[string]bool)
					}

					// Check if this environment has any config files
					files, err := config.TierFiles(filepath.Join(envPath, envName))
					if err != nil {
						return err
					}
					envMap[envName][tier.name] = len(files) > 0
				}
			}
		}
	}

	if len(envMap) == 0 {
		fmt.Printf("%s No environment configurations found\n\n", yellow("📭"))
		fmt.Printf("Create your first environment:\n")
		fmt.Printf("  devex config env init dev\n")
		fmt.Printf("  devex config env init staging\n")
		fmt.Printf("  devex config env init prod\n")
		return nil
	}

	// Display environments
	fmt.Printf("%-12s %-8s %-8s %-8s %s\n", "ENVIRONMENT", "DEFAULT", "TEAM", "USER", "STATUS")
	fmt.Println(strings.Repeat("─", 50))

	for _, env := range slices.Sorted(maps.Keys(envMap)) {
		status := ""
		if env == currentEnv {
			status = green("(current)")
		}

		defaultIcon := "❌"
		teamIcon := "❌"
		userIcon := "❌"

		if envMap[env]["Default"] {
			defaultIcon = "✅"
		}
		if envMap[env]["Team"] {
			teamIcon = "✅"
		}
		if envMap[env]["User"] {
			userIcon = "✅"
		}

		fmt.Printf("%-12s %-8s %-8s %-8s %s\n", env, defaultIcon, teamIcon, userIcon, status)
	}

	fmt.Printf("\n%s Legend:\n", cyan("💡"))
	fmt.Printf("  ✅ Environment has configuration files\n")
	fmt.Printf("  ❌ Environment has no configuration files\n")
	fmt.Printf("\nCreate new environment: devex config env init <environment>\n")

	return nil
}

// newConfigExportCmd creates the export subcommand
func newConfigExportCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		format   string
		output   string
		include  []string
		exclude  []string
		bundle   bool
		compress bool
	)

	cmd := &cobra.Command{
		Use:   "export",
		Short: "Export DevEx configurations",
		Args:  cobra.NoArgs,
		Long: `Export DevEx configuration files for backup, sharing, or migration.

This command allows you to export your configurations in various formats:
- YAML (default) - Individual config files
- JSON - Machine-readable format
- Bundle - Combined archive with all configs
- Archive - Compressed bundle for storage/transfer

Examples:
  # Export all configs to YAML
  devex config export

  # Export to JSON format
  devex config export --format json --output configs.json

  # Create compressed bundle
  devex config export --bundle --compress --output devex-config.tar.gz

  # Export only specific configs
  devex config export --include applications,environment

  # Export without the folders for single machines
  devex config export --exclude machines

The folders in machines/ are part of the user tier, and keep their names: after
an import, each one still counts only on its own machine.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return exportConfiguration(cmd.Context(), settings, format, output, include, exclude, bundle, compress)
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "yaml", "Export format (yaml, json, bundle, archive)")
	cmd.Flags().StringVarP(&output, "output", "o", "", "Output file/directory (defaults to current directory)")
	cmd.Flags().StringSliceVar(&include, "include", []string{}, "Config types to include (applications, environment, system, desktop, or machines for the folders of all machines)")
	cmd.Flags().StringSliceVar(&exclude, "exclude", []string{}, "Config types to exclude")
	cmd.Flags().BoolVar(&bundle, "bundle", false, "Create a bundled archive")
	cmd.Flags().BoolVar(&compress, "compress", false, "Compress the output (with bundle)")
	addNoTUIFlag(cmd)

	return cmd
}

// newConfigImportCmd creates the import subcommand
func newConfigImportCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		merge    bool
		force    bool
		backup   bool
		validate bool
		dryRun   bool
		format   string
	)

	cmd := &cobra.Command{
		Use:          "import [file]",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Short:        "Import DevEx configurations",
		Long: `Import DevEx configuration files from backup, shared configs, or migration.

This command allows you to import configurations from various sources:
- Individual YAML/JSON files
- Bundle archives created with export

Import modes:
- Merge: Recursively combine maps and lists; conflicts require --force (default)
- Replace: --merge=false replaces supplied files; changed files require --force
- Preview: --dry-run validates and shows exact changes without applying

Examples:
  # Import from bundle
  devex config import devex-config.tar.gz

  # Import with merge
  devex config import configs.yaml --merge

  # Import with backup of current configs
  devex config import configs.json --backup

  # Dry run to validate before import
  devex config import configs.yaml --dry-run`,
		RunE: func(cmd *cobra.Command, args []string) error {
			inputFile := ""
			if len(args) > 0 {
				inputFile = args[0]
			}
			options := viper.New()
			if err := options.MergeConfigMap(viper.AllSettings()); err != nil {
				return err
			}
			options.SetEnvPrefix("DEVEX")
			options.SetEnvKeyReplacer(strings.NewReplacer("-", "_"))
			options.AutomaticEnv()
			for _, key := range []string{"merge", "force", "backup", "validate", "dry-run", "format"} {
				if err := options.BindPFlag(key, cmd.Flags().Lookup(key)); err != nil {
					return err
				}
			}
			return runConfigurationImport(cmd.Context(), cmd.OutOrStdout(), settings, inputFile,
				options.GetBool("merge"), options.GetBool("force"), options.GetBool("backup"),
				options.GetBool("validate"), options.GetBool("dry-run"), options.GetString("format"))
		},
	}

	cmd.Flags().StringVar(&format, "format", "table", "Output format (table, json)")
	cmd.Flags().BoolVar(&merge, "merge", true, "Recursively merge with existing configuration; --merge=false replaces supplied files")
	cmd.Flags().BoolVar(&force, "force", false, "Accept imported values for conflicts (also required to replace changed files)")
	cmd.Flags().BoolVar(&backup, "backup", true, "Changed existing files are always backed up")
	cmd.Flags().BoolVar(&validate, "validate", true, "Semantic validation is always performed before import")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Show what would be imported without applying")

	return cmd
}

// exportConfiguration handles the configuration export functionality
func exportConfiguration(ctx context.Context, settings config.CrossPlatformSettings, format, output string, include, exclude []string, bundle, compress bool) error {
	cyan := color.New(color.FgCyan).SprintFunc()

	fmt.Printf("%s Exporting DevEx Configuration\n\n", cyan("📤"))

	// Get all configuration directories (default, team, user, environment-specific)
	defaultDir, teamDir, userDir, envDirs := settings.GetConfigDirsWithEnvironment()
	currentEnv := settings.GetEnvironment()

	// Collect all configuration data
	exportData := map[string]interface{}{
		"metadata": map[string]interface{}{
			"export_time":   time.Now().Format(time.RFC3339),
			"devex_version": "1.0.0", // TODO: Get from build info
			"environment":   currentEnv,
			"platform":      runtime.GOOS,
		},
		"configurations": map[string]interface{}{},
	}

	fmt.Printf("Environment: %s\n", currentEnv)

	// Collect configurations from all tiers
	tiers := []struct {
		name string
		path string
		key  string
	}{
		{"Default", defaultDir, "default"},
		{"Team", teamDir, "team"},
		{"User", userDir, "user"},
		{"Default Environment", envDirs["default"], "default_env"},
		{"Team Environment", envDirs["team"], "team_env"},
		{"User Environment", envDirs["user"], "user_env"},
	}

	configurations := make(map[string]interface{})
	for _, tier := range tiers {
		tierConfigs := make(map[string]interface{})

		listFiles := config.ConfigurationFiles
		if tier.key == config.TierUser && !slices.Contains(exclude, config.MachinesDirectory) {
			// With the folder of every machine, each under its own name.
			listFiles = config.UserConfigurationFiles
		}
		configFiles, err := listFiles(tier.path)
		if err != nil {
			return err
		}
		for _, configFile := range configFiles {
			if !includeConfiguration(configFile, include, exclude) {
				continue
			}
			data, err := fs.ReadFile(os.DirFS(tier.path), filepath.ToSlash(configFile))
			if err != nil {
				return fmt.Errorf("export %s configuration: %w", tier.key, err)
			}
			var configData interface{}
			if err := yaml.Unmarshal(data, &configData); err != nil {
				fmt.Printf("  ⚠ Warning: Failed to parse %s/%s: %v\n", tier.name, configFile, err)
				continue
			}
			configType := strings.TrimSuffix(filepath.ToSlash(configFile), filepath.Ext(configFile))
			tierConfigs[configType] = configData
			fmt.Printf("  ✓ Collected %s/%s\n", tier.name, configFile)
		}

		if len(tierConfigs) > 0 {
			configurations[tier.key] = tierConfigs
		}
	}

	exportData["configurations"] = configurations

	// Handle output format and location
	if bundle || format == "bundle" || format == "archive" {
		compress = compress || format == "archive"
		return exportAsBundle(ctx, exportData, output, compress)
	}

	switch format {
	case "json":
		return exportAsJSON(exportData, output)
	case "yaml":
		return exportAsYAML(exportData, output)
	default:
		return fmt.Errorf("unsupported format: %s", format)
	}
}

// exportAsYAML exports configuration as YAML format
func exportAsYAML(data map[string]interface{}, output string) error {
	yamlData, err := yaml.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal YAML: %w", err)
	}

	if output == "" {
		output = fmt.Sprintf("devex-config-%s.yaml", time.Now().Format("20060102-150405"))
	}

	if dryRunRequested() {
		return previewFile(os.Stdout, output)
	}
	if err := os.WriteFile(output, yamlData, 0600); err != nil {
		return fmt.Errorf("failed to write YAML file: %w", err)
	}

	green := color.New(color.FgGreen).SprintFunc()
	fmt.Printf("\n%s Configuration exported to: %s\n", green("✅"), output)
	return nil
}

// exportAsJSON exports configuration as JSON format
func exportAsJSON(data map[string]interface{}, output string) error {
	jsonData, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}

	if output == "" {
		output = fmt.Sprintf("devex-config-%s.json", time.Now().Format("20060102-150405"))
	}

	if dryRunRequested() {
		return previewFile(os.Stdout, output)
	}
	if err := os.WriteFile(output, jsonData, 0600); err != nil {
		return fmt.Errorf("failed to write JSON file: %w", err)
	}

	green := color.New(color.FgGreen).SprintFunc()
	fmt.Printf("\n%s Configuration exported to: %s\n", green("✅"), output)
	return nil
}

// exportAsBundle exports configuration as a compressed bundle
func exportAsBundle(ctx context.Context, data map[string]interface{}, output string, compress bool) error {
	if output == "" {
		if compress {
			output = fmt.Sprintf("devex-config-%s.tar.gz", time.Now().Format("20060102-150405"))
		} else {
			output = fmt.Sprintf("devex-config-%s.tar", time.Now().Format("20060102-150405"))
		}
	}

	if dryRunRequested() {
		return previewFile(os.Stdout, output)
	}

	// Create temporary directory for bundle contents
	tmpDir, err := os.MkdirTemp("", "devex-export-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tmpDir); removeErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to clean up temp directory %s: %v\n", tmpDir, removeErr)
		}
	}()

	// Write metadata
	metadataData, err := yaml.Marshal(data["metadata"])
	if err != nil {
		return fmt.Errorf("failed to marshal metadata: %w", err)
	}

	if err := os.WriteFile(filepath.Join(tmpDir, "metadata.yaml"), metadataData, 0600); err != nil {
		return fmt.Errorf("failed to write metadata: %w", err)
	}

	// Write individual config files
	configurations, ok := data["configurations"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("invalid configurations data")
	}
	for tier, tierConfigs := range configurations {
		tierDir := filepath.Join(tmpDir, tier)
		if err := os.MkdirAll(tierDir, 0750); err != nil {
			return fmt.Errorf("failed to create tier directory: %w", err)
		}

		tierConfigsMap, ok := tierConfigs.(map[string]interface{})
		if !ok {
			continue
		}
		for configType, configData := range tierConfigsMap {
			configYAML, err := yaml.Marshal(configData)
			if err != nil {
				return fmt.Errorf("failed to marshal config %s/%s: %w", tier, configType, err)
			}

			configFile, err := configurationFilePath(tierDir, configType)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(configFile), 0750); err != nil {
				return err
			}
			if err := os.WriteFile(configFile, configYAML, 0600); err != nil {
				return fmt.Errorf("failed to write config file: %w", err)
			}
		}
	}

	// Create archive
	var cmd *exec.Cmd
	if compress {
		cmd = exec.CommandContext(ctx, tarCommand(), "-czf", output, "-C", tmpDir, ".")
	} else {
		cmd = exec.CommandContext(ctx, tarCommand(), "-cf", output, "-C", tmpDir, ".")
	}

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to create archive: %w", err)
	}

	green := color.New(color.FgGreen).SprintFunc()
	fmt.Printf("\n%s Configuration bundle exported to: %s\n", green("✅"), output)
	return nil
}

// tarCommand returns the tar to run. Windows ships its own; the GNU tar that Git
// Bash puts first on PATH reads the C: of a Windows path as a remote host.
func tarCommand() string {
	if runtime.GOOS == "windows" {
		return filepath.Join(os.Getenv("SystemRoot"), "System32", "tar.exe")
	}
	return "tar"
}

func readConfigurationImport(ctx context.Context, inputFile string) (map[string]interface{}, error) {
	switch {
	case strings.HasSuffix(inputFile, ".tar.gz"), strings.HasSuffix(inputFile, ".tar"):
		return importFromBundle(ctx, inputFile)
	case strings.HasSuffix(inputFile, ".json"):
		return importFromJSON(inputFile)
	case strings.HasSuffix(inputFile, ".yaml"), strings.HasSuffix(inputFile, ".yml"):
		return importFromYAML(inputFile)
	default:
		return nil, fmt.Errorf("unsupported file format: %s", inputFile)
	}
}

// importFromBundle extracts and reads configuration from a tar bundle
func importFromBundle(ctx context.Context, bundlePath string) (map[string]interface{}, error) {
	// Create temporary directory for extraction
	tmpDir, err := os.MkdirTemp("", "devex-import-*")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer func() {
		if removeErr := os.RemoveAll(tmpDir); removeErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: failed to clean up temp directory %s: %v\n", tmpDir, removeErr)
		}
	}()

	// Extract bundle
	var cmd *exec.Cmd
	if strings.HasSuffix(bundlePath, ".tar.gz") {
		cmd = exec.CommandContext(ctx, tarCommand(), "-xzf", bundlePath, "-C", tmpDir)
	} else {
		cmd = exec.CommandContext(ctx, tarCommand(), "-xf", bundlePath, "-C", tmpDir)
	}

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("failed to extract bundle: %w", err)
	}

	// Read metadata
	metadataPath := filepath.Join(tmpDir, "metadata.yaml")
	var metadata map[string]interface{}
	if data, err := os.ReadFile(metadataPath); err == nil {
		if err := yaml.Unmarshal(data, &metadata); err != nil {
			// Metadata is optional, just log and continue
			fmt.Fprintf(os.Stderr, "Warning: failed to parse metadata: %v\n", err)
		}
	}

	// Read configurations from tier directories
	configurations := make(map[string]interface{})
	tiers := []string{"default", "team", "user", "default_env", "team_env", "user_env"}

	for _, tier := range tiers {
		tierDir := filepath.Join(tmpDir, tier)
		if _, err := os.Stat(tierDir); os.IsNotExist(err) {
			continue
		}

		tierConfigs := make(map[string]interface{})
		configFiles, err := config.UserConfigurationFiles(tierDir)
		if err != nil {
			return nil, err
		}

		for _, configFile := range configFiles {
			configPath := filepath.Join(tierDir, configFile)
			data, err := os.ReadFile(configPath)
			if err != nil {
				return nil, err
			}
			var configData interface{}
			if err := yaml.Unmarshal(data, &configData); err != nil {
				return nil, fmt.Errorf("parse bundle %s: %w", configFile, err)
			}
			configType := strings.TrimSuffix(filepath.ToSlash(configFile), filepath.Ext(configFile))
			tierConfigs[configType] = configData
		}

		if len(tierConfigs) > 0 {
			configurations[tier] = tierConfigs
		}
	}

	return map[string]interface{}{
		"metadata":       metadata,
		"configurations": configurations,
	}, nil
}

// importFromJSON reads configuration from JSON file
func importFromJSON(jsonPath string) (map[string]interface{}, error) {
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read JSON file: %w", err)
	}

	var importData map[string]interface{}
	if err := json.Unmarshal(data, &importData); err != nil {
		return nil, fmt.Errorf("failed to parse JSON: %w", err)
	}

	return importData, nil
}

// importFromYAML reads configuration from YAML file
func importFromYAML(yamlPath string) (map[string]interface{}, error) {
	data, err := os.ReadFile(yamlPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read YAML file: %w", err)
	}

	var importData map[string]interface{}
	if err := yaml.Unmarshal(data, &importData); err != nil {
		return nil, fmt.Errorf("failed to parse YAML: %w", err)
	}

	return importData, nil
}

// validateImportData validates the structure of import data
func validateImportData(data map[string]interface{}) error {
	// Check for required top-level keys
	if _, ok := data["configurations"]; !ok {
		return fmt.Errorf("missing 'configurations' key in import data")
	}

	// Validate configurations structure
	configurations, ok := data["configurations"].(map[string]interface{})
	if !ok {
		return fmt.Errorf("'configurations' must be a map")
	}

	// Validate tier structure
	validTiers := map[string]bool{
		"default": true, "team": true, "user": true,
		"default_env": true, "team_env": true, "user_env": true,
	}

	for tier, value := range configurations {
		if !validTiers[tier] {
			return fmt.Errorf("invalid tier: %s", tier)
		}
		entries, _ := value.(map[string]interface{})
		machines := map[string]string{}
		for _, key := range importKeys(entries) {
			if folder, _, ok := config.SplitMachinePath(key); ok {
				if first, seen := machines[strings.ToLower(folder)]; seen && first != folder {
					return fmt.Errorf("%s and %s are folders for the same machine: keep one", first, folder)
				}
				machines[strings.ToLower(folder)] = folder
			}
			if tier != config.TierUser && (key == config.MachinesDirectory || strings.HasPrefix(key, config.MachinesDirectory+"/")) {
				return fmt.Errorf("%s: only the user tier has a folder for a machine, not %s", key, tier)
			}
		}
	}

	return nil
}

// newConfigBackupCmd creates the backup subcommand
func newConfigBackupCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "Manage configuration backups",
		Long: `Create, restore, and manage backups of your DevEx configuration.

The backup system automatically creates backups before major operations
and allows manual backup creation and restoration.`,
	}

	// Add backup subcommands
	cmd.AddCommand(newConfigBackupCreateCmd(settings))
	cmd.AddCommand(newConfigBackupListCmd(settings))
	cmd.AddCommand(newConfigBackupRestoreCmd(settings))
	cmd.AddCommand(newConfigBackupDeleteCmd(settings))
	cmd.AddCommand(newConfigBackupCompareCmd(settings))
	cmd.AddCommand(newConfigBackupPushCmd(settings))
	cmd.AddCommand(newConfigBackupPullCmd(settings))
	cmd.AddCommand(newConfigBackupRemoteCmd())

	return cmd
}

// newConfigBackupCreateCmd creates a new backup
func newConfigBackupCreateCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		description string
		tags        []string
		compress    bool
	)

	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new configuration backup",
		Args:  cobra.NoArgs,
		Long: `Create a backup of your current DevEx configuration.

Examples:
  # Create a simple backup
  devex config backup create
  
  # Create backup with description
  devex config backup create --description "Before major update"
  
  # Create compressed backup with tags
  devex config backup create --compress --tags "stable,pre-update"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			manager := backup.NewBackupManager(baseDir)

			found, err := manager.HasConfiguration()
			if err != nil {
				return fmt.Errorf("failed to read %s: %w", manager.ConfigDir(), err)
			}
			if !found {
				fmt.Printf("Nothing to back up: there are no configuration files in %s\n", manager.ConfigDir())
				return nil
			}

			if dryRunRequested() {
				return previewBackupCreate(manager)
			}

			backupMetadata, err := manager.CreateBackup(backup.BackupOptions{
				Description:       description,
				Type:              "manual",
				Tags:              tags,
				Compress:          compress,
				RequireCompressed: true,
				MaxBackups:        backup.MaxBackups,
			})

			if err != nil {
				return fmt.Errorf("failed to create backup: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Created backup: %s\n", green("✓"), backupMetadata.ID)
			fmt.Printf("  Size: %s\n", formatBytes(backupMetadata.Size))
			fmt.Printf("  Files: %d\n", len(backupMetadata.Files))
			if description != "" {
				fmt.Printf("  Description: %s\n", description)
			}
			if len(tags) > 0 {
				fmt.Printf("  Tags: %s\n", strings.Join(tags, ", "))
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&description, "description", "d", "", "Backup description")
	cmd.Flags().StringSliceVarP(&tags, "tags", "t", []string{}, "Tags for the backup")
	cmd.Flags().BoolVarP(&compress, "compress", "c", true, "Compress the backup")
	addNoTUIFlag(cmd)

	return cmd
}

func previewBackupCreate(manager *backup.BackupManager) error {
	files, err := manager.Checksums([]backup.Part{backup.PartUser})
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", manager.ConfigDir(), err)
	}
	fmt.Printf("Would back up %d file(s) from %s\n", len(files), manager.ConfigDir())
	listed, err := manager.ListBackups("", 0)
	if err != nil {
		return fmt.Errorf("failed to list backups: %w", err)
	}
	automatic := 0
	for _, existing := range listed {
		if existing.Type == "auto" {
			automatic++
		}
	}
	if automatic > backup.MaxBackups {
		fmt.Printf("Would delete the %d oldest automatic backup(s), because DevEx keeps %d\n", automatic-backup.MaxBackups, backup.MaxBackups)
	}
	return nil
}

// newConfigBackupListCmd lists available backups
func newConfigBackupListCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		filter string
		limit  int
		format string
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List available configuration backups",
		Args:  cobra.NoArgs,
		Long: `List all available configuration backups.

Examples:
  # List all backups
  devex config backup list
  
  # List backups with filter
  devex config backup list --filter "stable"
  
  # List last 5 backups
  devex config backup list --limit 5`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			manager := backup.NewBackupManager(baseDir)

			backups, err := manager.ListBackups(filter, limit)
			if err != nil {
				return fmt.Errorf("failed to list backups: %w", err)
			}

			if len(backups) == 0 {
				fmt.Println("No backups found")
				return nil
			}

			switch format {
			case "json":
				data, err := json.MarshalIndent(backups, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
				return nil
			case "yaml":
				data, err := yaml.Marshal(backups)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
				return nil
			default:
				green := color.New(color.FgGreen).SprintFunc()
				fmt.Printf("Found %d backups:\n\n", len(backups))
				for _, b := range backups {
					fmt.Printf("%s %s\n", green("•"), b.ID)
					fmt.Printf("  Created: %s\n", b.Timestamp.Format("2006-01-02 15:04:05"))
					fmt.Printf("  Type: %s\n", b.Type)
					fmt.Printf("  Size: %s\n", formatBytes(b.Size))
					if b.Description != "" {
						fmt.Printf("  Description: %s\n", b.Description)
					}
					if len(b.Tags) > 0 {
						fmt.Printf("  Tags: %s\n", strings.Join(b.Tags, ", "))
					}
					fmt.Println()
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&filter, "filter", "f", "", "Filter backups by ID, type, or tag")
	cmd.Flags().IntVarP(&limit, "limit", "l", 0, "Limit number of results")
	cmd.Flags().StringVarP(&format, "output", "o", "table", "Output format (table, json, yaml)")

	return cmd
}

// newConfigBackupRestoreCmd restores a backup
func newConfigBackupRestoreCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		force bool
	)

	cmd := &cobra.Command{
		Use:   "restore [backup-id]",
		Short: "Restore a configuration backup",
		Args:  cobra.MaximumNArgs(1),
		Long: `Restore a previously created configuration backup.

When a configuration exists, this operation creates a pre-restore
backup automatically before applying the selected backup.

Examples:
  # Restore a specific backup
  devex config backup restore backup-20240817-143022
  
  # Force restore without confirmation
  devex config backup restore backup-20240817-143022 --force`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("backup ID required")
			}

			backupID := args[0]
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			manager := backup.NewBackupManager(baseDir)

			// Get backup info
			backupInfo, err := manager.GetBackup(backupID)
			if err != nil {
				return fmt.Errorf("failed to get backup: %w", err)
			}

			if dryRunRequested() {
				paths, err := manager.PreviewRestore(backupID)
				if err != nil {
					return fmt.Errorf("failed to restore backup: %w", err)
				}
				printFileList(os.Stdout, "Would put back", paths)
				if len(paths) == 0 {
					fmt.Printf("Would change nothing: the configuration has the same files as backup %s\n", backupID)
				}
				return nil
			}

			// Confirm restore
			if !force {
				fmt.Printf("Restore backup %s?\n", backupID)
				fmt.Printf("Created: %s\n", backupInfo.Timestamp.Format("2006-01-02 15:04:05"))
				if backupInfo.Description != "" {
					fmt.Printf("Description: %s\n", backupInfo.Description)
				}
				yellow := color.New(color.FgYellow).SprintFunc()
				fmt.Printf("\n%s This will replace your current configuration.\n", yellow("⚠"))
				confirmed, err := askToConfirm(cmd.Context(), "Continue? [y/N]: ", "--force")
				if err != nil {
					return err
				}
				if !confirmed {
					fmt.Println("Restore cancelled")
					return nil
				}
			}

			_, statErr := os.Lstat(manager.ConfigDir())
			hadConfig := !os.IsNotExist(statErr) || len(backupInfo.Parts) > 0

			// Perform restore
			if err := manager.RestoreBackup(backupID, ""); err != nil {
				return fmt.Errorf("failed to restore backup: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Successfully restored backup: %s\n", green("✓"), backupID)
			if hadConfig {
				fmt.Println("A pre-restore backup was created automatically")
			}

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation prompt")

	return cmd
}

// newConfigBackupDeleteCmd deletes a backup
func newConfigBackupDeleteCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "delete [backup-id]",
		Short: "Delete a configuration backup",
		Args:  cobra.MaximumNArgs(1),
		Long: `Delete a specific configuration backup.

Examples:
  # Delete a backup
  devex config backup delete backup-20240817-143022
  
  # Force delete without confirmation
  devex config backup delete backup-20240817-143022 --force`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("backup ID required")
			}

			backupID := args[0]
			if err := backup.ValidateID(backupID); err != nil {
				return err
			}
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			manager := backup.NewBackupManager(baseDir)

			if dryRunRequested() {
				folder, err := manager.PreviewDelete(backupID)
				if err != nil {
					return fmt.Errorf("failed to delete backup: %w", err)
				}
				fmt.Printf("Would delete backup %s in %s\n", backupID, folder)
				return nil
			}

			// Confirm deletion
			if !force {
				confirmed, err := askToConfirm(cmd.Context(), fmt.Sprintf("Delete backup %s? [y/N]: ", backupID), "--force")
				if err != nil {
					return err
				}
				if !confirmed {
					fmt.Println("Deletion cancelled")
					return nil
				}
			}

			if err := manager.DeleteBackup(backupID); err != nil {
				return fmt.Errorf("failed to delete backup: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Deleted backup: %s\n", green("✓"), backupID)
			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation prompt")

	return cmd
}

// newConfigBackupCompareCmd compares two backups
func newConfigBackupCompareCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "compare [backup-id-1] [backup-id-2]",
		Short: "Compare two configuration backups",
		Args:  cobra.MaximumNArgs(2),
		Long: `Compare two configuration backups to see differences.

The files in the backups are compared by content. Added files are only in the
second backup, removed files only in the first.

Examples:
  # Compare two backups
  devex config backup compare backup-20240817-143022 backup-20240817-150000`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 2 {
				return fmt.Errorf("two backup IDs required")
			}

			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			manager := backup.NewBackupManager(baseDir)

			comparison, err := manager.CompareBackups(args[0], args[1])
			if err != nil {
				return fmt.Errorf("failed to compare backups: %w", err)
			}

			fmt.Printf("Comparing %s with %s:\n\n", args[0], args[1])

			green := color.New(color.FgGreen).SprintFunc()
			red := color.New(color.FgRed).SprintFunc()
			yellow := color.New(color.FgYellow).SprintFunc()

			if len(comparison.AddedFiles) > 0 {
				fmt.Printf("%s Added files:\n", green("+"))
				for _, file := range comparison.AddedFiles {
					fmt.Printf("  + %s\n", file)
				}
				fmt.Println()
			}

			if len(comparison.RemovedFiles) > 0 {
				fmt.Printf("%s Removed files:\n", red("-"))
				for _, file := range comparison.RemovedFiles {
					fmt.Printf("  - %s\n", file)
				}
				fmt.Println()
			}

			if len(comparison.ModifiedFiles) > 0 {
				fmt.Printf("%s Modified files:\n", yellow("~"))
				for _, file := range comparison.ModifiedFiles {
					fmt.Printf("  ~ %s\n", file)
				}
			}

			if len(comparison.AddedFiles) == 0 && len(comparison.RemovedFiles) == 0 && len(comparison.ModifiedFiles) == 0 {
				fmt.Println("No differences found")
			}
			for _, place := range comparison.NotCompared {
				fmt.Printf("\nNot compared, because only one of the backups holds it: %s\n", place)
			}

			return nil
		},
	}

	return cmd
}

// formatBytes formats bytes to human-readable string
func formatBytes(bytes int64) string {
	const (
		KB = 1024
		MB = KB * 1024
		GB = MB * 1024
	)

	switch {
	case bytes >= GB:
		return fmt.Sprintf("%.2f GB", float64(bytes)/GB)
	case bytes >= MB:
		return fmt.Sprintf("%.2f MB", float64(bytes)/MB)
	case bytes >= KB:
		return fmt.Sprintf("%.2f KB", float64(bytes)/KB)
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// newConfigVersionCmd creates the version subcommand
func newConfigVersionCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Manage configuration versions and migrations",
		Long: `Track, migrate, and rollback configuration versions.

The version system automatically tracks configuration changes and 
provides migration paths between different versions.`,
	}

	// Add version subcommands
	cmd.AddCommand(newConfigVersionShowCmd(settings))
	cmd.AddCommand(newConfigVersionListCmd(settings))
	cmd.AddCommand(newConfigVersionMigrateCmd(settings))
	cmd.AddCommand(newConfigVersionRollbackCmd(settings))
	cmd.AddCommand(newConfigVersionCompatibilityCmd(settings))
	cmd.AddCommand(newConfigVersionUpdateCmd(settings))

	return cmd
}

// newConfigVersionShowCmd shows current version info
func newConfigVersionShowCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "show",
		Short: "Show current configuration version",
		Args:  cobra.NoArgs,
		Long: `Display information about the current configuration version.

Shows version number, timestamp, description, changes, and hash.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			currentVersion, err := vm.GetCurrentVersion()
			if err != nil {
				return fmt.Errorf("failed to get current version: %w", err)
			}

			switch format {
			case "json":
				data, err := json.MarshalIndent(currentVersion, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
			case "yaml":
				data, err := yaml.Marshal(currentVersion)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
			default:
				green := color.New(color.FgGreen).SprintFunc()
				blue := color.New(color.FgBlue).SprintFunc()

				fmt.Printf("%s Configuration Version\n\n", green("●"))
				fmt.Printf("Version: %s\n", blue(currentVersion.Version))
				fmt.Printf("Timestamp: %s\n", currentVersion.Timestamp.Format("2006-01-02 15:04:05"))
				if currentVersion.Description != "" {
					fmt.Printf("Description: %s\n", currentVersion.Description)
				}
				if currentVersion.Author != "" {
					fmt.Printf("Author: %s\n", currentVersion.Author)
				}
				// A new home has the placeholder hash "initial".
				fmt.Printf("Hash: %.16s\n", currentVersion.Hash)
				if currentVersion.BackupID != "" {
					fmt.Printf("Backup ID: %s\n", currentVersion.BackupID)
				}
				if len(currentVersion.Changes) > 0 {
					fmt.Println("\nChanges:")
					for _, change := range currentVersion.Changes {
						fmt.Printf("  • %s\n", change)
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")

	return cmd
}

// newConfigVersionListCmd lists all configuration versions
func newConfigVersionListCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		format string
		limit  int
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all configuration versions",
		Args:  cobra.NoArgs,
		Long: `List all configuration versions in chronological order.

Shows version history with timestamps and descriptions.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			versions, err := vm.ListVersions()
			if err != nil {
				return fmt.Errorf("failed to list versions: %w", err)
			}

			if limit > 0 && len(versions) > limit {
				versions = versions[:limit]
			}

			switch format {
			case "json":
				data, err := json.MarshalIndent(versions, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
			case "yaml":
				data, err := yaml.Marshal(versions)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
			default:
				green := color.New(color.FgGreen).SprintFunc()
				blue := color.New(color.FgBlue).SprintFunc()
				gray := color.New(color.FgHiBlack).SprintFunc()

				if len(versions) == 0 {
					fmt.Println("No versions found")
					return nil
				}

				fmt.Printf("Found %d versions:\n\n", len(versions))
				for i, v := range versions {
					var prefix string
					if i == 0 {
						prefix = green("●")
					} else {
						prefix = gray("○")
					}

					fmt.Printf("%s %s", prefix, blue(v.Version))
					if i == 0 {
						fmt.Printf(" %s", green("(current)"))
					}
					fmt.Println()
					fmt.Printf("    %s\n", v.Timestamp.Format("2006-01-02 15:04:05"))
					if v.Description != "" {
						fmt.Printf("    %s\n", v.Description)
					}
					if v.Author != "" {
						fmt.Printf("    by %s\n", v.Author)
					}
					fmt.Println()
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")
	cmd.Flags().IntVarP(&limit, "limit", "l", 0, "Limit number of versions to show")

	return cmd
}

// newConfigVersionMigrateCmd migrates to a specific version
func newConfigVersionMigrateCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "migrate [target-version]",
		Short: "Migrate configuration to a specific version",
		Args:  cobra.MaximumNArgs(1),
		Long: `Migrate configuration to a target version using available migrations.

Creates automatic backups before migration and validates compatibility.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("target version required")
			}

			targetVersion := args[0]
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			// Check compatibility first
			if !force {
				report, err := vm.CheckCompatibility(targetVersion)
				if err != nil {
					return fmt.Errorf("failed to check compatibility: %w", err)
				}

				if !report.Compatible {
					fmt.Printf("❌ Migration to %s is not compatible:\n", targetVersion)
					for _, issue := range report.Issues {
						fmt.Printf("  • %s\n", issue)
					}
					fmt.Println("\nUse --force to override compatibility checks")
					return fmt.Errorf("compatibility check failed")
				}

				if len(report.Warnings) > 0 {
					yellow := color.New(color.FgYellow).SprintFunc()
					fmt.Printf("%s Warnings:\n", yellow("⚠"))
					for _, warning := range report.Warnings {
						fmt.Printf("  • %s\n", warning)
					}
					fmt.Println()
				}

				if len(report.RequiredActions) > 0 {
					fmt.Println("Required actions before migration:")
					for _, action := range report.RequiredActions {
						fmt.Printf("  • %s\n", action)
					}
					if !dryRunRequested() {
						confirmed, err := askToConfirm(cmd.Context(), "\nContinue with migration? [y/N]: ", "--force")
						if err != nil {
							return err
						}
						if !confirmed {
							fmt.Println("Migration cancelled")
							return nil
						}
					}
				}
			}

			if dryRunRequested() {
				steps, files, err := vm.PreviewMigration(targetVersion)
				if err != nil {
					return fmt.Errorf("migration failed: %w", err)
				}
				for _, step := range steps {
					fmt.Printf("Would migrate from %s to %s: %s\n", step.FromVersion, step.ToVersion, step.Description)
				}
				printFileList(os.Stdout, "Would change", files)
				return nil
			}

			// Perform migration
			if err := vm.MigrateTo(targetVersion); err != nil {
				return fmt.Errorf("migration failed: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Successfully migrated to version %s\n", green("✓"), targetVersion)

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force migration ignoring compatibility checks")

	return cmd
}

// newConfigVersionRollbackCmd rolls back to a previous version
func newConfigVersionRollbackCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "rollback [version]",
		Short: "Rollback to a previous configuration version",
		Args:  cobra.MaximumNArgs(1),
		Long: `Rollback configuration to a previous version using backups.

This restores configuration from the backup created when the target version was active.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("target version required")
			}

			targetVersion := args[0]
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			if dryRunRequested() {
				result, err := vm.PreviewRollback(targetVersion)
				if err != nil {
					return fmt.Errorf("rollback failed: %w", err)
				}
				fmt.Printf("Would roll back to version %s\n", result.Version)
				printRollback(backup.NewBackupManager(baseDir), result, "Would put back", "Would remove")
				return nil
			}

			// Confirm rollback
			if !force {
				fmt.Printf("Rollback to version %s?\n", targetVersion)
				fmt.Printf("This will restore configuration from backup.\n")
				confirmed, err := askToConfirm(cmd.Context(), "Continue? [y/N]: ", "--force")
				if err != nil {
					return err
				}
				if !confirmed {
					fmt.Println("Rollback cancelled")
					return nil
				}
			}

			// Perform rollback
			result, err := vm.RollbackToVersion(targetVersion)
			if err != nil {
				return fmt.Errorf("rollback failed: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Successfully rolled back to version %s\n", green("✓"), result.Version)
			printRollback(backup.NewBackupManager(baseDir), result, "Put back", "Removed")

			return nil
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Force rollback without confirmation")

	return cmd
}

func printRollback(bm *backup.BackupManager, result *version.RollbackResult, restored, removed string) {
	list := func(verb string, files []backup.File) {
		const limit = 10
		for i, file := range files {
			if i == limit {
				fmt.Printf("  and %d more\n", len(files)-i)
				break
			}
			dir, _ := bm.PartDir(file.Part)
			fmt.Printf("  %s %s\n", verb, filepath.Join(dir, filepath.FromSlash(file.Path)))
		}
	}
	list(restored, result.Restored)
	list(removed, result.Removed)
	if len(result.Kept) > 0 {
		fmt.Println("These files were added since and no version holds them:")
		list("Kept", result.Kept)
	}
	if result.BackupID != "" {
		fmt.Printf("Backup %s holds the configuration from before the rollback\n", result.BackupID)
	}
}

// newConfigVersionCompatibilityCmd checks version compatibility
func newConfigVersionCompatibilityCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "compatibility [target-version]",
		Short: "Check compatibility with a target version",
		Args:  cobra.MaximumNArgs(1),
		Long: `Check if current configuration is compatible with a target version.

Shows potential issues, warnings, and required actions for migration.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("target version required")
			}

			targetVersion := args[0]
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			report, err := vm.CheckCompatibility(targetVersion)
			if err != nil {
				return fmt.Errorf("failed to check compatibility: %w", err)
			}

			switch format {
			case "json":
				data, err := json.MarshalIndent(report, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
			case "yaml":
				data, err := yaml.Marshal(report)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
			default:
				green := color.New(color.FgGreen).SprintFunc()
				red := color.New(color.FgRed).SprintFunc()
				yellow := color.New(color.FgYellow).SprintFunc()

				fmt.Printf("Compatibility Report: %s → %s\n\n", report.CurrentVersion, report.TargetVersion)

				if report.Compatible {
					fmt.Printf("%s Compatible\n", green("✓"))
				} else {
					fmt.Printf("%s Not Compatible\n", red("✗"))
				}

				if len(report.Issues) > 0 {
					fmt.Printf("\n%s Issues:\n", red("●"))
					for _, issue := range report.Issues {
						fmt.Printf("  • %s\n", issue)
					}
				}

				if len(report.Warnings) > 0 {
					fmt.Printf("\n%s Warnings:\n", yellow("●"))
					for _, warning := range report.Warnings {
						fmt.Printf("  • %s\n", warning)
					}
				}

				if len(report.RequiredActions) > 0 {
					fmt.Printf("\n%s Required Actions:\n", yellow("●"))
					for _, action := range report.RequiredActions {
						fmt.Printf("  • %s\n", action)
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")

	return cmd
}

// newConfigVersionUpdateCmd creates a new version
func newConfigVersionUpdateCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		description string
		changes     []string
	)

	cmd := &cobra.Command{
		Use:   "update",
		Short: "Create a new configuration version",
		Args:  cobra.NoArgs,
		Long: `Create a new version of the current configuration.

This creates a backup and updates the version history with the current state.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			vm := version.NewVersionManager(baseDir)

			if description == "" {
				description = "Manual version update"
			}

			if dryRunRequested() {
				next, err := vm.NextVersion()
				if err != nil {
					return fmt.Errorf("failed to create new version: %w", err)
				}
				fmt.Printf("Would create version %s from a new backup\n  Description: %s\n", next, description)
				return nil
			}

			// A version must not hold a change that is still being made.
			release, err := undo.NewUndoManager(baseDir).LockConfiguration()
			if err != nil {
				return err
			}
			defer release()
			newVersion, err := vm.UpdateVersion(description, changes)
			if err != nil {
				return fmt.Errorf("failed to create new version: %w", err)
			}

			green := color.New(color.FgGreen).SprintFunc()
			fmt.Printf("%s Created version %s\n", green("✓"), newVersion.Version)
			fmt.Printf("  Description: %s\n", newVersion.Description)
			fmt.Printf("  Backup ID: %s\n", newVersion.BackupID)
			if len(newVersion.Changes) > 0 {
				fmt.Println("  Changes:")
				for _, change := range newVersion.Changes {
					fmt.Printf("    • %s\n", change)
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&description, "description", "d", "", "Version description")
	cmd.Flags().StringSliceVarP(&changes, "changes", "c", []string{}, "List of changes")

	return cmd
}

// newConfigUndoCmd creates the undo subcommand
func newConfigUndoCmd(settings config.CrossPlatformSettings) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "undo",
		Short: "Undo recent configuration changes",
		Long: `Rollback recent configuration changes using backup and version history.

The undo system tracks all configuration operations and allows you to safely
rollback changes using the backup and version control systems.`,
	}

	// Add undo subcommands
	cmd.AddCommand(newConfigUndoListCmd(settings))
	cmd.AddCommand(newConfigUndoLastCmd(settings))
	cmd.AddCommand(newConfigUndoOperationCmd(settings))
	cmd.AddCommand(newConfigUndoStatusCmd(settings))

	return cmd
}

// newConfigUndoListCmd lists undoable operations
func newConfigUndoListCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var (
		format string
		limit  int
	)

	cmd := &cobra.Command{
		Use:   "list",
		Short: "List recent undoable operations",
		Args:  cobra.NoArgs,
		Long: `List recent operations that can be undone.

Shows operation details, timestamps, and potential risks of undoing each operation.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			undoManager := undo.NewUndoManager(baseDir)

			if limit == 0 {
				limit = 10 // Default limit
			}

			operations, err := undoManager.GetUndoableOperations(limit)
			if err != nil {
				return fmt.Errorf("failed to get undoable operations: %w", err)
			}

			if len(operations) == 0 {
				fmt.Println("No operations available to undo")
				return nil
			}

			switch format {
			case "json":
				data, err := json.MarshalIndent(operations, "", "  ")
				if err != nil {
					return fmt.Errorf("failed to marshal JSON: %w", err)
				}
				fmt.Println(string(data))
			case "yaml":
				data, err := yaml.Marshal(operations)
				if err != nil {
					return fmt.Errorf("failed to marshal YAML: %w", err)
				}
				fmt.Println(string(data))
			default:
				green := color.New(color.FgGreen).SprintFunc()
				yellow := color.New(color.FgYellow).SprintFunc()
				red := color.New(color.FgRed).SprintFunc()
				gray := color.New(color.FgHiBlack).SprintFunc()

				fmt.Printf("Recent undoable operations (showing %d):\n\n", len(operations))
				for i, op := range operations {
					fmt.Printf("%s %s", green("●"), op.Operation)
					if !op.CanUndo {
						fmt.Printf(" %s", red("(cannot undo)"))
					}
					fmt.Println()

					fmt.Printf("    ID: %s\n", gray(op.ID))
					fmt.Printf("    Time: %s\n", op.Timestamp.Format("2006-01-02 15:04:05"))
					fmt.Printf("    Description: %s\n", op.Description)
					if op.Target != "" {
						fmt.Printf("    Target: %s\n", op.Target)
					}

					if len(op.UndoRisks) > 0 {
						fmt.Printf("    %s Risks: %s\n", yellow("⚠"), strings.Join(op.UndoRisks, ", "))
					}

					if i < len(operations)-1 {
						fmt.Println()
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")
	cmd.Flags().IntVarP(&limit, "limit", "l", 10, "Number of operations to show")

	return cmd
}

// newConfigUndoLastCmd undoes the most recent operation
func newConfigUndoLastCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "last",
		Short: "Undo the most recent operation",
		Args:  cobra.NoArgs,
		Long: `Undo the most recent configuration operation.

This is a quick way to rollback the last change you made.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			undoManager := undo.NewUndoManager(baseDir)
			return undoLastOperation(cmd.Context(), undoManager, force)
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation and ignore risks")

	return cmd
}

// newConfigUndoOperationCmd undoes a specific operation
func newConfigUndoOperationCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "operation [operation-id]",
		Short: "Undo a specific operation",
		Args:  cobra.MaximumNArgs(1),
		Long: `Undo a specific operation by its ID.

Use 'devex config undo list' to see available operation IDs.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fmt.Errorf("operation ID required")
			}

			operationID := args[0]
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			undoManager := undo.NewUndoManager(baseDir)
			return undoSpecificOperation(cmd.Context(), undoManager, operationID, force)
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip confirmation and ignore risks")

	return cmd
}

// newConfigUndoStatusCmd shows undo system status
func newConfigUndoStatusCmd(settings config.CrossPlatformSettings) *cobra.Command {
	var format string

	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show undo system status",
		Args:  cobra.NoArgs,
		Long: `Display the current status of the undo system.

Shows available operations, recent activity, and system health.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseDir := devexpaths.ForHome(settings.HomeDir).Config
			undoManager := undo.NewUndoManager(baseDir)

			summary, err := undoManager.GetUndoSummary()
			if err != nil {
				return fmt.Errorf("failed to get undo summary: %w", err)
			}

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
				green := color.New(color.FgGreen).SprintFunc()
				blue := color.New(color.FgBlue).SprintFunc()
				gray := color.New(color.FgHiBlack).SprintFunc()

				fmt.Printf("%s Undo System Status\n\n", blue("●"))

				if summary.CanUndo {
					fmt.Printf("Status: %s\n", green("Ready"))
				} else {
					fmt.Printf("Status: %s\n", gray("No operations to undo"))
				}

				fmt.Printf("Total operations: %d\n", summary.TotalOperations)
				fmt.Printf("Undoable operations: %d\n", summary.UndoableOperations)

				if summary.LastOperation != nil {
					fmt.Printf("Last operation: %s\n", *summary.LastOperation)
				}

				if summary.LastUndo != nil {
					fmt.Printf("Last undo: %s\n", *summary.LastUndo)
				}

				if len(summary.RecentOperations) > 0 {
					fmt.Println("\nRecent operations:")
					for _, op := range summary.RecentOperations {
						fmt.Printf("  • %s\n", op)
					}
				}
			}

			return nil
		},
	}

	cmd.Flags().StringVarP(&format, "format", "f", "table", "Output format (table, json, yaml)")

	return cmd
}

// addNoTUIFlag accepts --no-tui on a command that always prints plain output,
// so scripts that pass it keep working.
func addNoTUIFlag(cmd *cobra.Command) {
	cmd.Flags().Bool("no-tui", false, "No effect: this command always prints plain output")
}
