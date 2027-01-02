package installers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/homebrew"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/providers"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var pluginBootstrap *bootstrap.PluginBootstrap
var testMode bool

// InitializeWithPluginBootstrap initializes the installer system with plugin bootstrap
func InitializeWithPluginBootstrap(pb *bootstrap.PluginBootstrap) {
	pluginBootstrap = pb
	log.Debug("Installer system initialized with plugin bootstrap")
}

// UsePluginBootstrap registers pb until the returned function restores the
// previous bootstrap.
func UsePluginBootstrap(pb *bootstrap.PluginBootstrap) (restore func()) {
	previous := pluginBootstrap
	InitializeWithPluginBootstrap(pb)
	return func() { InitializeWithPluginBootstrap(previous) }
}

// SetPluginBootstrapForTesting restores the previous bootstrap on cleanup.
func SetPluginBootstrapForTesting(pb *bootstrap.PluginBootstrap) func() {
	return UsePluginBootstrap(pb)
}

// EnableTestMode enables test mode with mock installers
func EnableTestMode() {
	testMode = true
	log.Debug("Test mode enabled for installer system")
}

// DisableTestMode disables test mode
func DisableTestMode() {
	testMode = false
	log.Debug("Test mode disabled for installer system")
}

// IsInstallerSupported checks if an installer method is supported on the current platform
func IsInstallerSupported(ctx context.Context, method string) bool {
	if testMode {
		_, ok := providers.Lookup(method)
		return ok
	}

	if pluginBootstrap == nil {
		return false
	}

	// The plugin method names its plugin in each app's command.
	if method == types.InstallMethodPlugin {
		return true
	}

	// Check if package manager plugin exists
	pluginName := "package-manager-" + method
	return pluginBootstrap.IsPluginAvailable(ctx, pluginName)
}

// GetInstaller returns the installer instance for the given method, or nil if not found
// NOTE: This now uses the plugin system instead of direct installer instances
func GetInstaller(ctx context.Context, method string) types.BaseInstaller {
	if !IsInstallerSupported(ctx, method) {
		return nil
	}

	// In test mode, return a mock installer
	if testMode {
		return &MockInstaller{
			method: method,
		}
	}

	return &PluginBasedInstaller{
		method:          method,
		ctx:             ctx,
		pluginBootstrap: pluginBootstrap,
	}
}

type pluginExecutor interface {
	RunPlugin(context.Context, string, sdk.Request) (sdk.Response, error)
}

// pluginVersionEnsurer is implemented by executors that can update a plugin
// older than a step's minimum version.
type pluginVersionEnsurer interface {
	EnsurePluginVersionWithContext(context.Context, string, string) (sdk.PluginMetadata, error)
}

// pluginIOExecutor is implemented by executors that accept caller-owned streams.
type pluginIOExecutor interface {
	RunPluginWithIO(context.Context, string, sdk.Request, sdk.OperationIO) (sdk.Response, error)
}

// PluginBasedInstaller wraps plugin execution in the BaseInstaller interface
type PluginBasedInstaller struct {
	method          string
	pluginBootstrap pluginExecutor
	ctx             context.Context
}

// Install executes the plugin install command
func (p *PluginBasedInstaller) Install(command string, repo types.Repository) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}

	if p.method == types.InstallMethodPlugin {
		_, err := runPluginCommand(p.context(), p.pluginBootstrap, command)
		return err
	}
	if p.method != "script" && !providers.Policy(p.method).ScriptDownload {
		return p.InstallPackages(p.context(), command, nil, nil)
	}
	packages, err := catalogPackageArguments(p.method, command)
	if err != nil {
		return err
	}
	req, err := buildPackageRequest(sdk.CommandInstall, packages, nil)
	if err != nil {
		return err
	}
	_, err = runPlugin(p.context(), p.pluginBootstrap, "package-manager-"+p.method, req, nil)
	return err
}

// Uninstall executes the plugin uninstall command
func (p *PluginBasedInstaller) Uninstall(command string, _ types.Repository) error {
	_, err := p.UninstallCommand(command)
	return err
}

// UninstallCommand preserves the plugin's evidence of what was removed.
func (p *PluginBasedInstaller) UninstallCommand(command string) (sdk.Response, error) {
	if p.pluginBootstrap == nil {
		return sdk.Response{}, fmt.Errorf("plugin bootstrap not initialized")
	}

	if p.method == types.InstallMethodPlugin {
		return runPluginCommand(p.context(), p.pluginBootstrap, command)
	}

	pluginName := "package-manager-" + p.method
	packages, options, err := p.resolveOperationPackages(command)
	if err != nil {
		return sdk.Response{}, err
	}
	req, err := buildPackageRequest(sdk.CommandUninstall, packages, options)
	if err != nil {
		return sdk.Response{}, err
	}
	if req.Options.Scope == "" {
		req.Options.Scope = itemScope(p.context())
	}
	return runPlugin(p.context(), p.pluginBootstrap, pluginName, req, nil)
}

// IsInstalled checks if a package is installed using the plugin
func (p *PluginBasedInstaller) IsInstalled(command string) (bool, error) {
	installed, _, err := p.IsInstalledWithVersion(command)
	return installed, err
}

// IsInstalledWithVersion checks if a package is installed using the plugin and
// returns the version reported by the plugin, if any.
func (p *PluginBasedInstaller) IsInstalledWithVersion(command string) (bool, string, error) {
	missing, version, err := p.checkInstalledPackages(command)
	if err != nil {
		return false, "", err
	}
	if len(missing) > 0 {
		return false, "", nil
	}
	return true, version, nil
}

// MissingPackages returns the packages in command that the plugin's installed
// query reports absent, or none when every package is installed. A failed
// query is an error, not proof of absence.
//
// For plugins without a package-specific installed query it skips the probe
// and reports nothing missing, so offline uninstalls are not blocked by a full
// package list query. Removal will report whether the package was present.
// This is not proof of presence: status checks HasInstalledQuery first and
// reports these methods by installed_binary or as unknown.
func (p *PluginBasedInstaller) MissingPackages(command string) ([]string, error) {
	missing, _, err := p.checkInstalledPackages(command)
	return missing, err
}

func installedResultVersion(resp sdk.Response) string {
	for _, res := range resp.Results {
		if v := strings.TrimSpace(res.Version); v != "" {
			return v
		}
	}
	return ""
}

func (p *PluginBasedInstaller) checkInstalledPackages(command string) ([]string, string, error) {
	if p.pluginBootstrap == nil {
		return nil, "", fmt.Errorf("plugin bootstrap not initialized")
	}
	supported, err := hasInstalledQuery(p.context(), p.pluginBootstrap, p.method, nil)
	if err != nil {
		return nil, "", err
	}
	if !supported {
		return nil, "", nil
	}

	pluginName := "package-manager-" + p.method
	packages, options, err := p.resolveOperationPackages(command)
	if err != nil {
		return nil, "", err
	}
	req, err := buildPackageRequest(sdk.CommandIsInstalled, packages, options)
	if err != nil {
		return nil, "", err
	}
	if req.Options.Scope == "" {
		req.Options.Scope = itemScope(p.context())
	}

	var resp sdk.Response
	err = RunInstalledCheck(p.context(), pluginName, 1, func(queryCtx context.Context) error {
		var runErr error
		resp, runErr = p.executeQuietly(queryCtx, pluginName, req)
		return runErr
	})
	if err != nil {
		if errors.Is(err, ErrInstalledCheckTimeout) {
			return nil, "", err
		}
		return nil, "", fmt.Errorf("plugin %s installation check failed: %w", pluginName, err)
	}
	missing := resp.MissingItems()
	if len(missing) > 0 {
		return missing, "", nil
	}
	return nil, installedResultVersion(resp), nil
}

