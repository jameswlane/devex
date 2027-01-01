package main

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

var version = "dev" // Set by goreleaser

var (
	userScope = &sdk.OperationPrivilege{Scope: sdk.ScopeUser}
	scoopEnv  = []string{"GIT_TERMINAL_PROMPT=0", "GCM_INTERACTIVE=never"}
)

// ScoopPlugin implements the Scoop package manager for Windows over protocol v2.
type ScoopPlugin struct {
	*sdk.PackageManagerPlugin
	provider *sdk.Provider[ScoopItem, ScoopSettings]
}

// NewScoopPlugin creates a new Scoop plugin wired for protocol v2.
func NewScoopPlugin() *ScoopPlugin {
	info := sdk.PluginInfo{
		Catalog:     sdk.CatalogFromMetadata(metadataYAML),
		APIVersion:  sdk.APIVersion,
		Name:        "package-manager-scoop",
		Version:     version,
		Description: "Scoop command-line installer for Windows",
		Author:      "DevEx Team",
		Repository:  "https://github.com/jameswlane/devex",
		Tags:        []string{"package-manager", "scoop", "windows"},
		Provides:    []string{"scoop"},
		Roles:       []string{"system-packages"},
		Requires:    []string{},
		Schemas:     []string{"item", "settings"},
		Commands: []sdk.PluginCommand{
			{
				Name:        sdk.CommandEnsureInstalled,
				Description: "Ensure Scoop packages are installed for the current user",
				Usage:       "Ensure configured buckets and install any missing Scoop packages",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandInstall,
				Description: "Install packages with Scoop for the current user",
				Usage:       "Install packages (scoop install --no-update-scoop <bucket>/<app>) after ensuring declared buckets",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandUninstall,
				Description: "Uninstall user-scoped Scoop packages",
				Usage:       "Uninstall packages (scoop uninstall <app>, never --purge)",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandIsInstalled,
				Description: "Check whether Scoop packages are installed for the current user",
				Usage:       "Check installation status from scoop export without changing state",
				Privilege:   userScope,
			},
			{
				Name:        "update",
				Description: "Update Scoop and configured buckets",
				Usage:       "Refresh Scoop and bucket lists without changing packages (scoop update)",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandUpgrade,
				Description: "Upgrade selected Scoop packages",
				Usage:       "Upgrade only the named packages (scoop update <app>)",
				Privilege:   userScope,
			},
			{
				Name:        "search",
				Description: "Search Scoop buckets for packages",
				Usage:       "Search packages with a validated term (scoop search <query>)",
				Privilege:   userScope,
			},
			{
				Name:        sdk.CommandList,
				Description: "List installed Scoop packages",
				Usage:       "List installed packages (scoop list)",
				Privilege:   userScope,
			},
		},
	}

	plugin := &ScoopPlugin{
		PackageManagerPlugin: sdk.NewPackageManagerPlugin(info, "scoop"),
	}
	plugin.initProvider(info)
	return plugin
}

func (p *ScoopPlugin) initProvider(info sdk.PluginInfo) {
	prov := sdk.NewProvider[ScoopItem, ScoopSettings](info)
	prov.Handle(sdk.CommandEnsureInstalled, p.handleInstall)
	prov.Handle(sdk.CommandInstall, p.handleInstall)
	prov.Handle(sdk.CommandUninstall, p.handleUninstall)
	prov.Handle(sdk.CommandIsInstalled, p.handleIsInstalled)
	prov.Handle("update", p.handleUpdate)
	prov.Handle(sdk.CommandUpgrade, p.handleUpgrade)
	prov.Handle("search", p.handleSearch)
	prov.Handle(sdk.CommandList, p.handleList)
	prov.HandleDescribe(p.handleDescribe)
	p.provider = prov
}

// Info returns the plugin's protocol v2 manifest.
func (p *ScoopPlugin) Info() sdk.PluginInfo {
	if p.provider != nil {
		return p.provider.Info()
	}
	return p.PackageManagerPlugin.Info()
}

// Schema returns the plugin's JSON Schema document for item and settings payloads.
func (p *ScoopPlugin) Schema() map[string]any {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	return p.provider.Schema()
}

