package commands

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/spf13/viper"

	"github.com/jameswlane/devex/apps/cli/internal/agentapi"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/channels"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/mcpserver"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/shellrc"
	"github.com/jameswlane/devex/apps/cli/internal/systemduser"
	"github.com/jameswlane/devex/apps/cli/internal/tui"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// initializeMCPPlugins discovers and initializes package-manager plugins; it is
// replaced in tests.
var initializeMCPPlugins = func(ctx context.Context) (*bootstrap.PluginBootstrap, error) {
	plugins, err := bootstrap.NewPluginBootstrap(viper.GetBool("skip-plugin-download") || viper.GetBool("offline"))
	if err != nil {
		return nil, err
	}
	if err := plugins.Initialize(ctx); err != nil {
		return nil, err
	}
	return plugins, nil
}

// mcpExecutor runs confirmed MCP installs and uninstalls through the same
// noninteractive paths as devex install and devex uninstall. Progress text goes
// to log, redacted; outcomes are returned per application.
type mcpExecutor struct {
	repo     types.Repository
	settings config.CrossPlatformSettings
	log      io.Writer

	mu        sync.Mutex
	bootstrap *bootstrap.PluginBootstrap
}

// plugins initializes package-manager plugins on first use with the caller's
// context. A failed or cancelled initialization is retried by the next call.
func (e *mcpExecutor) plugins(ctx context.Context) (pluginBootstrapProvider, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.bootstrap == nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		plugins, err := initializeMCPPlugins(ctx)
		if err != nil {
			return nil, fmt.Errorf("initialize package-manager plugins: %w", err)
		}
		e.bootstrap = plugins
	}
	plugins := e.bootstrap
	return func() *bootstrap.PluginBootstrap { return plugins }, nil
}

// progress returns a redacting writer for installer progress and errors.
func (e *mcpExecutor) progress() *mcpserver.RedactingWriter {
	return mcpserver.NewRedactingWriter(e.log)
}

func (e *mcpExecutor) ResolveInstall(ctx context.Context, request agentapi.PlanRequest) (agentapi.ExecutionSnapshot, error) {
	if request.Repo == nil {
		request.Repo = e.repo
	}
	request.RefuseChannelSwitch = true
	return resolveInstallExecution(ctx, e.settings, request, currentExecutionPolicy(), currentExecutionTrust())
}

func (e *mcpExecutor) Install(ctx context.Context, snapshot agentapi.ExecutionSnapshot) ([]mcpserver.Outcome, error) {
	if dryRunRequested() {
		return nil, errors.New("invalid_request: dry-run is set; the MCP server cannot execute an install")
	}
	if err := channels.CheckRefusedChannelSwitches(e.repo, snapshot.Roots); err != nil {
		return nil, err
	}
	// Mutations are serialized by the server. Use a private Viper during
	// execution so pinning cannot hide later config/environment changes from
	// the next request, or mutate the original flags and override maps.
	original := *viper.GetViper()
	scoped := viper.New()
	scoped.SetConfigFile(viper.ConfigFileUsed())
	if err := scoped.MergeConfigMap(viper.AllSettings()); err != nil {
		return nil, err
	}
	*viper.GetViper() = *scoped
	registry, hadRegistry := os.LookupEnv("DEVEX_PLUGIN_REGISTRY_URL")
	defer func() {
		*viper.GetViper() = original
		if hadRegistry {
			_ = os.Setenv("DEVEX_PLUGIN_REGISTRY_URL", registry)
		} else {
			_ = os.Unsetenv("DEVEX_PLUGIN_REGISTRY_URL")
		}
	}()
	// Initialize under the verified trust, never reuse an earlier bootstrap.
	if err := pinExecution(snapshot); err != nil {
		return nil, err
	}
	plugins, err := initializeMCPPlugins(ctx)
	if err != nil {
		return nil, fmt.Errorf("initialize package-manager plugins: %w", err)
	}
	provider := func() *bootstrap.PluginBootstrap { return plugins }
	var (
		mu       sync.Mutex
		outcomes []mcpserver.Outcome
	)
	observe := func(app, status string, err error) {
		outcome := mcpserver.Outcome{App: app, Status: status}
		if err != nil {
			outcome.Error = agentapi.APIError(err).Category + ": " + err.Error()
		}
		mu.Lock()
		defer mu.Unlock()
		outcomes = append(outcomes, outcome)
	}
	progress := e.progress()
	runErr := executeSnapshotObserved(ctx, progress, progress, snapshot, e.repo, provider, observe)
	_ = progress.Close()
	mu.Lock()
	defer mu.Unlock()
	// The run error also covers failures outside individual applications,
	// such as recording the run, so it is returned with the outcomes.
	return outcomes, runErr
}

