package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

// CurlpipeItem is the per-item payload accepted by the curlpipe plugin.
type CurlpipeItem struct {
	sdk.PackagesItem
	URL                string `json:"url,omitempty"`
	Force              bool   `json:"force,omitempty"`
	User               bool   `json:"user,omitempty"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	VerificationPolicy string `json:"verification_policy,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	SignatureURL       string `json:"signature_url,omitempty"`
	PublicKey          string `json:"public_key,omitempty"`
	SignerFingerprint  string `json:"signer_fingerprint,omitempty"`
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
	DryRun             bool   `json:"dry_run,omitempty"`
	Force              bool   `json:"force,omitempty"`
	User               bool   `json:"user,omitempty"`
	ArtifactPath       string `json:"artifact_path,omitempty"`
	VerificationPolicy string `json:"verification_policy,omitempty"`
	SHA256             string `json:"sha256,omitempty"`
	SignatureURL       string `json:"signature_url,omitempty"`
	PublicKey          string `json:"public_key,omitempty"`
	SignerFingerprint  string `json:"signer_fingerprint,omitempty"`
}

// CurlpipePlugin implements the Curl Pipe package manager over protocol v2.
type CurlpipePlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[CurlpipeItem, CurlpipeSettings]
	logger   sdk.Logger
}