// ExecuteRequest dispatches a protocol v2 request through the typed provider.
func (p *ScoopPlugin) ExecuteRequest(ctx context.Context, req sdk.Request, emit *sdk.EventEmitter) ([]sdk.Result, error) {
	if p.provider == nil {
		p.initProvider(p.PackageManagerPlugin.Info())
	}
	if err := rejectRawGlobal(req); err != nil {
		return nil, err
	}
	return p.provider.ExecuteRequest(ctx, req, emit)
}

func wrapElevationErr(err error) error {
	if err == nil {
		return nil
	}
	var auth *sdk.AuthorizationError
	if errors.As(err, &auth) && auth.Kind == sdk.AuthorizationRequired {
		return sdk.NewAuthorizationRequiredError(errElevatedScoop, err)
	}
	return err
}

// resolveScoopCommand resolves Scoop on PATH. Scoop's scoop.cmd launches
// bin\scoop.ps1 without forwarding $LASTEXITCODE, losing subcommand failures;
// when a sibling scoop.ps1 shim exists beside scoop.cmd, invoke that shim
// directly with pwsh (falling back to powershell) so exit codes are preserved
// and cmd.exe quoting is bypassed.
func resolveScoopCommand(args []string) (name string, argv []string, err error) {
	scoopPath, err := exec.LookPath("scoop")
	if err != nil {
		return "", nil, fmt.Errorf("%s", errMissingScoop)
	}
	if strings.EqualFold(filepath.Ext(scoopPath), ".cmd") {
		ps1 := filepath.Join(filepath.Dir(scoopPath), "scoop.ps1")
		if info, statErr := os.Stat(ps1); statErr == nil && !info.IsDir() {
			engine, engErr := exec.LookPath("pwsh")
			if engErr != nil {
				engine, engErr = exec.LookPath("powershell")
				if engErr != nil {
					return "", nil, fmt.Errorf("scoop requires pwsh or powershell on PATH: %w", engErr)
				}
			}
			fullArgs := make([]string, 0, 5+len(args))
			fullArgs = append(fullArgs, "-NoProfile", "-ExecutionPolicy", "Unrestricted", "-File", ps1)
			fullArgs = append(fullArgs, args...)
			return engine, fullArgs, nil
		}
	}
	return scoopPath, args, nil
}

func (p *ScoopPlugin) execScoop(ctx context.Context, args []string, streams sdk.OperationIO) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, argv, err := resolveScoopCommand(args)
	if err != nil {
		return err
	}
	err = sdk.RunOperation(ctx, sdk.ExecutionRequest{
		Privilege: *userScope,
		Name:      name,
		Args:      argv,
		Env:       scoopEnv,
	}, streams)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return wrapElevationErr(err)
}

// Scoop never gets the plugin's stdin: its PowerShell launcher reads redirected
// input to the end before starting Scoop, so an open pipe would hang the call.
func (p *ScoopPlugin) runScoop(ctx context.Context, args ...string) error {
	return p.execScoop(ctx, args, sdk.OperationIO{
		Stdout: os.Stdout,
		Stderr: os.Stderr,
	})
}

func (p *ScoopPlugin) runScoopTee(ctx context.Context, args ...string) (teeOutput, error) {
	var stdoutBuf, stderrBuf bytes.Buffer
	err := p.execScoop(ctx, args, sdk.OperationIO{
		Stdout: io.MultiWriter(os.Stdout, &stdoutBuf),
		Stderr: io.MultiWriter(os.Stderr, &stderrBuf),
	})
	return teeOutput{stdout: stdoutBuf.String(), stderr: stderrBuf.String()}, err
}

func (p *ScoopPlugin) runScoopCapture(ctx context.Context, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	err := p.execScoop(ctx, args, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		var auth *sdk.AuthorizationError
		if !errors.As(err, &auth) && stderr.Len() > 0 {
			_, _ = os.Stderr.Write(stderr.Bytes())
		}
		return "", err
	}
	return stdout.String(), nil
}

func (p *ScoopPlugin) readExport(ctx context.Context) (scoopExport, error) {
	out, err := p.runScoopCapture(ctx, "export")
	if err != nil {
		return scoopExport{}, err
	}
	return parseExport(out)
}

