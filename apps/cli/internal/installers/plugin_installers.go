package installers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/interaction"
	"github.com/jameswlane/devex/apps/cli/internal/log"
	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

var pluginBootstrap *bootstrap.PluginBootstrap
var testMode bool

// InitializeWithPluginBootstrap initializes the installer system with plugin bootstrap
func InitializeWithPluginBootstrap(pb *bootstrap.PluginBootstrap) {
	pluginBootstrap = pb
	log.Debug("Installer system initialized with plugin bootstrap")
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

// GetAvailableInstallers returns a list of available installer methods for the current platform
func GetAvailableInstallers(ctx context.Context) []string {
	if pluginBootstrap == nil {
		return []string{}
	}

	// Get available package manager plugins
	availablePlugins, err := pluginBootstrap.GetAvailablePlugins(ctx)
	if err != nil {
		// Return empty slice if unable to get plugins
		return []string{}
	}
	var installers []string

	for pluginName := range availablePlugins {
		// Only return package-manager plugins
		if strings.HasPrefix(pluginName, "package-manager-") {
			// Remove the "package-manager-" prefix
			method := strings.TrimPrefix(pluginName, "package-manager-")
			installers = append(installers, method)
		}
	}

	return installers
}

// IsInstallerSupported checks if an installer method is supported on the current platform
func IsInstallerSupported(ctx context.Context, method string) bool {
	// In test mode, support common package managers for testing
	if testMode {
		supportedTestMethods := []string{"apt", "dnf", "pacman", "snap", "brew", "yum", "zypper"}
		for _, supported := range supportedTestMethods {
			if method == supported {
				return true
			}
		}
		return false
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
		return runPluginCommand(p.context(), p.pluginBootstrap, command)
	}
	if p.method != "script" && p.method != "curlpipe" {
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
	_, err = p.pluginBootstrap.RunPlugin(p.context(), "package-manager-"+p.method, req)
	return err
}

// Uninstall executes the plugin uninstall command
func (p *PluginBasedInstaller) Uninstall(command string, repo types.Repository) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}

	if p.method == types.InstallMethodPlugin {
		return runPluginCommand(p.context(), p.pluginBootstrap, command)
	}

	pluginName := "package-manager-" + p.method
	packages, options, err := p.resolveOperationPackages(command)
	if err != nil {
		return err
	}
	req, err := buildPackageRequest(sdk.CommandUninstall, packages, options)
	if err != nil {
		return err
	}
	_, err = p.pluginBootstrap.RunPlugin(p.context(), pluginName, req)
	return err
}

// IsInstalled checks if a package is installed using the plugin
func (p *PluginBasedInstaller) IsInstalled(command string) (bool, error) {
	missing, err := p.MissingPackages(command)
	if err != nil {
		return false, err
	}
	return len(missing) == 0, nil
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
	if p.pluginBootstrap == nil {
		return nil, fmt.Errorf("plugin bootstrap not initialized")
	}
	if !HasInstalledQuery(p.method) {
		return nil, nil
	}

	pluginName := "package-manager-" + p.method
	packages, options, err := p.resolveOperationPackages(command)
	if err != nil {
		return nil, err
	}
	req, err := buildPackageRequest(sdk.CommandIsInstalled, packages, options)
	if err != nil {
		return nil, err
	}

	resp, err := p.executeQuietly(pluginName, req)
	if err != nil {
		return nil, fmt.Errorf("plugin %s installation check failed: %w", pluginName, err)
	}
	return resp.MissingItems(), nil
}

