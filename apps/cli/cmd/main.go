package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"
	"github.com/spf13/pflag"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/catalog"
	"github.com/jameswlane/devex/apps/cli/internal/commands"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configoverlay"
	"github.com/jameswlane/devex/apps/cli/internal/datastore"
	"github.com/jameswlane/devex/apps/cli/internal/datastore/repository"
	"github.com/jameswlane/devex/apps/cli/internal/dotfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/selfupdate"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/undo"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	"github.com/spf13/viper"
)

var (
	version = "dev" // Default version, overridden during build
	Exit    = os.Exit

	handBackHome = homeowner.HandBack
)

// Version updated for plugin SDK integration release

func main() {
	// Deferred first so it runs last, after the database is closed.
	defer handBack()
	if selfupdate.RunNotificationHelper(context.Background(), os.Args[1:]) {
		return
	}
	if handled, err := shellrc.RunActionsHelper(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		if err != nil {
			Exit(1)
		}
		return
	}
	if handled, err := systemduser.RunHelper(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		if err != nil {
			Exit(1)
		}
		return
	}
	if handled, err := dotfiles.RunFetchHelper(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		if err != nil {
			Exit(1)
		}
		return
	}
	if handled, err := undo.RunSetupUndoHelper(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		if err != nil {
			Exit(1)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A provider lookup's registry fetch stops when the command is interrupted.
	defer providers.UseContext(ctx)()
	// Validation, rejected command lines, presentation routes and offline agent
	// commands must not create databases, logs or initialize installation state
	// before reporting.
	if rejectedCommand(os.Args[1:]) || configurationValidationCommand(os.Args[1:]) || presentationCommand(os.Args[1:]) || agentSkillInstallCommand(os.Args[1:]) || agentSkillsCommand(os.Args[1:]) || agentInitCommand(os.Args[1:]) || agentSandboxCommand(os.Args[1:]) || agentDoctorCommand(os.Args[1:]) || agentLoginCommand(os.Args[1:]) {
		homeDir, homeErr := utils.GetHomeDir()
		if homeErr != nil {
			handleError("determining home directory", homeErr)
			return
		}
		settings := config.CrossPlatformSettings{HomeDir: homeDir}
		loadsSettings := agentInitCommand(os.Args[1:]) && agentInitRequestsMCP(os.Args[1:])
		if loadsSettings || configurationValidationCommand(os.Args[1:]) {
			// Read the shipped files the next command will use, not an older
			// release's copies that it is about to replace.
			refreshShippedConfig(homeDir, true)
		}
		if loadsSettings {
			loaded, loadErr := config.LoadCrossPlatformSettingsContext(ctx, homeDir)
			if loadErr != nil {
				handleError(configurationStep, loadErr)
				return
			}
			loaded.HomeDir = homeDir
			settings = loaded
		}
		root := commands.NewRootCmd(version, nil, settings)
		if err := root.ExecuteContext(ctx); err != nil {
			exit(exitCode(err))
		}
		return
	}
	dryRun := startupDryRun(os.Args[1:]) || readCommand(os.Args[1:])

	// Plugin storage refuses directories an older version left owned by root.
	// The pass at exit reports what this one could not repair.
	_ = handBackHome()

	// Initialize the log destination before resolving runtime verbosity.
	if dryRun {
		log.InitDefaultLogger(os.Stderr)
	} else if err := log.InitFileLogger(false); err != nil {
		// Fallback to stderr logging if file logging fails
		log.InitDefaultLogger(os.Stderr)
		_, err := fmt.Fprintf(os.Stderr, "Warning: Failed to initialize file logging: %v\n", err)
		if err != nil {
			return
		}
		_, err = fmt.Fprintf(os.Stderr, "Continuing with stderr logging...\n")
		if err != nil {
			return
		}
	}

	// Keep startup diagnostics error-only until Cobra resolves flags/env/config.
	log.SetLevel(log.ErrorLevel)

	// Set the CLI version for logging
	log.SetCLIVersion(version)

	// Detect platform information
	plat := platform.DetectPlatform()

	// Check if a platform is supported
	if !platform.IsSupportedPlatform() {
		handleError("checking platform", fmt.Errorf("unsupported platform: %s", plat.OS))
	}

	// Required tools are checked with PATH lookups only (no subprocesses).
	// Presentation commands returned above, so --help and --version stay usable.
	// The read-only MCP server inspects bundled and local data only, so it must
	// start in minimal environments that lack installer tools.
	if !readOnlyMCPServe(os.Args[1:]) {
		if err := utils.CheckDependencies(ctx, utils.RequiredDependencies); err != nil {
			handleError("validating required dependencies", fmt.Errorf("%w; %s", err, utils.RequiredDependenciesHint()))
		}
	}

	homeDir, err := utils.GetHomeDir()
	if err != nil {
		handleError("determining home directory", err)
	}

	// Initialize a database with proper directory creation
	repo, db, err := initializeDatabase(ctx, homeDir, dryRun)
	if err != nil {
		handleError("initializing database", err)
		return
	}
	defer func() { _ = db.Close() }()

	// init --force replaces the shipped files itself once its checks pass, and
	// config show reports on the files on disk, so neither gets a refresh.
	overwriting := resolveStartupRoute(os.Args[1:]).initOverwrite()
	if !overwriting && !resolveStartupRoute(os.Args[1:]).is("config", "show") {
		refreshShippedConfig(homeDir, dryRun)
	}

	// Undo and plain status use installed plugins only: validating the catalog
	// reads provider metadata from the cache, never the registry, and does not
	// reject providers that possibly stale cache omits (#940).
	if resolveStartupRoute(os.Args[1:]).localPluginsOnly() {
		viper.Set("skip-plugin-download", true)
		defer providers.SkipChecks()()
	}

	// Load cross-platform configuration
	crossPlatformSettings, err := config.LoadCrossPlatformSettingsContext(ctx, homeDir)
	if err != nil && overwriting {
		crossPlatformSettings, err = config.LoadSettingsForOverwrite(ctx, homeDir)
	}
	if err != nil && resolveStartupRoute(os.Args[1:]).is("config", "show") {
		// An older release's unedited shipped file may no longer load. The next
		// command replaces it, so show the configuration that command will use.
		refreshShippedConfig(homeDir, true)
		crossPlatformSettings, err = config.LoadCrossPlatformSettingsContext(ctx, homeDir)
	}
	if err != nil && ctx.Err() == nil && resolveStartupRoute(os.Args[1:]).is("mcp", "serve") {
		// A server that exits tells its client nothing. Serve the error.
		ctx = commands.WithMCPConfigError(ctx, err)
		crossPlatformSettings, err = config.CrossPlatformSettings{}, nil
	}
	if err != nil {
		handleError(configurationStep, err)
	}

	// Enable runtime catalog resolution after Cobra has parsed configuration.
	crossPlatformSettings.Catalog = &catalog.Result{}

	// Set runtime flags
	crossPlatformSettings.HomeDir = homeDir

	rootCmd := commands.NewRootCmd(version, repo, crossPlatformSettings)

	// Execute the command (fixed: removed duplicate execution)
	if err := rootCmd.ExecuteContext(ctx); err != nil {
		// Cobra already printed the error and usage hint to stderr; keep this record file-only.
		log.ErrorToFile("Error executing root command", err)
		if closeErr := log.Close(); closeErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: Failed to close log file: %v\n", closeErr)
		}
		exit(exitCode(err))
	}

	// Close the log file if it was opened
	if err := log.Close(); err != nil {
		_, err := fmt.Fprintf(os.Stderr, "Warning: Failed to close log file: %v\n", err)
		if err != nil {
			return
		}
	}
}

// exit hands back first, because os.Exit skips deferred calls.
func exit(code int) {
	handBack()
	Exit(code)
}

// handBack gives what a sudo run created in the invoking user's home to that
// user, so later runs work without sudo.
func handBack() {
	if err := handBackHome(); err != nil {
		reason := strings.ReplaceAll(err.Error(), "\n", "; ")
		_, _ = fmt.Fprintf(os.Stderr, "Warning: some DevEx files may still belong to root: %s; run 'sudo chown -RH \"$USER\": <DevEx directory>' to fix them\n", reason)
	}
}

// configurationStep names the startup step whose errors are about the user's
// configuration, so JSON output shows them.
const configurationStep = "loading cross-platform configuration"

func handleError(context string, err error) {
	if err != nil {
		if jsonOutputRequested(os.Args[1:]) {
			if context == configurationStep {
				err = agentapi.ConfigError(err)
			}
			safe := agentapi.APIError(err)
			_ = json.NewEncoder(os.Stdout).Encode(struct {
				Error *agentapi.Error `json:"error"`
			}{safe})
			_, _ = fmt.Fprintln(os.Stderr, safe.Message)
			exit(exitCode(err))
			return
		}
		log.Error("Error occurred", err, "context", context)
		closeErr := log.Close()
		_, writeErr := fmt.Fprintf(os.Stderr, "Error %s: %v\n", context, err)
		if writeErr != nil {
			return
		}
		if closeErr != nil {
			_, _ = fmt.Fprintf(os.Stderr, "Warning: Failed to close log file: %v\n", closeErr)
		}
		exit(exitCode(err))
	}
}

// exitCode preserves a plugin process exit status at the CLI boundary.
func exitCode(err error) int {
	var childExit *exec.ExitError
	if errors.As(err, &childExit) && childExit.ExitCode() > 0 {
		return childExit.ExitCode()
	}
	if errors.Is(err, tui.ErrPendingInstalls) {
		return 3
	}
	return 1
}

// refreshShippedConfig replaces unmodified copies of older shipped catalog
// files after an upgrade. Previews and read commands stage the same refresh in
// memory without writing to disk so they load what a write-capable run will use.
func refreshShippedConfig(homeDir string, dryRun bool) {
	configDir := (&config.CrossPlatformSettings{HomeDir: homeDir}).GetConfigDir()
	if dryRun {
		if updated, err := config.PreviewShippedConfig(configDir); err != nil {
			log.Warn("Failed to preview shipped configuration refresh", "dir", configDir, "error", err)
		} else if len(updated) > 0 {
			log.Debug("Previewing refreshed shipped configuration files in memory", "dir", configDir, "count", len(updated))
		}
		return
	}
	configoverlay.Set(nil)
	if updated, err := config.RefreshShippedConfig(configDir); err != nil {
		log.Warn("Failed to refresh shipped configuration", "dir", configDir, "error", err)
	} else if len(updated) > 0 {
		log.Info("Refreshed shipped configuration files", "dir", configDir, "count", len(updated))
	}
}

func initializeDatabase(ctx context.Context, homeDir string, dryRun bool) (types.Repository, *datastore.SQLite, error) {
	dirs := devexpaths.ForHome(homeDir)
	devexDir := dirs.State
	dbPath := filepath.Join(devexDir, "datastore.db")
	var sqlite *datastore.SQLite
	var err error
	if dryRun {
		if _, statErr := os.Stat(dbPath); errors.Is(statErr, os.ErrNotExist) {
			// No installation state exists yet; keep the empty preview off disk.
			sqlite, err = datastore.NewSQLiteContext(ctx, ":memory:")
		} else if statErr != nil {
			return nil, nil, fmt.Errorf("inspect datastore %q: %w; check directory permissions", dbPath, statErr)
		} else {
			sqlite, err = datastore.NewSQLiteReadOnlyContext(ctx, dbPath)
		}
	} else {
		if err := homeowner.MkdirAll(devexDir, 0750); err != nil {
			return nil, nil, fmt.Errorf("create datastore directory %q: %w; check directory permissions", devexDir, err)
		}
		sqlite, err = datastore.NewSQLiteContext(ctx, dbPath)
	}
	if err != nil {
		return nil, nil, err
	}
	return repository.NewRepository(sqlite), sqlite, nil
}

// startupDryRun decides before Cobra startup whether logging and database
// initialization must stay side-effect free. It follows the precedence of
// initializeConfig: the --dry-run flag, then DEVEX_DRY_RUN, then the config
// file.
func startupDryRun(args []string) bool {
	if dry, set := explicitDryRun(args); set {
		return dry
	}
	return commands.ConfigFileDryRun(startupConfigFile(args))
}

// explicitDryRun reads --dry-run as Cobra parses it, so a flag value such as
// --template --dry-run=false is not taken for the flag, and falls back to
// DEVEX_DRY_RUN. set is false when neither is given.
func explicitDryRun(args []string) (dry, set bool) {
	if route := resolveStartupRoute(args); route.flagSet("dry-run") {
		return route.flagTrue("dry-run"), true
	}
	if value, ok := os.LookupEnv("DEVEX_DRY_RUN"); ok && value != "" {
		dry, _ = strconv.ParseBool(value)
		return dry, true
	}
	return false, false
}

// startupConfigFile returns the config file initializeConfig will read: the
// --config flag, then DEVEX_CONFIG, else "" for the standard locations.
func startupConfigFile(args []string) string {
	route := resolveStartupRoute(args)
	if route.flagSet("config") {
		return route.flagValue("config")
	}
	return os.Getenv("DEVEX_CONFIG")
}

// configurationValidationCommand identifies the read-only validation route before startup.
func configurationValidationCommand(args []string) bool {
	return resolveStartupRoute(args).configurationValidation()
}

// agentSkillInstallCommand identifies "devex agent install-skill", which only
// copies the embedded bundle and needs no runtime startup.
func agentSkillInstallCommand(args []string) bool {
	return resolveStartupRoute(args).agentSkillInstall()
}

// agentInitCommand identifies "devex agent init", which scaffolds project agent
// files offline without bootstrapping databases or plugins.
func agentInitCommand(args []string) bool {
	return resolveStartupRoute(args).agentInit()
}

// agentInitRequestsMCP reports whether "devex agent init" requested --mcp,
// which reads agents.yaml without mutating DevEx state.
func agentInitRequestsMCP(args []string) bool {
	route := resolveStartupRoute(args)
	return route.agentInit() && route.flagTrue("mcp") && !route.helpRequested()
}

// agentSkillsCommand identifies "devex agent skills ...", which manages skill
// packs directly without bootstrapping plugins or the datastore.
func agentSkillsCommand(args []string) bool {
	return resolveStartupRoute(args).agentSkills()
}

// agentSandboxCommand identifies "devex agent sandbox", which only probes host
// sandbox prerequisites and writes agent-sandbox.json.
func agentSandboxCommand(args []string) bool {
	return resolveStartupRoute(args).agentSandbox()
}

// agentDoctorCommand identifies "devex agent doctor", which inspects installed
// coding agents without bootstrapping databases or plugins.
func agentDoctorCommand(args []string) bool {
	return resolveStartupRoute(args).agentDoctor()
}

// agentLoginCommand identifies "devex agent login <agent>", which hands off
// interactive authentication directly to the agent's own CLI.
func agentLoginCommand(args []string) bool {
	return resolveStartupRoute(args).agentLogin()
}

func readCommand(args []string) bool {
	return resolveStartupRoute(args).read()
}

// readOnlyMCPServe identifies "devex mcp serve", which needs neither
// installer tools nor writable state.
func readOnlyMCPServe(args []string) bool {
	return resolveStartupRoute(args).readOnlyMCPServe()
}

func jsonOutputRequested(args []string) bool {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--format=json" || arg == "-f=json" {
			return true
		}
		if (arg == "--format" || arg == "-f") && i+1 < len(args) && args[i+1] == "json" {
			return true
		}
	}
	return false
}

