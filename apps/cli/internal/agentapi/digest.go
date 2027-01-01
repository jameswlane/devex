package agentapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/configfiles"
	"github.com/jameswlane/devex/apps/cli/internal/execinputs"
	"github.com/jameswlane/devex/apps/cli/internal/security"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	"github.com/jameswlane/devex/apps/cli/internal/utils"
)

// PlanChangedMessage starts the error an install returns when its confirmed
// plan digest no longer matches. Remote callers recognize it in the output.
const PlanChangedMessage = "the installation plan changed after it was confirmed"

// ExecutionPolicy is the effective configuration that changes what an
// install does besides the applications themselves.
type ExecutionPolicy struct {
	RollbackOnFailure  bool `json:"rollback_on_failure"`
	InstallConcurrency int  `json:"install_concurrency"`
	Offline            bool `json:"offline"`
	NoCache            bool `json:"no_cache"`
	SkipPluginDownload bool `json:"skip_plugin_download"`
}

// ExecutionTrust is the effective plugin trust configuration of an install.
// It is bound into the digest but not shown, since it names local paths and URLs.
type ExecutionTrust struct {
	PluginRegistryURL     string
	PluginPublicKey       string
	PluginPublicKeyDigest string
}

// ExecutionSnapshot is a fully resolved install: the selected root
// applications whose lifecycles run, the settings they run with (including
// the resolved command-security policy), the plan shown for them, the
// execution policy, the plugin trust configuration and the local files the
// roots read while installing. Digest covers the execution, so a confirmed digest
// authorizes exactly this execution and nothing else.
type ExecutionSnapshot struct {
	Roots    []types.CrossPlatformApp
	Settings config.CrossPlatformSettings
	Plan     Plan
	Policy   ExecutionPolicy
	Trust    ExecutionTrust
	Security *security.SecurityConfig
	Inputs   execinputs.Inputs
	Digest   string

	// DroppedApps holds the advisory warnings added after computing Digest.
	DroppedApps []string
}

// RootNames returns the names of the selected root applications.
func (e ExecutionSnapshot) RootNames() []string {
	names := make([]string, 0, len(e.Roots))
	for _, app := range e.Roots {
		names = append(names, app.Name)
	}
	return names
}

// ResolveExecution resolves an install request once into the snapshot that
// both its preview digest and its execution use. The digest binds the
// selected roots (with their complete definitions, in execution order), the
// plan's order, methods, effects and warnings, the complete definition of
// every planned application including catalog dependencies (install
// commands, hooks, alternatives, files), the execution policy and plugin
// trust, the effective command-security policy (embedded settings or
// security.yaml), and the content of every config_files and copy-hook source
// plus the presence of every config_files marker the roots read. Any change
// to them changes the digest. Settings.ResolvedSecurity is set so execution
// uses the resolved security policy instead of loading it again.
func ResolveExecution(ctx context.Context, s config.CrossPlatformSettings, r PlanRequest, policy ExecutionPolicy, trust ExecutionTrust) (ExecutionSnapshot, error) {
	// One selection feeds both the plan and the roots: selecting twice could
	// see different host state and digest a plan other than the one executed
	// (#811).
	selection, err := SelectApplicationsWithWarnings(ctx, s, r)
	if err != nil {
		return ExecutionSnapshot{Plan: Plan{Apps: []PlannedApp{}, DependencyOrder: []string{}, Warnings: []string{}}}, APIError(err)
	}
	plan, err := planSelection(ctx, selection)
	if err != nil {
		return ExecutionSnapshot{Plan: plan}, err
	}
	roots, merged := selection.Apps, selection.Settings
	clonedRoots := make([]types.CrossPlatformApp, len(roots))
	for i, app := range roots {
		clonedRoots[i] = app.Clone()
	}
	roots = clonedRoots
	byName := map[string]types.CrossPlatformApp{}
	for _, app := range merged.GetAllApps() {
		byName[normalizeInstallLookup(app.Name)] = app.Clone()
	}
	for _, app := range roots {
		byName[normalizeInstallLookup(app.Name)] = app.Clone()
	}
	definitions := make([]types.CrossPlatformApp, 0, len(plan.DependencyOrder))
	for _, name := range plan.DependencyOrder {
		definitions = append(definitions, byName[normalizeInstallLookup(name)])
	}
	securityConfig, err := merged.LoadSecurityConfigForSettings()
	if err != nil {
		return ExecutionSnapshot{Plan: plan}, APIError(ConfigError(fmt.Errorf("load the command security policy: %w", err)))
	}
	merged.ResolvedSecurity = securityConfig
	inputs, err := rootInputs(roots)
	if err != nil {
		return ExecutionSnapshot{Plan: plan}, APIError(err)
	}
	// Plugin settings reach the plugins that execute the plan, so a plan
	// confirmed under one set of settings must not run under another. They are
	// hashed, never shown, so a secret among them stays unprinted.
	data, err := json.Marshal(struct {
		Roots       []types.CrossPlatformApp
		Plan        Plan
		Definitions []types.CrossPlatformApp
		Policy      ExecutionPolicy
		Trust       ExecutionTrust
		Security    *security.SecurityConfig
		Inputs      execinputs.Inputs
		Plugins     map[string]map[string]any
		// Another catalog app can change which root a dependency names, and
		// so what waits for what, without changing the roots or the plan.
		Dependencies map[string][]string
	}{roots, plan, definitions, policy, trust, securityConfig, inputs, merged.Plugins, types.InRunDependencies(roots)})
	if err != nil {
		return ExecutionSnapshot{Plan: plan}, APIError(fmt.Errorf("encode the plan digest: %w", err))
	}
	sum := sha256.Sum256(data)
	// These notices describe applications outside the plan, so they cannot invalidate approval.
	dropped := r.droppedApps(selection)
	plan.Warnings = append(plan.Warnings, dropped...)
	return ExecutionSnapshot{DroppedApps: dropped, Roots: roots, Settings: merged, Plan: plan, Policy: policy, Trust: trust, Security: securityConfig, Inputs: inputs, Digest: "sha256:" + hex.EncodeToString(sum[:])}, nil
}