// readExportOptional reads Scoop state when possible; missing Scoop or an
// elevated terminal returns haveState=false so dry-run and describe still plan.
func (p *ScoopPlugin) readExportOptional(ctx context.Context) (scoopExport, bool, error) {
	if err := ctx.Err(); err != nil {
		return scoopExport{}, false, err
	}
	if !p.IsAvailable() {
		return scoopExport{}, false, nil
	}
	state, err := p.readExport(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return scoopExport{}, false, ctx.Err()
		}
		var auth *sdk.AuthorizationError
		if errors.As(err, &auth) {
			return scoopExport{}, false, nil
		}
		return scoopExport{}, false, err
	}
	return state, true, nil
}

// checkManifest fails when the bucket no longer has the app's manifest. Scoop
// then still prints "<app>: <version> (latest version)" and exits 0.
func (p *ScoopPlugin) checkManifest(ctx context.Context, app exportApp) error {
	target := app.Source + "/" + app.Name
	if _, err := p.runScoopCapture(ctx, "cat", target); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("scoop could not read the manifest %s, so %s %s cannot be confirmed as the latest version; the bucket may have removed it: %w", target, app.Name, app.Version, err)
	}
	return nil
}

type installPlan struct {
	missingBuckets []resolvedBucket
	itemNeeds      []bool
	refNeeds       [][]bool // per item, whether each reference starts an install
	anyNeedInstall bool
}

func planInstall(items []resolvedItem, buckets []resolvedBucket, state scoopExport, haveState bool) (installPlan, error) {
	plan := installPlan{
		itemNeeds: make([]bool, len(items)),
		refNeeds:  make([][]bool, len(items)),
	}
	declaredSet := make(map[string]bool, len(buckets))
	for _, b := range buckets {
		declaredSet[strings.ToLower(b.name)] = true
	}

	planned := make(map[string]string) // app to the bucket an earlier reference installs it from
	for i, item := range items {
		plan.refNeeds[i] = make([]bool, len(item.refs))
		for j, ref := range item.refs {
			key := strings.ToLower(ref.app)
			if from, ok := planned[key]; ok {
				if ref.bucket != "" && !strings.EqualFold(from, ref.bucket) {
					return plan, fmt.Errorf("scoop package %s is requested from both bucket %q and bucket %q", ref.app, from, ref.bucket)
				}
				continue
			}
			app, ok := findUserApp(state.Apps, ref.app)
			if ok && !hasInfoToken(app.Info, "Install failed") {
				if ref.bucket != "" && !strings.EqualFold(app.Source, ref.bucket) {
					return plan, fmt.Errorf("scoop package %s is already installed from bucket %q, not requested bucket %q", ref.app, app.Source, ref.bucket)
				}
				continue
			}
			plan.itemNeeds[i], plan.refNeeds[i][j] = true, true
			plan.anyNeedInstall = true
			bucket := ref.installBucket()
			planned[key] = bucket
			if haveState && !declaredSet[strings.ToLower(bucket)] {
				if _, present := findBucket(state.Buckets, bucket); !present {
					return plan, fmt.Errorf("scoop bucket %q for %s is not installed; declare it under plugins.package-manager-scoop.buckets", bucket, ref.installTarget())
				}
			}
		}
	}

	if !plan.anyNeedInstall {
		return plan, nil
	}

	for _, b := range buckets {
		if existing, present := findBucket(state.Buckets, b.name); present {
			if err := verifyExistingBucket(existing, b); err != nil {
				return plan, err
			}
			continue
		}
		plan.missingBuckets = append(plan.missingBuckets, b)
	}
	return plan, nil
}

func bucketChange(b resolvedBucket, action string) sdk.Change {
	return sdk.Change{
		Kind:   "repository",
		Action: action,
		Name:   b.name,
		Detail: map[string]any{"url": b.url},
	}
}

func packageChanges(refs []packageRef, action string) []sdk.Change {
	changes := make([]sdk.Change, 0, len(refs))
	for _, ref := range refs {
		changes = append(changes, sdk.Change{
			Kind:   "package",
			Action: action,
			Name:   ref.raw,
		})
	}
	return changes
}