// presentationCommand identifies Cobra-only routes before runtime initialization.
func presentationCommand(args []string) bool {
	return resolveStartupRoute(args).presentation()
}

// rejectedCommand identifies command lines Cobra will reject before execution
// (unknown commands or flags, invalid arguments, conflicting or missing
// required flags) so they fail without creating logs or a datastore. It
// includes a command group without a subcommand, such as "devex config", for
// which Cobra prints help and exits 0.
func rejectedCommand(args []string) bool {
	return resolveStartupRoute(args).rejected()
}

// startupRoute is the command and flags Cobra resolves for a command line. It
// is computed before runtime initialization with Cobra's own command tree and
// flag definitions, so every flag, including value-taking global flags such as
// --install-concurrency 1 before the command, is parsed exactly as it is at
// execution and cannot be mistaken for a command name.
type startupRoute struct {
	// resolved is false when Cobra cannot resolve the command; execution then
	// fails with Cobra's own error.
	resolved bool
	// path holds the command names below the root, such as [mcp serve].
	path  []string
	flags *pflag.FlagSet
	// invalid is set when the command resolves but its flags do not parse,
	// its arguments fail validation (as an unknown command fails the root's),
	// or required or grouped flags fail validation; flags is then empty and
	// execution fails with Cobra's own error, or prints help when the argument
	// validator returns pflag.ErrHelp.
	invalid bool
	// completion is set for Cobra's hidden shell-completion commands, which
	// Cobra adds only while executing.
	completion bool
}