// WithoutPackages returns command with the packages that probe found absent
// left out, keeping its options and order, so removal can skip packages
// already absent. It returns "" when every package probe names is absent.
// When command names other packages or options than probe, absence under
// probe says nothing about command's other packages, so a partial absence
// returns command unchanged; so does any command for methods without an
// installed query.
func (p *PluginBasedInstaller) WithoutPackages(command, probe string, absent []string) (string, error) {
	if !HasInstalledQuery(p.method) || len(absent) == 0 {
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

// queryPackageNames returns the plugin arguments that name command's
// packages, mapping .rpm files to their package names.
func (p *PluginBasedInstaller) queryPackageNames(command string) ([]string, error) {
	packages, err := catalogPackageArguments(p.method, command)
	if err != nil {
		return nil, err
	}
	if p.method == "rpm" {
		return rpmPackageNames(p.context(), packages)
	}
	return packages, nil
}

// readRPMPackageName returns the NAME tag of a local .rpm file. --nomanifest
// and --noglob stop rpm reading a text file as a list of other packages or
// expanding the path, which could name a different package. It is a variable
// so specs can stand in for rpm. Like the plugin's install, it takes only a
// local regular file: rpm would fetch a URL, and a FIFO would block the query.
var readRPMPackageName = func(ctx context.Context, file string) (string, error) {
	if strings.Contains(file, "://") {
		return "", errors.New("it is a URL, not a local file")
	}
	info, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("it is not a regular file")
	}
	cmd := exec.CommandContext(ctx, "rpm", "--query", "--package", "--nomanifest", "--noglob", "--queryformat", "%{NAME}", file)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// rpmPackageNames maps .rpm file paths, which rpm install takes, to the
// package names that rpm is-installed and remove need. Other arguments are
// already package names.
func rpmPackageNames(ctx context.Context, packages []string) ([]string, error) {
	names := make([]string, 0, len(packages))
	for _, pkg := range packages {
		if !strings.HasSuffix(strings.ToLower(pkg), ".rpm") {
			names = append(names, pkg)
			continue
		}
		name, err := readRPMPackageName(ctx, pkg)
		if err == nil && name == "" {
			err = errors.New("the file has no NAME tag")
		}
		if err != nil {
			return nil, fmt.Errorf("cannot read the RPM package name from %s: %w; set uninstall_command to the package name (for example, uninstall_command: mypackage); if DevEx saved the app before you did, remove it with rpm --erase and run devex uninstall --forget <app>", pkg, err)
		}
		names = append(names, name)
	}
	return names, nil
}

// resolveOperationPackages splits command into package names and options for
// uninstall and is-installed requests.
func (p *PluginBasedInstaller) resolveOperationPackages(command string) ([]string, []string, error) {
	if p.method == "script" || p.method == "curlpipe" {
		pkgs, err := catalogPackageArguments(p.method, command)
		return pkgs, nil, err
	}
	request, err := types.ResolvePackageInstall(p.method, command, nil, nil)
	if err != nil {
		return nil, nil, err
	}
	packages := request.Packages
	if p.method == "rpm" {
		if packages, err = rpmPackageNames(p.context(), packages); err != nil {
			return nil, nil, err
		}
	}
	var options []string
	if p.method == "zypper" || p.method == "winget" {
		options = request.Options
	}
	return packages, options, nil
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

// BuildProviderRequest builds a protocol v2 Request carrying one item per app,
// marshalling each app's selected option's provider section as-is.
func BuildProviderRequest(command string, apps []types.CrossPlatformApp) (sdk.Request, error) {
	req := sdk.NewRequest(command)
	for _, app := range apps {
		raw, err := BuildProviderItem(app.Name, app.SelectedOption().Config)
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
	Schemas() *pluginschema.Store
	InstalledPlugins(ctx context.Context) map[string]sdk.PluginMetadata
}

type pluginSettingsSource interface {
	PluginSettings(pluginName string) map[string]any
}

type pluginEnsurer interface {
	EnsurePluginWithContext(ctx context.Context, pluginName string) (sdk.PluginMetadata, error)
}

// EffectivePluginSettings returns the configured provider-forwarded settings
// block for pluginName from the active plugin bootstrap, if initialized.
func EffectivePluginSettings(pluginName string) map[string]any {
	if pluginBootstrap == nil {
		return nil
	}
	return pluginBootstrap.PluginSettings(pluginName)
}

// effectiveRequestSettings merges the configured plugins.<name> block (via
// executor.PluginSettings, if supported) with reqSettings using the same
// request-wins case-insensitive override and CLI-owned key stripping as
// bootstrap.applyPluginSettings.
func effectiveRequestSettings(executor any, pluginName string, rawReqSettings json.RawMessage) (map[string]any, error) {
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
// excluded from validReq.
func ValidateProviderRequest(ctx context.Context, executor any, pluginName string, req sdk.Request) (validReq sdk.Request, validIndices []int, failedResults map[int]sdk.Result, err error) {
	effectiveSettings, err := effectiveRequestSettings(executor, pluginName, req.Settings)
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

func dispatchValidatedProviderRequest(ctx context.Context, executor pluginExecutor, pluginName string, req sdk.Request, quiet bool) (sdk.Response, error) {
	validReq, validIndices, failed, err := ValidateProviderRequest(ctx, executor, pluginName, req)
	if err != nil {
		return sdk.Response{}, markProviderNoResults(err)
	}
	if len(failed) == 0 {
		var resp sdk.Response
		var runErr error
		if ioExec, ok := executor.(pluginIOExecutor); ok && quiet {
			resp, runErr = ioExec.RunPluginWithIO(ctx, pluginName, req, sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr})
		} else {
			resp, runErr = executor.RunPlugin(ctx, pluginName, req)
		}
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

	var pluginResp sdk.Response
	var runErr error
	if quiet {
		if ioExec, ok := executor.(pluginIOExecutor); ok {
			pluginResp, runErr = ioExec.RunPluginWithIO(ctx, pluginName, validReq, sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr})
		} else {
			pluginResp, runErr = executor.RunPlugin(ctx, pluginName, validReq)
		}
	} else {
		pluginResp, runErr = executor.RunPlugin(ctx, pluginName, validReq)
	}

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
		return providerRequestRunnerForTesting(ctx, provider, req)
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
// "packages" and "options", or for apt (which always sends structured items).
func UsesStructuredProviderItem(ctx context.Context, provider string, providerConfig map[string]any) bool {
	return UsesStructuredProviderItemForExecutor(ctx, pluginBootstrap, provider, providerConfig)
}

// UsesStructuredProviderItemForExecutor checks whether providerConfig should be
// dispatched as a structured protocol v2 item, also inspecting executor for
// installed plugin schema metadata when available.
func UsesStructuredProviderItemForExecutor(ctx context.Context, executor any, provider string, providerConfig map[string]any) bool {
	if len(providerConfig) == 0 || provider == "" {
		return false
	}
	switch provider {
	case "curlpipe", "deb", "appimage", "script", types.InstallMethodPlugin, "docker":
		return false
	case "apt":
		return true
	}
	if types.HasStructuredProviderFields(providerConfig) {
		return true
	}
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
	raw, err := BuildProviderItem(appName, providerConfig)
	if err != nil {
		return err
	}
	req := sdk.NewRequest(sdk.CommandInstall)
	req.Items = []json.RawMessage{raw}
	if ProviderListsRefreshed(ctx, p.method) {
		settingsRaw, marshalErr := sdk.MarshalSettings(map[string]any{"skip_update": true})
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

// UninstallItem sends a single provider-section item to the plugin's uninstall command
// and returns the plugin's response so callers can report non-package changes.
func (p *PluginBasedInstaller) UninstallItem(ctx context.Context, appName string, providerConfig map[string]any) (sdk.Response, error) {
	if p.pluginBootstrap == nil {
		return sdk.Response{}, fmt.Errorf("plugin bootstrap not initialized")
	}
	raw, err := BuildProviderItem(appName, providerConfig)
	if err != nil {
		return sdk.Response{}, err
	}
	req := sdk.NewRequest(sdk.CommandUninstall)
	req.Items = []json.RawMessage{raw}
	if !interaction.IsInteractiveMode() {
		ctx = sdk.WithUnattended(ctx)
	}
	return dispatchValidatedProviderRequest(ctx, p.pluginBootstrap, "package-manager-"+p.method, req, false)
}

// IsInstalledItem sends a single provider-section item to the plugin's is-installed command.
func (p *PluginBasedInstaller) IsInstalledItem(appName string, providerConfig map[string]any) (bool, error) {
	if p.pluginBootstrap == nil {
		return false, fmt.Errorf("plugin bootstrap not initialized")
	}
	raw, err := BuildProviderItem(appName, providerConfig)
	if err != nil {
		return false, err
	}
	req := sdk.NewRequest(sdk.CommandIsInstalled)
	req.Items = []json.RawMessage{raw}
	resp, err := dispatchValidatedProviderRequest(p.context(), p.pluginBootstrap, "package-manager-"+p.method, req, true)
	if err != nil {
		return false, fmt.Errorf("plugin package-manager-%s installation check failed: %w", p.method, err)
	}
	return len(resp.MissingItems()) == 0, nil
}

// buildPackageRequest constructs a single v2 Request carrying one PackagesItem per package.
func buildPackageRequest(command string, packages, options []string) (sdk.Request, error) {
	req := sdk.NewRequest(command)
	optMap, _, scope := sdk.ParseFlagArgs(options)
	if scope != "" {
		req.Options.Scope = scope
	}
	for _, pkg := range packages {
		item := sdk.PackagesItem{
			ID:       pkg,
			Packages: []string{pkg},
			Options:  optMap,
		}
		raw, err := sdk.MarshalItem(item)
		if err != nil {
			return sdk.Request{}, err
		}
		req.Items = append(req.Items, raw)
	}
	return req, nil
}

// buildAppImageRequest builds the single install item for an AppImage:
// the download URL and the binary name it installs as.
func buildAppImageRequest(downloadURL, binaryName string, options []string) (sdk.Request, error) {
	req := sdk.NewRequest(sdk.CommandInstall)
	optMap, _, scope := sdk.ParseFlagArgs(options)
	req.Options.Scope = scope
	raw, err := sdk.MarshalItem(sdk.PackagesItem{ID: binaryName, Packages: []string{downloadURL, binaryName}, Options: optMap})
	if err != nil {
		return sdk.Request{}, err
	}
	req.Items = []json.RawMessage{raw}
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
func (p *PluginBasedInstaller) executeQuietly(pluginName string, req sdk.Request) (sdk.Response, error) {
	if ioExec, ok := p.pluginBootstrap.(pluginIOExecutor); ok {
		return ioExec.RunPluginWithIO(p.context(), pluginName, req, sdk.OperationIO{Stdout: os.Stderr, Stderr: os.Stderr})
	}
	return p.pluginBootstrap.RunPlugin(p.context(), pluginName, req)
}

// catalogPackageArguments returns identifiers for removal and discovery; only
// Zypper's --type selection and winget's --scope are meaningful outside
// installation. A machine-scope winget package is then checked and removed at
// the same system scope that installed it.
func catalogPackageArguments(method, command string) ([]string, error) {
	if method == "script" || method == "curlpipe" {
		parts := strings.Fields(command)
		packages := make([]string, 0, len(parts))
		for _, part := range parts {
			if !strings.HasPrefix(part, "-") && part != "sudo" && part != "install" && part != "remove" {
				packages = append(packages, part)
			}
		}
		return packages, nil
	}
	request, err := types.ResolvePackageInstall(method, command, nil, nil)
	if err != nil {
		return nil, err
	}
	if method == "zypper" || method == "winget" {
		return append(request.Options, request.Packages...), nil
	}
	return request.Packages, nil
}

// runPluginCommand runs a plugin install method command, such as
// "package-manager-mise ensure-installed", with the caller's terminal.
func runPluginCommand(ctx context.Context, executor pluginExecutor, command string) error {
	plugin, minVersion, req, err := BuildPluginCommandRequest(command)
	if err != nil {
		return err
	}
	if minVersion != "" {
		if ensurer, ok := executor.(pluginVersionEnsurer); ok {
			if _, err := ensurer.EnsurePluginVersionWithContext(ctx, plugin, minVersion); err != nil {
				return err
			}
		}
	}
	if ioExec, ok := executor.(pluginIOExecutor); ok {
		_, err = ioExec.RunPluginWithIO(ctx, plugin, req, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stderr, Stderr: os.Stderr})
		return err
	}
	_, err = executor.RunPlugin(ctx, plugin, req)
	return err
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
	return runPluginCommand(ctx, pluginBootstrap, command)
}

// InstallPackages sends a validated v2 request containing all packages in one plugin call.
func (p *PluginBasedInstaller) InstallPackages(ctx context.Context, command string, packages, options []string) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}
	request, err := types.ResolvePackageInstall(p.method, command, packages, options)
	if err != nil {
		return err
	}
	if len(request.Packages) == 0 {
		return fmt.Errorf("no packages specified")
	}
	req, err := buildPackageRequest(sdk.CommandInstall, request.Packages, request.Options)
	if err != nil {
		return err
	}
	_, err = p.pluginBootstrap.RunPlugin(ctx, "package-manager-"+p.method, req)
	return err
}

func executeInstallCommand(ctx context.Context, app types.AppConfig, repo types.Repository) error {
	if app.IsHookDrivenCurlpipe() {
		log.Info("Executing hook-driven curlpipe installation", "app", app.Name)
		return nil
	}
	if app.InstallMethod == "curlpipe" && IsReleaseArchive(app.DownloadURL) {
		log.Info("Installing release archive", "app", app.Name, "url", app.DownloadURL)
		return InstallReleaseArchive(ctx, app)
	}
	installer := GetInstaller(ctx, app.InstallMethod)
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
	if app.InstallMethod == "curlpipe" || app.InstallMethod == "deb" || app.InstallMethod == "appimage" {
		return InstallArtifact(ctx, app)
	}

	if plugin, ok := installer.(*PluginBasedInstaller); ok {
		if plugin.UsesStructuredItem(ctx, app.ProviderConfig) {
			return plugin.InstallItem(ctx, app.Name, app.ProviderConfig)
		}
		if len(app.Packages) > 0 || len(app.Options) > 0 {
			return plugin.InstallPackages(ctx, app.InstallCommand, app.Packages, app.Options)
		}
	}
	return installer.Install(app.InstallCommand, repo)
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

// InstallApp installs a single application
func InstallApp(ctx context.Context, app types.AppConfig, settings config.CrossPlatformSettings, repo types.Repository) (result error) {
	ctx, finishAudit := state.BeginApplication(ctx, app.Name, "plain", app)
	defer func() { finishAudit(result) }()
	log.Info("Installing app", "app", app.Name)

	orgPolicy, err := security.LoadOrgPolicy(settings.HomeDir)
	if err != nil {
		return err
	}
	if err := orgPolicy.CheckAppConfig(app); err != nil {
		return err
	}
	if err := orgPolicy.CheckApproval(ctx); err != nil {
		return err
	}
	if orgPolicy != nil {
		fmt.Fprintf(os.Stderr, "Applying organization policy %s %s (%s)\n", orgPolicy.DisplayName(), orgPolicy.Version, orgPolicy.Source)
	}

	if err := system.CheckApplicationRequirements(ctx, app.Name, app.SystemRequirements, nil); err != nil {
		return err
	}

	// Resolve the same configured policy used by the interactive installer.
	validator, err := settings.GetCommandValidator()
	if err != nil {
		return err
	}
	policy := utils.InstallHookPolicy{Validator: validator, AppName: app.Name}

	// Execute pre-install commands
	if err := state.AuditStep(ctx, "pre-install", len(app.PreInstall) > 0, func() error { return runInstallCommands(ctx, app.PreInstall, policy) }); err != nil {
		return fmt.Errorf("failed to execute pre-install commands: %w", err)
	}

	// Execute the actual install command
	if err := state.AuditStep(ctx, "install", true, func() error {
		if PackagesInstalled(ctx, app.Name) {
			log.Info("Packages were installed in the batch transaction", "app", app.Name)
			return nil
		}
		return executeInstallCommand(ctx, app, repo)
	}); err != nil {
		return fmt.Errorf("failed to execute install command: %w", err)
	}

	// Shared lifecycle stage: package install -> config_files -> post-install hooks.
	// Config-file problems are warnings: the audit step records them as a failed
	// step, but they don't fail the install.
	var changed error
	_ = state.AuditStep(ctx, "config-files", len(app.ConfigFiles) > 0, func() error {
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

	// Execute post-install commands
	if err := state.AuditStep(ctx, "post-install", len(app.PostInstall) > 0, func() error { return runInstallCommands(ctx, app.PostInstall, policy) }); err != nil {
		return fmt.Errorf("failed to execute post-install commands: %w", err)
	}

	log.Info("App installed successfully", "app", app.Name)
	return nil
}

func runInstallCommands(ctx context.Context, commands []types.InstallCommand, policies ...utils.InstallHookPolicy) error {
	if len(commands) == 0 {
		return nil
	}
	plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "install-hooks"})
	if err != nil {
		return err
	}
	log.Info("Starting runInstallCommands", "commands", len(commands))

	for _, cmd := range commands {
		if _, err := utils.InstallHookPrivilege(cmd); err != nil {
			return err
		}
		if err := utils.ApplyShellActions(ctx, cmd); err != nil {
			return err
		}
		if cmd.Shell != "" {
			log.Info("Executing shell command", "command", cmd.Shell)
			output, err := utils.ExecInstallHookWithContext(ctx, cmd, policies...)
			if output != "" {
				fmt.Fprint(os.Stdout, output)
			}
			if err != nil {
				log.Error("Failed to execute shell command", err, "output", output)
				return fmt.Errorf("failed to execute shell command: %w", err)
			}
		}

		if cmd.Copy != nil {
			source := utils.ExpandUserPlaceholders(cmd.Copy.Source, *plan.IntendedUser)
			destination := utils.ExpandUserPlaceholders(cmd.Copy.Destination, *plan.IntendedUser)
			log.Info("Copying file", "source", source, "destination", destination)
			if err := utils.CopyUserFileWithContext(ctx, source, destination); err != nil {
				log.Error("Failed to copy file", err, "source", source, "destination", destination)
				return fmt.Errorf("failed to copy file from %s to %s: %w", source, destination, err)
			}
		}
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

// CatalogPackageArguments resolves native package identifiers from a catalog command.
func CatalogPackageArguments(method, command string) ([]string, error) {
	return catalogPackageArguments(method, command)
}

// InstallArtifact dispatches integrity metadata alongside direct artifact arguments.
func InstallArtifact(ctx context.Context, app types.AppConfig) error {
	installer := GetInstaller(ctx, app.InstallMethod)
	if plugin, ok := installer.(*PluginBasedInstaller); ok {
		return plugin.InstallArtifact(ctx, app)
	}

	if installer == nil {
		return fmt.Errorf("artifact installer unavailable: %s", app.InstallMethod)
	}
	if app.DownloadURL != "" && app.InstallMethod != "appimage" {
		return installer.Install(app.DownloadURL, nil)
	}
	return installer.Install(app.InstallCommand, nil)
}

// InstallArtifact preserves metadata and native argv in the plugin request.
func (p *PluginBasedInstaller) InstallArtifact(ctx context.Context, app types.AppConfig) error {
	if p.pluginBootstrap == nil {
		return fmt.Errorf("plugin bootstrap not initialized")
	}
	command := app.InstallCommand
	packages := app.Packages
	options := app.Options
	if app.DownloadURL != "" {
		if app.InstallMethod == "appimage" {
			// An AppImage option may declare [url, binary] in packages, only
			// [binary] alongside options.url, or only options.url.
			if len(packages) == 1 && packages[0] != app.DownloadURL && !strings.Contains(packages[0], "://") {
				packages = []string{app.DownloadURL, packages[0]}
			} else if len(packages) == 0 && command == "" {
				command = app.DownloadURL
			}
		} else {
			// When a URL is declared (e.g. deb, curlpipe, tarball), it is the
			// artifact argument; app.Packages retains the package identity for
			// queries and removal.
			command = app.DownloadURL
			packages = nil
		}
	}
	var err error
	if app.InstallMethod != "curlpipe" {
		request, resolveErr := types.ResolvePackageInstall(app.InstallMethod, command, packages, options)
		if resolveErr != nil {
			return resolveErr
		}
		packages, options = request.Packages, request.Options
	} else if len(packages) == 0 {
		packages, err = catalogPackageArguments(app.InstallMethod, command)
	}
	if err != nil {
		return err
	}
	if len(app.Verification.Arguments()) > 0 && app.InstallMethod != "appimage" && len(packages) != 1 {
		return fmt.Errorf("verification metadata requires exactly one artifact")
	}
	if len(packages) > 0 {
		verification, cleanup, err := PrepareArtifact(ctx, packages[0], app.Verification)
		if err != nil {
			return err
		}
		defer cleanup()
		app.Verification = verification
	}
	var optFlags []string
	optFlags = append(optFlags, app.Verification.Arguments()...)
	if app.InstallMethod == "curlpipe" && app.InstallScope == "user" {
		hasUserFlag := false
		for _, opt := range options {
			if opt == "--user" {
				hasUserFlag = true
				break
			}
		}
		if !hasUserFlag {
			optFlags = append(optFlags, "--user")
		}
	}
	optFlags = append(optFlags, options...)
	var req sdk.Request
	if app.InstallMethod == "appimage" && len(packages) == 2 {
		// An AppImage is one item: its download URL and the binary name.
		req, err = buildAppImageRequest(packages[0], packages[1], optFlags)
	} else {
		req, err = buildPackageRequest(sdk.CommandInstall, packages, optFlags)
	}
	if err != nil {
		return err
	}
	if app.InstallScope != "" && req.Options.Scope == "" {
		req.Options.Scope = app.InstallScope
	}
	if executor, ok := p.pluginBootstrap.(pluginIOExecutor); ok {
		_, err = executor.RunPluginWithIO(ctx, "package-manager-"+app.InstallMethod, req, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stderr, Stderr: os.Stderr})
		return err
	}
	_, err = p.pluginBootstrap.RunPlugin(ctx, "package-manager-"+app.InstallMethod, req)
	return err
}
