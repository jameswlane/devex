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
	"unicode"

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
// those and no others. A path leaves every record once it is not excluded
// anymore, because whoever excludes it after that is not DevEx.
type defenderRecord struct {
	windowsRecordHead
	Added []string `json:"added"`
	// Pending are the ones that a stopped run was about to add. Something else
	// may have added them, so DevEx names them and never removes them.
	Pending []string `json:"pending,omitempty"`
}

// drop takes the folders off the record and reports whether there were any.
func (r *defenderRecord) drop(folders []string) bool {
	gone := func(path string) bool { return containsFolder(folders, path) }
	before := len(r.Added) + len(r.Pending)
	r.Added, r.Pending = slices.DeleteFunc(r.Added, gone), slices.DeleteFunc(r.Pending, gone)
	return len(r.Added)+len(r.Pending) != before
}

func containsFolder(folders []string, folder string) bool {
	return slices.ContainsFunc(folders, func(other string) bool { return sameFolder(other, folder) })
}

// sameFolder compares as Windows does: without case, but never one letter for
// another one. strings.EqualFold takes the Kelvin sign for a K.
func sameFolder(a, b string) bool {
	return slices.EqualFunc([]rune(a), []rune(b), func(x, y rune) bool {
		return unicode.ToUpper(x) == unicode.ToUpper(y) && unicode.ToLower(x) == unicode.ToLower(y)
	})
}

// defenderRead is the part that both scripts share. Windows shows an entry that
// starts with N/A: when it hides the exclusions, and an organization can hide
// them from administrators too. DevEx then can't tell what it changed.
const defenderRead = `
function Test-Policy($name) {
	foreach ($key in 'HKLM:\SOFTWARE\Policies\Microsoft\Windows Defender', 'HKLM:\SOFTWARE\Policies\Microsoft\Windows Defender\Policy Manager') {
		if ((Get-ItemProperty -LiteralPath $key -ErrorAction SilentlyContinue).$name -eq 1) { return $true }
	}
	return $false
}
function Read-Exclusions {
	if (Test-Policy 'HideExclusionsFromLocalAdmins') { throw 'your organization hides the exclusions of Defender, so DevEx can not check them' }
	foreach ($path in @((Get-MpPreference).ExclusionPath)) {
		if ("$path".StartsWith('N/A:')) { throw "Windows hides the exclusions of Defender: $path" }
		if ($path) { [string]$path }
	}
}
`

const defenderInspectScript = defenderRead + `
Send @{ managed = (Test-Policy 'DisableLocalAdminMerge') }
if ($request.elevated) { foreach ($path in @(Read-Exclusions)) { Send @{ path = $path } } }
`