func (p *CurlpipePlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[CurlpipeItem, CurlpipeSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleInstall)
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

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *CurlpipePlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

type resolvedCurlpipe struct {
	id           string
	urls         []string
	force        bool
	userScope    bool
	dryRun       bool
	verification sdk.ArtifactVerification
}

func extractCurlpipeItem(cc *sdk.CommandContext, item CurlpipeItem, settings CurlpipeSettings) (resolvedCurlpipe, error) {
	res := resolvedCurlpipe{
		id:        item.itemID(),
		urls:      item.effectiveURLs(),
		force:     settings.Force || item.Force,
		userScope: (cc != nil && cc.Options.Scope == "user") || settings.User || item.User,
		dryRun:    (cc != nil && cc.Options.DryRun) || settings.DryRun,
		verification: sdk.ArtifactVerification{
			CachedPath:    firstNonEmpty(item.ArtifactPath, settings.ArtifactPath),
			Policy:        firstNonEmpty(item.VerificationPolicy, settings.VerificationPolicy),
			SHA256:        firstNonEmpty(item.SHA256, settings.SHA256),
			SignatureURL:  firstNonEmpty(item.SignatureURL, settings.SignatureURL),
			PublicKeyPath: firstNonEmpty(item.PublicKey, settings.PublicKey),
			Fingerprint:   firstNonEmpty(item.SignerFingerprint, settings.SignerFingerprint),
		},
	}

	for key, val := range item.Options {
		switch key {
		case "dry_run":
			if b, ok := val.(bool); ok && b {
				res.dryRun = true
			}
		case "force":
			if b, ok := val.(bool); ok && b {
				res.force = true
			}
		case "user":
			if b, ok := val.(bool); ok && b {
				res.userScope = true
			}
		case "artifact_path":
			if s, ok := val.(string); ok {
				res.verification.CachedPath = s
			}
		case "verification_policy":
			if s, ok := val.(string); ok {
				res.verification.Policy = s
			}
		case "sha256":
			if s, ok := val.(string); ok {
				res.verification.SHA256 = s
			}
		case "signature_url":
			if s, ok := val.(string); ok {
				res.verification.SignatureURL = s
			}
		case "public_key":
			if s, ok := val.(string); ok {
				res.verification.PublicKeyPath = s
			}
		case "signer_fingerprint", "fingerprint":
			if s, ok := val.(string); ok {
				res.verification.Fingerprint = s
			}
		}
	}

	if res.verification.Policy != "" && res.verification.Policy != "required" && res.verification.Policy != "optional" {
		return res, fmt.Errorf("unknown verification policy %q", res.verification.Policy)
	}
	if res.verification.CachedPath != "" && res.verification.SHA256 == "" {
		return res, fmt.Errorf("--artifact-path requires a pinned --sha256")
	}
	return res, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (p *CurlpipePlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]sdk.Result, error) {
	results, err := p.handleInstall(ctx, cc, items, settings)
	if err != nil {
		return results, err
	}
	for i := range results {
		if results[i].Status == sdk.StatusInstalled {
			results[i].Status = sdk.StatusUpgraded
		}
	}
	return results, nil
}

// handleInstall executes installation scripts from URLs.
func (p *CurlpipePlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []CurlpipeItem, settings CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no URLs specified for installation")
	}

	resolved := make([]resolvedCurlpipe, 0, len(items))
	var allURLs []string
	hasVerification := false
	for _, item := range items {
		r, err := extractCurlpipeItem(cc, item, settings)
		if err != nil {
			return nil, err
		}
		if len(r.urls) == 0 {
			return nil, fmt.Errorf("no URLs specified for installation")
		}
		if len(r.verification.Arguments()) > 0 {
			hasVerification = true
		}
		allURLs = append(allURLs, r.urls...)
		resolved = append(resolved, r)
	}

	if len(allURLs) == 0 {
		return nil, fmt.Errorf("no URLs specified for installation")
	}
	if hasVerification && len(allURLs) != 1 {
		return nil, fmt.Errorf("verification metadata requires exactly one artifact")
	}

	// Validate all URLs first
	for _, r := range resolved {
		for _, scriptURL := range r.urls {
			if err := p.ValidateScriptURL(scriptURL); err != nil {
				return nil, fmt.Errorf("invalid URL '%s': %w", scriptURL, err)
			}
			if !r.force {
				if err := p.validateTrustedDomain(scriptURL); err != nil {
					return nil, fmt.Errorf("untrusted domain for URL '%s': %w (use --force to skip validation)", scriptURL, err)
				}
			}
		}
	}

	p.logger.Printf("Executing installation scripts: %s\n", strings.Join(allURLs, ", "))

	results := make([]sdk.Result, 0, len(resolved))
	for _, r := range resolved {
		if r.dryRun {
			for _, scriptURL := range r.urls {
				p.logger.Printf("[DRY RUN] Would execute script from: %s\n", scriptURL)
			}
			results = append(results, sdk.Result{
				Item:   r.id,
				Status: sdk.StatusPlanned,
			})
			continue
		}

		for _, scriptURL := range r.urls {
			if r.verification.CachedPath == "" && !p.IsAvailable() {
				return results, fmt.Errorf("curl is not available on this system")
			}

			cc.Progress(r.id, fmt.Sprintf("Executing script from: %s", scriptURL), 50)
			p.logger.Printf("Executing script from: %s\n", scriptURL)

			tempFile, err := os.CreateTemp("", "curlpipe-install-*.sh")
			if err != nil {
				return results, fmt.Errorf("failed to create temp file for script: %w", err)
			}
			tempPath := tempFile.Name()
			_ = tempFile.Close()

			execErr := func() error {
				defer func() { _ = os.Remove(tempPath) }()

				if r.verification.CachedPath != "" {
					if err := sdk.CopyCachedArtifact(ctx, r.verification.CachedPath, tempPath); err != nil {
						return err
					}
				} else if err := sdk.ExecCommandWithContext(ctx, false, "curl", "-fsSL", "-o", tempPath, "--", scriptURL); err != nil {
					return fmt.Errorf("failed to download script from '%s': %w", scriptURL, err)
				}

				verified, err := sdk.VerifyArtifact(ctx, tempPath, r.verification)
				if err != nil {
					return fmt.Errorf("download integrity verification failed: %w", err)
				}
				fmt.Fprintf(os.Stderr, "Download verification: checksum=%t signature=%t (false means skipped)\n", verified.ChecksumVerified, verified.SignatureVerified)

				if r.userScope {
					// #nosec G302 -- public install script must be readable by the invoking user
					if err := os.Chmod(tempPath, 0o644); err != nil {
						return fmt.Errorf("failed to make script readable for the invoking user: %w", err)
					}
					if err := sdk.ExecOperationWithContext(ctx, sdk.OperationPrivilege{Scope: sdk.ScopeUser}, "bash", tempPath); err != nil {
						return fmt.Errorf("failed to execute script from '%s': %w", scriptURL, err)
					}
				} else {
					if err := sdk.ExecCommandWithContext(ctx, true, "bash", tempPath); err != nil {
						return fmt.Errorf("failed to execute script from '%s': %w", scriptURL, err)
					}
				}
				return nil
			}()
			if execErr != nil {
				return results, execErr
			}

			p.logger.Success("Successfully executed script from %s", scriptURL)
			appName := p.extractAppNameFromURL(scriptURL)
			p.logger.Debug(fmt.Sprintf("Tracking installation: %s", appName))
		}

		results = append(results, sdk.Result{
			Item:   r.id,
			Status: sdk.StatusInstalled,
			Changes: []sdk.Change{{
				Kind:   "script",
				Action: "executed",
				Name:   r.id,
			}},
		})
	}

	return results, nil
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

func (p *CurlpipePlugin) handleIsInstalled(ctx context.Context, _ *sdk.CommandContext, items []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("no applications specified")
	}
	results := make([]sdk.Result, 0, len(items))
	for _, item := range items {
		results = append(results, sdk.Result{
			Item:   item.itemID(),
			Status: sdk.StatusNotInstalled,
		})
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
func (p *CurlpipePlugin) handleListTrusted(ctx context.Context, _ *sdk.CommandContext, _ []CurlpipeItem, _ CurlpipeSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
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
		for _, item := range items {
			r, err := extractCurlpipeItem(cc, item, settings)
			if err != nil {
				return sdk.Description{}, err
			}
			scope := sdk.ScopeSystem
			if r.userScope {
				scope = sdk.ScopeUser
			}
			for _, scriptURL := range r.urls {
				if err := p.ValidateScriptURL(scriptURL); err != nil {
					return sdk.Description{}, fmt.Errorf("invalid URL '%s': %w", scriptURL, err)
				}
				if !r.force {
					if err := p.validateTrustedDomain(scriptURL); err != nil {
						return sdk.Description{}, fmt.Errorf("untrusted domain for URL '%s': %w (use --force to skip validation)", scriptURL, err)
					}
				}
				desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{
					URL:          scriptURL,
					Verification: r.verification,
				})
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionShell,
					Target: scriptURL,
					Scope:  scope,
					Detail: fmt.Sprintf("Download and execute install script from %s", scriptURL),
				})
			}
		}
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}
