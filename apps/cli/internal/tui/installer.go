package tui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/inventory"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/performance"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// InstallerConfig holds configuration constants for the installer
type InstallerConfig struct {
	InstallationTimeout time.Duration
	InitializationDelay time.Duration

	// Error handling
	FailOnDatabaseErrors bool // Whether database errors should fail the installation
}

// DefaultInstallerConfig returns the default configuration
func DefaultInstallerConfig() InstallerConfig {
	return InstallerConfig{
		InstallationTimeout:  10 * time.Minute,
		InitializationDelay:  500 * time.Millisecond,
		FailOnDatabaseErrors: false, // By default, don't fail on DB errors
	}
}

// StreamingInstaller handles installation with real-time output and interaction
type StreamingInstaller struct {
	program             *tea.Program
	repo                types.Repository
	executor            CommandExecutor // Pluggable command executor for better testability
	repoMutex           sync.RWMutex    // Protects repository access from race conditions
	ctx                 context.Context
	cancel              context.CancelFunc
	config              InstallerConfig                  // Configuration settings
	performanceAnalyzer *performance.PerformanceAnalyzer // Performance analysis and warnings
	postInstallMutex    sync.Mutex
	postInstallWarnings []error
	restartNotices      []string
	outliveStop         []string // apps whose change can still finish after DevEx stopped
	inBatch             bool
	registered          []types.CrossPlatformApp
	batch               batchRunState         // Shared batch state across apps in one run
	precheck            *installedCheckResult // Pre-TUI plugin/installed check reused by preparePackageRun
}

// tuiErrWriter receives pre-TUI check status and plain/automated warnings; tests replace it.
var tuiErrWriter io.Writer = os.Stderr

// newInstallationProgram creates the Bubble Tea program for StartInstallation;
// tests replace it to exercise StartInstallation without a TTY.
var newInstallationProgram = func(m *Model, ctx context.Context) *tea.Program {
	return interaction.NewProgram(m, tea.WithContext(ctx))
}