// WithoutPackages returns command with the packages that probe found absent
// left out, keeping its options and order, so removal can skip packages
// already absent. It returns "" when every package probe names is absent.
// When command names other packages or options than probe, absence under
// probe says nothing about command's other packages, so a partial absence
// returns command unchanged; so does any command for methods without an
// installed query.
func (p *PluginBasedInstaller) WithoutPackages(command, probe string, absent []string) (string, error) {
	if len(absent) == 0 {
		return command, nil
	}
	supported, err := hasInstalledQuery(p.context(), p.pluginBootstrap, p.method, nil)
	if err != nil {
		return "", err
	}
	if !supported {
		return command, nil
	}
	probed, err := p.queryPackageNames(probe)
	if err != nil {
		return "", err
	}
	skip := make(map[string]bool, len(absent))
	for _, pkg := range absent {
		skip[pkg] = true
	}
	remaining := 0
	for _, arg := range probed {
		if !strings.HasPrefix(arg, "-") && !skip[arg] {
			remaining++
		}
	}
	if remaining == 0 {
		return "", nil
	}
	args, err := p.queryPackageNames(command)
	if err != nil {
		return "", err
	}
	if !sameArguments(args, probed) {
		return command, nil
	}
	kept := make([]string, 0, len(args))
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") || !skip[arg] {
			kept = append(kept, "'"+strings.ReplaceAll(arg, "'", "'\"'\"'")+"'")
		}
	}
	return p.method + " install " + strings.Join(kept, " "), nil
}

// sameArguments reports whether a and b hold the same arguments in any order.
func sameArguments(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func (p *PluginBasedInstaller) queryPackageNames(command string) ([]string, error) {
	return catalogPackageArguments(p.method, command)
}

// resolveOperationPackages splits command into package names and options for
// uninstall and is-installed requests.
func (p *PluginBasedInstaller) resolveOperationPackages(command string) ([]string, []string, error) {
	if p.method == "script" || providers.Policy(p.method).ScriptDownload {
		pkgs, err := catalogPackageArguments(p.method, command)
		return pkgs, nil, err
	}
	request, err := types.ReadPackageInstall(p.method, command, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	packages := request.Packages
	return packages, packageSelectors(p.method, request.Options), nil
}

// BuildProviderItem marshals a protocol v2 request item from an application's
// name and its selected option's provider section (opt.Config) without reading
// any provider-specific field.
func BuildProviderItem(appName string, providerConfig map[string]any) (json.RawMessage, error) {
	item := make(map[string]any, len(providerConfig))
	for k, v := range providerConfig {
		item[k] = v
	}
	item["id"] = appName
	return sdk.MarshalItem(item)
}

// BuildOptionItem is BuildProviderItem for an install option. It turns winget
// flags of whole items (such as Docker Desktop) into the plugin's options, as
// PackageInstallRequest does for plain package lists.
func BuildOptionItem(appName string, opt types.InstallOption) (json.RawMessage, error) {
	if opt.Provider == "winget" && !opt.IsVisualStudio() && len(opt.Flags()) > 0 {
		packages, err := opt.ResolvePackages()
		if err != nil {
			return nil, err
		}
		options, _, _ := sdk.ParseFlagArgs(packages.Options)
		opt.Config = maps.Clone(opt.Config)
		opt.Config["options"] = options
	}
	return BuildProviderItem(appName, opt.Config)
}

// BuildProviderRequest builds a protocol v2 Request carrying one item per app,
// marshalling the provider section of each selected install option.
func BuildProviderRequest(command string, apps []types.CrossPlatformApp) (sdk.Request, error) {
	req := sdk.NewRequest(command)
	for _, app := range apps {
		raw, err := BuildOptionItem(app.Name, app.SelectedOption())
		if err != nil {
			return sdk.Request{}, fmt.Errorf("build %s request item for %s: %w", command, app.Name, err)
		}
		req.Items = append(req.Items, raw)
	}
	return req, nil
}

var providerRequestRunnerForTesting func(context.Context, string, sdk.Request) (sdk.Response, error)

// SetProviderRequestRunnerForTesting replaces RunProviderRequest for tests
// across packages and returns a restore function.
func SetProviderRequestRunnerForTesting(fn func(context.Context, string, sdk.Request) (sdk.Response, error)) func() {
	prev := providerRequestRunnerForTesting
	providerRequestRunnerForTesting = fn
	return func() { providerRequestRunnerForTesting = prev }
}

type pluginSchemaSource interface {
	installedPluginSource
	Schemas() *pluginschema.Store
}

type pluginSettingsSource interface {
	PluginSettings(pluginName string) map[string]any
}

type pluginEnsurer interface {
	EnsurePluginWithContext(ctx context.Context, pluginName string) (sdk.PluginMetadata, error)
}

type pluginUpdater interface {
	UpdatePluginForItems(ctx context.Context, pluginName, version string, req sdk.Request) (bool, error)
}

// EffectivePluginSettings returns the configured provider-forwarded settings
// block for pluginName from the active plugin bootstrap, if initialized.
func EffectivePluginSettings(pluginName string) map[string]any {
	if pluginBootstrap == nil {
		return nil
	}
	return pluginBootstrap.PluginSettings(pluginName)
}

// EffectiveRequestSettings merges the configured plugins.<name> block (via
// executor.PluginSettings, if supported) with rawReqSettings using the same
// request-wins case-insensitive override and CLI-owned key stripping as
// bootstrap.applyPluginSettings.
func EffectiveRequestSettings(executor any, pluginName string, rawReqSettings json.RawMessage) (map[string]any, error) {
	merged := make(map[string]any)
	if provider, ok := executor.(pluginSettingsSource); ok && provider != nil {
		for k, v := range provider.PluginSettings(pluginName) {
			if pluginschema.CLIOwned(k) {
				continue
			}
			// Round-trip through JSON so slice/struct types match schema validation
			// expectations ([]any / map[string]any), just like applyPluginSettings.
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, fmt.Errorf("encode configured setting %s for plugin %s: %w", k, pluginName, err)
			}
			var decoded any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return nil, fmt.Errorf("decode configured setting %s for plugin %s: %w", k, pluginName, err)
			}
			merged[k] = decoded
		}
	}
	if len(rawReqSettings) > 0 && string(rawReqSettings) != "null" {
		var fromRequest map[string]any
		if err := json.Unmarshal(rawReqSettings, &fromRequest); err == nil {
			for key, val := range fromRequest {
				if pluginschema.CLIOwned(key) {
					continue
				}
				for configured := range merged {
					if configured != key && strings.EqualFold(configured, key) {
						delete(merged, configured)
					}
				}
				merged[key] = val
			}
		}
	}
	return merged, nil
}

