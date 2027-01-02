package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/installers"
	"github.com/jameswlane/devex/apps/cli/internal/keepawake"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/state"
	"github.com/jameswlane/devex/apps/cli/internal/system"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

var batchIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+/@:-]*$`)

// policyBatchable keeps apps the organization policy denies out of shared
// package transactions; each is then refused by its own install. Without a
// required plan approval nothing is batched.
func policyBatchable(ctx context.Context, apps []types.CrossPlatformApp, homeDir string) ([]types.CrossPlatformApp, error) {
	if len(apps) == 0 {
		return nil, nil
	}
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil || policy == nil {
		return apps, err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return nil, err
	}
	allowed := make([]types.CrossPlatformApp, 0, len(apps))
	for _, app := range apps {
		if policy.CheckApp(ctx, app) == nil {
			allowed = append(allowed, app)
		}
	}
	return allowed, nil
}

// lifecycleUnfinished reads the app's lifecycle marker under the repository lock.
func (si *StreamingInstaller) installUnfinished(app types.CrossPlatformApp) bool {
	si.repoMutex.Lock()
	defer si.repoMutex.Unlock()
	return InstallUnfinished(si.repo, app)
}

func (si *StreamingInstaller) lifecycleUnfinished(name string) bool {
	si.repoMutex.Lock()
	defer si.repoMutex.Unlock()
	return LifecycleUnfinished(si.repo, name)
}

func hasSchedulingBarrier(apps []types.CrossPlatformApp) bool {
	for _, app := range apps {
		opt := app.SelectedOption()
		if len(opt.DependsOn)+len(app.Conflicts)+len(opt.Hooks.PreInstall)+len(opt.ConfigFiles)+len(opt.Themes) > 0 {
			return true
		}
	}
	return false
}

// InRunDependencies maps each app to the apps in the run it depends on (app
// or option level), as types.InRunDependencies resolves them.
func InRunDependencies(allApps []types.CrossPlatformApp) map[string][]string {
	_, inRunDeps := inRunDependencyMap(allApps)
	return inRunDeps
}

// inRunDependencyMap returns the names conflicts match in allApps (app names
// and selected install commands) and each app's in-run dependencies.
func inRunDependencyMap(allApps []types.CrossPlatformApp) (runNames map[string]string, inRunDeps map[string][]string) {
	runNames = make(map[string]string, len(allApps)*2)
	for _, app := range allApps {
		if norm := strings.ToLower(strings.TrimSpace(app.Name)); norm != "" {
			runNames[norm] = app.Name
		}
	}
	for _, app := range allApps {
		cmd := strings.ToLower(strings.TrimSpace(app.SelectedOption().InstallCommand()))
		if cmd != "" {
			if _, taken := runNames[cmd]; !taken {
				runNames[cmd] = app.Name
			}
		}
	}
	return runNames, types.InRunDependencies(allApps)
}

// providerBatchEligibility partitions provider candidates into apps eligible
// for a combined batch install and apps that must keep per-app scheduling.
//
// An app joins the combined batch when:
//   - it has no pre-install hooks (app or option level) and no conflicts with any
//     app in the run; and
//   - every app it depends on (app or option level) that is in this run is
//     already installed.
//
// An app with an unfinished in-run prerequisite keeps per-app scheduling, so
// it installs only after its prerequisite succeeds: a combined transaction
// that fails falls back to per-item installs, which could otherwise install
// the dependent without its prerequisite.
//
// Config files, themes, and post-install hooks do not block batching; they
// still run in each app's own lifecycle after the batch.
func providerBatchEligibility(allApps, candidates []types.CrossPlatformApp, preinstalled map[string]bool) (batchApps, perAppApps []types.CrossPlatformApp) {
	runNames, inRunDeps := inRunDependencyMap(allApps)

	hasRunConflict := make(map[string]bool)
	for _, app := range allApps {
		for _, conflict := range app.Conflicts {
			if target, ok := runNames[strings.ToLower(strings.TrimSpace(conflict))]; ok && target != app.Name {
				hasRunConflict[app.Name] = true
				hasRunConflict[target] = true
			}
		}
	}

	eligible := make(map[string]bool, len(candidates))
	for _, app := range candidates {
		opt := app.SelectedOption()
		if len(app.Hooks.PreInstall) > 0 || len(opt.Hooks.PreInstall) > 0 || hasRunConflict[app.Name] {
			continue
		}
		eligible[app.Name] = true
	}

	for name := range eligible {
		for _, dep := range inRunDeps[name] {
			if !preinstalled[dep] {
				delete(eligible, name)
				break
			}
		}
	}

	for _, app := range candidates {
		if eligible[app.Name] {
			batchApps = append(batchApps, app)
		} else {
			perAppApps = append(perAppApps, app)
		}
	}
	return batchApps, perAppApps
}

func marshalRequestSettings(settings map[string]any) ([]byte, error) {
	return sdk.MarshalSettings(settings)
}

type prepListsData struct {
	Lists string `json:"lists"`
}

// prepListsState reads the explicit lists status reported by the provider's
// add-repository preparation response ("refreshed", "fresh", "failed", or "").
func prepListsState(resp sdk.Response) string {
	state := ""
	for _, res := range resp.Results {
		if len(res.Data) == 0 {
			continue
		}
		var payload prepListsData
		if err := json.Unmarshal(res.Data, &payload); err != nil {
			continue
		}
		switch payload.Lists {
		case "failed":
			return "failed"
		case "refreshed", "fresh":
			state = payload.Lists
		}
	}
	return state
}

// providerReturnedNothing reports whether a provider call failed without the
// plugin producing any results. Results that are present then come only from
// the CLI's schema gate, so the remaining apps should fall back to per-app
// installs rather than being failed by the transport error.
func providerReturnedNothing(resp sdk.Response, err error) bool {
	if err == nil {
		return false
	}
	return len(resp.Results) == 0 || errors.Is(err, installers.ErrProviderNoResults)
}

// recordFailedResults records each failed result as that app's batch error.
// fallbackFormat receives the provider and item name when the plugin gave no
// error text.
func (si *StreamingInstaller) recordFailedResults(resp sdk.Response, provider, fallbackFormat string) {
	for _, res := range resp.Results {
		if res.Status != sdk.StatusFailed {
			continue
		}
		msg := strings.TrimSpace(res.Error)
		if msg == "" {
			msg = fmt.Sprintf(fallbackFormat, provider, res.Item)
		}
		si.batch.setError(res.Item, errors.New(msg))
	}
}

// prepareProviderBatch installs the provider's apps with as few plugin calls as
// possible. When every candidate can join the combined install, that install
// is the only call. Otherwise one add-repository call first writes every
// candidate's sources and applies the list freshness rule once, per-app prep
// errors are recorded, and the combined install sends skip_update: true when
// the lists are usable.
func (si *StreamingInstaller) prepareProviderBatch(ctx context.Context, allApps, allowedApps []types.CrossPlatformApp, provider string) error {
	var candidates []types.CrossPlatformApp
	for _, app := range allowedApps {
		opt := app.SelectedOption()
		if opt.Provider != provider || si.batch.settled(app.Name) {
			continue
		}
		if app.Validate() != nil || len(opt.Config) == 0 {
			continue
		}
		if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { si.sendLog("INFO", message) }); err != nil {
			continue
		}
		candidates = append(candidates, app)
	}
	if len(candidates) == 0 {
		return nil
	}
	if err := AuthorizeInstallation(ctx, candidates, false); err != nil {
		return err
	}

	si.batch.mu.Lock()
	preinstalledSnapshot := copySet(si.batch.preinstalled)
	si.batch.mu.Unlock()
	batchApps, perAppApps := providerBatchEligibility(allApps, candidates, preinstalledSnapshot)
	batchApps, otherScope := sameScopeBatch(batchApps)
	perAppApps = append(perAppApps, otherScope...)

	// When every candidate can join the combined install, that install is the
	// run's only plugin call: the plugin writes the sources, refreshes the
	// lists at most once and installs. Otherwise one preparation call writes
	// every candidate's sources first, so per-app installs can skip the
	// refresh.
	listsUsable := false
	if len(perAppApps) > 0 {
		usable, done, prepErr := si.prepareProviderSources(ctx, provider, candidates)
		if prepErr != nil || done {
			return prepErr
		}
		listsUsable = usable
	}
	if len(batchApps) == 0 {
		return nil
	}
	return si.installProviderBatch(ctx, allApps, batchApps, provider, listsUsable)
}

// structuredProviders lists, in first-seen order, the providers of apps whose
// selected option is dispatched as a structured protocol v2 item.
func structuredProviders(ctx context.Context, apps []types.CrossPlatformApp) []string {
	var providers []string
	for _, app := range apps {
		opt := app.SelectedOption()
		if slices.Contains(providers, opt.Provider) || !installers.UsesStructuredProviderItem(ctx, opt.Provider, opt.Config) {
			continue
		}
		providers = append(providers, opt.Provider)
	}
	return providers
}

// prepareStructuredBatch installs a structured provider's batch-eligible apps
// in one plugin install call. Apps with an unfinished in-run prerequisite,
// pre-install hooks or run conflicts keep per-app scheduling.
func (si *StreamingInstaller) prepareStructuredBatch(ctx context.Context, allApps, allowedApps []types.CrossPlatformApp, provider, homeDir string) error {
	var candidates []types.CrossPlatformApp
	for _, app := range allowedApps {
		opt := app.SelectedOption()
		if opt.Provider != provider || si.batch.settled(app.Name) {
			continue
		}
		if app.Validate() != nil || len(opt.Config) == 0 {
			continue
		}
		if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, func(message string) { si.sendLog("INFO", message) }); err != nil {
			continue
		}
		candidates = append(candidates, app)
	}
	si.batch.mu.Lock()
	preinstalledSnapshot := copySet(si.batch.preinstalled)
	si.batch.mu.Unlock()
	// The provider's plugin installs its own tool before it installs items, so
	// an in-run dependency on the app that bootstraps that tool (mise's
	// `package-manager-mise ensure-installed`) does not hold the batch back.
	// Only an allowed bootstrap app with no unfinished in-run dependency and no
	// pre-install hooks qualifies.
	inRunDeps := InRunDependencies(allApps)
	for _, app := range allowedApps {
		if !bootstrapsProvider(app, provider) {
			continue
		}
		if slices.ContainsFunc(inRunDeps[app.Name], func(dep string) bool { return !preinstalledSnapshot[dep] }) {
			continue
		}
		if err := system.CheckApplicationRequirements(ctx, app.Name, app.SelectedOption().SystemRequirements, func(string) {}); err != nil {
			continue
		}
		preinstalledSnapshot[app.Name] = true
	}
	batchApps, _ := providerBatchEligibility(allApps, candidates, preinstalledSnapshot)
	batchApps, _ = sameScopeBatch(batchApps)
	if len(batchApps) < 2 {
		return nil
	}
	// An approval can expire during an earlier batch; none starts after.
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil {
		return err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return err
	}
	if err := AuthorizeInstallation(ctx, batchApps, false); err != nil {
		return err
	}
	return si.installProviderBatch(ctx, allApps, batchApps, provider, false)
}

// sameScopeBatch splits apps into those whose selected option has the first
// app's install scope and the rest. One request carries one install scope, so
// an app at another scope installs on its own.
func sameScopeBatch(apps []types.CrossPlatformApp) (batch, rest []types.CrossPlatformApp) {
	for _, app := range apps {
		if len(batch) == 0 || app.SelectedOption().Scope == batch[0].SelectedOption().Scope {
			batch = append(batch, app)
		} else {
			rest = append(rest, app)
		}
	}
	return batch, rest
}

// bootstrapsProvider reports whether app installs provider's own tool by
// running that provider plugin's ensure-installed command.
func bootstrapsProvider(app types.CrossPlatformApp, provider string) bool {
	opt := app.SelectedOption()
	if opt.Provider != "plugin" || len(app.Hooks.PreInstall) > 0 || len(opt.Hooks.PreInstall) > 0 {
		return false
	}
	request, err := opt.ResolvePackages()
	return err == nil && slices.Equal(request.Packages, []string{"package-manager-" + provider, sdk.CommandEnsureInstalled})
}

// prepareProviderSources sends one add-repository call carrying every
// candidate, records per-app failures, and reports whether the package lists
// are usable for installs that skip the refresh. done is true when nothing
// else should run in the batch (the call returned nothing or the refresh failed).
func (si *StreamingInstaller) prepareProviderSources(ctx context.Context, provider string, candidates []types.CrossPlatformApp) (listsUsable, done bool, err error) {
	prepReq, err := installers.BuildProviderRequest("add-repository", candidates)
	if err != nil {
		return false, true, err
	}
	candidateTargets := make([]string, len(candidates))
	for i, app := range candidates {
		candidateTargets[i] = app.Name
	}
	var prepResp sdk.Response
	prepErr := state.AuditTargetsStep(ctx, candidateTargets, "provider-sources", func() error {
		var callErr error
		prepResp, callErr = runProviderRequest(ctx, provider, prepReq)
		return callErr
	})
	if ctx.Err() != nil {
		return false, true, ctx.Err()
	}
	if providerReturnedNothing(prepResp, prepErr) {
		// Keep the CLI's own schema failures for their apps; the others
		// install one at a time and refresh lists themselves.
		si.recordFailedResults(prepResp, provider, "failed to prepare %s sources for %s")
		si.sendLog("WARN", fmt.Sprintf("Failed to prepare %s repositories; installing apps one at a time: %v", provider, prepErr))
		return false, true, nil
	}

	si.recordFailedResults(prepResp, provider, "failed to prepare %s sources for %s")

	listsState := prepListsState(prepResp)
	listsUsable = listsState == "refreshed" || listsState == "fresh"
	if listsState == "failed" {
		fallbackErr := prepErr
		if fallbackErr == nil {
			fallbackErr = fmt.Errorf("failed to refresh %s package lists", provider)
		}
		for _, app := range candidates {
			if si.batch.errorFor(app.Name) == nil {
				si.batch.setError(app.Name, fallbackErr)
			}
		}
		return false, true, nil
	}
	if listsUsable {
		si.batch.mark(&si.batch.refreshedProviders, provider)
	}
	return listsUsable, false, nil
}

// installProviderBatch installs the batch-eligible apps in one combined
// install call, skipping the refresh when a preparation call already made the
// lists usable, and records per-app results.
func (si *StreamingInstaller) installProviderBatch(ctx context.Context, allApps, batchApps []types.CrossPlatformApp, provider string, listsUsable bool) error {
	runnableBatch := make([]types.CrossPlatformApp, 0, len(batchApps))
	for _, app := range batchApps {
		if si.batch.errorFor(app.Name) == nil {
			runnableBatch = append(runnableBatch, app)
		}
	}
	if len(runnableBatch) == 0 {
		return nil
	}

	targets := make([]string, 0, len(runnableBatch))
	wasUnfinished := make(map[string]bool, len(runnableBatch))
	for _, app := range runnableBatch {
		targets = append(targets, app.Name)
		wasUnfinished[app.Name] = si.lifecycleUnfinished(app.Name)
	}
	if si.program != nil {
		for i, app := range allApps {
			for _, batched := range runnableBatch {
				if app.Name == batched.Name {
					si.program.Send(AppStartedMsg{AppName: app.Name, AppIndex: i})
					break
				}
			}
		}
	}
	for _, app := range runnableBatch {
		si.recordLifecycle(app.Name, app.SelectedChannel(), false)
	}

	req, err := installers.BuildProviderRequest(sdk.CommandInstall, runnableBatch)
	if err != nil {
		return err
	}
	req.Options.Scope = runnableBatch[0].SelectedOption().Scope
	if listsUsable {
		settingsRaw, marshalErr := marshalRequestSettings(map[string]any{"skip_update": true})
		if marshalErr != nil {
			return marshalErr
		}
		req.Settings = settingsRaw
	}
	si.sendLog("INFO", fmt.Sprintf("Installing %d %s applications in one transaction...", len(runnableBatch), provider))
	var resp sdk.Response
	runErr := state.AuditTargetsStep(ctx, targets, "install-batch", func() error {
		return si.withInstallTerminal(ctx, provider, func(ctx context.Context) error {
			var callErr error
			resp, callErr = runProviderRequest(ctx, provider, req)
			return callErr
		})
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if providerReturnedNothing(resp, runErr) {
		si.recordFailedResults(resp, provider, "batch %s install failed for %s")
		si.sendLog("WARN", fmt.Sprintf("Batch %s install failed; installing apps one at a time: %v", provider, runErr))
		return nil
	}
	for _, res := range resp.Results {
		switch res.Status {
		case sdk.StatusInstalled:
			si.batch.mark(&si.batch.batchInstalled, res.Item)
		case sdk.StatusAlreadyInstalled:
			if wasUnfinished[res.Item] {
				si.batch.mark(&si.batch.batchInstalled, res.Item)
			} else {
				si.recordLifecycle(res.Item, "", true)
				si.batch.mark(&si.batch.preinstalled, res.Item)
			}
		case sdk.StatusFailed:
			msg := strings.TrimSpace(res.Error)
			if msg == "" {
				msg = fmt.Sprintf("batch %s install failed for %s", provider, res.Item)
			}
			si.batch.setError(res.Item, errors.New(msg))
		}
	}
	return nil
}

// batchProviders groups the providers of apps, in first-seen order, by the
// batch path their plugins declare. Providers whose plugin declares none are
// left out, so their apps install one at a time.
func batchProviders(ctx context.Context, apps []types.CrossPlatformApp) map[installers.BatchPath][]string {
	paths := make(map[installers.BatchPath][]string)
	seen := make(map[string]bool)
	for _, app := range apps {
		provider := app.SelectedOption().Provider
		if provider == "" || seen[provider] {
			continue
		}
		seen[provider] = true
		path := installers.ProviderBatchPath(ctx, provider)
		if path != installers.BatchNone {
			paths[path] = append(paths[path], provider)
		}
	}
	return paths
}

// preparePackageRun batches provider requests by what each provider's plugin
// declares: structured items with one up-front sources call, structured items
// alone (both with per-app eligibility), or package names behind the
// existing scheduling barrier check. The normal lifecycle still runs each
// app's config files, themes, and post-install hooks.
func (si *StreamingInstaller) preparePackageRun(ctx context.Context, allApps, allowedApps []types.CrossPlatformApp, homeDir string) error {
	var check installedCheckResult
	if si.precheck != nil {
		check = *si.precheck
		si.precheck = nil
	} else {
		check = resolveAndCheckInstalled(ctx, allowedApps)
		si.repoMutex.Lock()
		markConfigured(si.repo, allowedApps, check.installed)
		si.repoMutex.Unlock()
	}
	for _, w := range check.warnings {
		si.sendLog("WARN", w.message)
	}
	if len(check.warnings) > 0 {
		si.batch.mu.Lock()
		si.batch.unansweredWarnings = append(si.batch.unansweredWarnings, check.warnings...)
		si.batch.mu.Unlock()
	}
	paths := check.paths
	installed := check.installed
	for _, app := range allApps {
		if !installed[app.Name] {
			continue
		}
		if !si.installUnfinished(app) {
			si.batch.mark(&si.batch.preinstalled, app.Name)
			continue
		}
		// A binary left by a different channel cannot satisfy this package step.
		si.repoMutex.Lock()
		channel, _ := unfinishedChannel(si.repo, app.Name)
		si.repoMutex.Unlock()
		if channel != "" && !strings.EqualFold(channel, app.SelectedChannel()) {
			continue
		}
		// plugin and script commands do more than place a program, so a present
		// binary does not show that their install step finished.
		provider := app.SelectedOption().Provider
		if provider == types.InstallMethodPlugin || provider == "script" {
			continue
		}
		si.batch.mark(&si.batch.batchInstalled, app.Name)
	}
	if slices.ContainsFunc(allowedApps, func(app types.CrossPlatformApp) bool { return !si.batch.has(si.batch.preinstalled, app.Name) }) {
		keepawake.Start(ctx)
	}
	if err := si.repairExistingDocker(ctx, allowedApps, homeDir); err != nil {
		return err
	}
	for _, provider := range paths[installers.BatchItemsWithSources] {
		// An approval can expire during an earlier batch; none starts after.
		policy, err := security.LoadOrgPolicy(homeDir)
		if err != nil {
			return err
		}
		if err := policy.CheckApproval(ctx); err != nil {
			return err
		}
		if err := si.prepareProviderBatch(ctx, allApps, allowedApps, provider); err != nil {
			return err
		}
	}
	for _, provider := range paths[installers.BatchItems] {
		if err := si.prepareStructuredBatch(ctx, allApps, allowedApps, provider, homeDir); err != nil {
			return err
		}
	}
	if hasSchedulingBarrier(allApps) {
		return nil
	}
	for _, manager := range paths[installers.BatchPackages] {
		group, packages := packageBatchGroup(ctx, manager, allowedApps, si.batch.settled, func(message string) { si.sendLog("INFO", message) })
		if len(group) < 2 {
			continue
		}
		// An approval can expire during an earlier batch; none starts after.
		policy, err := security.LoadOrgPolicy(homeDir)
		if err != nil {
			return err
		}
		if err := policy.CheckApproval(ctx); err != nil {
			return err
		}
		if err := AuthorizeInstallation(ctx, group, false); err != nil {
			return err
		}
		targets := make([]string, 0, len(group))
		for _, app := range group {
			targets = append(targets, app.Name)
			si.recordLifecycle(app.Name, app.SelectedChannel(), false)
		}
		opt := group[0].SelectedOption().WithPackages(packages)
		err = state.AuditTargetsStep(ctx, targets, "install-batch", func() error {
			timeout := si.config.InstallationTimeout
			if timeout <= 0 {
				timeout = DefaultInstallerConfig().InstallationTimeout
			}
			batchCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return installPackagesWithPlugin(installers.WithItemScope(batchCtx, opt.Scope), manager, "", opt.Packages(), nil)
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			si.sendLog("WARN", fmt.Sprintf("Batch %s install failed; falling back to individual apps: %v", manager, err))
			continue
		}
		for _, app := range group {
			si.batch.mark(&si.batch.batchInstalled, app.Name)
		}
	}
	return nil
}

// packageBatchGroup returns the apps manager would install in one shared
// transaction, and their packages. Fewer than two install on their own.
func packageBatchGroup(ctx context.Context, manager string, apps []types.CrossPlatformApp, settled func(string) bool, report func(string)) (group []types.CrossPlatformApp, packages []string) {
	for _, app := range apps {
		opt := app.SelectedOption()
		if opt.Provider != manager || settled(app.Name) {
			continue
		}
		// One request carries one install scope; an app at another
		// scope installs on its own.
		if len(group) > 0 && opt.Scope != group[0].SelectedOption().Scope {
			continue
		}
		request, err := opt.ResolvePackages()
		if err != nil || len(request.Packages) == 0 || len(request.Options) > 0 {
			continue
		}
		safe := true
		for _, pkg := range request.Packages {
			safe = safe && batchIdentifier.MatchString(pkg)
		}
		if !safe || app.Validate() != nil {
			continue
		}
		if err := system.CheckApplicationRequirements(ctx, app.Name, opt.SystemRequirements, report); err != nil {
			continue
		}
		group = append(group, app)
		packages = append(packages, request.Packages...)
	}
	return group, packages
}

// repairExistingDocker repairs an already-installed Linux Docker daemon instead
// of replacing its packages through the catalog provider. Running this before
// provider batches and requirement checks ensures a host with a stopped
// docker.io daemon is repaired rather than sent to apt or rejected for
// conflicting packages.
func (si *StreamingInstaller) repairExistingDocker(ctx context.Context, allowedApps []types.CrossPlatformApp, homeDir string) error {
	for _, app := range allowedApps {
		if !installers.IsLinuxDockerOption(app.SelectedOption()) || si.batch.has(si.batch.preinstalled, app.Name) {
			continue
		}
		if si.installUnfinished(app) || !installers.DockerDaemonPresent() {
			continue
		}
		si.sendLog("INFO", fmt.Sprintf("Repairing existing Docker daemon for %s by running %s", app.Name, installers.RedactPluginCommand(ctx, installers.DockerEnsureInstalledCommand)))
		err := RepairExistingDocker(ctx, app, homeDir, si.config.InstallationTimeout)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			si.batch.setError(app.Name, err)
			continue
		}
		si.batch.mark(&si.batch.preinstalled, app.Name)
	}
	return nil
}

// RepairExistingDocker makes the Docker daemon already on this Linux host
// usable through the Docker plugin (start it, add the missing docker command or
// the user's group), under the same policy checks as an install. It never
// replaces the daemon's packages. A timeout of zero uses the default.
func RepairExistingDocker(ctx context.Context, app types.CrossPlatformApp, homeDir string, timeout time.Duration) error {
	policy, err := security.LoadOrgPolicy(homeDir)
	if err != nil {
		return err
	}
	if err := policy.CheckApp(ctx, app); err != nil {
		return err
	}
	if err := policy.CheckApproval(ctx); err != nil {
		return err
	}
	if err := AuthorizeInstallation(ctx, []types.CrossPlatformApp{app}, false); err != nil {
		return err
	}
	if timeout <= 0 {
		timeout = DefaultInstallerConfig().InstallationTimeout
	}
	pluginCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return state.AuditTargetsStep(ctx, []string{app.Name}, "docker-repair", func() error {
		return runPluginCommand(pluginCtx, installers.DockerEnsureInstalledCommand)
	})
}
