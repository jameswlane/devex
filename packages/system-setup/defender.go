package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const defenderCommand = "defender"

var defenderInfo = sdk.PluginCommand{
	Name:        defenderCommand,
	Description: "Exclude folders from Microsoft Defender scans",
	Usage:       "defender [--apply] [--dry-run] [--config FILE] [--restore RECORD]",
	Flags: map[string]string{
		"apply":   "Apply the defender: section of system/windows/config.yaml",
		"dry-run": "Show the planned changes without making them",
		"config":  "Read the defender: section from this YAML file",
		"restore": "Remove the exclusions recorded in this file",
	},
}

// DefenderConfig is the `defender:` section of system/windows/config.yaml.
type DefenderConfig struct {
	// Exclude lists the folders that Microsoft Defender stops scanning. An entry
	// without a text is nil: YAML would leave it out of a list of strings.
	Exclude []*string `yaml:"exclude"`
}

// defenderRecord lists the exclusions that one apply added. --restore removes
// those and no others, and takes them off the list.
type defenderRecord struct {
	windowsRecordHead
	Added []string `json:"added"`
}

const defenderInspectScript = `
$policy = Get-ItemProperty -LiteralPath 'HKLM:\SOFTWARE\Policies\Microsoft\Windows Defender' -ErrorAction SilentlyContinue
Send @{ managed = ($policy.DisableLocalAdminMerge -eq 1) }
if ($request.elevated) {
	foreach ($path in @((Get-MpPreference).ExclusionPath)) { if ($path) { Send @{ path = [string]$path } } }
}
`

// defenderApplyScript adds or removes exclusions and reads them back. An
// exclusion that was there before is never touched by an apply, and is removed
// in the spelling that Defender has.
const defenderApplyScript = `
function Read-Exclusions { foreach ($path in @((Get-MpPreference).ExclusionPath)) { if ($path) { [string]$path } } }
function Find-Exclusion($all, $path) { $all | Where-Object { $_.TrimEnd('\') -eq $path } | Select-Object -First 1 }
$before = @(Read-Exclusions)
$problems = @{}
foreach ($path in @($request.paths)) {
	$found = Find-Exclusion $before $path
	try {
		if ($request.remove) { if ($found) { Remove-MpPreference -ExclusionPath $found } }
		elseif (-not $found) { Add-MpPreference -ExclusionPath $path }
	} catch { $problems[$path] = $_.Exception.Message }
}
$after = @()
$unread = ''
try { $after = @(Read-Exclusions) } catch { $unread = $_.Exception.Message }
foreach ($path in @($request.paths)) {
	Send @{ path = $path; before = [bool](Find-Exclusion $before $path); after = [bool](Find-Exclusion $after $path); error = $problems[$path]; unread = $unread }
}
`

type defenderStep struct {
	path string
	// done means that nothing has to change. It is only known with administrator rights.
	done    bool
	problem string
}

type defenderPlan struct {
	paths  sdk.Paths
	source string
	// restore is the record being undone, or empty.
	restore string
	dryRun  bool
	// exact is false without administrator rights: Windows then hides the exclusions.
	exact bool
	// managed means that Windows only follows the exclusions of an organization.
	managed bool
	steps   []defenderStep
	// left are exclusions that DevEx added and that are no longer configured.
	left []string
}

func (s defenderStep) changes() bool { return !s.done && s.problem == "" }

func (p *SystemSetupPlugin) handleDefender(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	plan, err := p.planDefender(ctx, cc, items, settings)
	if err != nil {
		return nil, err
	}
	plan.print()
	if !slices.ContainsFunc(plan.steps, defenderStep.changes) {
		return plan.results(), nil
	}
	command := windowsCommand(defenderCommand, "--apply", settings)
	if plan.restore != "" {
		command = windowsCommand(defenderCommand, "--restore="+powershellQuote(plan.restore), SystemSettings{})
	}
	if plan.dryRun {
		fmt.Println("\nDry run: nothing was changed")
		return plan.results(), nil
	}
	if !settings.Apply && plan.restore == "" {
		fmt.Printf("\nTo apply these changes, open a terminal with Run as administrator and run: %s\n", command)
		return plan.results(), nil
	}
	if plan.managed && plan.restore == "" {
		return nil, errors.New("nothing was changed: your organization manages the exclusions of Defender, and Windows ignores the ones added on this computer")
	}
	return plan.apply(ctx, command)
}