// ValidateProviderRequest validates the effective merged plugin settings
// (plugins.<name> + request settings) and every item in a structured provider
// request against the installed plugin's published schema before dispatch.
// Items that fail validation (or every item when the plugin's schema rejects
// the settings or publishes no schema) are returned in failedResults and
// excluded from validReq. Outside a dry run, a plugin that rejects an item is
// updated first when the registry has a newer release.
func ValidateProviderRequest(ctx context.Context, executor any, pluginName string, req sdk.Request) (validReq sdk.Request, validIndices []int, failedResults map[int]sdk.Result, err error) {
	effectiveSettings, err := EffectiveRequestSettings(executor, pluginName, req.Settings)
	if err != nil {
		return sdk.Request{}, nil, nil, err
	}
	if len(req.Items) == 0 && len(effectiveSettings) == 0 {
		return req, nil, nil, nil
	}
	schemaSrc, ok := executor.(pluginSchemaSource)
	if !ok || schemaSrc == nil {
		indices := make([]int, len(req.Items))
		for i := range req.Items {
			indices[i] = i
		}
		return req, indices, nil, nil
	}

	installed := schemaSrc.InstalledPlugins(ctx)
	meta, isInstalled := installed[pluginName]
	if !isInstalled {
		if ensurer, canEnsure := executor.(pluginEnsurer); canEnsure {
			ensured, ensureErr := ensurer.EnsurePluginWithContext(ctx, pluginName)
			if ensureErr != nil {
				return sdk.Request{}, nil, nil, ensureErr
			}
			meta = ensured
		}
	}

	pluginDesc := pluginName
	if strings.TrimSpace(meta.Version) != "" {
		pluginDesc = pluginName + " " + strings.TrimSpace(meta.Version)
	}

	store := schemaSrc.Schemas()
	var doc *pluginschema.Doc
	var loadErr error
	if store == nil {
		loadErr = pluginschema.ErrUnavailable
	} else {
		doc, loadErr = store.Load(ctx, pluginName)
	}
	if loadErr != nil && (errors.Is(loadErr, context.Canceled) || errors.Is(loadErr, context.DeadlineExceeded)) {
		return sdk.Request{}, nil, nil, loadErr
	}
	if doc != nil && strings.TrimSpace(doc.Version) != "" {
		pluginDesc = pluginName + " " + strings.TrimSpace(doc.Version)
	}

	failAll := func(msg string) (sdk.Request, []int, map[int]sdk.Result, error) {
		if len(req.Items) == 0 {
			return sdk.Request{}, nil, nil, errors.New(msg)
		}
		failed := make(map[int]sdk.Result, len(req.Items))
		for i, raw := range req.Items {
			failed[i] = sdk.Result{
				Item:   rawItemID(raw),
				Status: sdk.StatusFailed,
				Error:  msg,
			}
		}
		cleared := req
		cleared.Items = nil
		return cleared, nil, failed, nil
	}

	// Gate effective merged plugin settings against the plugin's settings schema
	// before dispatching, so an older plugin never silently ignores settings such
	// as plugins.package-manager-apt.sources.
	if len(effectiveSettings) > 0 {
		if loadErr != nil || doc == nil || doc.Settings == nil {
			msg := fmt.Sprintf("%s publishes no settings schema and cannot accept configured settings; run 'devex plugin update %s'", pluginDesc, pluginName)
			return failAll(msg)
		}
		// Flags such as --update=false arrive as strings; the SDK decodes them
		// as booleans, so validate them the same way.
		normalized := sdk.NormalizeBooleanSettings(doc.Settings, effectiveSettings)
		if issues := pluginschema.ValidateShape(doc.Settings, normalized); len(issues) > 0 {
			return failAll(formatProviderSchemaError(pluginName, pluginDesc, issues))
		}
	}

	if len(req.Items) == 0 {
		return req, nil, nil, nil
	}

	if loadErr != nil || doc == nil || doc.Item == nil {
		msg := fmt.Sprintf("%s publishes no item schema and cannot accept structured configuration; run 'devex plugin update %s'", pluginDesc, pluginName)
		return failAll(msg)
	}

	// The catalog this DevEx ships can use a field that a plugin installed by an
	// older DevEx does not know yet. An updated plugin has a new schema, so the
	// whole request is checked again.
	if updater, ok := executor.(pluginUpdater); ok && !req.Options.DryRun && rejectsAnyItem(doc.Item, req.Items) {
		updated, updateErr := updater.UpdatePluginForItems(ctx, pluginName, meta.Version, req)
		if updateErr != nil {
			return sdk.Request{}, nil, nil, updateErr
		}
		if updated {
			return ValidateProviderRequest(ctx, executor, pluginName, req)
		}
	}

	validReq = req
	validReq.Items = make([]json.RawMessage, 0, len(req.Items))
	validIndices = make([]int, 0, len(req.Items))
	failed := make(map[int]sdk.Result)

	for i, raw := range req.Items {
		var decoded map[string]any
		if decErr := json.Unmarshal(raw, &decoded); decErr != nil {
			failed[i] = sdk.Result{
				Item:   rawItemID(raw),
				Status: sdk.StatusFailed,
				Error:  fmt.Sprintf("invalid item payload for %s: %v", pluginDesc, decErr),
			}
			continue
		}
		issues := pluginschema.ValidateShape(doc.Item, decoded)
		if len(issues) > 0 {
			failed[i] = sdk.Result{
				Item:   rawItemID(raw),
				Status: sdk.StatusFailed,
				Error:  formatProviderSchemaError(pluginName, pluginDesc, issues),
			}
			continue
		}
		validReq.Items = append(validReq.Items, raw)
		validIndices = append(validIndices, i)
	}
	return validReq, validIndices, failed, nil
}

// rejectsAnyItem reports whether an item does not fit schema.
func rejectsAnyItem(schema map[string]any, items []json.RawMessage) bool {
	return schema != nil && slices.ContainsFunc(items, func(raw json.RawMessage) bool {
		var item map[string]any
		return json.Unmarshal(raw, &item) == nil && len(pluginschema.ValidateShape(schema, item)) > 0
	})
}

func rawItemID(raw json.RawMessage) string {
	var env struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &env)
	return env.ID
}

func formatProviderSchemaError(pluginName, pluginDesc string, issues []pluginschema.Issue) string {
	var unknownFields []string
	seenUnknown := make(map[string]bool)
	for _, issue := range issues {
		if strings.HasPrefix(issue.Message, "unknown field") {
			field := strings.TrimPrefix(issue.Pointer, "/")
			if slash := strings.IndexByte(field, '/'); slash >= 0 {
				field = field[:slash]
			}
			if field != "" && !seenUnknown[field] {
				seenUnknown[field] = true
				unknownFields = append(unknownFields, field)
			}
		}
	}
	if len(unknownFields) == 1 {
		return fmt.Sprintf("%s does not understand %q; run 'devex plugin update %s'", pluginDesc, unknownFields[0], pluginName)
	}
	if len(unknownFields) > 1 {
		quoted := make([]string, len(unknownFields))
		for i, f := range unknownFields {
			quoted[i] = fmt.Sprintf("%q", f)
		}
		return fmt.Sprintf("%s does not understand %s; run 'devex plugin update %s'", pluginDesc, strings.Join(quoted, ", "), pluginName)
	}
	details := make([]string, len(issues))
	for i, issue := range issues {
		details[i] = issue.String()
	}
	return fmt.Sprintf("%s rejected item configuration (%s); run 'devex plugin update %s' or fix the configuration", pluginDesc, strings.Join(details, "; "), pluginName)
}

// ErrProviderNoResults marks a provider request error where the plugin itself
// returned no results (it crashed, could not be started, or is missing).
// Results in the accompanying response, if any, come only from the CLI's own
// schema gate; callers check it with errors.Is to fall back to per-item work
// for the items that passed the gate.
var ErrProviderNoResults = errors.New("provider plugin returned no results")

// providerNoResultsError keeps the transport error's message while also
// matching ErrProviderNoResults.
type providerNoResultsError struct{ err error }

func (e *providerNoResultsError) Error() string { return e.err.Error() }

func (e *providerNoResultsError) Unwrap() []error {
	return []error{ErrProviderNoResults, e.err}
}

// pluginReturnedNothing reports whether a plugin call failed before the
// plugin itself reported any result. The SDK fills in failed results for a
// plugin that crashed, and marks that error with sdk.ErrNoPluginResults.
func pluginReturnedNothing(resp sdk.Response, err error) bool {
	if err == nil {
		return false
	}
	return len(resp.Results) == 0 || errors.Is(err, sdk.ErrNoPluginResults)
}

func markProviderNoResults(err error) error {
	if err == nil || errors.Is(err, ErrProviderNoResults) {
		return err
	}
	return &providerNoResultsError{err: err}
}

func dispatchValidatedProviderRequest(ctx context.Context, executor pluginExecutor, pluginName string, req sdk.Request, quiet bool) (response sdk.Response, err error) {
	defer func() {
		noteChecksums(pluginName, req, response)
		err = noteChanges(pluginName, req, response, err)
	}()
	validReq, validIndices, failed, err := ValidateProviderRequest(ctx, executor, pluginName, req)
	if err != nil {
		return sdk.Response{}, markProviderNoResults(err)
	}
	var defaultIO *sdk.OperationIO
	if quiet {
		q := quietPluginIO()
		defaultIO = &q
	}
	if len(failed) == 0 {
		resp, runErr := runPlugin(ctx, executor, pluginName, req, defaultIO)
		if pluginReturnedNothing(resp, runErr) {
			// Every result was synthesized by the SDK for a plugin that never
			// answered; drop them so callers retry the items instead of
			// recording them as failed by the plugin.
			resp.Results = nil
			return resp, markProviderNoResults(runErr)
		}
		return resp, runErr
	}
	if len(validReq.Items) == 0 {
		results := make([]sdk.Result, 0, len(req.Items))
		for i := range req.Items {
			results = append(results, failed[i])
		}
		resp := sdk.Response{Results: results}
		return resp, resp.Err()
	}

	pluginResp, runErr := runPlugin(ctx, executor, pluginName, validReq, defaultIO)

	if pluginReturnedNothing(pluginResp, runErr) {
		// The plugin produced nothing for the items that passed the schema
		// gate. Report only the gate's own failures and mark the error so
		// callers can retry the valid items instead of failing them all.
		schemaOnly := make([]sdk.Result, 0, len(failed))
		for i := range req.Items {
			if failRes, isFailed := failed[i]; isFailed {
				schemaOnly = append(schemaOnly, failRes)
			}
		}
		pluginResp.Results = schemaOnly
		return pluginResp, markProviderNoResults(runErr)
	}

	byID := make(map[string]sdk.Result, len(pluginResp.Results))
	for _, res := range pluginResp.Results {
		byID[res.Item] = res
	}
	validPos := make(map[int]int, len(validIndices))
	for pos, origIdx := range validIndices {
		validPos[origIdx] = pos
	}

	merged := make([]sdk.Result, 0, len(req.Items))
	for i, raw := range req.Items {
		if failRes, isFailed := failed[i]; isFailed {
			merged = append(merged, failRes)
			continue
		}
		id := rawItemID(raw)
		if res, ok := byID[id]; ok {
			merged = append(merged, res)
		} else if pos, ok := validPos[i]; ok && pos < len(pluginResp.Results) {
			merged = append(merged, pluginResp.Results[pos])
		} else if runErr != nil {
			merged = append(merged, sdk.Result{Item: id, Status: sdk.StatusFailed, Error: runErr.Error()})
		}
	}
	pluginResp.Results = merged
	if runErr != nil {
		return pluginResp, runErr
	}
	return pluginResp, pluginResp.Err()
}