// defenderApplyScript adds or removes exclusions and reads them back. An
// exclusion that was there before is never touched by an apply, and is removed
// in the spelling that Defender has. Paths are compared as Windows does: -eq
// would take two different names with accents for the same.
const defenderApplyScript = defenderRead + `
function Find-Exclusion($all, $path) { $all | Where-Object { [string]::Equals($_.TrimEnd('\'), $path, 'OrdinalIgnoreCase') } | Select-Object -First 1 }
$paths = @($request.paths)
$before = @()
$after = @()
$problems = New-Object string[] $paths.Count
$blocked = ''
$unread = ''
try { $before = @(Read-Exclusions) } catch { $blocked = $_.Exception.Message }
if (-not $blocked) {
	for ($i = 0; $i -lt $paths.Count; $i++) {
		$found = Find-Exclusion $before $paths[$i]
		try {
			if ($request.remove) { if ($found) { Remove-MpPreference -ExclusionPath $found } }
			elseif (-not $found) { Add-MpPreference -ExclusionPath $paths[$i] }
		} catch { $problems[$i] = $_.Exception.Message }
	}
	try { $after = @(Read-Exclusions) } catch { $unread = $_.Exception.Message }
}
for ($i = 0; $i -lt $paths.Count; $i++) {
	$problem = if ($blocked) { $blocked } else { $problems[$i] }
	Send @{ path = $paths[$i]; before = [bool](Find-Exclusion $before $paths[$i]); after = [bool](Find-Exclusion $after $paths[$i]); error = $problem; unread = $unread }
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
	// left are exclusions of DevEx that this run does not remove.
	left []defenderLeft
	// recorded has the records of earlier runs by their path.
	recorded map[string]defenderRecord
	// gone are the folders in the plan or in a record that are not excluded now.
	gone []string
}

// defenderLeft is an exclusion that DevEx added and that is no longer
// configured, or that a stopped run may have added.
type defenderLeft struct {
	path    string
	pending bool
}

func (s defenderStep) changes() bool { return !s.done && s.problem == "" }

func (p *SystemSetupPlugin) handleDefender(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	plan, err := p.planDefender(ctx, cc, items, settings)
	if err != nil {
		return nil, err
	}
	plan.print()
	writes := !plan.dryRun && (settings.Apply || plan.restore != "")
	if !slices.ContainsFunc(plan.steps, defenderStep.changes) {
		if writes {
			err = plan.forget(plan.gone)
		}
		return plan.results(), err
	}
	command := windowsCommand(defenderCommand, "--apply", settings)
	if plan.restore != "" {
		command = windowsCommand(defenderCommand, "--restore="+powershellQuote(plan.restore), SystemSettings{})
	}
	if plan.dryRun {
		fmt.Println("\nDry run: nothing was changed")
		return plan.results(), nil
	}
	if !writes {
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
	for _, left := range plan.left {
		desc.Notes = append(desc.Notes, left.path+": "+plan.describeLeft(left))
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
	plan.recorded = plan.records()
	if plan.restore != "" {
		plan.source = plan.restore
		record, err := readDefenderRecord(plan.restore)
		if err != nil {
			return plan, err
		}
		plan.recorded[plan.restore] = record
		for _, path := range record.Added {
			plan.steps = append(plan.steps, defenderStep{path: path})
		}
		plan.addLeft(record.Pending, true)
	} else {
		plan.steps, plan.source, err = loadDefender(settings.Config, plan.paths, identity.HomeDir)
		if err != nil {
			return plan, err
		}
		for _, record := range plan.recorded {
			plan.addLeft(record.Added, false)
			plan.addLeft(record.Pending, true)
		}
	}
	if len(plan.steps) == 0 && len(plan.recorded) == 0 {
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
		if err == nil && slices.ContainsFunc(steps, func(step defenderStep) bool { return sameFolder(step.path, folder) }) {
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
	for _, added := range slices.Concat(record.Added, record.Pending) {
		if clean, err := cleanWindowsFolder(added, ""); err != nil || clean != added {
			return record, fmt.Errorf("%s is not a DevEx defender record: bad folder %q", path, added)
		}
	}
	return record, nil
}

// records returns the records of earlier runs by their path.
func (p defenderPlan) records() map[string]defenderRecord {
	records := map[string]defenderRecord{}
	// The pattern has no error, and a folder that isn't there has no records.
	files, _ := filepath.Glob(filepath.Join(p.paths.Backups(), "system", defenderCommand+"-*.json"))
	for _, file := range files {
		record, err := readDefenderRecord(file)
		if err != nil {
			fmt.Printf("Warning: skipped a record of earlier exclusions: %v\n", err)
			continue
		}
		records[file] = record
	}
	return records
}

// addLeft notes the folders of a record that this run does not handle.
func (p *defenderPlan) addLeft(folders []string, pending bool) {
	for _, path := range folders {
		if slices.ContainsFunc(p.steps, func(step defenderStep) bool { return sameFolder(step.path, path) }) {
			continue
		}
		i := slices.IndexFunc(p.left, func(left defenderLeft) bool { return sameFolder(left.path, path) })
		if i < 0 {
			p.left = append(p.left, defenderLeft{path, pending})
		} else {
			p.left[i].pending = p.left[i].pending && pending
		}
	}
	slices.SortFunc(p.left, func(a, b defenderLeft) int { return strings.Compare(a.path, b.path) })
}

// forget takes folders that are not excluded anymore off every earlier record,
// so no later --restore removes what someone else adds.
func (p defenderPlan) forget(folders []string) error {
	var problems []error
	for file := range p.recorded {
		// Read it again, because another run can have changed it since.
		record, err := readDefenderRecord(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			problems = append(problems, err)
		} else if record.drop(folders) {
			problems = append(problems, saveWindowsRecord(file, defenderCommand, record))
		}
	}
	return errors.Join(problems...)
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
	for i, step := range p.steps {
		excluded := containsFolder(now, step.path)
		p.steps[i].done = excluded == (p.restore == "")
		if !excluded {
			p.gone = append(p.gone, step.path)
		}
	}
	p.left = slices.DeleteFunc(p.left, func(left defenderLeft) bool { return !containsFolder(now, left.path) })
	for _, record := range p.recorded {
		for _, path := range slices.Concat(record.Added, record.Pending) {
			if !containsFolder(now, path) && !containsFolder(p.gone, path) {
				p.gone = append(p.gone, path)
			}
		}
	}
	return nil
}

func (p defenderPlan) describe(step defenderStep) string {
	const unless = " (unless it already does; only an administrator terminal shows the exclusions)"
	text := "Defender stops scanning this folder and everything in it. It no longer finds malware there"
	switch {
	case step.problem != "":
		return step.problem
	case p.restore != "" && step.done:
		return "DevEx's exclusion is already gone"
	case p.restore != "":
		text = "DevEx removes its exclusion, and Defender scans this folder again unless another exclusion covers it"
	case step.done:
		return "already excluded, Defender does not scan this folder"
	}
	if !p.exact {
		text += unless
	}
	return text
}

func (p defenderPlan) describeLeft(left defenderLeft) string {
	still := "still does not scan it"
	if !p.exact {
		still = "may still not scan it"
	}
	why := "DevEx excluded this folder earlier and it is no longer in the configuration"
	if left.pending {
		why = "a run of DevEx was stopped while it excluded this folder, so DevEx can't tell who added the exclusion and does not remove it"
	}
	return fmt.Sprintf("%s, but Defender %s. To remove the exclusion, open a terminal with Run as administrator and run: Remove-MpPreference -ExclusionPath %s", why, still, powershellQuote(left.path))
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
	for _, left := range p.left {
		fmt.Printf("  ⚠ %s: %s\n", left.path, p.describeLeft(left))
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
	for _, left := range p.left {
		results = append(results, sdk.Result{Item: left.path, Status: sdk.StatusSkipped, Error: p.describeLeft(left)})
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

// confirm moves what an apply was seen to add from Pending to Added. It stays
// pending without a report, without a readback, or with an error while the
// exclusion is there.
func (r *defenderRecord) confirm(reports map[string]defenderReport) {
	planned := r.Pending
	r.Pending = nil
	for _, path := range planned {
		report, ok := reports[path]
		switch {
		case !ok, !report.Before && (report.Unread != "" || report.After && report.Error != ""):
			r.Pending = append(r.Pending, path)
		case !report.Before && report.After:
			r.Added = append(r.Added, path)
		}
	}
}

// removedFolders lists what was seen without an exclusion after a restore.
func removedFolders(reports map[string]defenderReport) []string {
	var removed []string
	for path, report := range reports {
		if !report.After && report.Unread == "" && report.Error == "" {
			removed = append(removed, path)
		}
	}
	return removed
}

func (p defenderPlan) apply(ctx context.Context, command string) ([]sdk.Result, error) {
	const what = "changing the exclusions of Defender"
	if err := checkWindowsAdmin(what, command); err != nil {
		return nil, err
	}
	folders, err := p.changing()
	if err != nil {
		return nil, fmt.Errorf("nothing was changed: %w", err)
	}
	record := defenderRecord{windowsRecordHead: windowsRecordHead{Version: 1, Command: defenderCommand}, Added: []string{}, Pending: folders}
	// Write the record first, so DevEx never adds an exclusion it can't name later.
	recordPath := ""
	if p.restore == "" {
		if recordPath, err = newWindowsRecord(p.paths, defenderCommand, record); err != nil {
			return nil, err
		}
	}
	reports := map[string]defenderReport{}
	input := map[string]any{"paths": folders, "remove": p.restore != ""}
	runErr := runWindowsScript(ctx, sdk.ScopeSystem, defenderApplyScript, input, func(line []byte) error {
		var report defenderReport
		err := json.Unmarshal(line, &report)
		reports[report.Path] = report
		return err
	})
	var auth *sdk.AuthorizationError
	if errors.As(runErr, &auth) {
		if recordPath != "" {
			_ = os.Remove(recordPath)
		}
		return nil, windowsAdminError(what, command, runErr)
	}
	gone := p.gone
	if p.restore == "" {
		record.confirm(reports)
	} else {
		gone = slices.Concat(gone, removedFolders(reports))
	}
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
	nothing := len(record.Added)+len(record.Pending) == 0
	return results, errors.Join(runErr, finishWindowsRecord(recordPath, defenderCommand, record, nothing, true), p.forget(gone))
}

// changing returns the folders to change. Reading Defender took a moment, so it
// checks that each new one is still the same folder.
func (p defenderPlan) changing() ([]string, error) {
	var folders []string
	for _, step := range p.steps {
		if !step.changes() {
			continue
		}
		if p.restore == "" {
			if err := checkRealFolder(step.path); err != nil {
				return nil, fmt.Errorf("%s: %w", step.path, err)
			}
		}
		folders = append(folders, step.path)
	}
	return folders, nil
}

// outcome prints and returns what happened to one folder.
func (p defenderPlan) outcome(path string, reports map[string]defenderReport) sdk.Result {
	report, ok := reports[path]
	result := sdk.Result{Item: path, Status: sdk.StatusInstalled}
	action, text := "add", "excluded, Defender no longer scans this folder"
	if p.restore != "" {
		result.Status, action, text = sdk.StatusRemoved, "remove", "DevEx's exclusion is removed"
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
	if report.Before == report.After {
		// Something else made the same change in the meantime.
		result = p.result(defenderStep{path: path, done: true})
		fmt.Printf("  ✓ %s: %s\n", path, p.describe(defenderStep{path: path, done: true}))
		return result
	}
	fmt.Printf("  ✓ %s: %s\n", path, text)
	result.Changes = []sdk.Change{{Kind: "defender-exclusion", Action: action, Name: path}}
	return result
}