func (p *SystemSetupPlugin) describeDefender(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	plan, err := p.planDefender(ctx, cc, items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       defenderCommand,
		Actions:       []sdk.PlannedAction{},
	}
	if plan.source == "" {
		desc.Notes = append(desc.Notes, fmt.Sprintf("No Defender exclusions are configured in %s", userWindowsConfigPath(plan.paths)))
	}
	for _, step := range plan.steps {
		if step.problem != "" {
			return sdk.Description{}, fmt.Errorf("%s: %s", step.path, step.problem)
		}
		if step.changes() {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionShell, Target: step.path, Scope: sdk.ScopeSystem, Detail: plan.describe(step)})
		}
	}
	for _, path := range plan.left {
		desc.Notes = append(desc.Notes, path+": "+plan.describeLeft(path))
	}
	desc.AlreadySatisfied = len(desc.Actions) == 0
	return desc, nil
}

// planDefender reads the configuration or the record and compares it with
// Defender. It changes nothing.
func (p *SystemSetupPlugin) planDefender(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (defenderPlan, error) {
	if len(items) > 0 {
		return defenderPlan{}, errors.New("defender takes no positional arguments")
	}
	if p.platform() != "windows" {
		return defenderPlan{}, errors.New("the Defender exclusions are only available on Windows")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return defenderPlan{}, fmt.Errorf("resolve user: %w", err)
	}
	plan := defenderPlan{
		paths:   sdk.PathsForHome(identity.HomeDir),
		restore: settings.Restore,
		dryRun:  settings.DryRun || (cc != nil && cc.Options.DryRun),
		exact:   windowsReadScope() == sdk.ScopeSystem,
	}
	if plan.restore != "" {
		plan.source = plan.restore
		record, err := readDefenderRecord(plan.restore)
		if err != nil {
			return plan, err
		}
		for _, path := range record.Added {
			plan.steps = append(plan.steps, defenderStep{path: path})
		}
	} else {
		plan.steps, plan.source, err = loadDefender(settings.Config, plan.paths, identity.HomeDir)
		if err != nil {
			return plan, err
		}
		plan.left = plan.addedEarlier()
	}
	if len(plan.steps) == 0 && len(plan.left) == 0 {
		return plan, nil
	}
	if err := plan.inspect(ctx); err != nil {
		return plan, fmt.Errorf("read the exclusions of Defender: %w", err)
	}
	return plan, nil
}

// loadDefender returns a step for every configured folder. It refuses the whole
// configuration when one of them must not be excluded.
func loadDefender(explicit string, paths sdk.Paths, home string) ([]defenderStep, string, error) {
	node, source, err := loadSystemSection(explicit, paths, "windows", defenderCommand, []string{"exclude"})
	if err != nil || node == nil {
		return nil, "", err
	}
	// Only the user can ask for an exclusion, never a file that came with DevEx.
	if explicit == "" && source != userWindowsConfigPath(paths) {
		return nil, "", nil
	}
	var cfg DefenderConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, "", fmt.Errorf("parse defender section in %s: %w", source, err)
	}
	steps := make([]defenderStep, 0, len(cfg.Exclude))
	for _, raw := range cfg.Exclude {
		if raw == nil {
			return nil, "", fmt.Errorf("invalid defender configuration in %s: an entry is empty", source)
		}
		folder, err := cleanWindowsFolder(*raw, home)
		if err == nil {
			if err = refuseFolder(folder, home); err != nil {
				err = fmt.Errorf("DevEx does not exclude this folder from scanning: %w", err)
			}
		}
		if err == nil && slices.ContainsFunc(steps, func(step defenderStep) bool { return strings.EqualFold(step.path, folder) }) {
			err = fmt.Errorf("%s is listed twice", folder)
		}
		step := defenderStep{path: folder}
		if err == nil {
			if err = checkRealFolder(folder); errors.Is(err, errNoFolder) {
				step.problem, err = "the folder doesn't exist; create it first, and run the command again", nil
			}
		}
		if err != nil {
			return nil, "", fmt.Errorf("invalid defender configuration in %s: %w", source, err)
		}
		steps = append(steps, step)
	}
	return steps, source, nil
}

func readDefenderRecord(path string) (defenderRecord, error) {
	var record defenderRecord
	if err := readWindowsRecord(path, defenderCommand, &record, &record.windowsRecordHead); err != nil {
		return record, err
	}
	for _, added := range record.Added {
		if clean, err := cleanWindowsFolder(added, ""); err != nil || clean != added {
			return record, fmt.Errorf("%s is not a DevEx defender record: bad folder %q", path, added)
		}
	}
	return record, nil
}