var (
	startupRoutesMu sync.Mutex
	startupRoutes   = map[string]startupRoute{}
)

// resolveStartupRoute resolves args once per command line; the route is
// read-only afterwards.
func resolveStartupRoute(args []string) startupRoute {
	key := strings.Join(args, "\x00")
	startupRoutesMu.Lock()
	defer startupRoutesMu.Unlock()
	if route, ok := startupRoutes[key]; ok {
		return route
	}
	route := computeStartupRoute(args)
	startupRoutes[key] = route
	return route
}

func computeStartupRoute(args []string) startupRoute {
	if len(args) > 0 && (args[0] == "__complete" || args[0] == "__completeNoDesc") {
		return startupRoute{resolved: true, path: []string{args[0]}, flags: pflag.NewFlagSet(args[0], pflag.ContinueOnError), completion: true}
	}
	// A throwaway tree: it is only used to resolve the route, never executed.
	root := commands.NewRootCmd(version, nil, config.CrossPlatformSettings{})
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	cmd, rest, err := root.Find(args)
	if err != nil || cmd == nil {
		return startupRoute{}
	}
	cmd.InitDefaultHelpFlag()
	cmd.InitDefaultVersionFlag()
	// Parse what Find leaves after the command path, as Cobra does at
	// execution, so the remaining positional arguments can be validated.
	path := strings.Fields(cmd.CommandPath())
	// Parsed flags are dropped from a rejected line: Cobra fails before acting
	// on any of them.
	rejected := startupRoute{resolved: true, invalid: true, path: path[1:], flags: pflag.NewFlagSet(path[0], pflag.ContinueOnError)}
	if err := cmd.ParseFlags(rest); err != nil {
		return rejected
	}
	route := startupRoute{resolved: true, path: path[1:], flags: cmd.Flags()}
	// Validate positional arguments, required flags and flag groups just as
	// Cobra's execute does, after flag parsing and unless help or version was
	// requested. For commands with DisableFlagParsing (such as plugin run),
	// pass the unparsed rest slice so the command's own validator parses its
	// flags.
	if !route.helpRequested() {
		posArgs := cmd.Flags().Args()
		if cmd.DisableFlagParsing {
			posArgs = rest
		}
		if err := cmd.ValidateArgs(posArgs); err != nil {
			return rejected
		}
		if err := cmd.ValidateRequiredFlags(); err != nil {
			return rejected
		}
		if err := cmd.ValidateFlagGroups(); err != nil {
			return rejected
		}
	}
	return route
}

