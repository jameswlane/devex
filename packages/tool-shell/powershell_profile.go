package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/powershell"
	managed "github.com/jameswlane/devex/packages/plugin-sdk/shellrc"
)

const (
	psShellName         = "powershell"
	psEditionCoreKey    = "core"
	psEditionDesktopKey = "desktop"
	psCoreBackupDir     = "powershell-7"
	psDesktopBackupDir  = "windows-powershell-5.1"
	psDevExHeader       = "# DevEx Shell Configuration"
	psReadLineHistory   = "if (Get-Module PSReadLine) { try { Set-PSReadLineOption -HistoryNoDuplicates -ErrorAction Stop } catch {} }"
	psSetupDescribeFlag = "--shell=powershell"
)

// isWindows reports whether the current platform is Windows; tests replace it.
var isWindows = func() bool { return runtime.GOOS == "windows" }

type psSetupPlan struct {
	edition powershell.Edition
	lines   []string
	blocked string
	err     error
}

type psSetupResultData struct {
	Shell       string           `json:"shell"`
	Edition     string           `json:"edition"`
	Version     string           `json:"version,omitempty"`
	ConfigFile  string           `json:"config_file"`
	Configured  *bool            `json:"configured,omitempty"`
	Changed     *bool            `json:"changed,omitempty"`
	Lines       []string         `json:"lines,omitempty"`
	DryRun      bool             `json:"dry_run,omitempty"`
	Blocked     string           `json:"blocked,omitempty"`
	Error       string           `json:"error,omitempty"`
	Description *sdk.Description `json:"description,omitempty"`
}

type psConfigResultData struct {
	Shell      string `json:"shell"`
	Edition    string `json:"edition"`
	Version    string `json:"version,omitempty"`
	ConfigFile string `json:"config_file"`
	Exists     bool   `json:"exists"`
	Configured bool   `json:"configured"`
	Blocked    string `json:"blocked,omitempty"`
}

func psEditionKey(ed powershell.Edition) string {
	if ed.Core {
		return psEditionCoreKey
	}
	return psEditionDesktopKey
}

func psEditionBackupDir(ed powershell.Edition) string {
	if ed.Core {
		return psCoreBackupDir
	}
	return psDesktopBackupDir
}

func discoverPowerShellEditions(ctx context.Context, operation string) ([]powershell.Edition, error) {
	if !isWindows() {
		return nil, fmt.Errorf("PowerShell %s is only supported on Windows", operation)
	}
	editions, err := powershell.Editions(ctx)
	if err != nil {
		return nil, err
	}
	if len(editions) == 0 {
		return nil, fmt.Errorf("no installed PowerShell editions found")
	}
	return editions, nil
}

// powerShellDefaultEntries returns the default DevEx profile lines for PowerShell.
func powerShellDefaultEntries() []string {
	aliases := [][2]string{
		{"ll", "Get-ChildItem"},
		{"la", "Get-ChildItem -Force"},
		{"..", "Set-Location .."},
		{"...", "Set-Location ../.."},
	}
	entries := make([]string, 0, len(aliases)+1)
	for _, pair := range aliases {
		line, err := managed.PowerShellAlias(pair[0], pair[1])
		if err == nil {
			entries = append(entries, line)
		}
	}
	return append(entries, psReadLineHistory)
}

func formatEditionBlocked(ed powershell.Edition, reason string) string {
	return fmt.Sprintf("%s (%s): %s", ed.Name, ed.Profile, reason)
}

func planPowerShellSetup(editions []powershell.Edition, changes *sdk.Changes) []psSetupPlan {
	configs := powerShellDefaultEntries()
	entries := append([]string{psDevExHeader}, configs...)
	plans := make([]psSetupPlan, 0, len(editions))
	for _, ed := range editions {
		plans = append(plans, planPowerShellEdition(ed, entries, configs, changes))
	}
	return plans
}

