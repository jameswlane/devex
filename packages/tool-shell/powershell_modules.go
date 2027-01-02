package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
)

const (
	psModulesCommand      = "powershell-modules"
	psModuleChangeKind    = "powershell-module"
	psActionApply         = "apply"
	psActionRemove        = "remove"
	defaultPSRepository   = "PSGallery"
	psScopeCurrentUser    = "CurrentUser"
	psModulesUsageMessage = "usage: powershell-modules <apply|remove> [module...]"
)

type psModuleSpec struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

type psModulesRequest struct {
	action     string
	targets    []string
	modules    []psModuleSpec
	repository string
}

// psDependency is a module that Install-Module would bring along. It fetches the
// exact version the gallery resolves, even when another one is installed.
type psDependency struct{ name, version string }

// errPSModuleAbsent means PowerShell answered and doesn't have the module.
var errPSModuleAbsent = errors.New("not found in the CurrentUser location after install")

type psInstallPlan struct {
	spec           psModuleSpec
	found          psFoundModule
	depends        []psDependency
	deps           []string // keys of listed modules to install first
	replaceOld     []psModuleRecord
	sourceLocation string
}

type psEditionPlan struct {
	needed       []psModuleSpec
	pending      map[string]bool
	dryRun       bool
	edition      powershell.Edition
	policyErr    string
	repoErr      string
	repoLocation string
	userRoot     string
	local        []psLocalModule
	satisfied    []psModuleSpec
	skipped      map[string]string // lower(name) -> min PowerShell version
	moduleErrs   map[string]string // lower(name) -> error message
	installs     map[string]psInstallPlan
	installOrder []string
	removals     []psModuleRecord
}

type psModuleResultData struct {
	Edition    string `json:"edition"`
	Module     string `json:"module,omitempty"`
	Version    string `json:"version,omitempty"`
	Scope      string `json:"scope"`
	Repository string `json:"repository,omitempty"`
	GalleryURL string `json:"gallery_url,omitempty"`
	Error      string `json:"error,omitempty"`
	DryRun     bool   `json:"dry_run,omitempty"`
}