// rootInputs fingerprints the local files the roots read while installing:
// config_files sources and markers, and copy-hook sources, expanded the same
// way execution expands them, for the selected platform configuration and
// its alternatives.
func rootInputs(roots []types.CrossPlatformApp) (execinputs.Inputs, error) {
	inputs := execinputs.Inputs{Files: map[string]string{}, Markers: map[string]bool{}}
	var identity *sdk.UserIdentity
	for _, app := range roots {
		opts := make([]types.InstallOption, 0, len(app.Install))
		for _, opt := range app.Install {
			if opt.AppliesToOS(types.CatalogOS()) {
				opts = append(opts, app.ResolvedOption(opt))
			}
		}
		if len(opts) == 0 {
			opts = append(opts, app.SelectedOption())
		}
		for _, opt := range opts {
			for _, file := range opt.ConfigFiles {
				if source, err := configfiles.Expand(file.Source); err == nil {
					inputs.Files[source] = execinputs.Fingerprint(source)
				}
				for _, marker := range file.RequiresAny {
					if path, err := configfiles.Expand(marker); err == nil {
						inputs.Markers[path] = execinputs.MarkerPresent(path)
					}
				}
			}
			for _, hook := range append(append([]types.InstallCommand{}, opt.Hooks.PreInstall...), opt.Hooks.PostInstall...) {
				unit := hook.SystemdUser
				if hook.Copy == nil && (unit == nil || unit.Source == "") {
					continue
				}
				if identity == nil {
					plan, err := sdk.NewPrivilegeResolver().Plan(sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: "install-hooks"})
					if err != nil {
						return inputs, fmt.Errorf("resolve the install user for the files of install hooks: %w", err)
					}
					identity = plan.IntendedUser
				}
				if hook.Copy != nil {
					source := utils.ExpandUserPlaceholders(hook.Copy.Source, *identity)
					inputs.Files[source] = execinputs.Fingerprint(source)
				}
				if unit != nil && unit.Source != "" {
					source := utils.SystemdUnitSource(*unit, *identity)
					inputs.Files[source] = execinputs.Fingerprint(source)
				}
			}
		}
	}
	return inputs, nil
}

// CheckCatalogNames reports names that match no catalog application on any
// platform. Unlike install selection it does not filter by the local
// platform, so a host can check names for another host's platform.
func CheckCatalogNames(settings config.CrossPlatformSettings, names []string) error {
	known := map[string]bool{}
	for _, app := range settings.GetAllApps() {
		known[normalizeInstallLookup(app.Name)] = true
		for _, opt := range app.Install {
			if cmd := opt.InstallCommand(); cmd != "" {
				known[normalizeInstallLookup(cmd)] = true
			}
		}
	}
	var unknown []string
	for _, name := range names {
		if !known[normalizeInstallLookup(name)] {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		return fmt.Errorf("applications not found in the catalog: %s; run 'devex list available' to see application names", strings.Join(unknown, ", "))
	}
	return nil
}