func planPowerShellEdition(ed powershell.Edition, entries, configs []string, changes *sdk.Changes) psSetupPlan {
	if ed.Blocked != "" {
		detail := fmt.Sprintf("%s: failed (blocked): %s", ed.Name, ed.Blocked)
		_ = changes.Do(sdk.PlannedAction{Kind: sdk.ActionFile, Target: ed.Profile, Scope: sdk.ScopeUser, Detail: detail}, nil)
		return psSetupPlan{edition: ed, blocked: ed.Blocked}
	}
	added, err := managed.PlanMergeLegacy(ed.Profile, entries, configs)
	if err != nil {
		detail := fmt.Sprintf("%s: failed: %v", ed.Name, err)
		_ = changes.Do(sdk.PlannedAction{Kind: sdk.ActionFile, Target: ed.Profile, Scope: sdk.ScopeUser, Detail: detail}, nil)
		return psSetupPlan{edition: ed, err: err}
	}
	if len(added) == 0 {
		changes.Note(fmt.Sprintf("%s (%s): already up to date", ed.Name, ed.Profile))
	}
	for _, line := range added {
		_ = changes.Do(sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: ed.Profile,
			Scope:  sdk.ScopeUser,
			Detail: fmt.Sprintf("%s: add to DevEx block: %s", ed.Name, line),
		}, nil)
	}
	return psSetupPlan{edition: ed, lines: added}
}

// boundedPreview limits a preview only when its caller accepts a partial one. A
// source check must get the full answer, or it refuses a request that
// downloads nothing.
func boundedPreview(ctx context.Context, limit time.Duration, bounded bool) (context.Context, context.CancelFunc) {
	if !bounded {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, limit)
}

func (p *ShellPlugin) pendingEditionCheck(command string, args []string) sdk.Description {
	changes := sdk.NewChanges(true)
	_ = changes.Do(sdk.PlannedAction{Kind: sdk.ActionShell, Target: "PowerShell", Scope: sdk.ScopeUser, Detail: "check installed PowerShell editions (PowerShell edition discovery did not finish in time. Try again)"}, nil)
	desc := changes.Description(p.Info().Name, command, args)
	desc.Partial = true
	return desc
}

func (p *ShellPlugin) describePowerShellSetup(ctx context.Context, allowPartial bool) (sdk.Description, error) {
	// Setup allows ten seconds for a profile preview.
	preview, cancel := boundedPreview(ctx, min(modulePreviewTimeout, 7*time.Second), allowPartial)
	defer cancel()
	editions, err := discoverPowerShellEditions(preview, "profile setup")
	if ctx.Err() != nil {
		return sdk.Description{}, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) && preview.Err() != nil {
		return p.pendingEditionCheck("setup", []string{psSetupDescribeFlag}), nil
	}
	if err != nil {
		return sdk.Description{}, err
	}
	changes := sdk.NewChanges(true)
	planPowerShellSetup(editions, changes)
	return changes.Description(p.Info().Name, "setup", []string{psSetupDescribeFlag}), nil
}

func (p *ShellPlugin) handlePowerShellSetup(ctx context.Context, cc *sdk.CommandContext) ([]sdk.Result, error) {
	editions, err := discoverPowerShellEditions(ctx, "profile setup")
	if err != nil {
		return nil, err
	}
	if cc.Options.DryRun {
		return p.dryRunPowerShellSetup(editions)
	}
	return p.applyPowerShellSetup(ctx, cc, editions)
}

func (p *ShellPlugin) dryRunPowerShellSetup(editions []powershell.Edition) ([]sdk.Result, error) {
	changes := sdk.NewChanges(true)
	plans := planPowerShellSetup(editions, changes)
	desc := changes.Description(p.Info().Name, "setup", []string{psSetupDescribeFlag})
	printPSPlan(desc)
	results := make([]sdk.Result, 0, len(plans))
	var errs []error
	for _, plan := range plans {
		res, err := psSetupPlanResult(plan, desc)
		results = append(results, res)
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

func psSetupPlanResult(plan psSetupPlan, desc sdk.Description) (sdk.Result, error) {
	ed := plan.edition
	payload := psSetupResultData{
		Shell:       psShellName,
		Edition:     ed.Name,
		Version:     ed.Version,
		ConfigFile:  ed.Profile,
		DryRun:      true,
		Description: &desc,
	}
	if plan.blocked != "" {
		msg := formatEditionBlocked(ed, plan.blocked)
		payload.Blocked = plan.blocked
		data, _ := json.Marshal(payload)
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg, Data: data}, errors.New(msg)
	}
	if plan.err != nil {
		msg := formatEditionBlocked(ed, plan.err.Error())
		payload.Error = plan.err.Error()
		data, _ := json.Marshal(payload)
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg, Data: data}, errors.New(msg)
	}
	lines := plan.lines
	if lines == nil {
		lines = []string{}
	}
	status := sdk.StatusPlanned
	if len(lines) == 0 {
		status = sdk.StatusAlreadyInstalled
	}
	payload.Lines = lines
	data, _ := json.Marshal(payload)
	return sdk.Result{Item: ed.Name, Status: status, Data: data}, nil
}