func (p *ScoopPlugin) ensureMissingBuckets(ctx context.Context, missing []resolvedBucket) ([]sdk.Change, error) {
	if len(missing) == 0 {
		return nil, nil
	}
	added := make([]sdk.Change, 0, len(missing))
	for _, b := range missing {
		if err := ctx.Err(); err != nil {
			return added, err
		}
		fmt.Printf("Adding Scoop bucket %s (%s)\n", b.name, b.url)
		addErr := p.runScoop(ctx, "bucket", "add", b.name, b.url)
		if ctx.Err() != nil {
			return added, ctx.Err()
		}
		var auth *sdk.AuthorizationError
		if errors.As(addErr, &auth) {
			return added, addErr
		}
		after, expErr := p.readExport(ctx)
		if addErr != nil {
			return added, fmt.Errorf("add Scoop bucket %s (%s): %w", b.name, b.url, addErr)
		}
		if expErr != nil {
			return added, fmt.Errorf("verify Scoop bucket %s after adding: %w", b.name, expErr)
		}
		existing, present := findBucket(after.Buckets, b.name)
		if !present {
			return added, fmt.Errorf("scoop bucket add %s exited 0, but bucket %q is not listed in scoop export; see Scoop output above", b.name, b.name)
		}
		if err := verifyExistingBucket(existing, b); err != nil {
			return added, err
		}
		added = append(added, bucketChange(b, "added"))
	}
	return added, nil
}

func (p *ScoopPlugin) handleInstall(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, buckets, err := parsePackageRequest(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		state, haveState, err := p.readExportOptional(ctx)
		if err != nil {
			return nil, err
		}
		plan, err := planInstall(resolved, buckets, state, haveState)
		if err != nil {
			return nil, err
		}
		results := make([]sdk.Result, 0, len(resolved))
		emittedBuckets := false
		for i, item := range resolved {
			if !plan.itemNeeds[i] {
				results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
				continue
			}
			var changes []sdk.Change
			if !emittedBuckets {
				for _, b := range plan.missingBuckets {
					changes = append(changes, bucketChange(b, "add"))
				}
				emittedBuckets = true
			}
			for j, ref := range item.refs {
				if plan.refNeeds[i][j] {
					changes = append(changes, sdk.Change{Kind: "package", Action: "install", Name: ref.installTarget()})
				}
			}
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusPlanned, Changes: changes})
		}
		return results, nil
	}

	if !p.IsAvailable() {
		return nil, fmt.Errorf("%s", errMissingScoop)
	}
	state, err := p.readExport(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := planInstall(resolved, buckets, state, true)
	if err != nil {
		return nil, err
	}
	if !plan.anyNeedInstall {
		results := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
		}
		return results, nil
	}

	if cc.Options.Offline {
		return nil, fmt.Errorf("installing needs the network because Scoop has no offline mode; run it without --offline")
	}

	addedBuckets, err := p.ensureMissingBuckets(ctx, plan.missingBuckets)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	emittedBuckets := false
	for i, item := range resolved {
		if !plan.itemNeeds[i] {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		var changes []sdk.Change
		if !emittedBuckets && len(addedBuckets) > 0 {
			changes = append(changes, addedBuckets...)
			emittedBuckets = true
		}
		for j, ref := range item.refs {
			if !plan.refNeeds[i][j] {
				continue
			}
			if err := ctx.Err(); err != nil {
				return results, err
			}
			target := ref.installTarget()
			wantBucket := ref.installBucket()
			fmt.Printf("Running scoop install: %s\n", target)
			installErr := p.runScoop(ctx, "install", "--no-update-scoop", target)
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			var auth *sdk.AuthorizationError
			if errors.As(installErr, &auth) {
				return results, installErr
			}
			after, expErr := p.readExport(ctx)
			if installErr != nil {
				return results, fmt.Errorf("scoop install %s failed: %w", target, installErr)
			}
			if expErr != nil {
				return results, fmt.Errorf("verify scoop install %s: %w", target, expErr)
			}
			app, ok := findUserApp(after.Apps, ref.app)
			if !ok {
				return results, fmt.Errorf("scoop install %s exited 0, but %s is not listed as installed for the current user; see Scoop output above", target, ref.app)
			}
			if hasInfoToken(app.Info, "Install failed") {
				return results, fmt.Errorf("scoop install %s exited 0, but Scoop reports 'Install failed' for %s; see Scoop output above", target, ref.app)
			}
			if !strings.EqualFold(app.Source, wantBucket) {
				return results, fmt.Errorf("scoop install %s exited 0, but %s was installed from bucket %q instead of %q; see Scoop output above", target, ref.app, app.Source, wantBucket)
			}
			changes = append(changes, sdk.Change{Kind: "package", Action: "installed", Name: ref.raw, Version: app.Version})
		}
		results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusInstalled, Changes: changes})
	}
	return results, nil
}