// rejected reports whether Cobra will reject the command line before executing
// it due to an unknown command, invalid, conflicting or missing required flags,
// or invalid positional arguments.
func (r startupRoute) rejected() bool {
	return !r.resolved || r.invalid
}

// is reports whether the route is exactly the given command path.
func (r startupRoute) is(path ...string) bool {
	if !r.resolved || len(r.path) != len(path) {
		return false
	}
	for i := range path {
		if r.path[i] != path[i] {
			return false
		}
	}
	return true
}

// under reports whether the route's first command is name.
func (r startupRoute) under(name string) bool {
	return r.resolved && len(r.path) > 0 && r.path[0] == name
}

// flagSet reports whether flag was given on the command line, whatever its
// value. For boolean flags, decisions must use flagTrue: --help=false is set
// but false.
func (r startupRoute) flagSet(name string) bool {
	if !r.resolved {
		return false
	}
	flag := r.flags.Lookup(name)
	return flag != nil && flag.Changed
}

// flagValue returns a flag's parsed value, or "" when the command has no such flag.
func (r startupRoute) flagValue(name string) string {
	if !r.resolved {
		return ""
	}
	if flag := r.flags.Lookup(name); flag != nil {
		return flag.Value.String()
	}
	return ""
}

// flagTrue reports whether a boolean flag's parsed value is true, as Cobra
// decides help and version output.
func (r startupRoute) flagTrue(name string) bool {
	return r.flagValue(name) == "true"
}