// RunProviderRequest executes a protocol v2 request against the package-manager
// plugin for provider, using the initialized plugin bootstrap. Read-only
// queries (is-installed) mirror output to stderr so machine-readable commands
// keep stdout clean.
func RunProviderRequest(ctx context.Context, provider string, req sdk.Request) (sdk.Response, error) {
	if providerRequestRunnerForTesting != nil {
		resp, err := providerRequestRunnerForTesting(ctx, provider, req)
		return resp, noteChanges(providers.PluginPrefix+provider, req, resp, err)
	}
	if testMode {
		results := make([]sdk.Result, 0, len(req.Items))
		status := sdk.StatusInstalled
		switch req.Command {
		case sdk.CommandIsInstalled:
			status = sdk.StatusNotInstalled
		case sdk.CommandUninstall:
			status = sdk.StatusRemoved
		}
		for _, raw := range req.Items {
			results = append(results, sdk.Result{Item: rawItemID(raw), Status: status})
		}
		return sdk.Response{Results: results}, nil
	}
	if pluginBootstrap == nil {
		return sdk.Response{}, fmt.Errorf("plugin bootstrap not initialized")
	}
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	pluginName := "package-manager-" + provider
	return dispatchValidatedProviderRequest(ctx, pluginBootstrap, pluginName, req, req.Command == sdk.CommandIsInstalled)
}

// UsesStructuredProviderItem reports whether a catalog option for provider
// should be dispatched as a raw protocol v2 item (InstallItem / UninstallItem /
// IsInstalledItem / BuildProviderRequest) rather than legacy string adapters.
//
// A provider qualifies when its installed plugin advertises an "item" schema in
// metadata, when providerConfig carries top-level provider-owned fields beyond
// "packages" and "options".
func UsesStructuredProviderItem(ctx context.Context, provider string, providerConfig map[string]any) bool {
	return UsesStructuredProviderItemForExecutor(ctx, pluginBootstrap, provider, providerConfig)
}

// UsesStructuredProviderItemForExecutor checks whether providerConfig should be
// dispatched as a structured protocol v2 item, also inspecting executor for
// installed plugin schema metadata when available.
func UsesStructuredProviderItemForExecutor(ctx context.Context, executor any, provider string, providerConfig map[string]any) bool {
	opt := types.InstallOption{Provider: provider, Config: providerConfig}
	return opt.UsesStructuredItem(func(name string) bool {
		return ProviderHasItemSchema(ctx, executor, name)
	})
}

// ProviderHasItemSchema checks installed metadata without downloading a plugin.
func ProviderHasItemSchema(ctx context.Context, executor any, provider string) bool {
	if schemaSrc, ok := executor.(pluginSchemaSource); ok && schemaSrc != nil {
		meta, installed := schemaSrc.InstalledPlugins(ctx)["package-manager-"+provider]
		if installed && slices.Contains(meta.Schemas, "item") {
			return true
		}
	}
	if pluginBootstrap != nil && executor != any(pluginBootstrap) {
		meta, installed := pluginBootstrap.InstalledPlugins(ctx)["package-manager-"+provider]
		if installed && slices.Contains(meta.Schemas, "item") {
			return true
		}
	}
	return false
}

// UsesStructuredItem reports whether this installer should dispatch
// providerConfig as a raw protocol v2 item.
func (p *PluginBasedInstaller) UsesStructuredItem(ctx context.Context, providerConfig map[string]any) bool {
	return UsesStructuredProviderItemForExecutor(ctx, p.pluginBootstrap, p.method, providerConfig)
}

// InstallItem sends a single provider-section item to the plugin's install command.
func (p *PluginBasedInstaller) InstallItem(ctx context.Context, appName string, providerConfig map[string]any) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}
	raw, err := BuildOptionItem(appName, types.InstallOption{Provider: p.method, Config: providerConfig})
	if err != nil {
		return err
	}
	req := sdk.NewRequest(sdk.CommandInstall)
	req.Items = []json.RawMessage{raw}
	req.Options.Scope = itemScope(ctx)
	if settings := ListRefreshSettings(p.method, hasPreInstallHooks(ctx), ProviderListsRefreshed(ctx, p.method)); len(settings) > 0 {
		settingsRaw, marshalErr := sdk.MarshalSettings(settings)
		if marshalErr != nil {
			return marshalErr
		}
		req.Settings = settingsRaw
	}
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	_, err = dispatchValidatedProviderRequest(ctx, p.pluginBootstrap, "package-manager-"+p.method, req, false)
	return err
}

// installedChecksums holds the checksum of each app a plugin installed from its
// provider section, until the install is recorded.
var installedChecksums sync.Map

func checksumKey(pluginName, appName string) string {
	return pluginName + "/" + strings.ToLower(strings.TrimSpace(appName))
}

// noteChecksums replaces what installedChecksums has for the items of an
// install request.
func noteChecksums(pluginName string, req sdk.Request, resp sdk.Response) {
	if req.Command != sdk.CommandInstall {
		return
	}
	for _, raw := range req.Items {
		id := rawItemID(raw)
		if result, ok := resp.ResultFor(id); ok && result.Status == sdk.StatusInstalled {
			installedChecksums.Store(checksumKey(pluginName, id), sdk.InstalledChecksum(result))
		} else {
			installedChecksums.Delete(checksumKey(pluginName, id))
		}
	}
}

// TakeInstalledChecksum returns the checksum that provider's plugin checked
// appName's download against, or "" for none, and forgets it, so that it is
// recorded for that install only. ok is false when the plugin didn't install
// appName from its provider section since the last call.
func TakeInstalledChecksum(provider, appName string) (checksum string, ok bool) {
	value, ok := installedChecksums.LoadAndDelete(checksumKey(providers.PluginPrefix+provider, appName))
	checksum, _ = value.(string)
	return checksum, ok
}

// UninstallItem sends a single provider-section item to the plugin's uninstall command
// and returns the plugin's response so callers can report non-package changes.
func (p *PluginBasedInstaller) UninstallItem(ctx context.Context, appName string, providerConfig map[string]any) (sdk.Response, error) {
	if p.pluginBootstrap == nil {
		return sdk.Response{}, fmt.Errorf("plugin bootstrap not initialized")
	}
	raw, err := BuildOptionItem(appName, types.InstallOption{Provider: p.method, Config: providerConfig})
	if err != nil {
		return sdk.Response{}, err
	}
	req := sdk.NewRequest(sdk.CommandUninstall)
	req.Options.Scope = itemScope(ctx)
	req.Items = []json.RawMessage{raw}
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	return dispatchValidatedProviderRequest(ctx, p.pluginBootstrap, "package-manager-"+p.method, req, false)
}

// IsInstalledItem sends a single provider-section item to the plugin's is-installed command.
func (p *PluginBasedInstaller) IsInstalledItem(appName string, providerConfig map[string]any) (bool, error) {
	installed, _, err := p.IsInstalledItemVersion(appName, providerConfig)
	return installed, err
}

