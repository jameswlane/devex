package main

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const pluginName = "package-manager-curlpipe"

// targetOS defaults to runtime.GOOS; tests override it via SetTargetOS.
var targetOS = runtime.GOOS

// lockScriptForRead holds a read-only share lock on a downloaded script on
// Windows; tests may replace it to verify lock-failure handling.
var lockScriptForRead = lockScriptFile

var installEnvNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// CurlpipeItem is the provider section of a curlpipe catalog install option.
type CurlpipeItem struct {
	sdk.DownloadItemBase
	URL             string                   `json:"url,omitempty" devex:"source=url,description=URL of the install script or release archive"`
	Verification    sdk.ArtifactVerification `json:"verification,omitempty" devex:"description=Checksum or signature the download must match"`
	Latest          bool                     `json:"latest,omitempty" devex:"description=The URL always serves the vendor's newest release, so upgrade gets it again instead of treating signature_url as a pin"`
	InstalledBinary string                   `json:"installed_binary,omitempty" devex:"description=Executable the install provides; is-installed and upgrade look for it"`
	Destination     string                   `json:"destination,omitempty" devex:"description=Absolute directory a release archive is installed into"`
	ExtractPath     string                   `json:"extract_path,omitempty" devex:"description=Directory inside a release archive that holds what is installed"`
	InstallEnv      map[string]string        `json:"install_env,omitempty" devex:"keys=^[A-Za-z_][A-Za-z0-9_]*$,description=Environment variables passed to the install script"`
	Force           bool                     `json:"force,omitempty" devex:"description=Skip the trusted-domain check for install scripts"`
}

func (i CurlpipeItem) effectiveURLs() []string {
	if i.URL != "" {
		return []string{i.URL}
	}
	if len(i.Packages) > 0 {
		return i.Packages
	}
	if i.ID != "" {
		return []string{i.ID}
	}
	return nil
}

func (i CurlpipeItem) itemID() string {
	if i.ID != "" {
		return i.ID
	}
	if i.URL != "" {
		return i.URL
	}
	if len(i.Packages) > 0 {
		return i.Packages[0]
	}
	return ""
}

// CurlpipeSettings holds provider-wide settings for curlpipe commands.
type CurlpipeSettings struct {
	sdk.SettingsBase
	DryRun bool `json:"dry_run,omitempty" devex:"description=Show what would run without running it"`
	Force  bool `json:"force,omitempty" devex:"description=Skip the trusted-domain check for install scripts"`
}

// CurlpipePlugin implements the Curl Pipe package manager over protocol v2.
type CurlpipePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[CurlpipeItem, CurlpipeSettings]
	logger   sdk.Logger
}