// addedEarlier lists what the records say DevEx added and the configuration no
// longer has.
func (p defenderPlan) addedEarlier() []string {
	var left []string
	// The pattern has no error, and a folder that isn't there has no records.
	files, _ := filepath.Glob(filepath.Join(p.paths.Backups(), "system", defenderCommand+"-*.json"))
	for _, file := range files {
		record, err := readDefenderRecord(file)
		if err != nil {
			fmt.Printf("Warning: skipped a record of earlier exclusions: %v\n", err)
			continue
		}
		for _, path := range record.Added {
			same := func(other string) bool { return strings.EqualFold(other, path) }
			if !slices.ContainsFunc(left, same) && !slices.ContainsFunc(p.steps, func(step defenderStep) bool { return same(step.path) }) {
				left = append(left, path)
			}
		}
	}
	slices.Sort(left)
	return left
}

// inspect compares the plan with what Defender excludes now.
func (p *defenderPlan) inspect(ctx context.Context) error {
	var now []string
	err := runWindowsScript(ctx, windowsReadScope(), defenderInspectScript, map[string]any{"elevated": p.exact}, func(line []byte) error {
		var report struct {
			Path    string `json:"path"`
			Managed bool   `json:"managed"`
		}
		if err := json.Unmarshal(line, &report); err != nil {
			return err
		}
		p.managed = p.managed || report.Managed
		if report.Path != "" {
			now = append(now, strings.TrimRight(report.Path, `\`))
		}
		return nil
	})
	if err != nil || !p.exact {
		return err
	}
	excluded := func(path string) bool {
		return slices.ContainsFunc(now, func(other string) bool { return strings.EqualFold(other, path) })
	}
	for i := range p.steps {
		p.steps[i].done = excluded(p.steps[i].path) == (p.restore == "")
	}
	p.left = slices.DeleteFunc(p.left, func(path string) bool { return !excluded(path) })
	return nil
}

func (p defenderPlan) describe(step defenderStep) string {
	const unless = " (unless it already does; only an administrator terminal shows the exclusions)"
	text := "Defender stops scanning this folder and everything in it. It no longer finds malware there"
	switch {
	case step.problem != "":
		return step.problem
	case p.restore != "" && step.done:
		return "not excluded, Defender scans this folder"
	case p.restore != "":
		text = "Defender scans this folder again"
	case step.done:
		return "already excluded, Defender does not scan this folder"
	}
	if !p.exact {
		text += unless
	}
	return text
}

func (p defenderPlan) describeLeft(path string) string {
	still := "still does not scan it"
	if !p.exact {
		still = "may still not scan it"
	}
	return fmt.Sprintf("DevEx excluded this folder earlier and it is no longer in the configuration, but Defender %s. To remove the exclusion, open a terminal with Run as administrator and run: Remove-MpPreference -ExclusionPath %s", still, powershellQuote(path))
}

func (p defenderPlan) print() {
	switch {
	case p.restore != "":
		fmt.Printf("Removing the Defender exclusions in: %s\n", p.source)
	case p.source == "":
		fmt.Printf("No Defender exclusions are configured. Add a defender: section to %s\n", userWindowsConfigPath(p.paths))
	default:
		fmt.Printf("Defender exclusions configuration: %s\n", p.source)
	}
	for _, step := range p.steps {
		mark := "•"
		if step.problem != "" {
			mark = "✗"
		} else if step.done {
			mark = "✓"
		}
		fmt.Printf("  %s %s: %s\n", mark, step.path, p.describe(step))
	}
	if len(p.steps) == 0 && p.source != "" {
		fmt.Println("  Nothing is listed")
	}
	for _, path := range p.left {
		fmt.Printf("  ⚠ %s: %s\n", path, p.describeLeft(path))
	}
	if p.managed && p.restore == "" && len(p.steps) > 0 {
		fmt.Println("\n⚠ Your organization manages the exclusions of Defender. Windows ignores the ones added on this computer.")
	}
}

func (p defenderPlan) results() []sdk.Result {
	results := make([]sdk.Result, 0, len(p.steps)+len(p.left))
	for _, step := range p.steps {
		results = append(results, p.result(step))
	}
	for _, path := range p.left {
		results = append(results, sdk.Result{Item: path, Status: sdk.StatusSkipped, Error: p.describeLeft(path)})
	}
	if len(results) == 0 {
		results = append(results, sdk.Result{Item: defenderCommand, Status: sdk.StatusSkipped})
	}
	return results
}

func (p defenderPlan) result(step defenderStep) sdk.Result {
	result := sdk.Result{Item: step.path, Status: sdk.StatusPlanned}
	switch {
	case step.problem != "":
		result.Status, result.Error = sdk.StatusFailed, step.problem
	case step.done && p.restore != "":
		result.Status = sdk.StatusNotInstalled
	case step.done:
		result.Status = sdk.StatusAlreadyInstalled
	}
	return result
}

// defenderReport is what the apply script says about one folder.
type defenderReport struct {
	Path   string `json:"path"`
	Before bool   `json:"before"`
	After  bool   `json:"after"`
	Error  string `json:"error"`
	Unread string `json:"unread"`
}

func (p defenderPlan) apply(ctx context.Context, command string) ([]sdk.Result, error) {
	const what = "changing the exclusions of Defender"
	if err := checkWindowsAdmin(what, command); err != nil {
		return nil, err
	}
	record := defenderRecord{windowsRecordHead: windowsRecordHead{Version: 1, Command: defenderCommand}, Added: []string{}}
	for _, step := range p.steps {
		if step.changes() {
			record.Added = append(record.Added, step.path)
		}
	}
	// Write the record first, so DevEx never adds an exclusion it can't name later.
	recordPath := p.restore
	if p.restore == "" {
		var err error
		if recordPath, err = newWindowsRecord(p.paths, defenderCommand, record); err != nil {
			return nil, err
		}
	}
	reports := map[string]defenderReport{}
	input := map[string]any{"paths": record.Added, "remove": p.restore != ""}
	runErr := runWindowsScript(ctx, sdk.ScopeSystem, defenderApplyScript, input, func(line []byte) error {
		var report defenderReport
		err := json.Unmarshal(line, &report)
		reports[report.Path] = report
		return err
	})
	var auth *sdk.AuthorizationError
	if errors.As(runErr, &auth) {
		if p.restore == "" {
			_ = os.Remove(recordPath)
		}
		return nil, windowsAdminError(what, command, runErr)
	}
	// Keep every exclusion that DevEx added, or may have added.
	record.Added = slices.DeleteFunc(record.Added, func(path string) bool {
		report, ok := reports[path]
		return ok && report.Unread == "" && (!report.After || report.Before && p.restore == "")
	})
	fmt.Println()
	results := make([]sdk.Result, 0, len(p.steps)+len(p.left))
	for _, step := range p.steps {
		if step.changes() {
			results = append(results, p.outcome(step.path, reports))
		} else {
			results = append(results, p.result(step))
		}
	}
	if len(p.left) > 0 {
		results = append(results, defenderPlan{exact: p.exact, left: p.left}.results()...)
	}
	if runErr != nil {
		runErr = fmt.Errorf("change the exclusions of Defender: %w", runErr)
	}
	if p.restore != "" {
		return results, errors.Join(runErr, saveWindowsRecord(recordPath, defenderCommand, record))
	}
	return results, errors.Join(runErr, finishWindowsRecord(recordPath, defenderCommand, record, len(record.Added) == 0, true))
}

// outcome prints and returns what happened to one folder.
func (p defenderPlan) outcome(path string, reports map[string]defenderReport) sdk.Result {
	report, ok := reports[path]
	result := sdk.Result{Item: path, Status: sdk.StatusInstalled}
	action, text := "add", "excluded, Defender no longer scans this folder"
	if p.restore != "" {
		result.Status, action, text = sdk.StatusRemoved, "remove", "not excluded anymore, Defender scans this folder"
	}
	problem := report.Error
	switch {
	case problem != "":
	case !ok:
		problem = "the run stopped before DevEx knew whether this changed"
	case report.Unread != "":
		problem = "the exclusions could not be read after the change: " + report.Unread
	case report.After != (p.restore == ""):
		problem = "Windows accepted the change, but the exclusions of Defender stayed the same; a policy or Tamper Protection can block it"
	}
	if problem != "" {
		fmt.Printf("  ✗ %s: %s\n", path, problem)
		return sdk.Result{Item: path, Status: sdk.StatusFailed, Error: problem}
	}
	fmt.Printf("  ✓ %s: %s\n", path, text)
	result.Changes = []sdk.Change{{Kind: "defender-exclusion", Action: action, Name: path}}
	return result
}