// startPackageChange parses a request that names packages. A dry run returns
// its planned results; otherwise the packages and Scoop's current state.
func (p *ScoopPlugin) startPackageChange(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings, action string) ([]resolvedItem, scoopExport, []sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, scoopExport{}, nil, err
	}
	resolved, _, err := parsePackageRequest(cc, items, settings)
	if err != nil {
		return nil, scoopExport{}, nil, err
	}
	if cc.Options.DryRun {
		planned := make([]sdk.Result, 0, len(resolved))
		for _, item := range resolved {
			planned = append(planned, sdk.Result{
				Item:    item.id,
				Status:  sdk.StatusPlanned,
				Changes: packageChanges(item.refs, action),
			})
		}
		return resolved, scoopExport{}, planned, nil
	}
	if !p.IsAvailable() {
		return nil, scoopExport{}, nil, fmt.Errorf("%s", errMissingScoop)
	}
	state, err := p.readExport(ctx)
	return resolved, state, nil, err
}

func (p *ScoopPlugin) handleUninstall(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	resolved, state, planned, err := p.startPackageChange(ctx, cc, items, settings, "remove")
	if err != nil || planned != nil {
		return planned, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		var changes []sdk.Change
		removedAny := false
		for _, ref := range item.refs {
			userApp, userOK := findUserApp(state.Apps, ref.app)
			if !userOK {
				if _, globalOK := findGlobalApp(state.Apps, ref.app); globalOK {
					return results, fmt.Errorf("scoop package %s is installed globally, not for the current user; DevEx manages only user-scoped Scoop packages", ref.app)
				}
				continue
			}
			// Scoop lists a failed install without its bucket.
			failed := userApp.Source == "" && hasInfoToken(userApp.Info, "Install failed")
			if ref.bucket != "" && !failed && !strings.EqualFold(userApp.Source, ref.bucket) {
				return results, fmt.Errorf("scoop package %s is installed from bucket %q, not requested bucket %q", ref.app, userApp.Source, ref.bucket)
			}
			if err := ctx.Err(); err != nil {
				return results, err
			}
			fmt.Printf("Running scoop uninstall: %s\n", ref.app)
			rmErr := p.runScoop(ctx, "uninstall", ref.app)
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			var auth *sdk.AuthorizationError
			if errors.As(rmErr, &auth) {
				return results, rmErr
			}
			after, expErr := p.readExport(ctx)
			if rmErr != nil {
				return results, fmt.Errorf("scoop uninstall %s failed: %w", ref.app, rmErr)
			}
			if expErr != nil {
				return results, fmt.Errorf("verify scoop uninstall %s: %w", ref.app, expErr)
			}
			if _, stillThere := findUserApp(after.Apps, ref.app); stillThere {
				return results, fmt.Errorf("scoop uninstall %s exited 0, but %s is still listed as installed; see Scoop output above", ref.app, ref.app)
			}
			state = after
			removedAny = true
			changes = append(changes, sdk.Change{Kind: "package", Action: "removed", Name: ref.raw})
		}
		if !removedAny {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusNotInstalled})
			continue
		}
		results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusRemoved, Changes: changes})
	}
	return results, nil
}