// IsInstalledItemVersion sends a single provider-section item to the plugin's
// is-installed command and returns whether it is installed along with any
// version reported by the plugin.
func (p *PluginBasedInstaller) IsInstalledItemVersion(appName string, providerConfig map[string]any) (bool, string, error) {
	if p.pluginBootstrap == nil {
		return false, "", fmt.Errorf("plugin bootstrap not initialized")
	}
	raw, err := BuildOptionItem(appName, types.InstallOption{Provider: p.method, Config: providerConfig})
	if err != nil {
		return false, "", err
	}
	req := sdk.NewRequest(sdk.CommandIsInstalled)
	req.Items = []json.RawMessage{raw}
	req.Options.Scope = itemScope(p.context())
	pluginName := "package-manager-" + p.method
	var resp sdk.Response
	err = RunInstalledCheck(p.context(), pluginName, 1, func(queryCtx context.Context) error {
		var runErr error
		resp, runErr = dispatchValidatedProviderRequest(queryCtx, p.pluginBootstrap, pluginName, req, true)
		return runErr
	})
	if err != nil {
		if errors.Is(err, ErrInstalledCheckTimeout) {
			return false, "", err
		}
		return false, "", fmt.Errorf("plugin %s installation check failed: %w", pluginName, err)
	}
	if notesRestarts(pluginName) || (types.InstallOption{Provider: p.method, Config: providerConfig}).IsVisualStudio() {
		NoteStudioCheck(appName, resp)
	}
	if len(resp.MissingItems()) > 0 {
		return false, "", nil
	}
	return true, installedResultVersion(resp), nil
}

// PackageInstallRequest resolves a catalog install command, or packages with
// options, to the install request its provider receives: a manager command such
// as `docker run` is stripped and the options are attached to each item.
func PackageInstallRequest(method, command string, packages, options []string) (sdk.Request, error) {
	request, err := types.ResolvePackageInstall(method, command, packages, options)
	if err != nil {
		return sdk.Request{}, err
	}
	if len(request.Packages) == 0 {
		return sdk.Request{}, fmt.Errorf("no packages specified")
	}
	if verb := providers.Policy(method).Verb; verb != "" && command != "" && len(request.Packages) > 1 {
		// Without the verb nothing tells an image from its command. The command
		// can hold secrets, such as an -e value, so it isn't shown.
		return sdk.Request{}, fmt.Errorf("the %s command has words after %q that could be another image or the container's command; write it as `%s %s [options] IMAGE [COMMAND...]`", method, request.Packages[0], method, verb)
	}
	return buildPackageRequest(sdk.CommandInstall, request.Packages, request.Options, request.Command...)
}

// packageItem is a PackagesItem with the command its container runs.
type packageItem struct {
	sdk.PackagesItem
	Command []string `json:"command,omitempty"`
}

// buildPackageRequest constructs a single v2 Request carrying one item per
// package. containerCommand, if any, runs inside the container it starts.
func buildPackageRequest(command string, packages, options []string, containerCommand ...string) (sdk.Request, error) {
	req := sdk.NewRequest(command)
	optMap, _, scope := sdk.ParseFlagArgs(options)
	if scope != "" {
		req.Options.Scope = scope
	}
	for _, pkg := range packages {
		item := packageItem{
			PackagesItem: sdk.PackagesItem{
				ID:       pkg,
				Packages: []string{pkg},
				Options:  optMap,
			},
			Command: containerCommand,
		}
		raw, err := sdk.MarshalItem(item)
		if err != nil {
			return sdk.Request{}, err
		}
		req.Items = append(req.Items, raw)
	}
	return req, nil
}

// BuildPluginCommandRequest parses a catalog/template plugin command string
// (such as "package-manager-docker@0.1.9 ensure-installed --add-user") into
// plugin name, minimum version, and a v2 sdk.Request whose flags are mapped to
// underscore-keyed settings.
func BuildPluginCommandRequest(command string) (pluginName, minVersion string, req sdk.Request, err error) {
	pluginName, args, err := types.ParsePluginCommand(command)
	if err != nil {
		return "", "", sdk.Request{}, err
	}
	minVersion = types.PluginCommandMinVersion(command)
	req, err = sdk.RequestFromArgs(args[0], args[1:])
	if err != nil {
		return "", "", sdk.Request{}, err
	}
	return pluginName, minVersion, req, nil
}

// executeQuietly runs a read-only plugin query with its output on stderr, so
// commands that print machine-readable results (for example
// `devex status --format json`) keep stdout clean.
func (p *PluginBasedInstaller) executeQuietly(ctx context.Context, pluginName string, req sdk.Request) (sdk.Response, error) {
	q := quietPluginIO()
	return runPlugin(ctx, p.pluginBootstrap, pluginName, req, &q)
}

// packageSelectors keeps only options that identify the installed target.
// ResolvePackageInstall validates and normalizes each method's flags first.
func packageSelectors(method string, options []string) []string {
	var selectors []string
	policy := providers.Policy(method)
	for _, option := range options {
		key, _, _ := strings.Cut(option, "=")
		if key != "" && (key == policy.Selector || key == policy.ScopeOption || key == policy.TargetOption) {
			selectors = append(selectors, option)
		}
	}
	return selectors
}

// catalogPackageArguments returns identifiers for removal and discovery.
func catalogPackageArguments(method, command string) ([]string, error) {
	if method == "script" || providers.Policy(method).ScriptDownload {
		return types.ScriptDownloadPackages(method, command), nil
	}
	request, err := types.ReadPackageInstall(method, command, nil, nil)
	if err != nil {
		return nil, err
	}
	return append(packageSelectors(method, request.Options), request.Packages...), nil
}

// runPluginCommand runs a plugin install method command, such as
// "package-manager-mise ensure-installed", with the caller's terminal.
func runPluginCommand(ctx context.Context, executor pluginExecutor, command string) (sdk.Response, error) {
	plugin, minVersion, req, err := BuildPluginCommandRequest(command)
	if err != nil {
		return sdk.Response{}, err
	}
	if minVersion != "" {
		if ensurer, ok := executor.(pluginVersionEnsurer); ok {
			if _, err := ensurer.EnsurePluginVersionWithContext(ctx, plugin, minVersion); err != nil {
				return sdk.Response{}, err
			}
		}
	}
	defaultIO := sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stderr, Stderr: os.Stderr}
	return runPlugin(ctx, executor, plugin, req, &defaultIO)
}

// RedactPluginCommand returns a plugin install method command safe to log:
// every flag value the plugin marked x-devex-secret is replaced, and when no
// schema can be read, including when no plugin bootstrap is initialized, every
// flag value is.
func RedactPluginCommand(ctx context.Context, command string) string {
	if pluginBootstrap == nil {
		return pluginschema.RedactFlagValues(command)
	}
	return pluginschema.NewChecker(pluginBootstrap.Schemas()).RedactCommand(ctx, command)
}

// RunPluginCommand runs a plugin install method command through the
// initialized plugin bootstrap.
func RunPluginCommand(ctx context.Context, command string) error {
	if pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}
	_, err := runPluginCommand(ctx, pluginBootstrap, command)
	return err
}

// InstallPackages sends a validated v2 request containing all packages in one plugin call.
func (p *PluginBasedInstaller) InstallPackages(ctx context.Context, command string, packages, options []string) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}
	req, err := PackageInstallRequest(p.method, command, packages, options)
	if err != nil {
		return err
	}
	// An option's scope (user or system) travels in ctx, as for structured
	// items; a --scope flag in options wins.
	if scope := itemScope(ctx); scope != "" && req.Options.Scope == "" {
		req.Options.Scope = scope
	}
	_, err = runPlugin(ctx, p.pluginBootstrap, "package-manager-"+p.method, req, nil)
	return err
}

var installerForMethod = GetInstaller

func executeInstallCommand(ctx context.Context, app types.AppConfig, repo types.Repository) error {
	if !providers.Policy(app.InstallMethod).Known {
		return providers.MissingPolicyError(app.InstallMethod)
	}
	if app.IsHookDrivenCurlpipe() {
		log.Info("Executing hook-driven curlpipe installation", "app", app.Name)
		return nil
	}
	installer := installerForMethod(ctx, app.InstallMethod)
	if installer == nil {
		pluginName := "package-manager-" + app.InstallMethod
		if pluginBootstrap != nil {
			if err := pluginBootstrap.PluginDownloadError(pluginName); err != nil {
				return fmt.Errorf("required plugin %s is unavailable: %w", pluginName, err)
			}
		}
		log.Error("Unsupported install method", fmt.Errorf("method: %s", app.InstallMethod))
		return fmt.Errorf("install method '%s' is not supported on this platform", app.InstallMethod)
	}
	log.Info("Executing installer", "method", app.InstallMethod)
	if plugin, ok := installer.(*PluginBasedInstaller); ok {
		if plugin.UsesStructuredItem(ctx, app.ProviderConfig) {
			return plugin.InstallItem(WithItemScope(ctx, app.InstallScope), app.Name, app.ProviderConfig)
		}
		if len(app.Packages) > 0 || len(app.Options) > 0 {
			return plugin.InstallPackages(WithItemScope(ctx, app.InstallScope), app.InstallCommand, app.Packages, app.Options)
		}
	}
	return installer.Install(app.InstallCommand, repo)
}