func (r startupRoute) helpRequested() bool {
	return r.flagTrue("help") || (len(r.path) == 0 && r.flagTrue("version"))
}

// presentation identifies Cobra-only routes: help, completion and --version.
func (r startupRoute) presentation() bool {
	return r.completion || r.helpRequested() || r.under("help") || r.under("completion")
}

// agentSkillInstall identifies "devex agent install-skill".
func (r startupRoute) agentSkillInstall() bool {
	return r.is("agent", "install-skill")
}

// agentInit identifies "devex agent init".
func (r startupRoute) agentInit() bool {
	return r.is("agent", "init")
}

// agentSkills identifies "devex agent skills" and any of its subcommands.
func (r startupRoute) agentSkills() bool {
	return r.resolved && len(r.path) >= 2 && r.path[0] == "agent" && r.path[1] == "skills"
}

// agentSandbox identifies "devex agent sandbox".
func (r startupRoute) agentSandbox() bool {
	return r.is("agent", "sandbox")
}

// agentDoctor identifies "devex agent doctor".
func (r startupRoute) agentDoctor() bool {
	return r.is("agent", "doctor")
}

// agentLogin identifies "devex agent login".
func (r startupRoute) agentLogin() bool {
	return r.is("agent", "login")
}

// configurationValidation identifies "devex config validate".
func (r startupRoute) configurationValidation() bool {
	return r.is("config", "validate")
}