// uninstallResolution is everything an MCP uninstall of one application uses.
type uninstallResolution struct {
	app         types.AppConfig
	configFiles []configfiles.File
	target      mcpserver.UninstallTarget
}

// resolveTrackedUninstall resolves one DevEx-tracked application and binds
// the resolved definition, its tracking record and the files the options
// remove into target.Definition.
func (e *mcpExecutor) resolveTrackedUninstall(ctx context.Context, settings config.CrossPlatformSettings, name string, options mcpserver.UninstallOptions) (uninstallResolution, error) {
	tracked, err := e.repo.GetApp(name)
	if err != nil && !strings.Contains(err.Error(), "not found") {
		return uninstallResolution{}, fmt.Errorf("failed to read installation record for %s: %w", name, err)
	}
	if tracked == nil {
		return uninstallResolution{}, fmt.Errorf("application %q is not tracked by DevEx; MCP removes only applications DevEx installed (see devex list installed)", name)
	}
	app, err := resolveUninstallApp(e.repo, settings, tracked.Name)
	if err != nil {
		return uninstallResolution{}, err
	}
	if err := validateExplicitRemoval(app); err != nil {
		return uninstallResolution{}, err
	}
	resolution := uninstallResolution{app: app}
	kept := func(remove bool) string {
		if remove {
			return "removed"
		}
		return "kept"
	}
	target := mcpserver.UninstallTarget{
		Name: app.Name, Method: app.InstallMethod, Privileges: "unknown",
		Config: kept(options.RemoveConfig), Data: kept(options.RemoveData),
		ConfigFiles: []string{}, DataPaths: []string{}, ShellEntries: []string{}, SystemdUnits: []string{},
	}
	target.Command = mcpserver.Sanitize(newRemovalTarget(ctx, app).preview())
	if providers.Policy(app.InstallMethod).ScriptDownload {
		target.Privileges = "current user; the command itself may call sudo, which fails without a terminal"
	} else {
		target.UnknownEffects = true
	}
	units, err := systemduser.Recorded(app.Name)
	if err != nil {
		return uninstallResolution{}, err
	}
	target.SystemdUnits = append(target.SystemdUnits, units...)
	shown := target.ShellEntries
	if options.RemoveConfig {
		record, err := configfiles.ReadResult(app.Name)
		if err != nil {
			return uninstallResolution{}, fmt.Errorf("failed to read managed configuration files for %s: %w", app.Name, err)
		}
		resolution.configFiles = record.Files
		for _, file := range record.Files {
			target.ConfigFiles = append(target.ConfigFiles, file.Destination)
		}
		actions, err := installedShellActions(app)
		if err != nil {
			return uninstallResolution{}, err
		}
		target.ShellEntries = shellEntries(actions)
		// Only lines that are in the files now are shown, but the digest covers
		// all: an earlier target of the plan may take a shared line out.
		if present, err := shellrc.RemoveActions(ctx, actions, shellrc.Actions{}, true); err == nil {
			shown = shellEntries(actions.Matching(present))
		} else {
			shown = target.ShellEntries
		}
	}
	if options.RemoveData && len(app.CleanupFiles) > 0 {
		home, err := utils.GetHomeDir()
		if err != nil {
			return uninstallResolution{}, err
		}
		for _, file := range app.CleanupFiles {
			path := file
			if strings.HasPrefix(path, "~/") {
				path = filepath.Join(home, path[2:])
			}
			if _, err := validateCleanupPath(path, home); err != nil {
				return uninstallResolution{}, fmt.Errorf("%s: refusing to plan removal of data path %s: %w", app.Name, file, err)
			}
			target.DataPaths = append(target.DataPaths, path)
		}
	}
	data, err := json.Marshal(struct {
		App         types.AppConfig
		Tracked     *types.AppConfig
		ConfigFiles []configfiles.File
		Target      mcpserver.UninstallTarget
	}{app, tracked, resolution.configFiles, target})
	if err != nil {
		return uninstallResolution{}, err
	}
	sum := sha256.Sum256(data)
	target.Definition = hex.EncodeToString(sum[:])
	target.ShellEntries = shown
	resolution.target = target
	return resolution, nil
}