func (p *ScoopPlugin) handleIsInstalled(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, _, err := parsePackageRequest(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if !p.IsAvailable() {
		return nil, fmt.Errorf("%s", errMissingScoop)
	}
	state, err := p.readExport(ctx)
	if err != nil {
		return nil, err
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		allPresent := true
		for _, ref := range item.refs {
			app, ok := findUserApp(state.Apps, ref.app)
			if !ok || hasInfoToken(app.Info, "Install failed") {
				allPresent = false
				break
			}
			if ref.bucket != "" && !strings.EqualFold(app.Source, ref.bucket) {
				allPresent = false
				break
			}
		}
		status := sdk.StatusInstalled
		if !allPresent {
			status = sdk.StatusNotInstalled
		}
		results = append(results, sdk.Result{Item: item.id, Status: status})
	}
	return results, nil
}

func (p *ScoopPlugin) handleUpdate(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := validateBaseRequest(cc, settings); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("update takes no arguments; it refreshes Scoop and buckets, use upgrade <app>... to upgrade packages")
	}
	if cc.Options.DryRun {
		return []sdk.Result{{Item: "scoop", Status: sdk.StatusPlanned}}, nil
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("update needs the network; run it without --offline")
	}
	output, err := p.runScoopTee(ctx, "update")
	if err != nil {
		return nil, err
	}
	if reason, failed := updateOutputFailure(output); failed {
		return nil, fmt.Errorf("scoop update exited 0 but did not complete cleanly: %s", reason)
	}
	return []sdk.Result{{Item: "scoop", Status: sdk.StatusUpgraded}}, nil
}

func (p *ScoopPlugin) handleUpgrade(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	resolved, state, planned, err := p.startPackageChange(ctx, cc, items, settings, "upgrade")
	if err != nil || planned != nil {
		return planned, err
	}
	if cc.Options.Offline {
		return nil, fmt.Errorf("upgrade needs the network because Scoop has no offline mode; run it without --offline")
	}

	results := make([]sdk.Result, 0, len(resolved))
	for _, item := range resolved {
		var changes []sdk.Change
		upgradedAny := false
		for _, ref := range item.refs {
			prev, ok := findUserApp(state.Apps, ref.app)
			if !ok {
				if _, globalOK := findGlobalApp(state.Apps, ref.app); globalOK {
					return results, fmt.Errorf("scoop package %s is installed globally, not for the current user; DevEx manages only user-scoped Scoop packages", ref.app)
				}
				return results, fmt.Errorf("scoop package %s is not installed", ref.raw)
			}
			if hasInfoToken(prev.Info, "Install failed") {
				return results, fmt.Errorf("scoop package %s has a failed installation; reinstall or uninstall it before upgrading", ref.app)
			}
			if ref.bucket != "" && !strings.EqualFold(prev.Source, ref.bucket) {
				return results, fmt.Errorf("scoop package %s is installed from bucket %q, not requested bucket %q", ref.app, prev.Source, ref.bucket)
			}
			if !isValidSegment(prev.Source) {
				return results, fmt.Errorf("scoop package %s was installed from %q, not from a bucket; DevEx upgrades only packages from buckets, which the source policy can check", ref.app, prev.Source)
			}
			if hasInfoToken(prev.Info, "Held package") {
				return results, fmt.Errorf("scoop package %s is held at version %s; run 'scoop unhold %s' to allow upgrades", ref.app, prev.Version, ref.app)
			}
			if err := ctx.Err(); err != nil {
				return results, err
			}
			fmt.Printf("Running scoop update: %s\n", ref.app)
			output, upErr := p.runScoopTee(ctx, "update", ref.app)
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			if upErr != nil {
				return results, fmt.Errorf("scoop update %s failed: %w", ref.app, upErr)
			}
			after, expErr := p.readExport(ctx)
			if expErr != nil {
				return results, fmt.Errorf("verify scoop upgrade %s: %w", ref.app, expErr)
			}
			curr, currOK := findUserApp(after.Apps, ref.app)
			if !currOK || hasInfoToken(curr.Info, "Install failed") {
				return results, fmt.Errorf("scoop update %s exited 0, but %s is no longer cleanly installed; see Scoop output above", ref.app, ref.app)
			}
			state = after

			if curr.Version != prev.Version {
				upgradedAny = true
				changes = append(changes, sdk.Change{Kind: "package", Action: "upgraded", Name: ref.raw, Version: curr.Version})
				continue
			}

			// A failed bucket refresh means "already newest" cannot be trusted.
			if reason, failed := updateOutputFailure(output); failed {
				return results, fmt.Errorf("scoop update %s could not verify latest version because refresh failed: %s", ref.app, reason)
			}
			if isUpgradeAlreadyLatest(output, curr.Name, curr.Version) {
				if err := p.checkManifest(ctx, curr); err != nil {
					return results, err
				}
				continue
			}
			if line := upgradeFailureLine(output); line != "" {
				return results, fmt.Errorf("scoop update %s exited 0 without upgrading (%s): %s", ref.app, curr.Version, line)
			}
			return results, fmt.Errorf("scoop update %s exited 0 without upgrading (%s) or confirming it is already at the latest version", ref.app, curr.Version)
		}
		if !upgradedAny {
			results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusAlreadyInstalled})
			continue
		}
		results = append(results, sdk.Result{Item: item.id, Status: sdk.StatusUpgraded, Changes: changes})
	}
	return results, nil
}