// initOverwrite identifies "devex init --force" (or -f) when it will rewrite
// shipped configuration rather than validate or export the existing tree.
func (r startupRoute) initOverwrite() bool {
	return r.is("init") && r.flagTrue("force") && !r.flagTrue("validate") && !r.flagTrue("export")
}

// readOnlyMCPServe identifies "devex mcp serve" without --allow-mutations,
// which needs neither installer tools nor writable state.
func (r startupRoute) readOnlyMCPServe() bool {
	return r.is("mcp", "serve") && !r.flagTrue("allow-mutations")
}

// localPluginsOnly identifies undo and status without a template flag, which
// use installed plugins only and never contact the plugin registry.
func (r startupRoute) localPluginsOnly() bool {
	if !r.resolved || len(r.path) != 1 {
		return false
	}
	templated := false
	r.flags.Visit(func(flag *pflag.Flag) {
		templated = templated || strings.HasPrefix(flag.Name, "template")
	})
	return r.path[0] == "undo" || (r.path[0] == "status" && !templated)
}

// read identifies side-effect-free inspection routes.
func (r startupRoute) read() bool {
	if !r.resolved || len(r.path) == 0 {
		return false
	}
	if r.flagTrue("fix") {
		return false
	}
	// Any template flag given, even with a false or empty value, takes the
	// normal startup path; that errs on the side of initializing state.
	templated := false
	r.flags.Visit(func(flag *pflag.Flag) {
		templated = templated || strings.HasPrefix(flag.Name, "template")
	})
	if templated {
		return false
	}
	switch r.path[0] {
	case "platform", "inventory":
		return true
	case "mcp":
		return r.readOnlyMCPServe()
	case "list", "status":
		// Interactive list and status keep first-run bootstrap and state
		// creation; only the JSON inspection contract is side-effect free.
		return r.flagValue("format") == "json"
	case "config":
		return r.is("config", "effective") || r.is("config", "show")
	case "agent":
		return r.agentSkillInstall() || r.agentSkills() || r.agentInit() || r.agentSandbox() || r.is("agent", "diff") || r.agentDoctor() || r.agentLogin()
	}
	return false
}