type itemScopeKey struct{}

// WithItemScope carries an install option's scope (user or system) to the
// provider request for that option.
func WithItemScope(ctx context.Context, scope string) context.Context {
	if scope == "" {
		return ctx
	}
	return context.WithValue(ctx, itemScopeKey{}, scope)
}

func itemScope(ctx context.Context) string {
	scope, _ := ctx.Value(itemScopeKey{}).(string)
	return scope
}

type preInstallHooksKey struct{}

// withPreInstallHooks marks ctx after an app's pre_install hooks ran, so its
// install refreshes the package lists.
func withPreInstallHooks(ctx context.Context) context.Context {
	return context.WithValue(ctx, preInstallHooksKey{}, true)
}

func hasPreInstallHooks(ctx context.Context) bool {
	present, _ := ctx.Value(preInstallHooksKey{}).(bool)
	return present
}

// ListRefreshSettings returns the per-request list-refresh settings for an
// install of provider. When pre_install hooks ran before the install and the
// provider keeps package lists, it forces a refresh and clears any configured
// skip_update because a hook may have added a repository. Otherwise, when lists
// were refreshed up front, it skips a repeat refresh.
func ListRefreshSettings(provider string, preInstallHooks, listsRefreshed bool) map[string]any {
	if preInstallHooks && providers.Policy(provider).RefreshLists {
		return map[string]any{
			"update":      true,
			"skip_update": false,
		}
	}
	if listsRefreshed {
		return map[string]any{"skip_update": true}
	}
	return nil
}

// ItemScopeForTesting returns the scope WithItemScope put in ctx.
func ItemScopeForTesting(ctx context.Context) string {
	return itemScope(ctx)
}

// HasInstalledQuery reports whether the plugin can probe this item. A
// package-only operation has no provider section and passes nil.
func HasInstalledQuery(ctx context.Context, method string, item map[string]any) (bool, error) {
	return hasInstalledQuery(ctx, nil, method, item)
}

func hasInstalledQuery(ctx context.Context, executor pluginExecutor, method string, item map[string]any) (bool, error) {
	if config.IsBuiltinInstallMethod(method) {
		return false, nil
	}
	info, err := providerPluginInfo(ctx, executor, method)
	if err != nil || !info.HasCommand(sdk.CommandIsInstalled) {
		return false, err
	}
	binary, _ := item["installed_binary"].(string)
	return !slices.Contains(info.Capabilities, sdk.CapabilityRequiresInstalledBinary) || strings.TrimSpace(binary) != "", nil
}

// ItemFromOperand asks the selected provider to prepare a catalog section.
// A failed conversion must not silently become a different, generic item.
func ItemFromOperand(ctx context.Context, method, operand string) (map[string]any, error) {
	if pluginBootstrap == nil {
		return nil, errors.New("plugin bootstrap not initialized")
	}
	req, err := buildPackageRequest(sdk.CommandItemFromOperand, []string{operand}, nil)
	if err != nil {
		return nil, err
	}
	resp, err := runPlugin(ctx, pluginBootstrap, providers.PluginPrefix+method, req, nil)
	if err != nil {
		return nil, fmt.Errorf("%s item-from-operand: %w", method, err)
	}
	if len(resp.Results) != 1 || resp.Results[0].Item != operand || resp.Results[0].Status != sdk.StatusPlanned {
		return nil, fmt.Errorf("%s item-from-operand: expected one planned result for %q", method, operand)
	}
	var config map[string]any
	if err := json.Unmarshal(resp.Results[0].Data, &config); err != nil || len(config) == 0 {
		return nil, fmt.Errorf("%s item-from-operand: expected a non-empty JSON object", method)
	}
	return config, nil
}

type packagesInstalledKey struct{}

// WithPackagesInstalled marks an app whose packages a shared batch transaction
// already installed, so InstallApp skips only its install step.
func WithPackagesInstalled(ctx context.Context, appName string) context.Context {
	return context.WithValue(ctx, packagesInstalledKey{}, appName)
}

// PackagesInstalled reports whether WithPackagesInstalled marked this app.
func PackagesInstalled(ctx context.Context, appName string) bool {
	name, ok := ctx.Value(packagesInstalledKey{}).(string)
	return ok && name == appName
}

type providerListsRefreshedKey struct{}

// WithProviderListsRefreshed marks providers whose package lists were already
// refreshed up front in this run, so subsequent per-app installs pass
// skip_update: true and never refresh a second time.
func WithProviderListsRefreshed(ctx context.Context, provider string) context.Context {
	prev, _ := ctx.Value(providerListsRefreshedKey{}).(map[string]bool)
	next := make(map[string]bool, len(prev)+1)
	for k, v := range prev {
		next[k] = v
	}
	next[provider] = true
	return context.WithValue(ctx, providerListsRefreshedKey{}, next)
}

// ProviderListsRefreshed reports whether provider's lists were refreshed up front in ctx.
func ProviderListsRefreshed(ctx context.Context, provider string) bool {
	refreshed, _ := ctx.Value(providerListsRefreshedKey{}).(map[string]bool)
	return refreshed[provider]
}

// InstallCrossPlatformApp installs a cross-platform application using the appropriate OS-specific configuration
func InstallCrossPlatformApp(ctx context.Context, app types.CrossPlatformApp, settings config.CrossPlatformSettings, repo types.Repository) (result error) {
	ctx, finishAudit := state.BeginApplication(ctx, app.Name, "plain", app)
	defer func() { finishAudit(result) }()
	log.Info("Installing cross-platform app", "app", app.Name)

	// Validate that the app is supported on the current platform
	if !app.IsSupported() {
		return fmt.Errorf("app %s is not supported on current platform", app.Name)
	}

	// Validate the app configuration
	if err := app.Validate(); err != nil {
		return fmt.Errorf("app validation failed: %w", err)
	}

	// Convert to AppConfig for direct installation
	appConfig := app.ToLegacyAppConfig()

	// Install the app directly
	return InstallApp(ctx, appConfig, settings, repo)
}

// AppLifecycleOptions configures the shared application installation lifecycle
// executed by RunAppLifecycle.
type AppLifecycleOptions struct {
	// BeforeHooks, when non-nil, runs after system requirements pass and before
	// pre-install hooks (for example to validate provider policy).
	BeforeHooks func(context.Context) error
	// RunHooks executes pre-install and post-install hook lists.
	RunHooks func(ctx context.Context, hooks []types.InstallCommand) error
	// Install executes the package, plugin, or script install stage after
	// pre-install hooks and before config_files and post-install hooks.
	Install func(ctx context.Context) error
	// WrapPreInstallError, WrapInstallError, and WrapPostInstallError format
	// errors returned by their respective stages. When nil, the error is
	// returned unchanged.
	WrapPreInstallError  func(error) error
	WrapInstallError     func(error) error
	WrapPostInstallError func(error) error
}

// ScriptInstallCommand returns the shell command for a provider: script app,
// falling back to space-joined Packages when InstallCommand is empty.
func ScriptInstallCommand(app types.AppConfig) (string, error) {
	command := app.InstallCommand
	if command == "" {
		// The packages form runs its joined packages, as in the TUI.
		command = strings.Join(app.Packages, " ")
	}
	if strings.TrimSpace(command) == "" {
		return "", fmt.Errorf("script option for %s has no command", app.Name)
	}
	return command, nil
}