func (p *ScoopPlugin) handleSearch(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	query, escaped, err := parseSearchQuery(cc, items, settings)
	if err != nil {
		return nil, err
	}
	output, err := p.runScoopTee(ctx, "search", escaped)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var auth *sdk.AuthorizationError
		if errors.As(err, &auth) {
			return nil, err
		}
		combined := strings.ToLower(output.stdout + "\n" + output.stderr)
		if sdk.ExitStatus(err) == 1 && (strings.Contains(combined, "no matches found") || strings.TrimSpace(combined) == "") {
			return nil, fmt.Errorf("no Scoop package matches %q: %w", query, err)
		}
		return nil, fmt.Errorf("scoop search %q failed: %w", query, err)
	}
	return cc.ItemResults(query, sdk.Result{Status: sdk.StatusInstalled}), nil
}

func (p *ScoopPlugin) handleList(ctx context.Context, cc *sdk.CommandContext, items []ScoopItem, settings ScoopSettings) ([]sdk.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, err := validateBaseRequest(cc, settings); err != nil {
		return nil, err
	}
	if len(items) != 0 {
		return nil, fmt.Errorf("list takes no arguments; use is-installed <app> to check specific packages")
	}
	if err := p.runScoop(ctx, "list"); err != nil {
		return nil, err
	}
	return []sdk.Result{{Item: "scoop", Status: sdk.StatusInstalled}}, nil
}

func bucketDownloadURL(name string, existing exportBucket) (string, bool) {
	if u, ok := httpRemoteURL(existing.Source); ok {
		return u, true
	}
	if isRemoteSource(existing.Source) {
		return "", false
	}
	if knownURL, ok := knownBuckets[strings.ToLower(name)]; ok {
		return knownURL, true
	}
	return "", false
}

func (p *ScoopPlugin) refreshDownloads(ctx context.Context) ([]sdk.PlannedDownload, error) {
	state, haveState, err := p.readExportOptional(ctx)
	if err != nil {
		return nil, err
	}
	if !haveState {
		return []sdk.PlannedDownload{{URL: knownBuckets["main"], Detail: "bucket main"}}, nil
	}
	var downloads []sdk.PlannedDownload
	seen := make(map[string]bool)
	addDownload := func(name, rawURL string) {
		key := normalizeRemoteURL(rawURL)
		if seen[key] {
			return
		}
		seen[key] = true
		downloads = append(downloads, sdk.PlannedDownload{URL: rawURL, Detail: fmt.Sprintf("bucket %s", name)})
	}

	mainIsGitClone := false
	for _, b := range state.Buckets {
		if strings.EqualFold(b.Name, "main") && isRemoteSource(b.Source) {
			mainIsGitClone = true
		}
		if u, ok := httpRemoteURL(b.Source); ok {
			addDownload(b.Name, u)
		}
	}
	if !mainIsGitClone {
		addDownload("main", knownBuckets["main"])
	}
	return downloads, nil
}