// shellEntries lists actions as an uninstall plan shows them.
func shellEntries(actions shellrc.Actions) []string {
	entries := []string{}
	for _, shell := range slices.Sorted(maps.Keys(actions.Init)) {
		for _, line := range actions.Init[shell] {
			entries = append(entries, mcpserver.Sanitize(shell+": "+line))
		}
	}
	for _, dir := range actions.Dirs {
		entries = append(entries, "PATH: "+dir)
	}
	return entries
}

func (e *mcpExecutor) PlanUninstall(ctx context.Context, names []string, options mcpserver.UninstallOptions) ([]mcpserver.UninstallTarget, error) {
	_, settings, _, err := configuredApplications(ctx, e.settings)
	if err != nil {
		return nil, err
	}
	targets := make([]mcpserver.UninstallTarget, 0, len(names))
	var problems []string
	for _, name := range names {
		resolution, err := e.resolveTrackedUninstall(ctx, settings, name, options)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		targets = append(targets, resolution.target)
	}
	if len(problems) > 0 {
		return nil, &agentapi.Error{Category: "not_found", Message: strings.Join(problems, "; ")}
	}
	// Targets run one at a time, so a provider's tool (mise, Docker) goes
	// after the approved applications that install through it.
	var users, tools []mcpserver.UninstallTarget
	for _, target := range targets {
		usedByTarget := false
		for _, other := range targets {
			usedByTarget = usedByTarget || (other.Name != target.Name && containsFoldString(providerToolRequirements(other.Method), target.Name))
		}
		if usedByTarget {
			tools = append(tools, target)
		} else {
			users = append(users, target)
		}
	}
	return append(users, tools...), nil
}

func (e *mcpExecutor) Uninstall(ctx context.Context, targets []mcpserver.UninstallTarget, options mcpserver.UninstallOptions) ([]mcpserver.Outcome, error) {
	if dryRunRequested() {
		return nil, errors.New("invalid_request: dry-run is set; the MCP server cannot execute an uninstall")
	}
	_, settings, _, err := configuredApplications(ctx, e.settings)
	if err != nil {
		return nil, err
	}
	// MCP skips eager plugin bootstrap, so package-manager installers exist
	// only after this, even when uninstall is the first mutation.
	for _, target := range targets {
		policy := providers.Policy(target.Method)
		if !policy.Known {
			return nil, providers.MissingPolicyError(target.Method)
		}
		if policy.ScriptDownload {
			continue
		}
		provider, err := e.plugins(ctx)
		if err != nil {
			return nil, err
		}
		if err := prepareApplicationInstallers(ctx, provider); err != nil {
			return nil, fmt.Errorf("initialize package-manager plugins: %w", err)
		}
		break
	}
	progress := e.progress()
	defer func() { _ = progress.Close() }()
	outcomes := make([]mcpserver.Outcome, 0, len(targets))
	for _, target := range targets {
		if ctx.Err() != nil {
			break
		}
		failed := func(err error) {
			outcomes = append(outcomes, mcpserver.Outcome{App: target.Name, Status: tui.ChangeFailure(err).Status(), Error: agentapi.APIError(err).Category + ": " + err.Error()})
		}
		// Re-resolve right before acting and execute only what was approved.
		resolution, err := e.resolveTrackedUninstall(ctx, settings, target.Name, options)
		if err != nil {
			failed(err)
			continue
		}
		if resolution.target.Definition != target.Definition {
			failed(errors.New("plan_rejected: its definition, tracking record or files changed since the plan was approved; nothing was removed"))
			continue
		}
		// One application at a time, with dependent checks on, no cascade,
		// orphan removal, service stops, system cleanup or Docker data removal.
		approvedConfig := resolution.configFiles
		status := "removed"
		err = executeUninstall(ctx, []types.AppConfig{resolution.app}, nil, uninstallExecution{
			keepConfig: !options.RemoveConfig, keepData: !options.RemoveData, settings: settings,
			restartNeeded: func(string) { status = tui.OutcomeRestartNeeded.Status() },
			cleanupConfig: func(app *types.AppConfig, emit func(string)) error {
				return configfiles.CleanupRecorded(app.Name, approvedConfig, emit)
			},
		}, e.repo, progress, progress)
		if err != nil {
			failed(err)
			outcomes[len(outcomes)-1].Recovery = &target
			continue
		}
		outcomes = append(outcomes, mcpserver.Outcome{App: target.Name, Status: status})
	}
	return outcomes, nil
}