// RunAppLifecycle runs the shared application installation sequence:
// system requirements -> BeforeHooks -> pre-install hooks -> install ->
// config_files -> post-install hooks, recording each stage with state.AuditStep.
func RunAppLifecycle(ctx context.Context, app types.AppConfig, opts AppLifecycleOptions) error {
	if err := system.CheckApplicationRequirements(ctx, app.Name, app.SystemRequirements, nil); err != nil {
		return err
	}
	if err := homebrew.CheckInstall(app.Name); err != nil {
		return err
	}
	if opts.BeforeHooks != nil {
		if err := opts.BeforeHooks(ctx); err != nil {
			return err
		}
	}

	// Execute pre-install commands
	if err := state.AuditStep(ctx, "pre-install", len(app.PreInstall) > 0, func() error {
		if len(app.PreInstall) == 0 {
			return nil
		}
		return opts.RunHooks(ctx, app.PreInstall)
	}); err != nil {
		if opts.WrapPreInstallError != nil {
			return opts.WrapPreInstallError(err)
		}
		return err
	}
	installCtx := ctx
	if len(app.PreInstall) > 0 {
		installCtx = withPreInstallHooks(ctx)
	}

	// Execute the actual install command
	if err := state.AuditStep(ctx, "install", true, func() error {
		if opts.Install == nil {
			return nil
		}
		return opts.Install(installCtx)
	}); err != nil {
		if opts.WrapInstallError != nil {
			return opts.WrapInstallError(err)
		}
		return err
	}

	// Shared lifecycle stage: package install -> config_files -> post-install hooks.
	// Config-file problems are warnings: the audit step records them as a failed
	// step, but they don't fail the install, unless the app is nothing else.
	var changed error
	filesErr := state.AuditStep(ctx, "config-files", len(app.ConfigFiles) > 0, func() error {
		result := configfiles.Apply(ctx, app.Name, app.ConfigFiles, false, func(message string) {
			if strings.HasPrefix(message, "Warning:") {
				log.Warn(message)
			} else {
				log.Info(message)
			}
		})
		changed = result.Changed
		if len(result.Warnings) > 0 {
			return errors.New(strings.Join(result.Warnings, "; "))
		}
		return nil
	})
	if changed != nil {
		return fmt.Errorf("apply configuration files: %w", changed)
	}
	if filesErr != nil && app.InstallMethod == types.InstallMethodConfig {
		return fmt.Errorf("apply configuration files: %w", filesErr)
	}

	// Execute post-install commands
	if err := state.AuditStep(ctx, "post-install", len(app.PostInstall) > 0, func() error {
		if len(app.PostInstall) == 0 {
			return nil
		}
		return opts.RunHooks(ctx, app.PostInstall)
	}); err != nil {
		if opts.WrapPostInstallError != nil {
			return opts.WrapPostInstallError(err)
		}
		return err
	}

	return nil
}

// InstallManager discovers the launch policy before partitioning a Windows
// install. A failed preparation is reported by the ordinary installer.
func InstallManager(ctx context.Context, apps []types.CrossPlatformApp) *sdk.ExecutableManager {
	if pluginBootstrap == nil || testMode {
		return nil
	}
	manager := pluginBootstrap.GetManager()
	known := manager.ListPluginsWithContext(ctx)
	for _, app := range apps {
		opt := app.SelectedOption()
		name := types.InstallPluginName(opt.Provider, opt.InstallCommand())
		if _, ok := known[name]; !ok {
			_ = PrepareAppPlugin(ctx, app.ToLegacyAppConfig())
		}
	}
	return manager
}

// PrepareAppPlugin ensures the plugin behind app's install option is installed
// and usable before any hooks or theme prompts run. Nothing is needed for
// script and config options, hook-driven curlpipe options, or apps whose package step is
// skipped.
func PrepareAppPlugin(ctx context.Context, app types.AppConfig) error {
	if PackagesInstalled(ctx, app.Name) {
		return nil
	}
	if app.InstallMethod == "" || types.InstallsWithoutPlugin(app.InstallMethod) || app.IsHookDrivenCurlpipe() {
		return nil
	}
	var (
		pluginName string
		minVersion string
		err        error
	)
	if app.InstallMethod == types.InstallMethodPlugin {
		pluginName, minVersion, _, err = BuildPluginCommandRequest(app.InstallCommand)
		if err != nil {
			return err
		}
	} else {
		pluginName = providers.PluginPrefix + app.InstallMethod
	}
	if testMode || providerRequestRunnerForTesting != nil {
		if app.InstallMethod == types.InstallMethodPlugin {
			return nil
		}
		if _, ok := providers.Lookup(app.InstallMethod); !ok {
			return fmt.Errorf("required plugin %s is unavailable: install method '%s' is not supported on this platform", pluginName, app.InstallMethod)
		}
		return nil
	}
	if pluginBootstrap == nil {
		return fmt.Errorf("required plugin %s is unavailable: install method '%s' is not supported on this platform", pluginName, app.InstallMethod)
	}
	if err := pluginBootstrap.CheckEnabled(pluginName); err != nil {
		return err
	}
	if err := pluginBootstrap.PreparePlugin(ctx, pluginName, minVersion); err != nil {
		return fmt.Errorf("required plugin %s is unavailable: %w", pluginName, err)
	}
	return nil
}

// InstallApp installs a single application
func InstallApp(ctx context.Context, app types.AppConfig, settings config.CrossPlatformSettings, repo types.Repository) (result error) {
	ctx, finishAudit := state.BeginApplication(ctx, app.Name, "plain", app)
	defer func() { finishAudit(result) }()
	log.Info("Installing app", "app", app.Name)

	orgPolicy, err := security.LoadOrgPolicy(settings.HomeDir)
	if err != nil {
		return err
	}
	if err := orgPolicy.CheckAppConfig(ctx, app); err != nil {
		return err
	}
	if err := orgPolicy.CheckApproval(ctx); err != nil {
		return err
	}
	if orgPolicy != nil {
		fmt.Fprintf(os.Stderr, "Applying organization policy %s %s (%s)\n", orgPolicy.DisplayName(), orgPolicy.Version, orgPolicy.Source)
	}
	keepawake.Start(ctx)

	var policy utils.InstallHookPolicy
	if err := RunAppLifecycle(ctx, app, AppLifecycleOptions{
		BeforeHooks: func(hookCtx context.Context) error {
			// Establish the provider's safety requirements before executing any hooks.
			if app.InstallMethod != "" && !providers.Policy(app.InstallMethod).Known {
				return providers.MissingPolicyError(app.InstallMethod)
			}
			command := app.InstallCommand
			if app.InstallMethod == "script" {
				var err error
				if command, err = ScriptInstallCommand(app); err != nil {
					return err
				}
			}
			if err := types.CheckInstallCommandSyntax(app.InstallMethod, command); err != nil {
				return fmt.Errorf("install command of %s: %w", app.Name, err)
			}
			// Resolve the same configured policy used by the interactive installer.
			validator, err := settings.GetCommandValidator()
			if err != nil {
				return err
			}
			policy = utils.InstallHookPolicy{Validator: validator, AppName: app.Name}
			// Ensure the provider plugin is installed and usable before any hooks run.
			if err := PrepareAppPlugin(hookCtx, app); err != nil {
				return err
			}
			return CheckAppHookTerminal(hookCtx, app)
		},
		RunHooks: func(hookCtx context.Context, hooks []types.InstallCommand) error {
			return runInstallCommands(hookCtx, hooks, policy)
		},
		WrapPreInstallError: func(err error) error {
			return fmt.Errorf("failed to execute pre-install commands: %w", err)
		},
		Install: func(installCtx context.Context) error {
			if PackagesInstalled(installCtx, app.Name) {
				log.Info("Packages were installed in the batch transaction", "app", app.Name)
				return nil
			}
			if app.InstallMethod == types.InstallMethodConfig {
				return nil
			}
			// A script option's command runs in the CLI's own shell, as in the
			// TUI installer; no package-manager-script plugin exists.
			if app.InstallMethod == "script" {
				command, cmdErr := ScriptInstallCommand(app)
				if cmdErr != nil {
					return cmdErr
				}
				return runInstallCommands(installCtx, []types.InstallCommand{{Shell: command}}, policy)
			}
			return executeInstallCommand(installCtx, app, repo)
		},
		WrapInstallError: func(err error) error {
			return fmt.Errorf("failed to execute install command: %w", err)
		},
		WrapPostInstallError: func(err error) error {
			return fmt.Errorf("failed to execute post-install commands: %w", err)
		},
	}); err != nil {
		return err
	}

	log.Info("App installed successfully", "app", app.Name)
	return nil
}

// CheckScriptCommand reports whether the configured command policy lets
// RunScriptCommand run command.
func CheckScriptCommand(settings config.CrossPlatformSettings, appName, command string) error {
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return err
	}
	_, err = utils.InstallHookPolicy{Validator: validator, AppName: appName}.Check(types.InstallCommand{Shell: command})
	return err
}