func (p *ShellPlugin) handlePowerShellModules(ctx context.Context, cc *sdk.CommandContext, items []ShellItem, settings ShellSettings) ([]sdk.Result, error) {
	req, err := resolvePSModulesRequest(items, settings)
	if err != nil {
		return nil, err
	}
	editions, err := discoverPowerShellEditions(ctx, "module management")
	if err != nil {
		return nil, err
	}
	if !cc.Options.DryRun {
		unlock, err := lockPSModuleState()
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	state, err := loadPSModuleState()
	if err != nil {
		return nil, err
	}
	changes := sdk.NewChanges(cc.Options.DryRun)
	run := p.runPSModulesApply
	if req.action == psActionRemove {
		run = p.runPSModulesRemove
	}
	results, err := run(ctx, req, editions, state, changes, cc.Options.DryRun)
	if cc.Options.DryRun {
		printPSPlan(changes.Description(p.Info().Name, psModulesCommand, nil))
	} else {
		printPSModuleResults(results)
	}
	if err != nil {
		return results, err
	}
	return answerItems(items, results, func(about []sdk.Result) sdk.ResultStatus {
		if req.action == psActionRemove {
			return firstStatus(about, sdk.StatusNotInstalled, sdk.StatusPlanned, sdk.StatusRemoved)
		}
		if status := firstStatus(about, sdk.StatusAlreadyInstalled, sdk.StatusPlanned, sdk.StatusInstalled, sdk.StatusRemoved); status != sdk.StatusRemoved {
			return status
		}
		return sdk.StatusInstalled // it only removed modules that are no longer listed
	}), nil
}

// answerItems adds a result for each requested item, such as "apply", because
// DevEx counts an item without one as failed. The results so far are named
// after an edition or its module; status sums up those about the item.
func answerItems(items []ShellItem, results []sdk.Result, status func(about []sdk.Result) sdk.ResultStatus) []sdk.Result {
	answers := slices.Clone(results)
	for _, item := range items {
		if item.ID == "" || slices.ContainsFunc(answers, func(res sdk.Result) bool { return res.Item == item.ID }) {
			continue
		}
		about := slices.DeleteFunc(slices.Clone(results), func(res sdk.Result) bool {
			return !strings.HasSuffix(strings.ToLower(res.Item), "/"+strings.ToLower(item.ID))
		})
		if len(about) == 0 {
			about = results
		}
		answers = append(answers, sdk.Result{Item: item.ID, Status: status(about)})
	}
	return answers
}

// firstStatus returns the first of statuses that a result has, or otherwise.
func firstStatus(results []sdk.Result, otherwise sdk.ResultStatus, statuses ...sdk.ResultStatus) sdk.ResultStatus {
	for _, status := range statuses {
		if slices.ContainsFunc(results, func(res sdk.Result) bool { return res.Status == status }) {
			return status
		}
	}
	return otherwise
}

// printPSPlan shows a dry run to someone who runs the command by hand.
func printPSPlan(plan sdk.Description) {
	for _, action := range plan.Actions {
		if action.Kind == sdk.ActionFile {
			fmt.Printf("%s: %s\n", action.Target, action.Detail)
		} else {
			fmt.Printf("Would %s\n", action.Detail)
		}
	}
	for _, note := range plan.Notes {
		fmt.Println(note)
	}
}

func printPSModuleResults(results []sdk.Result) {
	for _, res := range results {
		if res.Error == "" {
			fmt.Println(strings.TrimSpace(fmt.Sprintf("%s %s: %s", res.Item, res.Version, res.Status)))
		}
	}
}

// Leave time for the CLI to receive a partial preview before its 30s deadline.
var modulePreviewTimeout = 15 * time.Second

func (p *ShellPlugin) describePowerShellModules(ctx context.Context, items []ShellItem, settings ShellSettings, allowPartial bool) (sdk.Description, error) {
	req, err := resolvePSModulesRequest(items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	local := req.action == psActionRemove || len(req.modules) == 0
	preview, cancel := boundedPreview(ctx, modulePreviewTimeout, !local || allowPartial)
	defer cancel()
	editions, err := discoverPowerShellEditions(preview, "module management")
	if ctx.Err() != nil {
		return sdk.Description{}, ctx.Err()
	}
	if err != nil {
		if !errors.Is(err, context.DeadlineExceeded) || preview.Err() == nil {
			return sdk.Description{}, err
		}
		if local {
			return p.pendingEditionCheck(psModulesCommand, append([]string{req.action}, req.targets...)), nil
		}
		changes := sdk.NewChanges(true)
		recordPendingModules(changes, req.modules, "PowerShell edition discovery")
		return p.moduleDescription(changes, true, allowPartial)
	}
	state, err := loadPSModuleState()
	if err != nil {
		return sdk.Description{}, err
	}
	changes := sdk.NewChanges(true)
	if req.action == psActionRemove {
		_, _ = p.runPSModulesRemove(ctx, req, editions, state, changes, true)
		return changes.Description(p.Info().Name, psModulesCommand, append([]string{psActionRemove}, req.targets...)), nil
	}
	_, _ = p.runPSModulesApply(preview, req, editions, state, changes, true)
	if ctx.Err() != nil {
		return sdk.Description{}, ctx.Err()
	}
	return p.moduleDescription(changes, preview.Err() != nil, allowPartial)
}

// Older callers also use describe to enforce source rules before making changes.
func (p *ShellPlugin) moduleDescription(changes *sdk.Changes, partial, allowPartial bool) (sdk.Description, error) {
	if partial && !allowPartial {
		return sdk.Description{}, errors.New("PowerShell module preview timed out before all download sources could be verified. Try again")
	}
	desc := changes.Description(p.Info().Name, psModulesCommand, []string{psActionApply})
	desc.Partial = partial
	return desc, nil
}

func recordPendingModules(changes *sdk.Changes, modules []psModuleSpec, lookup string) {
	for _, spec := range modules {
		_ = changes.Do(sdk.PlannedAction{Kind: sdk.ActionPackage, Target: spec.Name, Scope: sdk.ScopeUser,
			Detail: fmt.Sprintf("check PowerShell module %s before installing it if needed (%s did not finish in time. Try again)", spec.Name, lookup)}, nil)
	}
}

func listLocalModules(ctx context.Context, ed powershell.Edition, names []string) (string, []psLocalModule, error) {
	if len(names) == 0 {
		return "", nil, nil
	}
	script, err := buildListModulesScript(names)
	if err != nil {
		return "", nil, err
	}
	out, err := psRunScript(ctx, ed, script)
	if err != nil {
		return "", nil, fmt.Errorf("%s: list installed modules: %w", ed.Name, err)
	}
	resp, err := decodePSJSON[psListModulesResp](out)
	if err != nil {
		return "", nil, fmt.Errorf("%s: %w", ed.Name, err)
	}
	return resp.UserRoot, resp.Modules, nil
}

func collectInspectionNames(specs []psModuleSpec, owned []psModuleRecord) []string {
	seen := make(map[string]bool)
	var names []string
	add := func(name string) {
		key := strings.ToLower(name)
		if !seen[key] {
			seen[key] = true
			names = append(names, name)
		}
	}
	for _, spec := range specs {
		add(spec.Name)
	}
	for _, rec := range owned {
		add(rec.Name)
	}
	return names
}

func (p *ShellPlugin) runPSModulesApply(ctx context.Context, req psModulesRequest, editions []powershell.Edition, state *psModuleState, changes *sdk.Changes, dryRun bool) ([]sdk.Result, error) {
	configured := make(map[string]psModuleSpec, len(req.modules))
	for _, spec := range req.modules {
		configured[strings.ToLower(spec.Name)] = spec
	}
	// Inspect both editions locally before a gallery lookup can exhaust the budget.
	plans := make([]*psEditionPlan, 0, len(editions))
	for _, ed := range editions {
		plans = append(plans, planApplyForEdition(ctx, req, ed, state, changes, dryRun, configured))
	}
	for _, plan := range plans {
		plan.resolveGallery(ctx, req, state, configured)
	}
	// Keep configuration order and name each module once across editions.
	var pending []psModuleSpec
	for _, spec := range req.modules {
		key := strings.ToLower(spec.Name)
		if slices.ContainsFunc(plans, func(plan *psEditionPlan) bool { return plan.pending[key] }) {
			pending = append(pending, spec)
		}
	}
	recordPendingModules(changes, pending, req.repository+" lookup")
	if ctx.Err() == nil {
		promoteIncompatibleModules(req.modules, plans)
	}

	var results []sdk.Result
	var errs []error
	for _, plan := range plans {
		edResults, edErrs := executeEditionApplyPlan(ctx, req, plan, state, changes, dryRun)
		results = append(results, edResults...)
		errs = append(errs, edErrs...)
	}
	if len(results) == 0 && len(errs) == 0 {
		data, _ := json.Marshal(map[string]any{"action": psActionApply, "dry_run": dryRun})
		results = append(results, sdk.Result{Item: psModulesCommand, Status: sdk.StatusAlreadyInstalled, Data: data})
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

func recordRefusal(changes *sdk.Changes, target, reason string) {
	_ = changes.Do(sdk.PlannedAction{
		Kind:   sdk.ActionPackage,
		Target: target,
		Scope:  sdk.ScopeUser,
		Detail: "fail: " + reason,
	}, nil)
}

func psResultItem(ed powershell.Edition, moduleName string) string {
	if moduleName == "" {
		return ed.Name
	}
	return ed.Name + "/" + moduleName
}

func formatSpecLabel(spec psModuleSpec) string {
	if spec.Version != "" {
		return spec.Name + " " + spec.Version
	}
	return spec.Name
}

func isValidHTTPURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Host != "" && (parsed.Scheme == "https" || parsed.Scheme == "http")
}

func psModuleResult(ed powershell.Edition, name, version, repo, galleryURL string, status sdk.ResultStatus, changes []sdk.Change, dryRun bool) sdk.Result {
	data, _ := json.Marshal(psModuleResultData{
		Edition:    ed.Name,
		Module:     name,
		Version:    version,
		Scope:      psScopeCurrentUser,
		Repository: repo,
		GalleryURL: galleryURL,
		DryRun:     dryRun,
	})
	return sdk.Result{
		Item:    psResultItem(ed, name),
		Status:  status,
		Version: version,
		Changes: changes,
		Data:    data,
	}
}

func psFailedResult(item string, ed powershell.Edition, name, reason string, dryRun bool) sdk.Result {
	data, _ := json.Marshal(psModuleResultData{
		Edition: ed.Name,
		Module:  name,
		Scope:   psScopeCurrentUser,
		Error:   reason,
		DryRun:  dryRun,
	})
	return sdk.Result{
		Item:   item,
		Status: sdk.StatusFailed,
		Error:  reason,
		Data:   data,
	}
}