func (p *ShellPlugin) applyPowerShellSetup(ctx context.Context, cc *sdk.CommandContext, editions []powershell.Edition) ([]sdk.Result, error) {
	results := make([]sdk.Result, 0, len(editions))
	var errs []error
	for _, ed := range editions {
		res, err := p.applyPowerShellEdition(ctx, cc, ed)
		results = append(results, res)
		if err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

func (p *ShellPlugin) applyPowerShellEdition(ctx context.Context, cc *sdk.CommandContext, ed powershell.Edition) (sdk.Result, error) {
	configuredFalse := false
	if ed.Blocked != "" {
		msg := formatEditionBlocked(ed, ed.Blocked)
		data, _ := json.Marshal(psSetupResultData{
			Shell:      psShellName,
			Edition:    ed.Name,
			Version:    ed.Version,
			ConfigFile: ed.Profile,
			Configured: &configuredFalse,
			Blocked:    ed.Blocked,
		})
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg, Data: data}, errors.New(msg)
	}
	cc.Progress(ed.Name, fmt.Sprintf("Adding PowerShell configurations for %s...", ed.Name), 70)
	changed, err := p.addShellConfigurations(psShellName, ed.Profile)
	if err != nil {
		msg := formatEditionBlocked(ed, err.Error())
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg}, errors.New(msg)
	}
	var changes []sdk.Change
	if changed {
		changes = []sdk.Change{{
			Kind:   "file",
			Action: "update",
			Name:   ed.Profile,
			Detail: map[string]any{"shell": psShellName, "edition": ed.Name},
		}}
	}
	rechecked, err := powershell.Recheck(ctx, ed)
	if err != nil {
		msg := formatEditionBlocked(ed, fmt.Sprintf("recheck profile: %v", err))
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Changes: changes, Error: msg}, errors.New(msg)
	}
	if rechecked.Blocked != "" {
		msg := formatEditionBlocked(rechecked, rechecked.Blocked)
		data, _ := json.Marshal(psSetupResultData{
			Shell:      psShellName,
			Edition:    rechecked.Name,
			Version:    rechecked.Version,
			ConfigFile: rechecked.Profile,
			Configured: &configuredFalse,
			Changed:    &changed,
			Blocked:    rechecked.Blocked,
		})
		return sdk.Result{Item: rechecked.Name, Status: sdk.StatusFailed, Changes: changes, Error: msg, Data: data}, errors.New(msg)
	}
	status := sdk.StatusInstalled
	if !changed {
		status = sdk.StatusAlreadyInstalled
	}
	configuredTrue := true
	data, _ := json.Marshal(psSetupResultData{
		Shell:      psShellName,
		Edition:    rechecked.Name,
		Version:    rechecked.Version,
		ConfigFile: rechecked.Profile,
		Configured: &configuredTrue,
		Changed:    &changed,
	})
	cc.Progress(rechecked.Name, fmt.Sprintf("%s configured successfully", rechecked.Name), 100)
	return sdk.Result{Item: rechecked.Name, Status: status, Changes: changes, Data: data}, nil
}

func (p *ShellPlugin) handlePowerShellConfig(ctx context.Context) ([]sdk.Result, error) {
	editions, err := discoverPowerShellEditions(ctx, "profile config")
	if err != nil {
		return nil, err
	}
	fmt.Printf("Current shell: %s\n", psShellName)
	results := make([]sdk.Result, 0, len(editions))
	var errs []error
	for _, ed := range editions {
		res, readErr := inspectPowerShellConfig(ed)
		results = append(results, res)
		if readErr != nil {
			errs = append(errs, readErr)
		}
	}
	if len(errs) > 0 {
		return results, errors.Join(errs...)
	}
	return results, nil
}