var (
	// dangerousPatterns are regex patterns for potentially dangerous command constructs
	dangerousPatterns = []*regexp.Regexp{
		regexp.MustCompile(`[;&|]{1,2}\s*rm\s+-rf\s+/`),               // Dangerous rm -rf / after command separators
		regexp.MustCompile(`[;&|]{1,2}\s*sudo\s+rm\s+-rf`),            // Dangerous sudo rm -rf after command separators
		regexp.MustCompile(`[;&|]{1,2}\s*rm\s+-rf\s+/(home|var|usr)`), // Dangerous rm -rf on system directories
		regexp.MustCompile(`\|\s*(bash|sh)\s+-c\s+.*rm`),              // Pipes to shell with rm commands
		regexp.MustCompile(`\|\s*(bash|sh)\s+-c\s+.*>\s*/`),           // Pipes to shell writing to filesystem
		regexp.MustCompile(`[;&|]{1,2}\s*curl\s+.*\|\s*(sh|bash)`),    // Download and execute patterns
		regexp.MustCompile(`[;&|]{1,2}\s*wget\s+.*\|\s*(sh|bash)`),    // Download and execute patterns
		// Removed overly restrictive command substitution blocking
		// regexp.MustCompile(`\$\([^)]*\)`),                          // Command substitution - TOO RESTRICTIVE
		// regexp.MustCompile(`\$\{[^}]*\}`),                          // Variable expansion - TOO RESTRICTIVE
		// Allow safe command substitution patterns but block dangerous ones
		regexp.MustCompile(`\$\((rm|dd|mkfs|fdisk|kill|killall|shutdown|reboot)\s`), // Dangerous commands in substitution
		regexp.MustCompile(`\$\{(rm|dd|mkfs|fdisk|kill|killall|shutdown|reboot)\s`), // Dangerous commands in variable expansion
		regexp.MustCompile(`\.\./.*\.\./.*\.\./`),                                   // Multiple directory traversal attempts
		regexp.MustCompile(`\.\./`),                                                 // Directory traversal patterns
		regexp.MustCompile(`/etc/passwd`),                                           // Sensitive files
		regexp.MustCompile(`/etc/shadow`),                                           // Sensitive files
		regexp.MustCompile(`rm\s+-rf\s+/(\w+|\s|$)`),                                // Dangerous rm commands on system dirs and root
		regexp.MustCompile(`dd\s+if=/dev.*of=/`),                                    // Dangerous dd commands writing to files
		regexp.MustCompile(`:\(\)\{.*;\s*:\s*\|`),                                   // Fork bombs
		regexp.MustCompile(`>\s*/etc/(passwd|shadow|sudoers)`),                      // Writing to critical system files
		regexp.MustCompile(`>\s*/dev/(sd[a-z]|hd[a-z])\b`),                          // Writing to block devices (not /dev/null)
		regexp.MustCompile(`\|\s*(sh|bash)\s*<?`),                                   // Pipes specifically to shell interpreters (more specific)
		regexp.MustCompile("`[^`]*`"),                                               // Backtick command substitution
		regexp.MustCompile(`>\s*/dev/(sd[a-z]|hd[a-z]|tty)`),                        // Writing to specific dangerous device files
		regexp.MustCompile(`;\s*\w+.*&&.*chmod`),                                    // Multi-command with chmod
		regexp.MustCompile(`&&.*python.*-c`),                                        // Python code execution
		regexp.MustCompile(`\b(sh|bash)\s+-c\b`),                                    // Direct shell code execution
		regexp.MustCompile(`>\s*/etc/`),                                             // Writing to /etc directory
	}

	// structuralPatterns are broad shell-structure patterns that are exempted
	// when a command redirects to /dev/null (such as `foo >/dev/null 2>&1 || true`).
	// Destructive and sensitive-file checks in dangerousPatterns are never exempted.
	structuralPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\s+&\s+[^&]+`),                    // Background processes with additional commands (but not &&)
		regexp.MustCompile(`\|\s+[a-zA-Z_][a-zA-Z0-9_]*\s*$`), // Pipes to potentially malicious commands (not safe patterns)
		regexp.MustCompile(`\s+\|\|\s+\w+`),                   // OR operator with additional commands
		regexp.MustCompile(`[;&|]+\s*$`),                      // Commands ending with operators
	}
)

// CommandRejectedError reports a command refused before it started, by the
// security validator or by the installer's dangerous-pattern list. Hooks treat
// it as a policy rejection, never as an optional runtime failure.
type CommandRejectedError struct {
	Command string
	Reason  string
	Err     error
}

func (e *CommandRejectedError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("command validation failed: %v", e.Err)
	}
	return fmt.Sprintf("command %q rejected: %s; rewrite the command without that construct or move it to a shell hook", e.Command, e.Reason)
}

func (e *CommandRejectedError) Unwrap() error { return e.Err }

func checkDangerousPatterns(command, normalized string) error {
	for _, pattern := range dangerousPatterns {
		if pattern.MatchString(command) || (normalized != "" && normalized != command && pattern.MatchString(normalized)) {
			return &CommandRejectedError{Command: command, Reason: fmt.Sprintf("matches dangerous pattern %s", pattern.String())}
		}
	}
	if strings.Contains(command, ">/dev/null") || strings.Contains(command, "2>/dev/null") {
		return nil
	}
	for _, pattern := range structuralPatterns {
		if pattern.MatchString(command) || (normalized != "" && normalized != command && pattern.MatchString(normalized)) {
			return &CommandRejectedError{Command: command, Reason: fmt.Sprintf("matches dangerous pattern %s", pattern.String())}
		}
	}
	return nil
}

func missingBashError(command string, err error) error {
	reason := "shell syntax"
	if split, splitErr := types.SplitCommand(command); splitErr == nil && split.ShellReason != "" {
		reason = split.ShellReason
	}
	return fmt.Errorf("command requires bash (uses %s), but bash was not found on PATH; install bash or rewrite the command without shell syntax: %w", reason, err)
}

// parseCommand safely parses a command string into executable parts
// Returns (executable, args, needsShell) where needsShell indicates if shell execution is required
// SECURITY: This function allows shell execution for pipes/expansions but validates syntax and patterns first
func parseCommand(command string) (string, []string, bool, error) {
	// A YAML block ends with a line break. Any other space can belong to an
	// escape.
	command = strings.TrimRight(command, "\r\n")
	if strings.TrimSpace(command) == "" {
		return "", nil, false, &CommandRejectedError{Command: command, Reason: "empty command"}
	}

	split, err := types.SplitCommand(command)
	if err != nil {
		return "", nil, false, err
	}

	// SECURITY: Check against dangerous patterns using both raw text and resolved words
	if err := checkDangerousPatterns(command, split.Normalized); err != nil {
		return "", nil, false, err
	}

	if split.NeedsShell {
		// Return shell execution for commands with shell operators or expansions
		return "bash", []string{"-c", command}, true, nil
	}

	if len(split.Words) == 0 || split.Words[0] == "" {
		return "", nil, false, &CommandRejectedError{Command: command, Reason: "empty command"}
	}

	// Only allow direct execution of validated commands
	return split.Words[0], split.Words[1:], false, nil
}

// CommandExecutor defines the interface for command execution, allowing for better testing and modularity
type CommandExecutor interface {
	// ExecuteCommand executes a command with the given context and returns the command handle
	ExecuteCommand(ctx context.Context, command string) (*exec.Cmd, error)
	// ValidateCommand validates a command for security before execution
	ValidateCommand(command string) error
}

// DefaultCommandExecutor implements CommandExecutor using the standard approach
type DefaultCommandExecutor struct {
	// Additional fields can be added here for configuration
}

// NewDefaultCommandExecutor creates a new default command executor
func NewDefaultCommandExecutor() *DefaultCommandExecutor {
	return &DefaultCommandExecutor{}
}

// ExecuteCommand implements CommandExecutor.ExecuteCommand
func (ce *DefaultCommandExecutor) ExecuteCommand(ctx context.Context, command string) (*exec.Cmd, error) {
	if err := checkWindowsSudo(command); err != nil {
		return nil, err
	}
	// Validate command first
	if err := ce.ValidateCommand(command); err != nil {
		return nil, &CommandRejectedError{Command: command, Err: err}
	}

	// Parse and execute using safest method
	executable, args, needsShell, err := parseCommand(command)
	if err != nil {
		return nil, err
	}
	if !needsShell && executable == "sudo" {
		if len(args) > 0 && args[0] == "-n" {
			args = args[1:]
		}
		if len(args) == 0 {
			return nil, fmt.Errorf("sudo requires a command")
		}
		if strings.HasPrefix(args[0], "-") {
			cmd := exec.CommandContext(ctx, "sudo", append([]string{"-n"}, args...)...)
			cmd.SysProcAttr = ce.getPlatformSysProcAttr()
			return cmd, nil
		}
		cmd, err := sdk.PrepareOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Name: args[0], Args: args[1:]})
		if err != nil {
			return nil, err
		}
		cmd.SysProcAttr = ce.getPlatformSysProcAttr()
		return cmd, nil
	}
	if needsShell {
		args = []string{"-c", utils.NonInteractiveSudoShell(command)}
	}
	cmd := exec.CommandContext(ctx, executable, args...)
	if needsShell && errors.Is(cmd.Err, exec.ErrNotFound) {
		cmd.Err = missingBashError(command, cmd.Err)
	}
	cmd.SysProcAttr = ce.getPlatformSysProcAttr()

	return cmd, nil
}

// ValidateCommand implements CommandExecutor.ValidateCommand using the new security package
func (ce *DefaultCommandExecutor) ValidateCommand(command string) error {
	// Use the new security validation package with moderate security level
	validator := security.NewCommandValidator(security.SecurityLevelModerate)
	return validator.ValidateCommand(command)
}

// NewStreamingInstaller creates a new streaming installer with context cancellation
func NewStreamingInstaller(program *tea.Program, repo types.Repository, ctx context.Context, settings config.CrossPlatformSettings) *StreamingInstaller {
	instCtx, cancel := context.WithCancel(ctx)

	// Initialize performance analyzer
	analyzer, err := performance.NewPerformanceAnalyzer(settings)
	if err != nil {
		log.Warn("Failed to initialize performance analyzer", "error", err)
		// Continue without performance analysis rather than failing
		analyzer = nil
	}

	return &StreamingInstaller{
		program:             program,
		repo:                repo,
		executor:            NewDefaultCommandExecutor(), // Use default command executor
		ctx:                 instCtx,
		cancel:              cancel,
		config:              DefaultInstallerConfig(),
		performanceAnalyzer: analyzer,
	}
}

// NewStreamingInstallerWithExecutor creates a streaming installer with a custom command executor for testing
func NewStreamingInstallerWithExecutor(program *tea.Program, repo types.Repository, ctx context.Context, executor CommandExecutor, settings config.CrossPlatformSettings) *StreamingInstaller {
	instCtx, cancel := context.WithCancel(ctx)

	// Initialize performance analyzer
	analyzer, err := performance.NewPerformanceAnalyzer(settings)
	if err != nil {
		log.Warn("Failed to initialize performance analyzer", "error", err)
		analyzer = nil
	}

	return &StreamingInstaller{
		program:             program,
		repo:                repo,
		executor:            executor,
		ctx:                 instCtx,
		cancel:              cancel,
		config:              DefaultInstallerConfig(),
		performanceAnalyzer: analyzer,
	}
}

// InstallApps installs applications in independent serial lanes with streaming output and context cancellation.
// It processes each app in the provided slice, handling errors and context cancellation gracefully.
// If context cancellation occurs, the installation stops immediately and returns the cancellation error.
// Individual app failures are logged but don't stop the overall installation process, unless caused by cancellation.
//
// Parameters:
//   - ctx: Context for cancellation and timeout control
//   - apps: Slice of CrossPlatformApp configurations to install
//   - settings: Installation settings including verbosity and dry-run flags
//
// Returns:
//   - error: joined per-app failures, cancellation, or authorization errors; nil on success
func (si *StreamingInstaller) InstallApps(ctx context.Context, apps []types.CrossPlatformApp, settings config.CrossPlatformSettings) (result error) {
	run := state.CurrentApplicationRun(ctx)
	ownsRun := run == nil
	if ownsRun {
		if unchanged := UnchangedInstall(ctx, si.repo, settings, apps, nil); len(unchanged) > 0 {
			return si.reportUpdates(ctx, unchanged, nil)
		}
		var err error
		run, err = state.StartApplicationRun(ctx, apps, settings)
		if err != nil {
			return err
		}
	}
	var recordErrors error
	defer func() {
		result = errors.Join(result, recordErrors)
		if ownsRun {
			result = errors.Join(result, run.Finish(ctx, result))
		}
	}()
	// Keep plugin subprocesses off the terminal while the full-screen TUI owns it.
	if si.program != nil {
		ctx = si.withPluginLogs(ctx, "")
		if runtime.GOOS == "linux" {
			// Run plugins unattended on Linux so sudo and package managers cannot
			// prompt over the TUI. macOS uses a native elevation prompt, and
			// Windows winget without an explicit scope needs attended mode.
			ctx = sdk.WithUnattended(ctx)
		}
	}
	ctx = inventory.BeforeInstall(ctx, apps)
	ctx = state.WithInstallationAudit(ctx, "tui", struct {
		Apps     []types.CrossPlatformApp
		Settings config.CrossPlatformSettings
	}{apps, settings})
	si.batch = batchRunState{}
	si.analyzeInstallPlan(apps)
	contexts := make(map[string]context.Context)
	ctx = state.WithAuditApplications(ctx, contexts)
	finishes := make(map[string]func(error))
	outcomes := outcomeRecorder(ctx)
	var finishMutex sync.Mutex
	complete := func(name string, err error) {
		finishMutex.Lock()
		defer finishMutex.Unlock()
		if finish := finishes[name]; finish != nil {
			finish(err)
			recordErrors = errors.Join(recordErrors, run.CompleteApp(ctx, name, err))
			delete(finishes, name)
		}
	}
	for _, app := range apps {
		contexts[app.Name], finishes[app.Name] = state.BeginApplication(ctx, app.Name, "tui", app)
	}
	defer func() {
		for _, app := range apps {
			outcomes.Record(app.Name, unstartedOutcome(ctx, result), result)
			complete(app.Name, result)
		}
	}()
	prepare := func(ctx context.Context, apps []types.CrossPlatformApp) error {
		pending := apps
		if si.precheck != nil {
			pending = slices.DeleteFunc(slices.Clone(apps), func(app types.CrossPlatformApp) bool {
				return si.precheck.installed[app.Name] && !si.installUnfinished(app)
			})
		}
		allowed, err := policyBatchable(ctx, pending, settings.HomeDir)
		if err != nil {
			return err
		}
		return si.preparePackageRun(ctx, apps, allowed, settings.HomeDir)
	}
	si.postInstallMutex.Lock()
	si.inBatch = true
	si.registered = nil
	si.postInstallMutex.Unlock()
	defer si.finishStartupCleanup(ctx, settings)
	skipped := map[string]bool{}
	lanesErr := runInstallLanes(ctx, apps, prepare, si.handsOverTerminal, func(ctx context.Context, i int, app types.CrossPlatformApp) error {
		if si.batch.has(si.batch.preinstalled, app.Name) {
			finishMutex.Lock()
			skipped[app.Name] = true
			finishMutex.Unlock()
			return nil
		}
		if batchErr := si.batch.errorFor(app.Name); batchErr != nil {
			outcomes.Record(app.Name, installOutcome(ctx, batchErr), batchErr)
			complete(app.Name, batchErr)
			si.sendLog("ERROR", fmt.Sprintf("Failed to install %s: %v", app.Name, batchErr))
			if si.program != nil {
				si.program.Send(AppCompleteMsg{AppName: app.Name, Error: batchErr})
			}
			return batchErr
		}
		// An app the organization policy denies needs no sudo; InstallApp
		// reports the denial.
		if allowed, policyErr := policyBatchable(ctx, []types.CrossPlatformApp{app}, settings.HomeDir); policyErr == nil {
			if err := AuthorizeInstallation(ctx, allowed, false); err != nil {
				return err
			}
		}
		// Check for context cancellation before each app
		select {
		case <-ctx.Done():
			si.sendLog("INFO", "Installation cancelled before starting next app")
			return ctx.Err()
		default:
		}

		// Send app started message to update TUI display
		if si.program != nil {
			si.program.Send(AppStartedMsg{
				AppName:  app.Name,
				AppIndex: i,
			})
		}

		if si.program != nil {
			ctx = si.withPluginLogs(ctx, app.Name)
		}
		installErr := si.InstallApp(state.WithAuditApplication(ctx, app.Name), app, settings)
		outcome := installOutcome(ctx, installErr)
		if installErr == nil {
			outcome = InstalledOutcome(app)
			if outcome == OutcomeRestartNeeded {
				si.sendLog("INFO", RestartMessage(app.Name))
			} else if app.SelectedOption().IsVisualStudio() {
				si.sendLog("INFO", installedMessage(app.Name))
			}
		}
		outcomes.Record(app.Name, outcome, installErr)
		complete(app.Name, installErr)
		if err := installErr; err != nil {
			message := fmt.Sprintf("Failed to install %s: %v", app.Name, err)
			if special := ChangeFailure(err); special != OutcomeFailed {
				message = special.FailureMessage(app.Name, err)
			}
			si.sendLog("ERROR", message)
			if si.program != nil {
				si.program.Send(AppCompleteMsg{
					AppName: app.Name,
					Error:   err,
				})
			}
			return fmt.Errorf("%s: %w", app.Name, err)
		}

		if si.program != nil {
			si.program.Send(AppCompleteMsg{
				AppName: app.Name,
				Restart: outcome == OutcomeRestartNeeded,
			})
		}
		return nil
	})
	updates := UpdateInstalled(ctx, si.repo, settings, InstalledSubset(apps, skipped), nil)
	return si.installationResult(lanesErr, si.reportUpdates(ctx, updates, complete))
}

func (si *StreamingInstaller) reportUpdates(ctx context.Context, updates []InstalledUpdate, complete func(string, error)) error {
	var failures []error
	for _, u := range updates {
		if complete != nil {
			complete(u.Name, u.Err)
		}
		outcomeRecorder(ctx).Record(u.Name, u.Outcome(), u.Err)
		for _, line := range u.Lines {
			si.sendLog("INFO", line)
		}
		if u.Err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", u.Name, u.Err))
			si.sendLog("ERROR", u.Status())
		} else {
			si.sendLog("INFO", u.Status())
		}
		if si.program != nil {
			si.program.Send(AppCompleteMsg{AppName: u.Name, Restart: u.Restart, Skipped: !u.Updated, Updated: u.Updated, Error: u.Err})
		}
	}
	return errors.Join(failures...)
}

// Surface optional hook failures in the completion summary without marking the
// successfully installed package as failed or preventing its registration.
func (si *StreamingInstaller) installationResult(failures ...error) error {
	si.postInstallMutex.Lock()
	defer si.postInstallMutex.Unlock()
	failures = append(failures, si.postInstallWarnings...)
	si.postInstallWarnings = nil
	return errors.Join(failures...)
}

// analyzeInstallPlan computes app-specific warnings once before execution.
func (si *StreamingInstaller) analyzeInstallPlan(apps []types.CrossPlatformApp) {
	for _, app := range apps {
		// Perform performance analysis and show warnings
		if si.performanceAnalyzer != nil {
			si.sendLog("INFO", fmt.Sprintf("Analyzing performance characteristics for %s...", app.Name))
			warnings := si.performanceAnalyzer.AnalyzePreInstall(app.Name, app)

			// Display warnings to user
			for _, warning := range warnings {
				formattedWarning := performance.FormatWarning(warning)

				// Send warning with appropriate level
				switch warning.Level {
				case performance.WarningLevelCritical:
					si.sendLog("CRITICAL", formattedWarning)
				case performance.WarningLevelWarning:
					si.sendLog("WARN", formattedWarning)
				case performance.WarningLevelCaution:
					si.sendLog("CAUTION", formattedWarning)
				case performance.WarningLevelInfo:
					si.sendLog("INFO", formattedWarning)
				}

				// Note: Removed synchronous sleep to prevent TUI thread blocking
				// Critical warnings are highlighted through styling instead
			}

			if len(warnings) > 0 {
				si.sendLog("INFO", fmt.Sprintf("Performance analysis complete. Found %d warning(s) for %s", len(warnings), app.Name))
			} else {
				si.sendLog("INFO", fmt.Sprintf("Performance analysis complete. No issues detected for %s", app.Name))
			}
		}
	}
}

// InstallApp installs a single application with streaming output and comprehensive error handling.
// It executes the complete installation lifecycle: validation, pre-install commands, main installation,
// post-install commands, and database registration. All command execution is validated for security.
//
// The installation process includes:
//   - Performance analysis and warnings (if enabled)
//   - Platform-specific configuration resolution
//   - App validation using the app's Validate() method
//   - Pre-install command execution (if configured)
//   - Main installation command execution via the configured install method
//   - Post-install command execution (if configured)
//   - Database registration of the successfully installed app
//   - Post-installation performance tracking
//
// Parameters:
//   - app: CrossPlatformApp configuration containing installation instructions
//   - settings: Installation settings including verbosity flags
//
// Returns:
//   - error: nil on success, or detailed error indicating which phase failed
func (si *StreamingInstaller) InstallApp(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings) (result error) {
	ctx, finishAudit := state.BeginApplication(ctx, app.Name, "tui", app)
	defer func() { finishAudit(result) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	si.sendLog("INFO", fmt.Sprintf("Starting installation of %s", app.Name))

	orgPolicy, err := security.LoadOrgPolicy(settings.HomeDir)
	if err != nil {
		return err
	}
	if err := orgPolicy.CheckApp(ctx, app); err != nil {
		return err
	}
	if err := orgPolicy.CheckApproval(ctx); err != nil {
		return err
	}
	if orgPolicy != nil {
		si.sendLog("INFO", fmt.Sprintf("Applying organization policy %s %s (%s)", orgPolicy.DisplayName(), orgPolicy.Version, orgPolicy.Source))
	}

	startTime := time.Now()

	// Get platform-specific configuration
	opt := app.SelectedOption()
	if opt.Provider == "" {
		return fmt.Errorf("no configuration available for current platform")
	}
	// Fail before any hook runs, so a rejected method leaves nothing behind.
	if err := unsupportedInstallMethod(opt.Provider); err != nil {
		si.recordFailedInstallation(app.Name, startTime, err)
		return err
	}

	if err := types.CheckInstallCommandSyntax(opt.Provider, opt.InstallCommand()); err != nil {
		err = fmt.Errorf("install command of %s: %w", app.Name, err)
		si.recordFailedInstallation(app.Name, startTime, err)
		return err
	}

	if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { si.sendLog("INFO", message) }); err != nil {
		return err
	}

	if err := homebrew.CheckInstall(app.Name); err != nil {
		return err
	}

	// Validate app
	if err := app.Validate(); err != nil {
		return fmt.Errorf("app validation failed: %w", err)
	}

	// Ensure the provider plugin is installed and usable before theme prompts,
	// lifecycle markers, or pre-install hooks run. Docker container installs in
	// the TUI invoke the docker CLI directly rather than a plugin.
	if opt.Provider != "docker" && !si.batch.has(si.batch.batchInstalled, app.Name) {
		if err := installers.PrepareAppPlugin(ctx, app.ToLegacyAppConfig()); err != nil {
			si.recordFailedInstallation(app.Name, startTime, err)
			return err
		}
	}

	// Handle theme selection if app has themes
	if len(opt.Themes) > 0 {
		si.sendLog("INFO", fmt.Sprintf("App %s has %d themes available, prompting user for selection", app.Name, len(opt.Themes)))
		if err := state.AuditStep(ctx, "theme-selection", true, func() error { return si.handleThemeSelection(ctx, app.Name, opt.Themes) }); err != nil {
			return fmt.Errorf("theme selection failed: %w", err)
		}
	}

	// Resolve the same configured hook policy used by noninteractive installs.
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return err
	}
	policy := utils.InstallHookPolicy{Validator: validator, AppName: app.Name}

	// Until registration finishes, a rerun must not skip this app as installed.
	si.recordLifecycle(app.Name, app.SelectedChannel(), false)

	// Handle pre-install commands
	if err := state.AuditStep(ctx, "pre-install", len(opt.Hooks.PreInstall) > 0, func() error { return si.executeCommands(ctx, opt.Hooks.PreInstall, policy) }); err != nil {
		si.recordFailedInstallation(app.Name, startTime, err)
		return fmt.Errorf("pre-install failed: %w", err)
	}

	// Check and install platform dependencies before main installation
	if err := si.checkAndInstallDependencies(ctx, opt); err != nil {
		si.recordFailedInstallation(app.Name, startTime, err)
		return fmt.Errorf("dependency checking failed: %w", err)
	}

	// Execute main installation command
	si.sendLog("INFO", fmt.Sprintf("Installing %s using %s...", app.Name, opt.Provider))
	if err := state.AuditStep(ctx, "install", true, func() error { return si.executeInstallCommand(ctx, app, &opt) }); err != nil {
		si.recordFailedInstallation(app.Name, startTime, err)
		return fmt.Errorf("installation failed: %w", err)
	}

	// Shared lifecycle stage: package install -> config_files -> post-install hooks.
	// Config-file problems are warnings: recorded as a failed audit step and in the
	// completion summary, without failing the install, unless the app is nothing else.
	configures := opt.Provider == types.InstallMethodConfig
	err = state.AuditStep(ctx, "config-files", len(opt.ConfigFiles) > 0, func() error {
		result := configfiles.Apply(ctx, app.Name, opt.ConfigFiles, false, func(message string) {
			level := "INFO"
			if strings.HasPrefix(message, "Warning:") {
				level = "WARN"
			}
			si.sendLog(level, message)
		})
		if !configures {
			si.postInstallMutex.Lock()
			for _, warning := range result.Warnings {
				si.postInstallWarnings = append(si.postInstallWarnings, errors.New(warning))
			}
			si.postInstallMutex.Unlock()
		}
		if len(result.Warnings) > 0 {
			return errors.New(strings.Join(result.Warnings, "; "))
		}
		return nil
	})

	if err != nil && configures {
		si.recordFailedInstallation(app.Name, startTime, err)
		return fmt.Errorf("apply configuration files: %w", err)
	}

	// Optional hooks retain their failed audit result even when registration continues.
	// The lifecycle stays incomplete so the next run retries the hook.
	// For hook-driven curlpipe and config apps, post_install IS the installation step, so failure fails the install.
	hooksComplete := true
	if err := state.AuditStep(ctx, "post-install", len(opt.Hooks.PostInstall) > 0, func() error { return si.executeCommands(ctx, opt.Hooks.PostInstall, policy) }); err != nil {
		if utils.IsHookRejection(err) || configures || opt.IsHookDrivenCurlpipe() {
			si.recordFailedInstallation(app.Name, startTime, err)
			return fmt.Errorf("post-install failed: %w", err)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		hooksComplete = false
		si.sendLog("WARN", fmt.Sprintf("Optional post-install step for %s failed: %v", app.Name, err))
		si.postInstallMutex.Lock()
		si.postInstallWarnings = append(si.postInstallWarnings, fmt.Errorf("%s: post-install step failed: %w", app.Name, err))
		si.postInstallMutex.Unlock()
	}

	// Apply selected theme if user made a choice and themes are available
	if len(opt.Themes) > 0 {
		if err := si.applySelectedTheme(ctx, app.Name, opt.Themes); err != nil {
			si.sendLog("WARN", fmt.Sprintf("Failed to apply theme for %s: %v", app.Name, err))
			// Don't fail installation if theme application fails
		}
	}

	// Save to repository with configurable error handling
	err = state.AuditStep(ctx, "registration", true, func() error {
		si.repoMutex.Lock()
		defer si.repoMutex.Unlock()
		// Register the app, its installed definition and its receipt the same
		// way plain and automated installs do; a receipt failure only warns.
		if err := inventory.ApplicationList(settings).Register(ctx, si.repo, app, func(recErr error) {
			si.sendLog("WARN", fmt.Sprintf("Could not record the installed version of %s: %v", app.Name, recErr))
		}); err != nil {
			return err
		}
		return recordChannelLifecycle(si.repo, app.Name, app.SelectedChannel(), hooksComplete)
	})
	if err != nil {
		// Enhanced error context with specific details
		errorContext := fmt.Sprintf("Failed to save app '%s' to database (method: %s, installer: %s): %v",
			app.Name, opt.Provider, si.getInstallerType(), err)
		si.sendLog("ERROR", errorContext)

		if si.config.FailOnDatabaseErrors {
			// Fail the installation if configured to do so with enhanced context
			return fmt.Errorf("database operation failed for app '%s' using %s installer: %w",
				app.Name, si.getInstallerType(), err)
		}

		// Log prominently but don't fail the installation with specific guidance
		si.sendLog("WARN", fmt.Sprintf("Installation of %s succeeded but app tracking may be inconsistent", app.Name))
		si.sendLog("WARN", "Consider fixing database connectivity for proper app tracking")
		si.sendLog("WARN", "This may affect 'devex uninstall' and installation status queries")
	} else {
		si.sendLog("INFO", fmt.Sprintf("App %s (via %s) registered in database successfully",
			app.Name, si.getInstallerType()))
		if hooksComplete {
			si.noteRegistered(ctx, app, settings)
		}
	}

	// Record post-installation performance metrics
	if si.performanceAnalyzer != nil {
		// Estimate download size (we don't have exact size without more complex tracking)
		estimatedSize := int64(50 * 1024 * 1024) // Default 50MB, could be improved with actual tracking

		// Record metrics with success status
		if err := si.performanceAnalyzer.AnalyzePostInstall(app.Name, startTime, true, estimatedSize); err != nil {
			si.sendLog("WARN", fmt.Sprintf("Failed to record performance metrics for %s: %v", app.Name, err))
			// Don't fail installation if metrics recording fails
		} else {
			installTime := time.Since(startTime)
			si.sendLog("INFO", fmt.Sprintf("Performance metrics recorded for %s (install time: %v)", app.Name, installTime))
		}
	}

	if !app.SelectedOption().IsVisualStudio() {
		si.sendLog("INFO", installedMessage(app.Name))
	}
	return nil
}

// recordLifecycle stores the lifecycle marker; a failed write only warns.
func (si *StreamingInstaller) recordLifecycle(name, channel string, complete bool) {
	si.repoMutex.Lock()
	err := recordChannelLifecycle(si.repo, name, channel, complete)
	si.repoMutex.Unlock()
	if err != nil {
		si.sendLog("WARN", fmt.Sprintf("Could not record install state for %s: %v", name, err))
	}
}

// recordFailedInstallation records performance metrics for failed installations
func (si *StreamingInstaller) recordFailedInstallation(appName string, startTime time.Time, err error) {
	if si.performanceAnalyzer != nil {
		// Record failed installation metrics
		if recordErr := si.performanceAnalyzer.AnalyzePostInstall(appName, startTime, false, 0); recordErr != nil {
			si.sendLog("WARN", fmt.Sprintf("Failed to record failure metrics for %s: %v", appName, recordErr))
		}
	}
}

// executeInstallCommand executes the main installation command
func (si *StreamingInstaller) executeInstallCommand(ctx context.Context, app types.CrossPlatformApp, opt *types.InstallOption) error {
	if si.batch.has(si.batch.batchInstalled, app.Name) {
		return nil
	}
	if batchErr := si.batch.errorFor(app.Name); batchErr != nil {
		return batchErr
	}
	return si.withInstallTerminal(ctx, opt.Provider, func(ctx context.Context) error {
		return si.runInstallCommand(ctx, app, opt)
	})
}

func (si *StreamingInstaller) runInstallCommand(ctx context.Context, app types.CrossPlatformApp, opt *types.InstallOption) error {
	// Hook-driven curlpipe definitions install through their own hooks.
	if opt.IsHookDrivenCurlpipe() {
		si.sendLog("INFO", fmt.Sprintf("Installing %s via install hooks", app.Name))
		return nil
	}
	// Download providers (curlpipe, deb, appimage) and every other structured
	// provider install through their plugin, which owns the download,
	// verification and installed-binary check.
	structuredProvider := installers.UsesStructuredProviderItem(ctx, opt.Provider, opt.Config)
	if structuredProvider || opt.Provider == "winget" {
		timeout := si.config.InstallationTimeout
		switch {
		case opt.IsVisualStudio():
			timeout = max(timeout, 2*time.Hour)
		case opt.Provider == types.InstallMethodVendor:
			// The download counts too, and Docker Desktop's is over 500 MB.
			timeout = max(timeout, time.Hour)
		}
		if timeout <= 0 {
			timeout = DefaultInstallerConfig().InstallationTimeout
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if structuredProvider {
			req, err := installers.BuildProviderRequest(sdk.CommandInstall, []types.CrossPlatformApp{app})
			if err != nil {
				return err
			}
			req.Options.Scope = opt.Scope
			if settings := installers.ListRefreshSettings(opt.Provider, len(opt.Hooks.PreInstall) > 0, si.batch.has(si.batch.refreshedProviders, opt.Provider)); len(settings) > 0 {
				settingsRaw, marshalErr := marshalRequestSettings(settings)
				if marshalErr != nil {
					return marshalErr
				}
				req.Settings = settingsRaw
			}
			_, err = runProviderRequest(ctx, opt.Provider, req)
			return err
		}
		// winget has no shell form here: the plugin resolves the package
		// ID and --scope, as on the plain install path.
		return installPackagesWithPlugin(installers.WithItemScope(ctx, opt.Scope), opt.Provider, "", opt.Packages(), opt.Flags())
	}
	if opt.Provider == types.InstallMethodPlugin {
		command := opt.InstallCommand()
		si.sendLog("INFO", fmt.Sprintf("Installing %s by running %s", app.Name, installers.RedactPluginCommand(ctx, command)))
		timeout := si.config.InstallationTimeout
		if timeout <= 0 {
			timeout = DefaultInstallerConfig().InstallationTimeout
		}
		pluginCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		return runPluginCommand(pluginCtx, command)
	}
	switch opt.Provider {
	case "curlpipe", "deb", "appimage":
		return fmt.Errorf("%s option for %s has no url", opt.Provider, app.Name)
	case "docker":
		return si.executeDockerInstall(ctx, app, opt)
	case types.InstallMethodConfig:
		return nil // its hooks and config_files do everything
	case "script":
		return si.executeCommandStream(ctx, opt.InstallCommand())
	default:
		if err := unsupportedInstallMethod(opt.Provider); err != nil {
			return err
		}
		// Any other provider a plugin manifest declares installs through
		// that plugin, under the install deadline, as on the plain install
		// path; only script runs a shell command.
		timeout := si.config.InstallationTimeout
		if timeout <= 0 {
			timeout = DefaultInstallerConfig().InstallationTimeout
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		command := ""
		packages := opt.Packages()
		if len(packages) == 0 {
			command = opt.InstallCommand()
		}
		return installPackagesWithPlugin(installers.WithItemScope(ctx, opt.Scope), opt.Provider, command, packages, opt.Flags())
	}
}

// unsupportedInstallMethod rejects a method no plugin manifest provides,
// or one whose catalog policy is unknown,
// (scoop, chocolatey), so its package name is never run as a shell command;
// the plain install path rejects it the same way.
func unsupportedInstallMethod(method string) error {
	if config.ClassifyInstallMethod(method) == config.MethodUnknown {
		return providers.Unknown(method)
	}
	// Hooks, dependencies and the install command all read the provider's
	// catalog policy, so an unknown one is refused before any of them run.
	if !providers.Policy(method).Known {
		return providers.MissingPolicyError(method)
	}
	return nil
}

// runPluginCommand runs a plugin install method step; tests replace it.
var runPluginCommand = installers.RunPluginCommand

// SetRunPluginCommandForTesting replaces runPluginCommand for tests in other
// packages and returns a restore function.
func SetRunPluginCommandForTesting(fn func(context.Context, string) error) func() {
	prev := runPluginCommand
	runPluginCommand = fn
	return func() { runPluginCommand = prev }
}

// installPackagesWithPlugin sends a package request to the method's
// package-manager plugin. Specs replace it to observe the request.
var installPackagesWithPlugin = func(ctx context.Context, method, command string, packages, options []string) error {
	plugin, ok := installers.GetInstaller(ctx, method).(*installers.PluginBasedInstaller)
	if !ok {
		return fmt.Errorf("required plugin package-manager-%s is unavailable", method)
	}
	return plugin.InstallPackages(ctx, command, packages, options)
}

// executeCommands executes a list of install commands with context cancellation support
func (si *StreamingInstaller) executeCommands(ctx context.Context, commands []types.InstallCommand, policies ...utils.InstallHookPolicy) error {
	var policy utils.InstallHookPolicy
	if len(policies) > 0 {
		policy = policies[0]
	}
	timeout := si.config.InstallationTimeout
	if timeout <= 0 {
		timeout = DefaultInstallerConfig().InstallationTimeout
	}
	return utils.RunInstallHooks(ctx, commands, utils.InstallHookRunOptions{
		Policy:       policy,
		ShellTimeout: timeout,
		OnCancel: func() {
			si.sendLog("INFO", "Command execution cancelled")
		},
		OnShell: func(script string) {
			si.sendLog("INFO", fmt.Sprintf("Executing shell: %s", script))
		},
		OnShellOutput: func(output string) {
			si.sendLog("INFO", output)
		},
		OnShellError: func(err error, _ string) error {
			return fmt.Errorf("install hook failed: %w", err)
		},
		OnCopy: func(source, destination string) {
			si.sendLog("INFO", fmt.Sprintf("Copying %s to %s", source, destination))
		},
		OnUnit: func(line string) { si.sendLog("INFO", line) },
		OnSleep: func(seconds int) {
			si.sendLog("INFO", fmt.Sprintf("Sleeping for %d seconds", seconds))
		},
	})
}

// executeCommandStream executes a command with streaming output
func (si *StreamingInstaller) executeCommandStream(ctx context.Context, command string) error {
	timeoutCtx, cancel := context.WithTimeout(ctx, si.config.InstallationTimeout)
	defer cancel()

	// Validate and parse command safely
	if strings.TrimSpace(command) == "" {
		return fmt.Errorf("empty command")
	}

	if err := checkWindowsSudo(command); err != nil {
		return err
	}

	// Execute command using the pluggable executor interface
	cmd, err := si.executor.ExecuteCommand(timeoutCtx, command)
	if err != nil {
		return err
	}

	// Hand os/exec writers instead of StdoutPipe/StderrPipe: Wait closes those
	// pipes as soon as the process exits, so reading them concurrently with
	// Wait drops a short-lived command's output. With writers, Wait normally
	// returns only after every byte has been copied to the readers below.
	stdoutWriter, stderrWriter, finishStreams := si.openLogStreams(nil)
	defer finishStreams()
	cmd.Stdout = stdoutWriter
	cmd.Stderr = stderrWriter

	// Cancel the whole process group, including shell pipeline children.
	configureCommandCancellation(cmd)
	// Bound post-exit copying when a descendant holds output descriptors open.
	// Expiry can also cut off a slow consumer; it does not establish the cause.
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = time.Second
	}

	// Start command
	if err := cmd.Start(); err != nil {
		return err
	}

	// Wait for command completion and bounded output copying.
	cmdErr := cmd.Wait()
	captureCutOff := errors.Is(cmdErr, exec.ErrWaitDelay)
	if captureCutOff && cmd.ProcessState != nil && cmd.ProcessState.Success() {
		// Preserve the direct command's success, but report the possible loss below.
		cmdErr = nil
	}

	// Signal EOF to the readers and wait for them to log the remaining lines.
	finishStreams()
	if captureCutOff {
		si.sendLog("WARN", fmt.Sprintf("Command output capture ended before copying completed; output may be incomplete (WaitDelay=%s)", cmd.WaitDelay))
	}

	if timeoutCtx.Err() != nil {
		return timeoutCtx.Err()
	}
	if runtime.GOOS != "windows" && cmdErr != nil && types.CommandInvokesSudo(command) {
		if err := authorizeSudo(ctx, false); err != nil {
			return err
		}
	}
	return cmdErr
}

// withPluginLogs sends the output of plugins that work for app to the installer
// log. It keeps app for printRestartNotices when DevEx stops waiting for a
// change that can go on without it.
func (si *StreamingInstaller) withPluginLogs(ctx context.Context, app string) context.Context {
	return installers.WithPluginStreams(ctx, func() (sdk.OperationIO, func()) {
		var outlives atomic.Bool
		stdout, stderr, finish := si.openLogStreams(&outlives)
		return sdk.OperationIO{Stdin: nil, Stdout: stdout, Stderr: stderr}, func() {
			finish()
			if outlives.Load() && ctx.Err() != nil {
				si.postInstallMutex.Lock()
				si.outliveStop = append(si.outliveStop, app)
				si.postInstallMutex.Unlock()
			}
		}
	})
}

// openLogStreams returns writers that forward stdout and stderr lines to the
// installer log, and a finish function that closes both writers and waits for
// the readers to flush. It sets outlives when the command says that stopping
// DevEx doesn't stop it.
func (si *StreamingInstaller) openLogStreams(outlives *atomic.Bool) (stdout, stderr io.Writer, finish func()) {
	stdoutReader, stdoutWriter := io.Pipe()
	stderrReader, stderrWriter := io.Pipe()

	var wg sync.WaitGroup
	stream := func(reader *io.PipeReader, source string) {
		defer wg.Done()
		si.streamOutput(reader, source, outlives)
		// Drain anything streamOutput left unread so the writer never blocks.
		_, _ = io.Copy(io.Discard, reader)
	}

	wg.Add(2)
	go stream(stdoutReader, "STDOUT")
	go stream(stderrReader, "STDERR")

	var once sync.Once
	finish = func() {
		once.Do(func() {
			_ = stdoutWriter.Close()
			_ = stderrWriter.Close()
			wg.Wait()
		})
	}
	return stdoutWriter, stderrWriter, finish
}

// streamOutput streams command output to the TUI with proper error handling
// It handles carriage returns and progress indicators from package managers like apt
func (si *StreamingInstaller) streamOutput(reader io.Reader, source string, outlives *atomic.Bool) {
	// Use a custom scanner that handles both \n and \r as delimiters
	scanner := bufio.NewScanner(reader)

	// Custom split function that handles both newlines and carriage returns
	scanner.Split(func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		if atEOF && len(data) == 0 {
			return 0, nil, nil
		}

		// Look for \n or \r
		for i := 0; i < len(data); i++ {
			if data[i] == '\n' {
				// Found newline, return the line including the newline
				return i + 1, data[:i], nil
			}
			if data[i] == '\r' {
				// Found carriage return
				if i+1 < len(data) && data[i+1] == '\n' {
					// \r\n sequence (Windows style)
					return i + 2, data[:i], nil
				}
				// Just \r (progress update style)
				return i + 1, data[:i], nil
			}
		}

		// At EOF return what we have. Also cut a very long line, because the
		// scanner stops for good at a line over its 64 KiB limit.
		if atEOF || len(data) >= 32*1024 {
			return len(data), data, nil
		}

		// Request more data
		return 0, nil, nil
	})

	var currentLine string // Track the current line being updated

	for scanner.Scan() {
		line := scanner.Text()

		// Clean up ANSI escape sequences and control characters
		line = cleanTerminalOutput(line)
		if source == "STDERR" && strings.HasPrefix(line, "Notice: Restart Windows ") {
			si.postInstallMutex.Lock()
			si.restartNotices = append(si.restartNotices, line)
			si.postInstallMutex.Unlock()
		}

		if outlives != nil && source == "STDERR" && outlivesStop.MatchString(line) {
			outlives.Store(true)
		}

		// Skip empty lines and apt database reading progress
		if strings.TrimSpace(line) == "" {
			continue
		}

		// Filter out apt progress messages that cause display issues
		if strings.Contains(line, "Reading database") ||
			strings.Contains(line, "Scanning processes") ||
			strings.Contains(line, "Scanning candidates") ||
			strings.Contains(line, "Scanning linux images") ||
			strings.Contains(line, "Readin database") { // Handle partial lines from carriage returns
			// These are progress indicators that update in place
			// We'll show them once when complete
			if !strings.Contains(line, "done") && !strings.Contains(line, "100%") {
				// Store but don't display intermediate progress
				currentLine = line
				continue
			}
			currentLine = ""
		}

		// Send the last progress line, then the line that followed it
		if currentLine != "" {
			si.sendLog(source, currentLine)
			currentLine = ""
		}
		si.sendLog(source, line)
	}

	// Send any remaining line
	if currentLine != "" {
		si.sendLog(source, currentLine)
	}

	// Check for scanner errors (but ignore closed pipe errors)
	if err := scanner.Err(); err != nil && !strings.Contains(err.Error(), "file already closed") {
		si.sendLog("ERROR", fmt.Sprintf("Scanner error in %s: %v", source, err))
	}
}

// cleanTerminalOutput removes ANSI escape sequences and control characters
func cleanTerminalOutput(s string) string {
	// Remove ANSI escape sequences (including all variants)
	ansiRegex := regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)
	s = ansiRegex.ReplaceAllString(s, "")

	// Remove cursor positioning sequences
	cursorRegex := regexp.MustCompile(`\x1b\[[0-9]*[ABCD]`)
	s = cursorRegex.ReplaceAllString(s, "")

	// Remove additional control sequences
	ctrlRegex := regexp.MustCompile(`\x1b[()][0-9A-Z]`)
	s = ctrlRegex.ReplaceAllString(s, "")

	// Remove carriage returns that aren't followed by newlines
	s = strings.ReplaceAll(s, "\r", "")

	// Remove other control characters except tabs and newlines
	var result strings.Builder
	for _, r := range s {
		if r == '\t' || r == '\n' || (r >= 32 && r < 127) || r > 127 {
			result.WriteRune(r)
		}
	}

	return strings.TrimSpace(result.String())
}

// sendLog sends a log message to both the TUI and persistent log file
func (si *StreamingInstaller) sendLog(level, message string) {
	// ALWAYS write to persistent log file first (for debugging support)
	switch strings.ToUpper(level) {
	case "ERROR":
		log.Error(message, nil, "source", "tui_installer")
	case "WARN", "WARNING":
		log.Warn(message, "source", "tui_installer")
	case "DEBUG":
		log.Debug(message, "source", "tui_installer")
	case "STDOUT", "STDERR":
		// Native tools write progress and notices to stderr; a failed command
		// is reported separately at error level, so stream lines are info.
		log.Info(message, "source", "tui_installer", "stream", strings.ToLower(level))
	case "INFO":
		log.Info(message, "source", "tui_installer")
	default:
		log.Info(fmt.Sprintf("[%s] %s", level, message), "source", "tui_installer")
	}

	// Skip TUI sending when program is nil (during testing)
	if si.program == nil {
		return
	}

	// Add panic protection for program.Send calls
	defer func() {
		if r := recover(); r != nil {
			// TUI program may have exited, log to stderr and file
			errorMsg := fmt.Sprintf("TUI unavailable, message: %s", message)
			log.Error(errorMsg, nil, "source", "tui_panic")
			fmt.Fprintf(os.Stderr, "[%s] %s: %s (TUI unavailable)\n",
				time.Now().Format("15:04:05"), level, message)
		}
	}()

	// Check if context is cancelled before sending to TUI
	select {
	case <-si.ctx.Done():
		// Context cancelled, don't send to TUI but log was already written
		return
	default:
		si.program.Send(LogMsg{
			Message:   message,
			Timestamp: time.Now(),
			Level:     level,
		})
	}
}

// StartInstallation starts the installation process in the TUI with context cancellation and user interaction.
// This is the main entry point for TUI-based installations, providing a split-pane interface with
// real-time progress tracking (left pane) and streaming command output (right pane).
//
// The function:
//   - Creates a Bubble Tea TUI with split-pane layout
//   - Initializes a StreamingInstaller with context cancellation support
//   - Starts installation in background goroutine with proper cleanup
//   - Handles user interactions including password prompts
//   - Provides real-time progress updates and log streaming
//
// Parameters:
//   - apps: Slice of CrossPlatformApp configurations to install
//   - repo: Repository interface for app state persistence
//   - settings: Installation settings including verbosity and dry-run options
//
// Returns:
//   - error: nil on successful TUI completion, or error from TUI framework or installation
func StartInstallation(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings) error {
	return StartInstallationWithPreparation(ctx, apps, repo, settings, tuiErrWriter, nil, nil)
}

// StartInstallationWithPreparation lets install switch channels only for apps
// that can run here. Setup refuses switches and needs no preparation.
func StartInstallationWithPreparation(ctx context.Context, apps []types.CrossPlatformApp, repo types.Repository, settings config.CrossPlatformSettings, report io.Writer, initialize func() error, prepare func([]types.CrossPlatformApp) error) (result error) {
	ctx, release := keepawake.NewRun(ctx)
	defer release()
	if unchanged := UnchangedInstall(ctx, repo, settings, apps, nil); len(unchanged) > 0 {
		for _, u := range unchanged {
			if report != nil && (prepare != nil || outcomeRecorder(ctx) == nil) {
				for _, line := range u.Lines {
					fmt.Fprintln(report, line)
				}
				fmt.Fprintln(report, u.Status())
			}
			outcomeRecorder(ctx).Record(u.Name, u.Outcome(), nil)
		}
		var plan TerminalPlan
		plan.TrackDocker(ctx, apps)
		return plan.Report(report, nil)
	}
	if initialize != nil {
		if err := initialize(); err != nil {
			return err
		}
	}
	run, err := state.StartApplicationRun(ctx, apps, settings)
	if err != nil {
		return err
	}
	runCtx := ctx
	ctx = state.WithApplicationRun(ctx, run)
	defer func() { result = JoinRecordError(result, run.Finish(runCtx, result)) }()
	plan := PlanTerminalInstalls(ctx, apps, repo, nil, false)
	// Setup records the outcomes and displays the returned errors at completion.
	printRefusals := prepare != nil || outcomeRecorder(ctx) == nil
	defer func() { result = plan.report(report, result, printRefusals) }()
	if plan.desktopOutcomes != nil {
		ctx = WithOutcomeRecorder(ctx, plan.desktopOutcomes)
	}
	if prepare != nil && len(plan.Ready) > 0 {
		if err := prepare(plan.Ready); err != nil {
			var failures PreparationErrors
			if !errors.As(err, &failures) {
				return err
			}
			plan.Ready = failures.Ready(plan.Ready)
			plan.Refused = append(plan.Refused, failures...)
		}
	}
	for _, name := range plan.Administrator {
		outcomeRecorder(ctx).Record(name, OutcomeAdministratorRequired, installers.ErrAdministratorRights)
	}
	for _, failure := range plan.Refused {
		outcomeRecorder(ctx).Record(failure.Name, failure.Outcome, failure.Err)
		if err := run.CompleteApp(ctx, failure.Name, failure.Err); err != nil {
			return err
		}
	}
	present := make(map[string]bool, len(plan.Present))
	for _, name := range plan.Present {
		present[name] = true
	}
	ready := plan.Ready
	apps = slices.Concat(ready, InstalledSubset(apps, present))
	if len(apps) == 0 {
		return ctx.Err()
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			result = errors.Join(result, fmt.Errorf("streaming installer panic: %v", recovered))
			log.Error("Streaming installer failed", result)
		}
	}()
	ctx = state.WithInstallationAudit(ctx, "tui", struct {
		Apps     []types.CrossPlatformApp
		Settings config.CrossPlatformSettings
	}{apps, settings})
	recordUnstarted := func(err error) {
		for _, app := range apps {
			outcomeRecorder(ctx).Record(app.Name, unstartedOutcome(ctx, err), err)
			_, finish := state.BeginApplication(ctx, app.Name, "tui", app)
			finish(err)
			result = errors.Join(result, run.CompleteApp(ctx, app.Name, err))
		}
	}
	allowed, err := policyBatchable(ctx, ready, settings.HomeDir)
	if err != nil {
		recordUnstarted(err)
		return err
	}
	var precheck installedCheckResult
	if len(allowed) > 0 {
		_, _ = fmt.Fprintln(tuiErrWriter, "Checking installed applications...")
		precheck = resolveAndCheckInstalled(ctx, allowed)
		markConfigured(repo, allowed, precheck.installed)
		if err := ctx.Err(); err != nil {
			recordUnstarted(err)
			return err
		}
	}
	if precheck.installed == nil {
		precheck.installed = map[string]bool{}
	}
	for name := range present {
		precheck.installed[name] = true
	}
	toAuthorize := make([]types.CrossPlatformApp, 0, len(allowed))
	for _, app := range allowed {
		if precheck.installed[app.Name] && !InstallUnfinished(repo, app) {
			continue
		}
		toAuthorize = append(toAuthorize, app)
	}
	if err := authorizeBeforeTUI(ctx, toAuthorize); err != nil {
		for _, w := range precheck.warnings {
			installers.WarnUnansweredPluginOnce(tuiErrWriter, w.key, w.message)
		}
		recordUnstarted(err)
		return err
	}

	// Create cancellable context from the passed context for installation control
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Create TUI model
	m := NewModel(apps)

	// Create program
	p := newInstallationProgram(m, ctx)

	// Ensure proper cleanup even if Run() panics
	defer func() {
		if p != nil {
			p.Kill()
		}
	}()

	// Create streaming installer with context
	installer := NewStreamingInstaller(p, repo, ctx, settings)
	installer.precheck = &precheck
	// The full-screen log disappears as soon as the worker finishes.
	defer installer.printRestartNotices(tuiErrWriter)
	defer installer.cancel() // Ensure cleanup

	return runInstallationProgram(ctx, cancel, m, p, func() error {
		select {
		case <-ctx.Done():
			recordUnstarted(ctx.Err())
			return ctx.Err()
		case <-time.After(installer.config.InitializationDelay):
		}
		err := installer.InstallApps(ctx, apps, settings)
		if err != nil {
			installer.sendLog("ERROR", fmt.Sprintf("Installation failed: %v (log: %s)", err, log.GetLogFile()))
		} else {
			installer.sendLog("INFO", "Application installation finished; setup configuration may follow")
		}
		return err
	})
}

// outlivesStop matches what a plugin says before a change that goes on when
// DevEx stops, because an administrator approved it.
var outlivesStop = regexp.MustCompile(`stopping DevEx doesn't stop|stop DevEx after you agree`)

func (si *StreamingInstaller) printRestartNotices(out io.Writer) {
	for _, app := range si.outliveStop {
		check := "devex status"
		if app != "" {
			check += fmt.Sprintf(" --app %q", app)
		}
		fmt.Fprintf(out, "Notice: DevEx stopped, but if you gave administrator rights, that change can still finish. Check in a few minutes with: %s\n", check)
	}
	for _, notice := range si.restartNotices {
		fmt.Fprintln(out, notice)
	}
}

// handleThemeSelection uses the global theme preference instead of prompting for individual apps
func (si *StreamingInstaller) handleThemeSelection(ctx context.Context, appName string, themes []types.Theme) error {
	si.sendLog("INFO", fmt.Sprintf("Using global theme preference for %s", appName))

	// Get the global theme preference that was set during setup
	if si.repo == nil {
		si.sendLog("INFO", fmt.Sprintf("No repository available, skipping theme selection for %s", appName))
		return nil
	}

	si.repoMutex.RLock()
	globalTheme, err := si.repo.Get("global_theme")
	si.repoMutex.RUnlock()

	if err != nil || globalTheme == "" {
		si.sendLog("INFO", fmt.Sprintf("No global theme preference found, skipping theme selection for %s", appName))
		return nil //nolint:nilerr // logged above; a missing theme must not fail the install
	}

	// Find the global theme in the app's available themes
	var selectedTheme *types.Theme
	for _, theme := range themes {
		if theme.Name == globalTheme {
			selectedTheme = &theme
			break
		}
	}

	if selectedTheme == nil {
		si.sendLog("WARN", fmt.Sprintf("Global theme '%s' not found in available themes for %s, skipping", globalTheme, appName))
		return nil
	}

	si.sendLog("INFO", fmt.Sprintf("Using global theme '%s' for %s", selectedTheme.Name, appName))

	// Store app-specific theme preference using the global theme
	themeKey := fmt.Sprintf("app_theme_%s", appName)
	si.repoMutex.Lock()
	err = si.repo.Set(themeKey, selectedTheme.Name)
	si.repoMutex.Unlock()
	if err != nil {
		si.sendLog("WARN", fmt.Sprintf("Failed to store theme preference for %s: %v", appName, err))
		// Don't fail installation if theme preference storage fails
	} else {
		si.sendLog("INFO", fmt.Sprintf("Theme preference stored: %s -> %s", appName, selectedTheme.Name))
	}

	return nil
}

// applySelectedTheme applies the selected theme files for a specific app
func (si *StreamingInstaller) applySelectedTheme(ctx context.Context, appName string, themes []types.Theme) error {
	// Get the selected theme preference from repository
	if si.repo == nil {
		si.sendLog("INFO", fmt.Sprintf("No repository available, skipping theme application for %s", appName))
		return nil
	}

	themeKey := fmt.Sprintf("app_theme_%s", appName)
	si.repoMutex.RLock()
	selectedThemeName, err := si.repo.Get(themeKey)
	si.repoMutex.RUnlock()
	if err != nil {
		si.sendLog("INFO", fmt.Sprintf("No theme preference found for %s, skipping theme application", appName))
		return nil //nolint:nilerr // logged above; a missing theme must not fail the install
	}

	// Find the selected theme in the available themes
	var selectedTheme *types.Theme
	for _, theme := range themes {
		if theme.Name == selectedThemeName {
			selectedTheme = &theme
			break
		}
	}

	if selectedTheme == nil {
		si.sendLog("WARN", fmt.Sprintf("Selected theme '%s' not found for %s", selectedThemeName, appName))
		return nil
	}

	si.sendLog("INFO", fmt.Sprintf("Applying theme '%s' for %s", selectedTheme.Name, appName))

	result := configfiles.Apply(ctx, appName, selectedTheme.Files, false, func(message string) {
		level := "INFO"
		if strings.HasPrefix(message, "Warning:") {
			level = "WARN"
		}
		si.sendLog(level, message)
	})
	if len(result.Warnings) > 0 {
		si.sendLog("WARN", fmt.Sprintf("Theme '%s' for %s applied with %d problem(s)", selectedTheme.Name, appName, len(result.Warnings)))
		return nil
	}

	si.sendLog("INFO", fmt.Sprintf("Theme '%s' applied for %s", selectedTheme.Name, appName))
	return nil
}

// getInstallerType returns a human-readable description of the current installer context
func (si *StreamingInstaller) getInstallerType() string {
	return "StreamingInstaller"
}

// checkAndInstallDependencies checks platform-specific dependencies and installs missing ones
func (si *StreamingInstaller) checkAndInstallDependencies(_ context.Context, _ types.InstallOption) error {
	// Dependency installation moved to the package-manager plugins. This used to
	// re-detect the platform and log three placeholder lines for every app; the
	// hook stays so callers keep a single place to add real dependency checks.
	return nil
}