func (p *ScoopPlugin) handleDescribe(ctx context.Context, cc *sdk.CommandContext, targetCommand string, items []ScoopItem, settings ScoopSettings) (sdk.Description, error) {
	if err := ctx.Err(); err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        "package-manager-scoop",
		Command:       targetCommand,
		Actions:       []sdk.PlannedAction{},
	}
	switch targetCommand {
	case sdk.CommandInstall, sdk.CommandEnsureInstalled:
		resolved, buckets, err := parsePackageRequest(cc, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		state, haveState, err := p.readExportOptional(ctx)
		if err != nil {
			return sdk.Description{}, err
		}
		plan, err := planInstall(resolved, buckets, state, haveState)
		if err != nil {
			return sdk.Description{}, err
		}
		if !plan.anyNeedInstall {
			desc.AlreadySatisfied = true
			return desc, nil
		}
		seenDownloads := make(map[string]bool)
		addDownload := func(name, rawURL string) {
			key := normalizeRemoteURL(rawURL)
			if seenDownloads[key] {
				return
			}
			seenDownloads[key] = true
			desc.Downloads = append(desc.Downloads, sdk.PlannedDownload{
				URL:    rawURL,
				Detail: fmt.Sprintf("bucket %s", name),
			})
		}

		declaredBuckets := make(map[string]bool, len(buckets))
		for _, b := range buckets {
			declaredBuckets[strings.ToLower(b.name)] = true
		}

		for _, b := range plan.missingBuckets {
			detail := fmt.Sprintf("bucket %s", b.name)
			desc.Actions = append(desc.Actions, sdk.PlannedAction{
				Kind:   sdk.ActionRepository,
				Target: b.url,
				Scope:  sdk.ScopeUser,
				Detail: detail,
			})
			addDownload(b.name, b.url)
		}
		for i, item := range resolved {
			for j, ref := range item.refs {
				if !plan.refNeeds[i][j] {
					continue
				}
				bucketName := ref.installBucket()
				if haveState {
					if existing, present := findBucket(state.Buckets, bucketName); present {
						if u, ok := bucketDownloadURL(bucketName, existing); ok {
							addDownload(bucketName, u)
						}
					}
				} else if !declaredBuckets[strings.ToLower(bucketName)] {
					if knownURL, ok := knownBuckets[strings.ToLower(bucketName)]; ok {
						addDownload(bucketName, knownURL)
					}
				}
				target := ref.installTarget()
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: target,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Install Scoop package %s", target),
				})
			}
		}
		return desc, nil
	case sdk.CommandUninstall:
		resolved, _, err := parsePackageRequest(cc, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		for _, item := range resolved {
			for _, ref := range item.refs {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: ref.raw,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Uninstall Scoop package %s", ref.raw),
				})
			}
		}
		return desc, nil
	case sdk.CommandUpgrade:
		resolved, _, err := parsePackageRequest(cc, items, settings)
		if err != nil {
			return sdk.Description{}, err
		}
		downloads, err := p.refreshDownloads(ctx)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Downloads = downloads
		for _, item := range resolved {
			for _, ref := range item.refs {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionPackage,
					Target: ref.raw,
					Scope:  sdk.ScopeUser,
					Detail: fmt.Sprintf("Upgrade Scoop package %s", ref.raw),
				})
			}
		}
		return desc, nil
	case "update":
		if _, err := validateBaseRequest(cc, settings); err != nil {
			return sdk.Description{}, err
		}
		if len(items) != 0 {
			return sdk.Description{}, fmt.Errorf("update takes no arguments; it refreshes Scoop and buckets, use upgrade <app>... to upgrade packages")
		}
		downloads, err := p.refreshDownloads(ctx)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Downloads = downloads
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionRepository,
			Target: "scoop",
			Scope:  sdk.ScopeUser,
			Detail: "Update Scoop and configured buckets",
		})
		return desc, nil
	default:
		return sdk.Description{}, sdk.ErrDescribeUnsupported
	}
}

func main() {
	sdk.Serve(NewScoopPlugin())
}

//go:embed metadata.yaml
var metadataYAML []byte