func (p *CurlpipePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[CurlpipeItem, CurlpipeSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleEnsureInstalled)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle(sdk.CommandList, p.handleListTrusted)
	prov.Handle("validate-url", p.handleValidateURL)
	prov.Handle("list-trusted", p.handleListTrusted)
	prov.Handle("preview", p.handlePreview)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *CurlpipePlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *CurlpipePlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *CurlpipePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

type resolvedCurlpipe struct {
	id              string
	url             string
	force           bool
	userScope       bool
	dryRun          bool
	verification    sdk.ArtifactVerification
	latest          bool
	installedBinary string
	destination     string
	extractPath     string
	installEnv      []string
}

func (r resolvedCurlpipe) archive() bool { return isReleaseArchive(r.url) }

func (r resolvedCurlpipe) envSuffix() string {
	if len(r.installEnv) == 0 {
		return ""
	}
	return " with " + strings.Join(r.installEnv, " ")
}

func resolveInstallEnv(id string, env map[string]string) ([]string, error) {
	if len(env) == 0 {
		return nil, nil
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	assignments := make([]string, 0, len(names))
	for _, name := range names {
		if !installEnvNamePattern.MatchString(name) {
			return nil, fmt.Errorf("item %s has invalid install_env name %q: must match ^[A-Za-z_][A-Za-z0-9_]*$", id, name)
		}
		value := env[name]
		if strings.ContainsAny(value, "\x00\n\r") {
			return nil, fmt.Errorf("item %s has invalid install_env value for %s: must not contain NUL bytes or newlines", id, name)
		}
		assignments = append(assignments, name+"="+value)
	}
	return assignments, nil
}

// fixed reports whether the vendor or the catalog says which file the URL
// serves, so an upgrade can tell whether that changed. The signature of an item
// that sets latest proves who made the newest file, not which release it is.
func (r resolvedCurlpipe) fixed() bool {
	if r.verification.ChecksumURL != "" {
		return true
	}
	return !r.latest && sdk.PinOf(r.url, r.verification).IsPinned()
}

// installed reports whether the item is present: its installed_binary when it
// names one, otherwise whether DevEx recorded installing it.
func (r resolvedCurlpipe) installed() (bool, error) {
	if r.installedBinary != "" {
		return binaryInstalled(r.installedBinary, r.destination), nil
	}
	_, ok, err := sdk.InstalledArtifactPin(pluginName, r.id)
	return ok, err
}

func extractCurlpipeItem(cc *sdk.CommandContext, item CurlpipeItem, settings CurlpipeSettings) (resolvedCurlpipe, error) {
	urls := item.effectiveURLs()
	if len(urls) == 0 {
		return resolvedCurlpipe{}, fmt.Errorf("no URL specified for %s", item.itemID())
	}
	if len(urls) > 1 {
		return resolvedCurlpipe{}, fmt.Errorf("item %s names %d URLs; give one url per item", item.itemID(), len(urls))
	}
	// Only the request scope selects user scope: the CLI picks the plugin's
	// privilege from it, so no setting or item field may lower it (#1004).
	res := resolvedCurlpipe{
		id:              item.itemID(),
		url:             urls[0],
		force:           settings.Force || item.Force,
		userScope:       cc != nil && cc.Options.Scope == "user",
		dryRun:          (cc != nil && cc.Options.DryRun) || settings.DryRun,
		verification:    item.Verification,
		latest:          item.Latest,
		installedBinary: item.InstalledBinary,
		destination:     item.Destination,
		extractPath:     item.ExtractPath,
	}
	if _, ok := item.Options["user"]; ok {
		return res, fmt.Errorf("item %s sets options.user, which curlpipe does not support; set scope: user on the install option instead", res.id)
	}
	for key, val := range item.Options {
		b, ok := val.(bool)
		if !ok || !b {
			continue
		}
		switch key {
		case "dry_run":
			res.dryRun = true
		case "force":
			res.force = true
		}
	}
	// Command-line requests (devex plugin run) carry verification as flags.
	verification, err := sdk.VerificationFromOptions(res.verification, item.Options)
	if err != nil {
		return res, err
	}
	res.verification = verification
	if res.latest && res.verification.SHA256 != "" {
		return res, fmt.Errorf("item %s sets both latest and verification.sha256; a fixed checksum can't match every new release, so remove one of them", res.id)
	}
	installEnv, err := resolveInstallEnv(res.id, item.InstallEnv)
	if err != nil {
		return res, err
	}
	res.installEnv = installEnv
	return res, nil
}

func (p *CurlpipePlugin) resolveItems(cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]resolvedCurlpipe, error) {
	if len(items) == 0 {
		return nil, fmt.Errorf("no URLs specified for installation")
	}
	resolved := make([]resolvedCurlpipe, 0, len(items))
	for _, item := range items {
		r, err := extractCurlpipeItem(cc, item, settings)
		if err != nil {
			return nil, err
		}
		if err := p.ValidateScriptURL(r.url); err != nil {
			return nil, fmt.Errorf("invalid URL '%s': %w", r.url, err)
		}
		if r.archive() {
			if len(r.installEnv) > 0 {
				return nil, fmt.Errorf("item %s sets install_env, which is not supported for release archives", r.id)
			}
			if err := validateReleaseArchive(r); err != nil {
				return nil, err
			}
		} else {
			if err := validateScriptPlatform(r.url); err != nil {
				return nil, err
			}
			if !r.force {
				if err := p.validateTrustedDomain(r.url); err != nil {
					return nil, fmt.Errorf("untrusted domain for URL '%s': %w (use --force to skip validation)", r.url, err)
				}
			}
		}
		resolved = append(resolved, r)
	}
	return resolved, nil
}

// handleEnsureInstalled installs only the items that are not present yet.
func (p *CurlpipePlugin) handleEnsureInstalled(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]sdk.Result, error) {
	resolved, err := p.resolveItems(cc, items, settings)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(resolved))
	for _, r := range resolved {
		present := false
		if r.installedBinary != "" {
			present = binaryInstalled(r.installedBinary, r.destination)
		}
		if present {
			results = append(results, sdk.Result{Item: r.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		result, err := p.installOne(ctx, cc, r)
		results = append(results, result)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

// handleUpgrade reinstalls an item pinned by checksum or signature when the
// catalog moved it to a new pin, and re-runs unpinned install scripts, which
// fetch the vendor's latest release.
func (p *CurlpipePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]sdk.Result, error) {
	resolved, err := p.resolveItems(cc, items, settings)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(resolved))
	for _, r := range resolved {
		if r.fixed() {
			installed, err := r.installed()
			if err != nil {
				return results, err
			}
			pin := sdk.PinOf(r.url, r.verification)
			if installed {
				if pin, err = sdk.LatestPin(ctx, r.url, r.verification, sdk.FetchOptionsFrom(cc)); err != nil {
					return results, fmt.Errorf("failed to check %s for an upgrade: %w", r.id, err)
				}
			}
			decision, err := sdk.DecideArtifactUpgrade(pluginName, r.id, pin, installed)
			if err != nil {
				return results, err
			}
			switch decision {
			case sdk.UpgradeNotInstalled:
				results = append(results, sdk.Result{Item: r.id, Status: sdk.StatusNotInstalled})
				continue
			case sdk.UpgradeSkip:
				results = append(results, sdk.Result{Item: r.id, Status: sdk.StatusAlreadyInstalled})
				continue
			}
		} else if r.archive() {
			installed, err := r.installed()
			if err != nil {
				return results, err
			}
			if !installed {
				results = append(results, sdk.Result{Item: r.id, Status: sdk.StatusNotInstalled})
				continue
			}
		}
		result, err := p.installOne(ctx, cc, r)
		if result.Status == sdk.StatusInstalled {
			result.Status = sdk.StatusUpgraded
		}
		results = append(results, result)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

// handleInstall downloads and verifies each item's script or release archive,
// then runs or unpacks it.
func (p *CurlpipePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := p.resolveItems(cc, items, settings)
	if err != nil {
		return nil, err
	}
	results := make([]sdk.Result, 0, len(resolved))
	for _, r := range resolved {
		result, err := p.installOne(ctx, cc, r)
		results = append(results, result)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func (p *CurlpipePlugin) installOne(ctx context.Context, cc *sdk.CommandContext, r resolvedCurlpipe) (sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Result{Item: r.id, Status: sdk.StatusFailed}, err
	}
	if r.dryRun {
		// DevEx asks for a dry run before it removes the version another channel
		// installed, so this must refuse what the install would refuse.
		fetch := sdk.FetchOptionsFrom(cc)
		if fetch.Offline && (fetch.NoCache || !sdk.ArtifactAvailableOffline(ctx, r.verification)) {
			err := fmt.Errorf("%s can't be installed offline: it needs a cached download that only verification.sha256 checks", r.id)
			return sdk.Result{Item: r.id, Status: sdk.StatusFailed, Error: err.Error()}, err
		}
		p.logger.Printf("[DRY RUN] Would install %s from: %s%s\n", r.id, r.url, r.envSuffix())
		if r.verification.ChecksumURL != "" {
			p.logger.Printf("[DRY RUN] Would check it against checksum file: %s\n", sdk.ShownURL(r.verification.ChecksumURL))
		}
		if r.verification.SignatureURL != "" {
			if r.verification.Fingerprint != "" {
				p.logger.Printf("[DRY RUN] Would verify signature from: %s (fingerprint %s)\n", sdk.ShownURL(r.verification.SignatureURL), r.verification.Fingerprint)
			} else {
				p.logger.Printf("[DRY RUN] Would verify signature from: %s\n", sdk.ShownURL(r.verification.SignatureURL))
			}
		}
		return sdk.Result{Item: r.id, Status: sdk.StatusPlanned}, nil
	}
	kind, action := "script", "executed"
	var verified sdk.VerificationResult
	var err error
	if r.archive() {
		kind, action = "archive", "extracted"
		cc.Progress(r.id, fmt.Sprintf("Installing release archive %s", r.url), 50)
		verified, err = installReleaseArchive(ctx, cc, r)
	} else {
		cc.Progress(r.id, fmt.Sprintf("Executing script from: %s", r.url), 50)
		verified, err = p.runScript(ctx, cc, r)
	}
	if err != nil {
		return sdk.Result{Item: r.id, Status: sdk.StatusFailed, Error: err.Error()}, err
	}
	if err := sdk.RecordArtifactPin(pluginName, r.id, sdk.InstalledPin(r.url, r.verification, verified)); err != nil {
		p.logger.Warning("could not record the installed artifact for %s: %v", r.id, err)
	}
	p.logger.Success("Installed %s from %s", r.id, r.url)
	return sdk.Result{
		Item:    r.id,
		Status:  sdk.StatusInstalled,
		Changes: []sdk.Change{{Kind: kind, Action: action, Name: r.id, Detail: verified.Detail()}},
	}, nil
}

// scriptTempPattern returns the temp-file pattern for a downloaded install
// script. PowerShell -File requires a .ps1 suffix on Windows.
func scriptTempPattern(prefix string) string {
	if targetOS == "windows" {
		return prefix + "-*.ps1"
	}
	return prefix + "-*.sh"
}

// scriptInterpreter returns the interpreter and argv for running a downloaded
// install script on targetOS.
func scriptInterpreter(scriptPath string) (string, []string) {
	if targetOS == "windows" {
		return "powershell.exe", []string{
			"-NoProfile",
			"-NonInteractive",
			"-ExecutionPolicy", "Bypass",
			"-File", scriptPath,
		}
	}
	return "bash", []string{scriptPath}
}

// resetWindowsPowerShellModulePath drops a PSModulePath inherited from the
// caller before powershell.exe (Windows PowerShell 5.1) runs a script. When
// DevEx starts from a PowerShell 7 terminal, PSModulePath lists PowerShell 7's
// module folders first; Windows PowerShell then loads modules it cannot use and
// built-in commands such as Get-FileHash fail. Without the variable, Windows
// PowerShell builds its own default module path. The plugin process runs one
// request, so changing its environment affects only the script it starts.
func resetWindowsPowerShellModulePath() {
	if targetOS == "windows" {
		_ = os.Unsetenv("PSModulePath")
	}
}

// validateScriptPlatform rejects script URLs whose file extension belongs to
// the other shell family so a POSIX .sh script is never handed to PowerShell
// and a .ps1 script is never handed to bash.
func validateScriptPlatform(scriptURL string) error {
	parsed, err := url.Parse(scriptURL)
	if err != nil {
		return fmt.Errorf("invalid URL '%s': %w", scriptURL, err)
	}
	ext := strings.ToLower(path.Ext(parsed.Path))
	if targetOS == "windows" && ext == ".sh" {
		return fmt.Errorf("POSIX shell script '%s' cannot run under PowerShell on Windows", scriptURL)
	}
	if targetOS != "windows" && ext == ".ps1" {
		return fmt.Errorf("PowerShell script '%s' cannot run under bash on %s", scriptURL, targetOS)
	}
	return nil
}

// runScript downloads, verifies and runs one install script.
func (p *CurlpipePlugin) runScript(ctx context.Context, cc *sdk.CommandContext, r resolvedCurlpipe) (verified sdk.VerificationResult, err error) {
	tempFile, err := os.CreateTemp("", scriptTempPattern("curlpipe-install"))
	if err != nil {
		return verified, fmt.Errorf("failed to create temp file for script: %w", err)
	}
	tempPath := tempFile.Name()
	_ = tempFile.Close()
	var scriptLock io.Closer
	defer func() {
		if scriptLock != nil {
			_ = scriptLock.Close()
		}
		_ = os.Remove(tempPath)
	}()

	// Only a SHA256 can be checked again once a cached copy is locked, so a
	// script with another check is always downloaded, locked and then checked.
	options := sdk.FetchOptionsFrom(cc)
	if targetOS == "windows" && !options.Offline && (r.verification.SignatureURL != "" || r.verification.ChecksumURL != "") {
		options.NoCache = true
	}
	downloaded := false
	verified, err = sdk.FetchArtifact(ctx, r.url, tempPath, r.verification, options, func(ctx context.Context, source, destination string) error {
		// Release the previous read-only share lock before overwriting tempPath
		// on a signature-mismatch retry.
		if scriptLock != nil {
			_ = scriptLock.Close()
			scriptLock = nil
		}
		if !p.IsAvailable() {
			return fmt.Errorf("curl is not available on this system")
		}
		if err := downloadArtifact(ctx, source, destination); err != nil {
			return fmt.Errorf("failed to download script from '%s': %w", source, err)
		}
		lock, err := lockScriptForRead(destination)
		if err != nil {
			return fmt.Errorf("failed to lock script before verification: %w", err)
		}
		scriptLock = lock
		downloaded = true
		return nil
	})
	if err != nil {
		return verified, err
	}
	if !downloaded {
		lock, err := lockScriptForRead(tempPath)
		if err != nil {
			return verified, fmt.Errorf("failed to lock cached script before verification: %w", err)
		}
		scriptLock = lock
		if scriptLock != nil {
			if _, err := sdk.VerifyArtifact(ctx, tempPath, sdk.ArtifactVerification{
				Policy: "required",
				SHA256: r.verification.SHA256,
			}); err != nil {
				return verified, fmt.Errorf("cached script verification failed after locking: %w", err)
			}
		}
	}
	fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)

	interp, args := scriptInterpreter(tempPath)
	resetWindowsPowerShellModulePath()
	if r.userScope && targetOS != "windows" {
		// #nosec G302 -- public install script must be readable by the invoking user
		if err := os.Chmod(tempPath, 0o644); err != nil {
			return verified, fmt.Errorf("failed to make script readable for the invoking user: %w", err)
		}
	}
	defer p.recordUserPath(r)()
	if len(r.installEnv) > 0 {
		scope := sdk.ScopeSystem
		if r.userScope {
			scope = sdk.ScopeUser
		} else if targetOS == "darwin" {
			// The macOS administrator prompt runs the command without
			// ExecutionRequest.Env.
			args = append(append(slices.Clone(r.installEnv), interp), args...)
			interp = "env"
		}
		err := sdk.RunOperation(ctx, sdk.ExecutionRequest{
			Privilege: sdk.OperationPrivilege{Scope: scope},
			Name:      interp,
			Args:      args,
			Env:       r.installEnv,
		}, sdk.OperationIO{Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr})
		if err != nil {
			return verified, fmt.Errorf("failed to execute script from '%s': %w", r.url, err)
		}
		return verified, nil
	}
	if r.userScope {
		if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, interp, args...); err != nil {
			return verified, fmt.Errorf("failed to execute script from '%s': %w", r.url, err)
		}
		return verified, nil
	}
	if targetOS == "windows" {
		if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, interp, args...); err != nil {
			return verified, fmt.Errorf("failed to execute script from '%s': %w", r.url, err)
		}
		return verified, nil
	}
	if err := sdk.ExecCommandWithContext(ctx, true, interp, args...); err != nil {
		return verified, fmt.Errorf("failed to execute script from '%s': %w", r.url, err)
	}
	return verified, nil
}

// handleUninstall handles removal requests (manual removal required for curlpipe).
func (p *CurlpipePlugin) handleUninstall(ctx context.Context, _ *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var apps []string
	for _, item := range items {
		apps = append(apps, item.effectiveURLs()...)
	}
	if len(apps) == 0 {
		return nil, fmt.Errorf("no applications specified")
	}

	for _, app := range apps {
		if err := p.validateAppName(app); err != nil {
			return nil, fmt.Errorf("invalid application name '%s': %w", app, err)
		}
	}

	return nil, &sdk.ManualRemovalRequiredError{Applications: apps}
}

// handleIsInstalled reports an item installed when its installed_binary is
// present. Without one curlpipe cannot tell, so the item reads as missing.
func (p *CurlpipePlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no applications specified")
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		status := sdk.StatusNotInstalled
		installed, err := binaryInstalledForScope(item.InstalledBinary, item.Destination, cc.Options.Scope)
		if err != nil {
			return nil, err
		}
		if installed {
			status = sdk.StatusInstalled
		}
		results = append(results, sdk.Result{Item: item.itemID(), Status: status})
	}
	return results, nil
}

// handleValidateURL validates URLs for installation.
func (p *CurlpipePlugin) handleValidateURL(ctx context.Context, _ *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var urls []string
	for _, item := range items {
		urls = append(urls, item.effectiveURLs()...)
	}
	if len(urls) == 0 {
		return nil, fmt.Errorf("no URL specified")
	}

	results := make([]sdk.Result, 0, len(urls))
	for _, scriptURL := range urls {
		if err := p.ValidateScriptURL(scriptURL); err != nil {
			p.logger.Printf("❌ %s: Invalid URL format - %v\n", scriptURL, err)
			results = append(results, sdk.Result{Item: scriptURL, Status: sdk.StatusSkipped})
			continue
		}

		if err := p.validateTrustedDomain(scriptURL); err != nil {
			p.logger.Printf("⚠️ %s: Untrusted domain - %v\n", scriptURL, err)
		} else {
			p.logger.Printf("✅ %s: Trusted domain\n", scriptURL)
		}
		results = append(results, sdk.Result{Item: scriptURL, Status: sdk.StatusInstalled})
	}

	return results, nil
}

// handleListTrusted lists all trusted domains.
func (p *CurlpipePlugin) handleListTrusted(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) > 0 {
		return nil, fmt.Errorf("%s takes no arguments", cc.Request.Command)
	}
	p.logger.Printf("Trusted domains for curl pipe installations:\n")
	trustedDomains := p.GetTrustedDomains()
	for i, domain := range trustedDomains {
		p.logger.Printf("%d. %s\n", i+1, domain)
	}
	p.logger.Printf("\nNote: Use --force flag to bypass domain validation (use with extreme caution)\n")
	return []sdk.Result{{Item: "curlpipe", Status: sdk.StatusInstalled}}, nil
}

func (p *CurlpipePlugin) handleDescribe(_ context.Context, cc *sdk.CommandContext, targetCommand string, items []CurlpipeItem, settings CurlpipeSettings) (sdk.Description, error) {
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled, sdk.CommandUpgrade:
		if len(items) == 0 {
			return sdk.Description{}, fmt.Errorf("no URLs specified for installation")
		}
		desc := sdk.Description{
			SchemaVersion: sdk.DescriptionSchemaVersion,
			Plugin:        "package-manager-curlpipe",
			Command:       targetCommand,
			Actions:       []sdk.PlannedAction{},
		}
		resolved, err := p.resolveItems(cc, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, r := range resolved {
			scope := sdk.ScopeSystem
			if r.userScope {
				scope = sdk.ScopeUser
			}
			desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{URL: r.url, Verification: r.verification})
			if r.archive() {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionShell,
					Target: r.destination,
					Scope:  scope,
					Detail: fmt.Sprintf("Download release archive %s and install it into %s", r.url, r.destination),
				})
				continue
			}
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionShell,
				Target: r.url,
				Scope:  scope,
				Detail: fmt.Sprintf("Download and execute install script from %s%s", r.url, r.envSuffix()),
			})
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}