// RunScriptCommand runs a script option's shell command, such as its
// uninstall_command, in the CLI's own shell under the configured command
// policy, as InstallApp runs its install command.
func RunScriptCommand(ctx context.Context, settings config.CrossPlatformSettings, appName, command string) error {
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return err
	}
	policy := utils.InstallHookPolicy{Validator: validator, AppName: appName}
	return runInstallCommands(ctx, []types.InstallCommand{{Shell: command}}, policy)
}

func runInstallCommands(ctx context.Context, commands []types.InstallCommand, policies ...utils.InstallHookPolicy) error {
	if len(commands) == 0 {
		return nil
	}
	var policy utils.InstallHookPolicy
	if len(policies) > 0 {
		policy = policies[0]
	}
	log.Info("Starting runInstallCommands", "commands", len(commands))
	if err := utils.RunInstallHooks(ctx, commands, utils.InstallHookRunOptions{
		Policy: policy,
		OnShell: func(script string) {
			log.Info("Executing shell command", "command", script)
		},
		OnShellOutput: func(output string) {
			fmt.Fprint(os.Stdout, output)
		},
		OnShellError: func(err error, output string) error {
			log.Error("Failed to execute shell command", err, "output", output)
			return fmt.Errorf("failed to execute shell command: %w", err)
		},
		OnCopy: func(source, destination string) {
			log.Info("Copying file", "source", source, "destination", destination)
		},
		OnCopyError: func(source, destination string, err error) error {
			log.Error("Failed to copy file", err, "source", source, "destination", destination)
			return fmt.Errorf("failed to copy file from %s to %s: %w", source, destination, err)
		},
		OnUnit: func(line string) { log.Info(line) },
		OnSleep: func(seconds int) {
			log.Info("Sleeping", "seconds", seconds)
		},
	}); err != nil {
		return err
	}

	log.Info("Completed runInstallCommands successfully")
	return nil
}

// MockInstaller is a test-only installer that simulates package manager operations
type MockInstaller struct {
	method string
}

// Install simulates package installation
func (m *MockInstaller) Install(command string, repo types.Repository) error {
	log.Info("Mock install", "method", m.method, "command", command)
	// Simulate successful installation in test mode
	return nil
}

// Uninstall simulates package uninstallation
func (m *MockInstaller) Uninstall(command string, repo types.Repository) error {
	log.Info("Mock uninstall", "method", m.method, "command", command)
	// Simulate successful uninstallation in test mode
	return nil
}

// IsInstalled simulates checking if a package is installed
func (m *MockInstaller) IsInstalled(command string) (bool, error) {
	log.Info("Mock check installed", "method", m.method, "command", command)
	// Simulate package being installed in test mode
	return true, nil
}

func (p *PluginBasedInstaller) context() context.Context {
	ctx := p.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	return ctx
}

// PackageQuery runs a read-only provider query for one package and rejects
// missing or malformed responses instead of interpreting them as no findings.
func PackageQuery(ctx context.Context, method, command, name string) ([]string, error) {
	info, err := ProviderPluginInfo(ctx, method)
	if err != nil {
		return nil, err
	}
	if !info.HasCommand(command) {
		return nil, fmt.Errorf("%s does not support %s", method, command)
	}
	req, err := buildPackageRequest(command, []string{name}, nil)
	if err != nil {
		return nil, err
	}
	lines, err := packageQueryLines(ctx, method, req, name, false)
	if err != nil {
		return nil, err
	}
	return lines, nil
}

// InstalledPackageQuery runs a read-only query for name, one of app's native
// packages, keeping what selects its kind (a Zypper pattern, a Homebrew Cask).
// It omits optional diagnostics for absent plugins and unsupported commands.
// A query that fails part of the way returns what it found with its error.
// Neither discovery nor execution may download plugins. A package manager can
// read its repositories over the network for the answer, so the wait is limited.
func InstalledPackageQuery(ctx context.Context, app types.AppConfig, command, name string) ([]string, error) {
	method := app.InstallMethod
	providerInfoForTesting.mu.RLock()
	infos := providerInfoForTesting.infos
	providerInfoForTesting.mu.RUnlock()
	var info sdk.PluginInfo
	if infos != nil {
		info = infos[method]
	} else if pluginBootstrap != nil {
		info = pluginBootstrap.InstalledPlugins(ctx)[providers.PluginPrefix+method].PluginInfo
	}
	if !info.HasCommand(command) {
		return nil, nil
	}
	req, err := appPackageRequest(ctx, app, command, name)
	if err != nil {
		return nil, err
	}
	return diagnosticWaits.limit(ctx, diagnosticQuery{method: method, command: command}, func(ctx context.Context) ([]string, error) {
		return packageQueryLines(ctx, method, req, name, true)
	})
}

// appPackageRequest addresses one of app's packages the way installing it does:
// as its catalog item, or with the options that select the package kind.
func appPackageRequest(ctx context.Context, app types.AppConfig, command, name string) (sdk.Request, error) {
	if UsesStructuredProviderItem(ctx, app.InstallMethod, app.ProviderConfig) {
		opt := types.InstallOption{Provider: app.InstallMethod, Config: app.ProviderConfig}
		raw, err := BuildOptionItem(name, opt.WithPackages([]string{name}))
		if err != nil {
			return sdk.Request{}, err
		}
		req := sdk.NewRequest(command)
		req.Items = []json.RawMessage{raw}
		return req, nil
	}
	var selectors []string
	if resolved, err := types.ReadPackageInstall(app.InstallMethod, app.InstallCommand, app.Packages, app.Options); err == nil {
		selectors = packageSelectors(app.InstallMethod, resolved.Options)
	}
	return buildPackageRequest(command, []string{name}, selectors)
}

func packageQueryLines(ctx context.Context, method string, req sdk.Request, name string, localOnly bool) ([]string, error) {
	res, err := queryPackageResult(ctx, method, req, name, localOnly)
	var lines []string
	if err != nil {
		if len(res.Data) > 0 && json.Unmarshal(res.Data, &lines) != nil {
			return nil, err
		}
		return lines, err
	}
	if res.Status != sdk.StatusPlanned || json.Unmarshal(res.Data, &lines) != nil || lines == nil {
		return nil, fmt.Errorf("invalid %s result from %s for %s", req.Command, method, name)
	}
	return lines, nil
}

// QueryPackageResult addresses the native package, not its catalog display name.
func QueryPackageResult(ctx context.Context, method, command, name string) (sdk.Result, error) {
	req, err := buildPackageRequest(command, []string{name}, nil)
	if err != nil {
		return sdk.Result{}, err
	}
	req.Options.Scope = itemScope(ctx)
	return queryPackageResult(ctx, method, req, name, false)
}

// queryPackageResult returns the one result for name. When the query failed, the
// result comes with the error, if the plugin sent one.
func queryPackageResult(ctx context.Context, method string, req sdk.Request, name string, localOnly bool) (sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Result{}, err
	}
	pluginName := providers.PluginPrefix + method
	if providerRequestRunnerForTesting == nil && pluginBootstrap == nil {
		return sdk.Result{}, fmt.Errorf("plugin_unavailable: cannot query %s without plugin bootstrap", method)
	}
	// Queries are not schema-checked: installing the item already was.
	var resp sdk.Response
	run := func(ctx context.Context) (err error) {
		q := quietPluginIO()
		switch {
		case providerRequestRunnerForTesting != nil:
			resp, err = providerRequestRunnerForTesting(ctx, method, req)
		case localOnly:
			resp, err = runInstalledPlugin(ctx, pluginBootstrap, pluginName, req, q)
		default:
			resp, err = runPlugin(ctx, pluginBootstrap, pluginName, req, &q)
		}
		return err
	}
	var err error
	if req.Command == sdk.CommandIsInstalled {
		err = RunInstalledCheck(ctx, pluginName, 1, run)
	} else {
		err = run(ctx)
	}
	res, ok := resp.ResultFor(name)
	if err != nil {
		return res, err
	}
	if err = resp.Err(); err != nil {
		return res, err
	}
	if !ok || len(resp.Results) != 1 {
		return sdk.Result{}, fmt.Errorf("%s returned no unique %s result for %s", method, req.Command, name)
	}
	return res, nil
}

// ReinstallPackage repeats the selected install operation without rerunning
// application hooks or replacing the backup rollback is about to restore.
func ReinstallPackage(ctx context.Context, app types.AppConfig, repo types.Repository) error {
	return executeInstallCommand(ctx, app, repo)
}