func inspectPowerShellConfig(ed powershell.Edition) (sdk.Result, error) {
	fmt.Printf("Edition: %s (%s)\nConfiguration file: %s\n", ed.Name, ed.Version, ed.Profile)
	exists, entries, readErr := managed.Read(ed.Profile)
	if readErr != nil {
		msg := formatEditionBlocked(ed, readErr.Error())
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg}, errors.New(msg)
	}
	configured := exists && len(entries) > 0
	switch {
	case !exists:
		fmt.Printf("❌ Configuration file does not exist: %s\n", ed.Profile)
	case configured:
		fmt.Printf("✅ DevEx configurations are present in %s\n", ed.Profile)
	default:
		fmt.Printf("❌ No DevEx configurations found in %s\n", ed.Profile)
	}
	if ed.Blocked != "" {
		fmt.Printf("⚠️  Profile blocked: %s\n", ed.Blocked)
	}
	status := sdk.StatusNotInstalled
	if configured {
		status = sdk.StatusInstalled
	}
	data, _ := json.Marshal(psConfigResultData{
		Shell:      psShellName,
		Edition:    ed.Name,
		Version:    ed.Version,
		ConfigFile: ed.Profile,
		Exists:     exists,
		Configured: configured,
		Blocked:    ed.Blocked,
	})
	if ed.Blocked != "" {
		msg := formatEditionBlocked(ed, ed.Blocked)
		return sdk.Result{Item: ed.Name, Status: sdk.StatusFailed, Error: msg, Data: data}, errors.New(msg)
	}
	return sdk.Result{Item: ed.Name, Status: status, Data: data}, nil
}

func (p *ShellPlugin) handlePowerShellBackup(ctx context.Context, cc *sdk.CommandContext) ([]sdk.Result, error) {
	editions, err := discoverPowerShellEditions(ctx, "profile backup")
	if err != nil {
		return nil, err
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, fmt.Errorf("failed to get home directory: %w", err)
	}
	homeDir := identity.HomeDir

	profiles := make([]string, 0, len(editions))
	for _, ed := range editions {
		profiles = append(profiles, ed.Profile)
	}
	if cc.Options.DryRun {
		data, _ := json.Marshal(map[string]any{
			"shell":   psShellName,
			"files":   profiles,
			"dry_run": true,
		})
		return []sdk.Result{{Item: psShellName, Status: sdk.StatusPlanned, Data: data}}, nil
	}

	backupPath, err := p.createBackupDirectory(homeDir)
	if err != nil {
		return nil, err
	}
	backedUpFiles, skipped := backupPowerShellEditions(editions, backupPath, sdk.PathsForHome(homeDir).Backups())
	if len(backedUpFiles) == 0 && len(skipped) > 0 {
		return nil, fmt.Errorf("no files were backed up; could not copy %s", strings.Join(skipped, ", "))
	}

	p.reportBackupResults(len(backedUpFiles), len(skipped), backupPath)
	changes := make([]sdk.Change, 0, len(backedUpFiles))
	for _, dst := range backedUpFiles {
		changes = append(changes, sdk.Change{Kind: "file", Action: "create", Name: dst})
	}
	resultData := map[string]any{
		"shell":       psShellName,
		"backup_path": backupPath,
		"files":       backedUpFiles,
		"count":       len(backedUpFiles),
	}
	if len(skipped) > 0 {
		resultData["skipped"] = skipped
	}
	data, _ := json.Marshal(resultData)
	result := sdk.Result{Item: psShellName, Status: sdk.StatusInstalled, Changes: changes, Data: data}
	if len(skipped) > 0 {
		err = fmt.Errorf("the backup in %s is incomplete; could not copy %s", backupPath, strings.Join(skipped, ", "))
		result.Status, result.Error = sdk.StatusFailed, err.Error()
	}
	return []sdk.Result{result}, err
}

func backupPowerShellEditions(editions []powershell.Edition, backupPath, backupsDir string) (copied, skipped []string) {
	for _, ed := range editions {
		if _, statErr := os.Lstat(ed.Profile); errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		editionDir := filepath.Join(backupPath, psEditionBackupDir(ed))
		if mkErr := os.MkdirAll(editionDir, 0o700); mkErr != nil {
			skipped = append(skipped, ed.Profile)
			continue
		}
		c, s := backupTree(ed.Profile, filepath.Join(editionDir, filepath.Base(ed.Profile)), backupsDir)
		copied = append(copied, c...)
		skipped = append(skipped, s...)
	}
	return copied, skipped
}
