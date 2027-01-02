package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/agentsandbox"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/selfupdate"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
)

type rootRuntime struct {
	pluginBootstrap *bootstrap.PluginBootstrap
	// settings carries the loaded configuration, so the plugin system can be
	// given the `plugins:` section every request needs.
	settings config.CrossPlatformSettings
}

type rootOptions struct {
	runSetup    func(*cobra.Command, []string) error
	hasTerminal func(*cobra.Command) bool
}

func NewRootCmd(version string, repo types.Repository, settings config.CrossPlatformSettings) *cobra.Command {
	return newRootCmd(version, repo, settings, rootOptions{})
}

func newRootCmd(version string, repo types.Repository, settings config.CrossPlatformSettings, options rootOptions) *cobra.Command {
	mcpVersion = version
	inventoryVersion = version
	runtime := &rootRuntime{settings: settings}
	// Commands build a plugin bootstrap of their own in several places. Record
	// the configured blocks once so every one of them refuses a disabled
	// plugin and sends the settings the user configured.
	bootstrap.SetConfiguredPluginSettings(settings.Plugins)
	// Organization policy reads the schemas of installed plugins to find the
	// sources in a provider section. The running plugin system serves them
	// once it starts; before then, or in read-only commands such as MCP
	// planning, a read-only one does, which downloads nothing.
	security.SetSchemaLoader(pluginschema.NewStore(settings.HomeDir, &localPlugins{provider: runtime.getPluginBootstrap}))
	setupCmd := NewSetupCmd(repo, settings)
	if options.runSetup == nil {
		options.runSetup = setupCmd.RunE
	}
	if options.hasTerminal == nil {
		options.hasTerminal = hasInteractiveTerminal
	}
	var notification *selfupdate.Notification
	cmd := &cobra.Command{
		Use:   "devex",
		Short: "DevEx CLI for setting up your development environment",
		Long: `DevEx is a CLI tool that helps you configure your development environment with minimal effort.

It automates the installation and configuration of:
  • Programming languages (Node.js, Python, Go, Ruby, etc.)
  • Development tools (Docker, Git, VS Code, etc.)
  • Databases (PostgreSQL, MySQL, Redis, etc.)
  • Desktop themes and GNOME extensions
  • Shell configurations and dotfiles

Package manager support:
  • Stable: APT (Debian/Ubuntu)
  • Experimental: DNF (Fedora/RHEL), Pacman (Arch), Flatpak, Snap, Homebrew, Mac App Store, winget, Chocolatey, Scoop

Support matrix and limitations: https://docs.devex.sh/platforms

All installations are configurable via YAML files in $DEVEX_DATA_DIR/config/`,
		Version:     version,
		Annotations: map[string]string{catalogAnnotation: catalogRequired},
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			// Cobra checks required and grouped flags only after this hook, so
			// checking here fails before configuration or plugins load.
			if err := cmd.ValidateRequiredFlags(); err != nil {
				return err
			}
			if err := cmd.ValidateFlagGroups(); err != nil {
				return err
			}
			// Presentation routes must not initialize plugins or update checks.
			if showsHelp(cmd) {
				loadHelpConfig(cmd)
				return nil
			}
			if cmd.Name() == "completion" || cmd.Name() == "__complete" || cmd.Name() == "__completeNoDesc" {
				return nil
			}
			if cmd.Name() == "try" || cmd.HasParent() && cmd.Parent().Name() == "try" {
				return nil
			}
			// Local-only commands read provider metadata from the cache and
			// installed plugins, so configuration validation never fetches the
			// registry index for them; that metadata may be incomplete, so
			// provider names it omits are not errors.
			if localPluginsOnly(cmd) || isConfigApply(cmd) {
				viper.Set("skip-plugin-download", true)
				defer providers.SkipChecks()()
			}
			if err := loadCommandConfig(cmd); err != nil {
				if f := cmd.Flags().Lookup("format"); f != nil && f.Value.String() == "json" {
					return writeAPIJSON(cmd, nil, agentapi.APIError(agentapi.ConfigError(err)))
				}
				return err
			}
			// Refuse commands that require an interactive terminal before loading
			// catalogs, starting update checks, or creating plugin state.
			if err := refuseHeadlessInteractiveCommand(cmd, args); err != nil {
				return err
			}
			warnIgnoredSections(cmd, settings)
			if err := checkInstallConcurrency(); err != nil {
				return err
			}
			if isConfigApply(cmd) {
				return config.LoadCatalogOffline(cmd.Context(), settings)
			}
			if cmd.HasParent() && requiresCatalog(cmd) {
				if err := loadCommandCatalog(cmd, settings); err != nil {
					return err
				}
			}
			// Only --custom needs plugin commands. Let the selected provider
			// load on demand without bootstrapping unrelated plugins.
			if cmd.Name() == "add" {
				if custom, _ := cmd.Flags().GetBool("custom"); custom {
					skip := viper.GetBool("offline") || viper.GetBool("skip-plugin-download") || viper.GetBool("dry-run")
					plugins, err := bootstrap.NewPluginBootstrap(skip)
					if err != nil {
						return err
					}
					plugins.SetPluginSettings(settings.Plugins)
					runtime.pluginBootstrap = plugins
					installers.InitializeWithPluginBootstrap(plugins)
				}
				return nil
			}
			// Even offline bootstrap can create plugin state or execute local plugins.
			// Preview commands resolve their plans without initializing the runtime.
			if viper.GetBool("dry-run") {
				// Status and inventory only ask the installed plugins what is
				// there. Without them, every application looks broken.
				if isAgentPluginCommand(cmd) || cmd.Name() == "status" && cmd.Parent() == cmd.Root() || cmd.Name() == "inventory" {
					return runtime.discoverLocalPlugins(cmd.Context())
				}
				return nil
			}
			if readAPICommand(cmd) {
				// Inventory, JSON status and agent diff probe already installed plugins;
				// they never download plugins or create plugin state.
				if cmd.Name() == "status" || cmd.Name() == "inventory" || isAgentDiffCommand(cmd) {
					return runtime.discoverLocalPlugins(cmd.Context())
				}
				return nil
			}

			notification = startUpdateNotification(cmd, version)

			// Undo restores from local history; Git identity uses the installed
			// tool-git only. Plain status probes installed plugins without downloads.
			if localPluginsOnly(cmd) {
				if cmd.Name() == "undo" {
					return nil
				}
				return runtime.discoverLocalPlugins(cmd.Context())
			}

			// Install resolves applications before initializing plugins so invalid input
			// fails without downloads; bare devex and setup own their setup flow.
			cmdName := cmd.Name()
			// Remote installs run the remote host's DevEx and plugins, not local ones.
			for parent := cmd.Parent(); parent != nil; parent = parent.Parent() {
				// Dotfiles deployment never runs plugins.
				if parent.Name() == "plugin" || parent.Name() == "runs" || parent.Name() == "remote" || parent.Name() == "dotfiles" {
					return nil
				}
				// Profiles manage configuration files only; they never need, download
				// or run plugins, even before invalid input is rejected.
				if parent.Name() == "profile" && parent.Parent() == cmd.Root() {
					return nil
				}
			}
			if cmd.Parent() == nil || (cmdName == "install" && !hasTemplateFlag(cmd)) || cmdName == "update" || cmdName == "upgrade" || cmdName == "setup" || (cmd.Parent() != nil && cmd.Parent().Name() == "setup") {
				log.Debug("Deferring plugin initialization to command", "command", cmdName)
				return nil
			}

			if cmdName == "self-update" || cmdName == "paths" || cmdName == "help" {
				return nil
			}
			// Detection installs and runs only the stack detector plugin.
			if detectCommand(cmd) {
				return nil
			}
			// Generating a dev container never runs plugins.
			if cmd.Parent() != nil && cmd.Parent().Name() == "devcontainer" {
				return nil
			}
			return runtime.initializePluginSystem(cmd.Context())
		},
		PersistentPostRun: func(cmd *cobra.Command, args []string) {
			if message := notification.Finish(); message != "" {
				cmd.PrintErrln(message)
			}
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if !interaction.IsInteractiveMode() || !options.hasTerminal(cmd) {
				return printRootNextSteps(cmd)
			}

			// Existing tracked applications indicate an environment already managed by DevEx.
			apps, err := repo.ListApps()
			if err != nil {
				return fmt.Errorf("check setup state: %w; run 'devex status' to inspect your environment", err)
			}
			if len(apps) > 0 {
				return printRootNextSteps(cmd)
			}

			// Only the first-run setup flow needs the root catalog opt-in.
			if requiresCatalog(cmd) {
				if err := loadCommandCatalog(cmd, settings); err != nil {
					return err
				}
			}

			// Invoke the handler directly: Execute on a child restarts the root command.
			return options.runSetup(cmd, args)
		},
		// Cobra's default check for root arguments runs while it looks up the
		// command, before flags are parsed, so an unknown flag swallows the next
		// word and "devex --bogus plugin run" reported "run" as an unknown
		// command. Checking arguments here runs after flag parsing instead.
		Args:         unknownCommandArgs,
		SilenceUsage: true, // Prevent usage spam on runtime errors
	}

	cmd.AddCommand(NewSelfUpdateCmd(version, nil))
	cmd.AddCommand(newPathsCmd())
	cmd.AddCommand(NewPolicyCmd(settings))
	cmd.AddCommand(NewApprovalCmd(settings))

	// Register other commands
	cmd.AddCommand(setupCmd)
	cmd.AddCommand(newTryCmd(settings.HomeDir))
	cmd.AddCommand(NewInstallCmdWithPluginProvider(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewUninstallCmd(repo, settings))
	cmd.AddCommand(newPackageMaintenanceCmdWithRepo("update", repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(newPackageMaintenanceCmdWithRepo("upgrade", repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewRollbackCmd(repo, settings))
	cmd.AddCommand(NewStatusCmdWithPluginProvider(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewMaintainCmdWithPluginProvider(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewInitCmd(repo, settings))
	cmd.AddCommand(NewAddCmd(repo, settings))
	cmd.AddCommand(NewRemoveCmdWithPluginProvider(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewConfigCmdWithPluginProvider(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(NewUndoCmd(repo, settings))
	cmd.AddCommand(NewRecoveryCmd(repo, settings))
	cmd.AddCommand(NewTemplateCmd(repo, settings, runtime.getPluginBootstrap))
	runsCmd := NewRunsCmd()
	runsCmd.AddCommand(newRunsResumeCmd(repo, settings, runtime.getPluginBootstrap))
	cmd.AddCommand(runsCmd)
	cmd.AddCommand(NewCacheCmd(repo, settings))
	cmd.AddCommand(NewDetectCmd(repo, settings))
	cmd.AddCommand(NewListCmd(repo, settings))
	cmd.AddCommand(NewRemoteCmd(repo, settings))
	cmd.AddCommand(NewProfileCmd(repo, settings))
	cmd.AddCommand(NewInventoryCmd(repo, settings))
	cmd.AddCommand(NewDevcontainerCmd(repo, settings))
	cmd.AddCommand(NewDotfilesCmd(repo, settings))
	cmd.AddCommand(NewPlatformCmd(repo, settings))
	cmd.AddCommand(NewMCPCmd(repo, settings))
	cmd.AddCommand(NewAgentCmdWithDeps(settings, runtime.getPluginBootstrap, agentsandbox.DefaultProbe(), nil))
	cmd.AddCommand(NewShellCmd(repo, settings))
	cmd.AddCommand(NewSystemCmd(settings))
	cmd.AddCommand(NewCompletionCmd())
	cmd.AddCommand(bootstrap.NewPluginManagementCmdWithSettings(settings.Plugins))
	cmd.SetHelpCommand(NewHelpCmd(repo, settings))
	enforceGroupSubcommands(cmd)

	// Define persistent flags (available to all subcommands)
	cmd.PersistentFlags().Int("install-concurrency", 1, "Maximum concurrent installations (at least 1)")
	_ = viper.BindPFlag("install-concurrency", cmd.PersistentFlags().Lookup("install-concurrency"))
	cmd.PersistentFlags().BoolP("verbose", "v", false, "Enable debug logging unless log-level is configured")
	cmd.PersistentFlags().BoolP("quiet", "q", false, "Suppress routine logs and notifications; preserve errors, results and consent prompts")
	cmd.PersistentFlags().Bool("dry-run", false, "Show what would be done without executing")
	cmd.PersistentFlags().String("config", "", "Config file (default: $DEVEX_CONFIG_DIR/config.yaml)")
	cmd.PersistentFlags().String("log-level", "info", "Log level (debug, info, warn, error)")
	cmd.PersistentFlags().Bool("skip-plugin-download", false, "Skip automatic plugin downloads")
	cmd.PersistentFlags().Bool("non-interactive", false, "Run without interactive prompts")
	// Read at startup, before Cobra runs (see toolCheck in cmd).
	cmd.PersistentFlags().Bool("install-git", false, "On macOS and Windows, install a missing Git without asking. Windows can still prompt for administrator rights.")
	cmd.PersistentFlags().Bool("offline", false, "Use installed plugins and cached pinned installation artifacts only")
	cmd.PersistentFlags().Bool("no-cache", false, "Bypass installation artifact and validation caches")
	_ = viper.BindPFlag("no-cache", cmd.PersistentFlags().Lookup("no-cache"))

	// Bind persistent flags to viper for global access
	_ = viper.BindPFlag("quiet", cmd.PersistentFlags().Lookup("quiet"))
	_ = viper.BindPFlag("verbose", cmd.PersistentFlags().Lookup("verbose"))
	_ = viper.BindPFlag("dry-run", cmd.PersistentFlags().Lookup("dry-run"))
	_ = viper.BindPFlag("config", cmd.PersistentFlags().Lookup("config"))
	_ = viper.BindPFlag("log-level", cmd.PersistentFlags().Lookup("log-level"))
	_ = viper.BindPFlag("skip-plugin-download", cmd.PersistentFlags().Lookup("skip-plugin-download"))
	_ = viper.BindPFlag("offline", cmd.PersistentFlags().Lookup("offline"))

	return cmd
}

// hasTemplateFlag reports whether a command was given a non-empty --template;
// commands without that flag never have one.
func hasTemplateFlag(cmd *cobra.Command) bool {
	flag := cmd.Flags().Lookup("template")
	return flag != nil && flag.Value.String() != ""
}

// initializeConfig implements 12-Factor configuration hierarchy:
// 1. Command-line flags (highest priority)
// 2. Environment variables
// 3. Configuration files
// 4. Default values (lowest priority)
func initializeConfig(cmd *cobra.Command) error {
	return initializeConfigFrom(cmd, loadCLIConfig)
}

// initializeConfigFrom is initializeConfig with the config file read by load.
func initializeConfigFrom(cmd *cobra.Command, load func(cfgFile string) error) error {
	// 1. Set configuration defaults
	setConfigurationDefaults()

	// 2. Environment variables with DEVEX prefix
	viper.SetEnvPrefix("DEVEX")
	viper.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	viper.AutomaticEnv()
	// Preserve legacy debug environment aliases below the supported verbose key.
	_ = viper.BindEnv("verbose", "DEVEX_VERBOSE", "DEVEX_DEBUG", "DEBUG")
	interaction.BindEnvironment()
	_ = viper.BindEnv("channel", "DEVEX_CHANNEL")
	_ = viper.BindEnv(state.DBPathConfigKey, state.DBPathEnvVar, state.DBPathAutoEnvVar)

	cfgFile := viper.GetString("config")
	if err := load(cfgFile); err != nil {
		return err
	}
	// Clear a self-referencing config key in the config-file layer so a
	// standard config.yaml is not mistaken for an explicit --config or
	// DEVEX_CONFIG selection, without overriding a --config flag.
	if cfgFile == "" && viper.GetString("config") != "" && viper.GetString("config") == viper.ConfigFileUsed() {
		if err := viper.MergeConfigMap(map[string]any{"config": ""}); err != nil {
			return err
		}
	}

	// 5. Bind all command flags to Viper for hierarchical configuration
	if err := viper.BindPFlags(cmd.Flags()); err != nil {
		return err
	}

	// Propagate dry-run from env or config into commands that bind a local
	// --dry-run flag to a Go variable. The flag isn't marked Changed, so
	// explicit flags still outrank env and config.
	if flag := cmd.Flags().Lookup("dry-run"); flag != nil && !flag.Changed && viper.GetBool("dry-run") {
		if err := flag.Value.Set("true"); err != nil {
			return err
		}
	}

	// 6. Validate configuration after all sources are loaded
	if err := validateViperConfiguration(); err != nil {
		return err
	}
	level := viper.GetString("log-level")
	// An explicitly configured level wins over the verbose shorthand.
	if !cmd.Flags().Changed("log-level") && !cmd.Root().PersistentFlags().Changed("log-level") && os.Getenv("DEVEX_LOG_LEVEL") == "" && !viper.InConfig("log-level") && viper.GetBool("verbose") {
		level = "debug"
	}
	log.Configure(level, viper.GetBool("quiet"))
	return nil
}

func checkInstallConcurrency() error {
	if viper.GetInt("install-concurrency") < 1 {
		return fmt.Errorf("install-concurrency must be at least 1")
	}
	return nil
}

// loadCLIConfig keeps file loading separate from application resolution.
func loadCLIConfig(cfgFile string) error {
	return readCLIConfig(viper.GetViper(), cfgFile)
}

// readCLIConfig reads the CLI config file into v, from cfgFile or else from the
// standard locations. A missing file in the standard locations is not an error.
func readCLIConfig(v *viper.Viper, cfgFile string) error {
	// 3. Configuration file paths (in order of precedence)
	if cfgFile != "" {
		// Use config file from the flag
		v.SetConfigFile(cfgFile)
	} else {
		// Look for config in standard locations
		home, err := devexHomeDir()
		if err != nil {
			return err
		}

		// Search DevEx config directories for config.yaml; a file elsewhere
		// requires --config or DEVEX_CONFIG.
		v.AddConfigPath(devexpaths.ForHome(home).Config)     // User override
		v.AddConfigPath(devexpaths.ForHome(home).Defaults()) // Default location
		v.SetConfigName("config")
		v.SetConfigType("yaml")
	}

	// 4. Read config file (ignore if not found)
	if err := v.ReadInConfig(); err != nil {
		var configFileNotFoundError viper.ConfigFileNotFoundError
		if !errors.As(err, &configFileNotFoundError) {
			var parseErr viper.ConfigParseError
			if errors.As(err, &parseErr) {
				return fmt.Errorf("config file %q: %w", v.ConfigFileUsed(), err)
			}
			return err
		}
		// Config file not found is acceptable - we'll use defaults
		log.Debug("Config file not found, using defaults")
	} else {
		log.Debug("Using config file", "path", v.ConfigFileUsed())
	}

	return nil
}

// ConfigFileDryRun reports whether the CLI config file that initializeConfig
// would read sets dry-run, so startup can avoid writes before Cobra runs.
// cfgFile is the --config value or "" for the standard locations. A file that
// cannot be read counts as a preview: execution then fails on the same error,
// and startup must not write state first.
func ConfigFileDryRun(cfgFile string) bool {
	v := viper.New()
	if err := readCLIConfig(v, cfgFile); err != nil {
		return true
	}
	return v.GetBool("dry-run")
}

// ConfigFileBool reads one boolean from the CLI config file before Cobra runs.
// A file that cannot be read counts as false; execution then reports the error.
func ConfigFileBool(cfgFile, key string) bool {
	v := viper.New()
	return readCLIConfig(v, cfgFile) == nil && v.GetBool(key)
}

// setConfigurationDefaults sets default values for configuration options
func setConfigurationDefaults() {
	// Core application defaults
	viper.SetDefault("install-concurrency", 1)
	viper.SetDefault("verbose", false)
	viper.SetDefault("quiet", false)
	viper.SetDefault("dry-run", false)
	viper.SetDefault("log-level", "info")

	// Configuration file defaults
	viper.SetDefault("config", "")
	viper.SetDefault(state.DBPathConfigKey, "")

	// Command-specific defaults
	viper.SetDefault("categories", []string{})
	viper.SetDefault("channel", "")
	viper.SetDefault("channels", map[string]string{})
	viper.SetDefault("non-interactive", false)
	viper.SetDefault("skip-plugin-download", false)
	viper.SetDefault("offline", false)
	viper.SetDefault("update_check", true)
	viper.SetDefault(keepawake.Setting, true)

	log.Debug("Configuration defaults set")
}

// validateViperConfiguration validates the loaded configuration for consistency and correctness
func validateViperConfiguration() error {
	// Validate log level
	logLevel := viper.GetString("log-level")
	validLogLevels := []string{"debug", "info", "warn", "error"}
	if !contains(validLogLevels, logLevel) {
		return fmt.Errorf("invalid log-level '%s' - must be one of: %s",
			logLevel, strings.Join(validLogLevels, ", "))
	}

	if _, err := channels.ConflictChoices(viper.GetViper()); err != nil {
		return err
	}
	stack, err := channels.StackFromViper()
	if err != nil {
		return fmt.Errorf("invalid stack config: %w", err)
	}
	if err := stack.Validate(); err != nil {
		return fmt.Errorf("invalid stack config:\n%w", err)
	}

	log.Debug("Configuration validation passed")
	return nil
}

// contains checks if a slice contains a specific string
func contains(slice []string, item string) bool {
	for _, s := range slice {
		if s == item {
			return true
		}
	}
	return false
}

// Require both streams to be terminals so redirected stdin or output never starts a TUI.
func hasInteractiveTerminal(cmd *cobra.Command) bool {
	if cmd == nil {
		return interaction.HasTerminal(nil, nil)
	}
	return interaction.HasTerminal(cmd.InOrStdin(), cmd.OutOrStdout())
}

// refuseHeadlessInteractiveCommand stops commands that require an interactive
// terminal before PersistentPreRunE loads catalogs or initializes plugins.
func refuseHeadlessInteractiveCommand(cmd *cobra.Command, args []string) error {
	if cmd == nil || cmd.Parent() != cmd.Root() {
		return nil
	}
	switch cmd.Name() {
	case "setup":
		return checkSetupTerminal(cmd)
	case "remove":
		return checkRemoveTerminal(cmd, args)
	case "add":
		return checkAddTerminal(cmd, args)
	case "init":
		return checkInitTerminal(cmd)
	default:
		return nil
	}
}

func printRootNextSteps(cmd *cobra.Command) error {
	_, err := fmt.Fprintln(cmd.OutOrStdout(), `DevEx helps set up and manage your development environment.

Next steps:
  devex setup     Start guided setup in an interactive terminal
  devex install   Install configured applications
  devex status    Inspect your environment
  devex --help    Show all commands`)
	return err
}

func (r *rootRuntime) initializePluginSystem(ctx context.Context) error {
	var err error

	// Skip plugin system in offline mode or when explicitly disabled
	shouldSkipDownload := viper.GetBool("skip-plugin-download") || viper.GetBool("offline")

	r.pluginBootstrap, err = bootstrap.NewPluginBootstrap(shouldSkipDownload)
	if err != nil {
		log.Warn("Failed to initialize plugin system", "error", err)
		return nil // Don't fail the entire CLI
	}

	r.pluginBootstrap.SetPluginSettings(r.settings.Plugins)

	if err := r.pluginBootstrap.Initialize(ctx); err != nil {
		log.Warn("Failed to bootstrap plugins", "error", err)
		return nil // Don't fail the entire CLI
	}

	installers.InitializeWithPluginBootstrap(r.pluginBootstrap)

	// Show platform info in verbose mode
	if viper.GetBool("verbose") {
		platform := r.pluginBootstrap.GetPlatform()
		log.Info("Platform detected", "platform", platform.String())
		log.Info("Available package managers", "managers", platform.PackageManagers)
	}

	return nil
}

// discoverLocalPlugins registers installers for plugins that are already
// installed, with downloads disabled, for read-only inspection commands.
func (r *rootRuntime) discoverLocalPlugins(ctx context.Context) error {
	pluginBootstrap, err := bootstrap.NewPluginBootstrap(true)
	if err != nil {
		log.Debug("Local plugin discovery unavailable", "error", err)
		return nil
	}
	pluginBootstrap.SetPluginSettings(r.settings.Plugins)
	if err := pluginBootstrap.Initialize(ctx); err != nil {
		log.Debug("Local plugin discovery failed", "error", err)
		return nil
	}
	r.pluginBootstrap = pluginBootstrap
	installers.InitializeWithPluginBootstrap(pluginBootstrap)
	return nil
}

func (r *rootRuntime) getPluginBootstrap() *bootstrap.PluginBootstrap {
	return r.pluginBootstrap
}

func readAPICommand(cmd *cobra.Command) bool {
	if mcpServeCommand(cmd) || isAgentSkillsCommand(cmd) {
		return true
	}
	switch cmd.Name() {
	case "platform", "inventory":
		return true
	case "list":
		// Interactive list keeps first-run bootstrap; JSON inspection does not.
		format, _ := cmd.Flags().GetString("format")
		return format == "json"
	case "status":
		// Interactive status bootstraps plugins to probe installed state; only
		// the JSON inspection contract reports unavailable plugins as unknown.
		fix, _ := cmd.Flags().GetBool("fix")
		template, _ := cmd.Flags().GetString("template")
		format, _ := cmd.Flags().GetString("format")
		return !fix && template == "" && format == "json"
	case "install-skill", "init", "sandbox", "diff", "doctor", "login":
		return cmd.Parent() != nil && cmd.Parent().Name() == "agent"
	case "keygen", "sign", "verify":
		return cmd.Parent() != nil && cmd.Parent().Name() == "approval"
	case "effective", "show", "validate":
		return cmd.Parent() != nil && (cmd.Parent().Name() == "config" || (cmd.Name() == "show" && cmd.Parent().Name() == "policy"))
	}
	return false
}

// localPluginsOnly reports whether cmd uses only installed plugins and never
// contacts the plugin registry: undo, and status without --template.
func localPluginsOnly(cmd *cobra.Command) bool {
	if cmd.Parent() == nil || cmd.Parent() != cmd.Root() {
		return false
	}
	return cmd.Name() == "undo" || (cmd.Name() == "status" && !hasTemplateFlag(cmd))
}

func isAgentDiffCommand(cmd *cobra.Command) bool {
	return cmd.Name() == "diff" && cmd.Parent() != nil && cmd.Parent().Name() == "agent"
}

func isAgentPluginCommand(cmd *cobra.Command) bool {
	return (cmd.Name() == "apply" || cmd.Name() == "diff") && cmd.Parent() != nil && cmd.Parent().Name() == "agent"
}

func isAgentSkillsCommand(cmd *cobra.Command) bool {
	for cur := cmd; cur != nil; cur = cur.Parent() {
		if cur.Name() == "skills" && cur.Parent() != nil && cur.Parent().Name() == "agent" {
			return true
		}
	}
	return false
}

// enforceGroupSubcommands makes every command group below parent reject unknown
// subcommands. Cobra prints help for a command that is not runnable before it
// checks the arguments, so a group needs a RunE for its Args to be called.
func enforceGroupSubcommands(parent *cobra.Command) {
	for _, sub := range parent.Commands() {
		if sub.HasSubCommands() && !sub.Runnable() {
			sub.Args = groupArgs
			sub.RunE = func(cmd *cobra.Command, _ []string) error {
				return cmd.Help()
			}
		}
		enforceGroupSubcommands(sub)
	}
}

// groupArgs validates a command group's arguments. Without a subcommand it
// returns pflag.ErrHelp, so Cobra prints the group's help and exits 0 without
// running PersistentPreRunE. A group with --help-context set still runs.
func groupArgs(cmd *cobra.Command, args []string) error {
	if len(args) > 0 {
		return unknownCommandArgs(cmd, args)
	}
	if contextual, _ := cmd.Flags().GetBool("help-context"); contextual {
		return nil
	}
	return pflag.ErrHelp
}

// unknownCommandArgs rejects positional arguments to a command or command group
// with the same message Cobra's lookup gives an unknown command.
func unknownCommandArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "unknown command %q for %q", args[0], cmd.CommandPath())
	if !cmd.DisableSuggestions {
		if cmd.SuggestionsMinimumDistance <= 0 {
			cmd.SuggestionsMinimumDistance = 2
		}
		if suggestions := cmd.SuggestionsFor(args[0]); len(suggestions) > 0 {
			sb.WriteString("\n\nDid you mean this?\n")
			for _, s := range suggestions {
				fmt.Fprintf(&sb, "\t%v\n", s)
			}
		}
	}
	fmt.Fprintf(&sb, "\nRun '%s --help' for usage.", cmd.CommandPath())
	return errors.New(sb.String())
}

func warnIgnoredSections(cmd *cobra.Command, settings config.CrossPlatformSettings) {
	// Validation prints these as part of its own report.
	validate, _ := cmd.Flags().GetBool("validate")
	if viper.GetBool("quiet") || (cmd.Name() == "validate" && cmd.Parent().Name() == "config") || (cmd.Name() == "init" && validate) {
		return
	}
	for _, d := range agentapi.IgnoredSections(settings) {
		cmd.PrintErrf("Warning: %s: %s\n", d.File, d.Message)
	}
}
