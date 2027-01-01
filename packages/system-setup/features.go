package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

const featuresCommand = "features"

var featuresInfo = sdk.PluginCommand{
	Name:        featuresCommand,
	Description: "Turn Windows optional features and capabilities on or off",
	Usage:       "features [--apply] [--dry-run] [--config FILE] [--restore RECORD]",
	Flags: map[string]string{
		"apply":   "Apply the features: section of system/windows/config.yaml",
		"dry-run": "Show the planned changes without making them",
		"config":  "Read the features: section from this YAML file",
		"restore": "Undo the changes recorded in this file",
	},
}

// FeaturesConfig is the `features:` section of system/windows/config.yaml.
//
// Optional and Capabilities turn each named item on (true) or off (false).
// Services start now and with Windows. Anything not listed is left alone.
type FeaturesConfig struct {
	Optional     map[string]*bool `yaml:"optional"`
	Capabilities map[string]*bool `yaml:"capabilities"`
	Services     []string         `yaml:"services"`
}

const (
	kindFeature    = "feature"
	kindCapability = "capability"
	kindService    = "service"

	stateOn  = "on"
	stateOff = "off"

	// serviceAuto is how Win32_Service names a service that starts with Windows.
	serviceAuto = "Auto"

	noService = "Windows has no service with this name"
)

// featureItem is the state of one item: the one DevEx wants, or the one it
// recorded. State is for features and capabilities, Start and Running are for
// services.
type featureItem struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state,omitempty"`
	Start   string `json:"start,omitempty"`
	Running bool   `json:"running,omitempty"`
}

func (i featureItem) String() string {
	if i.Kind != kindService {
		return i.State
	}
	running := "stopped"
	if i.Running {
		running = "running"
	}
	return running + ", " + map[string]string{
		serviceAuto: "starts with Windows", "Manual": "starts when needed", "Disabled": "disabled",
	}[i.Start]
}

// featuresRecord lists what one apply changed, with the state before, in the
// order of the changes. --restore undoes exactly that, in reverse.
type featuresRecord struct {
	windowsRecordHead
	Items []featureItem `json:"items"`
}

// featureNow is the state that Windows reports for an item.
type featureNow struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state"`
	Start   string `json:"start"`
	Running bool   `json:"running"`
	Missing bool   `json:"missing"`
	// Restart is set on the line about Windows itself.
	Restart bool `json:"restart"`
}

// item returns the state as on or off. pending means that it only becomes so
// at the next restart, and known is false for a state DevEx can't judge.
func (n featureNow) item() (item featureItem, pending, known bool) {
	item = featureItem{Kind: n.Kind, Name: n.Name, Start: n.Start, Running: n.Running}
	if n.Kind == kindService {
		return item, false, n.Start != ""
	}
	switch n.State {
	case "Enabled", "Installed":
		item.State = stateOn
	case "EnablePending", "InstallPending":
		item.State, pending = stateOn, true
	case "Disabled", "DisabledWithPayloadRemoved", "NotPresent", "Removed", "Staged", "Resolved":
		item.State = stateOff
	case "DisablePending", "UninstallPending":
		item.State, pending = stateOff, true
	}
	return item, pending, item.State != ""
}

type featureVerdict int

const (
	featureMatches featureVerdict = iota
	featureChange
	// featureUnknown needs administrator rights to tell whether it changes.
	featureUnknown
	// featureLater is a service that comes with an item that is turned on first.
	featureLater
	featureRestart
	featureSkip
	featureFailed
)

// featureStep is the plan for one item.
type featureStep struct {
	want    featureItem
	now     featureItem
	verdict featureVerdict
	problem string
}

func (s featureStep) waits() bool { return s.verdict == featureRestart }

func (s featureStep) changes() bool {
	return s.verdict == featureChange || s.verdict == featureUnknown || s.verdict == featureLater
}

type featuresPlan struct {
	paths  sdk.Paths
	source string
	// restore is the record being undone, or empty.
	restore string
	dryRun  bool
	steps   []featureStep
	// restartPending means that Windows waits for a restart, for whatever reason.
	restartPending bool
}

func (p *SystemSetupPlugin) handleFeatures(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	plan, err := p.planFeatures(ctx, cc, items, settings)
	if err != nil {
		return nil, err
	}
	if plan.source == "" {
		fmt.Printf("No Windows features are configured. Add a features: section to %s\n", userWindowsConfigPath(plan.paths))
		return []sdk.Result{{Item: featuresCommand, Status: sdk.StatusSkipped}}, nil
	}
	plan.print()
	if !slices.ContainsFunc(plan.steps, featureStep.changes) {
		return plan.results(), nil
	}
	command := windowsCommand(featuresCommand, "--apply", settings)
	if plan.restore != "" {
		command = windowsCommand(featuresCommand, "--restore="+powershellQuote(plan.restore), SystemSettings{})
	}
	if plan.dryRun {
		fmt.Println("\nDry run: nothing was changed")
		return plan.results(), nil
	}
	if !settings.Apply && plan.restore == "" {
		fmt.Printf("\nTo apply these changes, open a terminal with Run as administrator and run: %s\n", command)
		return plan.results(), nil
	}
	return applyFeatures(ctx, plan, command)
}

func (p *SystemSetupPlugin) describeFeatures(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	plan, err := p.planFeatures(ctx, cc, items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       featuresCommand,
		Actions:       []sdk.PlannedAction{},
	}
	if plan.source == "" {
		desc.Notes = append(desc.Notes, fmt.Sprintf("No Windows features are configured in %s", userWindowsConfigPath(plan.paths)))
	}
	for _, step := range plan.steps {
		if step.verdict == featureFailed {
			return sdk.Description{}, fmt.Errorf("%s: %s", step.want.Name, step.problem)
		}
		if !step.changes() {
			continue
		}
		kind := sdk.ActionShell
		if step.want.Kind == kindService {
			kind = sdk.ActionService
		}
		desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: kind, Target: step.want.Name, Scope: sdk.ScopeSystem, Detail: step.describe()})
	}
	if plan.needsRestart() {
		desc.Notes = append(desc.Notes, "Restart needed: Windows has changes that only take effect after a restart")
	}
	desc.AlreadySatisfied = len(desc.Actions) == 0
	return desc, nil
}

// planFeatures reads the configuration or the record and compares it with
// Windows. It changes nothing.
func (p *SystemSetupPlugin) planFeatures(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (featuresPlan, error) {
	if len(items) > 0 {
		return featuresPlan{}, errors.New("features takes no positional arguments")
	}
	if p.platform() != "windows" {
		return featuresPlan{}, errors.New("optional features are only available on Windows")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return featuresPlan{}, fmt.Errorf("resolve user: %w", err)
	}
	plan := featuresPlan{
		paths:   sdk.PathsForHome(identity.HomeDir),
		restore: settings.Restore,
		dryRun:  settings.DryRun || (cc != nil && cc.Options.DryRun),
	}
	var wants []featureItem
	if plan.restore != "" {
		plan.source = plan.restore
		wants, err = readFeaturesRecord(plan.restore)
	} else {
		wants, plan.source, err = loadFeatures(settings.Config, plan.paths)
	}
	if err != nil || len(wants) == 0 {
		return plan, err
	}
	now, err := inspectFeatures(ctx, wants)
	if err != nil {
		return featuresPlan{}, fmt.Errorf("read the state of the Windows features: %w", err)
	}
	plan.restartPending = now.restart
	plan.steps, err = now.compare(wants, plan.restore != "")
	return plan, err
}

func loadFeatures(explicit string, paths sdk.Paths) ([]featureItem, string, error) {
	node, source, err := loadSystemSection(explicit, paths, "windows", featuresCommand, []string{"optional", "capabilities", "services"})
	if err != nil || node == nil {
		return nil, "", err
	}
	var cfg FeaturesConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, "", fmt.Errorf("parse features section in %s: %w", source, err)
	}
	wants, err := cfg.items()
	if err != nil {
		return nil, "", fmt.Errorf("invalid features configuration in %s: %w", source, err)
	}
	return wants, source, nil
}

// featureName covers the names Windows uses. It has no wildcards, which the
// DISM commands would accept.
var featureName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._~$+-]*$`)

// items lists what the configuration asks for, in the order to apply it: a
// service can come with a feature or capability.
func (c FeaturesConfig) items() ([]featureItem, error) {
	var items []featureItem
	add := func(section string, item featureItem) error {
		if !featureName.MatchString(item.Name) {
			return fmt.Errorf("%s entry %q is not a valid name; wildcards are not supported", section, item.Name)
		}
		if slices.ContainsFunc(items, item.sameAs) {
			return fmt.Errorf("%s is listed twice in %s", item.Name, section)
		}
		items = append(items, item)
		return nil
	}
	for _, section := range []struct {
		name, kind string
		entries    map[string]*bool
	}{{"optional", kindFeature, c.Optional}, {"capabilities", kindCapability, c.Capabilities}} {
		for _, name := range slices.Sorted(maps.Keys(section.entries)) {
			if section.entries[name] == nil {
				return nil, fmt.Errorf("%s entry %s needs true or false", section.name, name)
			}
			if err := add(section.name, featureItem{Kind: section.kind, Name: name, State: onOff(*section.entries[name])}); err != nil {
				return nil, err
			}
		}
	}
	for _, name := range c.Services {
		if err := add("services", featureItem{Kind: kindService, Name: name, Start: serviceAuto, Running: true}); err != nil {
			return nil, err
		}
	}
	return items, nil
}

func (i featureItem) sameAs(other featureItem) bool {
	return i.Kind == other.Kind && strings.EqualFold(i.Name, other.Name)
}

func readFeaturesRecord(path string) ([]featureItem, error) {
	var record featuresRecord
	if err := readWindowsRecord(path, featuresCommand, &record, &record.windowsRecordHead); err != nil {
		return nil, err
	}
	for _, item := range record.Items {
		if !item.valid() {
			return nil, fmt.Errorf("%s is not a DevEx features record: bad item %q", path, item.Name)
		}
	}
	slices.Reverse(record.Items)
	return record.Items, nil
}

func (i featureItem) valid() bool {
	if !featureName.MatchString(i.Name) {
		return false
	}
	switch i.Kind {
	case kindFeature, kindCapability:
		return i.State == stateOn || i.State == stateOff
	case kindService:
		return slices.Contains([]string{serviceAuto, "Manual", "Disabled"}, i.Start)
	}
	return false
}

// windowsFeatures is what Windows reports.
type windowsFeatures struct {
	// exact is false without administrator rights: capabilities are then unknown,
	// and a feature that waits for a restart can't be told from a finished one.
	exact   bool
	restart bool
	items   []featureNow
}

func inspectFeatures(ctx context.Context, wants []featureItem) (windowsFeatures, error) {
	scope := windowsReadScope()
	now := windowsFeatures{exact: scope == sdk.ScopeSystem}
	services := []string{}
	for _, want := range wants {
		if want.Kind == kindService {
			services = append(services, want.Name)
		}
	}
	has := func(kind string) bool {
		return slices.ContainsFunc(wants, func(want featureItem) bool { return want.Kind == kind })
	}
	input := map[string]any{
		"elevated": now.exact, "features": has(kindFeature), "capabilities": has(kindCapability), "services": services,
	}
	err := runWindowsScript(ctx, scope, featuresInspectScript, input, func(line []byte) error {
		var item featureNow
		if err := json.Unmarshal(line, &item); err != nil {
			return err
		}
		if item.Kind == "windows" {
			now.restart = item.Restart
			return nil
		}
		now.items = append(now.items, item)
		return nil
	})
	return now, err
}

// find returns the item Windows has under this name. The name of a capability
// can leave out everything from the first ~, as in OpenSSH.Server.
func (w windowsFeatures) find(want featureItem) (featureNow, error) {
	var short []featureNow
	for _, item := range w.items {
		if item.Kind != want.Kind {
			continue
		}
		if strings.EqualFold(item.Name, want.Name) {
			return item, nil
		}
		if base, _, _ := strings.Cut(item.Name, "~"); item.Kind == kindCapability && strings.EqualFold(base, want.Name) {
			short = append(short, item)
		}
	}
	switch len(short) {
	case 0:
		return featureNow{Kind: want.Kind, Name: want.Name, Missing: true}, nil
	case 1:
		return short[0], nil
	}
	names := make([]string, 0, len(short))
	for _, item := range short {
		names = append(names, item.Name)
	}
	slices.Sort(names)
	return featureNow{}, fmt.Errorf("several capabilities have this name; use the full one: %s", listSome(names))
}

func listSome(names []string) string {
	const most = 5
	if len(names) > most {
		return strings.Join(names[:most], ", ") + fmt.Sprintf(" and %d more", len(names)-most)
	}
	return strings.Join(names, ", ")
}

// compare plans each wanted item. It fails when two names mean the same item.
func (w windowsFeatures) compare(wants []featureItem, restoring bool) ([]featureStep, error) {
	steps := make([]featureStep, 0, len(wants))
	for _, want := range wants {
		step := w.step(want, restoring)
		for _, earlier := range steps {
			if earlier.want.sameAs(step.want) {
				return nil, fmt.Errorf("%s and %s are the same item", want.Name, earlier.want.Name)
			}
		}
		steps = append(steps, step)
	}
	// A missing service can come with an item that is turned on first, or that
	// waits for a restart.
	turnsOn := func(has func(featureStep) bool) bool {
		return slices.ContainsFunc(steps, func(step featureStep) bool { return step.want.State == stateOn && has(step) })
	}
	if turnsOn(featureStep.changes) {
		return steps, nil
	}
	waits := turnsOn(featureStep.waits)
	for i := range steps {
		switch {
		case steps[i].verdict != featureLater:
		case waits:
			steps[i].verdict = featureRestart
		default:
			steps[i].verdict, steps[i].problem = featureFailed, noService
		}
	}
	return steps, nil
}

func (w windowsFeatures) step(want featureItem, restoring bool) featureStep {
	step := featureStep{want: want}
	fail := func(problem string) featureStep {
		step.verdict, step.problem = featureFailed, problem
		return step
	}
	if want.Kind == kindCapability && !w.exact {
		step.verdict = featureUnknown
		return step
	}
	found, err := w.find(want)
	if err != nil {
		return fail(err.Error())
	}
	step.want.Name = found.Name
	if found.Missing {
		switch {
		case want.Kind == kindService && restoring:
			step.verdict, step.problem = featureSkip, "the service is gone"
		case want.Kind == kindService:
			step.verdict = featureLater
		default:
			return fail(fmt.Sprintf("this edition of Windows has no %s with this name", kindTitle(want.Kind)))
		}
		return step
	}
	now, pending, known := found.item()
	step.now = now
	switch {
	case !known && w.exact:
		return fail(fmt.Sprintf("Windows reports the state %q, which DevEx leaves alone", cmp.Or(found.State, found.Start)))
	case !known:
		step.verdict = featureUnknown
	case restoring && want.Kind == kindService && now.Start != serviceAuto && now != step.want:
		step.verdict, step.problem = featureSkip, "its startup type was changed after DevEx set it"
	case now != step.want:
		step.verdict = featureChange
	case pending, !w.exact && w.restart && want.Kind != kindService:
		step.verdict = featureRestart
	}
	return step
}

func kindTitle(kind string) string {
	return map[string]string{kindFeature: "optional feature", kindCapability: "capability", kindService: "service"}[kind]
}

// describe says what the step does, or why it does nothing.
func (s featureStep) describe() string {
	switch s.verdict {
	case featureMatches:
		return s.now.String()
	case featureChange:
		return fmt.Sprintf("%s → %s", s.now, s.want)
	case featureUnknown:
		return fmt.Sprintf("→ %s, unless it already is (only an administrator terminal shows the current state)", s.want)
	case featureLater:
		return fmt.Sprintf("not there yet → %s", s.want)
	case featureRestart:
		return fmt.Sprintf("%s after a restart (restart needed)", s.want)
	}
	return s.problem
}

func (p featuresPlan) print() {
	title := "Windows features configuration"
	if p.restore != "" {
		title = "Restoring Windows features from"
	}
	fmt.Printf("%s: %s\n", title, p.source)
	for _, kind := range []struct{ kind, title string }{
		{kindFeature, "Optional features"}, {kindCapability, "Capabilities"}, {kindService, "Services"},
	} {
		printed := false
		for _, step := range p.steps {
			if step.want.Kind != kind.kind {
				continue
			}
			if !printed {
				fmt.Printf("\n%s:\n", kind.title)
				printed = true
			}
			fmt.Printf("  %s %s: %s\n", step.mark(), step.want.Name, step.describe())
		}
	}
	p.printNotes()
	if p.needsRestart() {
		printRestartNeeded()
	}
	if len(p.steps) == 0 {
		fmt.Println("\nNothing is listed")
	}
}

func (s featureStep) mark() string {
	switch s.verdict {
	case featureMatches:
		return "✓"
	case featureRestart, featureSkip:
		return "⚠"
	case featureFailed:
		return "✗"
	}
	return "•"
}

// printNotes names the effects that Windows adds to the listed changes.
func (p featuresPlan) printNotes() {
	var feature, download, ssh bool
	for _, step := range p.steps {
		if !step.changes() {
			continue
		}
		on := step.want.State == stateOn
		feature = feature || step.want.Kind == kindFeature
		download = download || step.want.Kind == kindCapability && on
		ssh = ssh || on && strings.HasPrefix(strings.ToLower(step.want.Name), "openssh.server")
	}
	if feature {
		fmt.Println("\nWindows can also switch features that belong to a listed one. DevEx reports and records those too.")
	}
	if download {
		fmt.Println("\nWindows downloads capabilities from Windows Update, which can take several minutes.")
	}
	if ssh {
		fmt.Println("\nWith OpenSSH.Server, Windows adds a firewall rule that lets other computers connect to this one (TCP port 22).")
	}
}

func printRestartNeeded() {
	fmt.Println("\n⚠ Restart needed: Windows has changes that only take effect after a restart. DevEx never restarts Windows. Restart it yourself, then run the command again to check.")
}

func (p featuresPlan) needsRestart() bool {
	return p.restartPending || slices.ContainsFunc(p.steps, featureStep.waits)
}

// restartData marks a result that waits for a restart. Its status is planned,
// because the change is not in effect.
var restartData = json.RawMessage(`{"restart_required":true}`)

var restartResult = sdk.Result{Item: "restart", Status: sdk.StatusPlanned, Data: restartData}

// results reports a plan that was not applied.
func (p featuresPlan) results() []sdk.Result {
	results := make([]sdk.Result, 0, len(p.steps)+1)
	for _, step := range p.steps {
		results = append(results, step.result())
	}
	if len(results) == 0 {
		results = append(results, sdk.Result{Item: featuresCommand, Status: sdk.StatusSkipped})
	}
	if p.needsRestart() {
		results = append(results, restartResult)
	}
	return results
}

func (s featureStep) result() sdk.Result {
	result := sdk.Result{Item: s.want.Name, Status: sdk.StatusPlanned}
	switch s.verdict {
	case featureMatches:
		result.Status = sdk.StatusAlreadyInstalled
	case featureRestart:
		result.Data = restartData
	case featureSkip:
		result.Status, result.Error = sdk.StatusSkipped, s.problem
	case featureFailed:
		result.Status, result.Error = sdk.StatusFailed, s.problem
	}
	return result
}

// featureReport is what the apply script did with one item.
type featureReport struct {
	Kind    string     `json:"kind"`
	Name    string     `json:"name"`
	Before  featureNow `json:"before"`
	After   featureNow `json:"after"`
	Restart bool       `json:"restart"`
	Missing bool       `json:"missing"`
	// Side means that Windows switched the feature along with a listed one.
	Side  bool   `json:"side"`
	Error string `json:"error"`
}

func (r *featureReport) UnmarshalJSON(data []byte) error {
	type plain featureReport
	if err := json.Unmarshal(data, (*plain)(r)); err != nil {
		return err
	}
	r.Before.Kind, r.Before.Name = r.Kind, r.Name
	r.After.Kind, r.After.Name = r.Kind, r.Name
	return nil
}

func applyFeatures(ctx context.Context, plan featuresPlan, command string) ([]sdk.Result, error) {
	var operations []featureItem
	record := featuresRecord{windowsRecordHead: windowsRecordHead{Version: 1, Command: featuresCommand}}
	for _, step := range plan.steps {
		if step.changes() {
			operations = append(operations, step.want)
		}
		if step.verdict == featureChange {
			record.Items = append(record.Items, step.now)
		}
	}
	// Write the record first, so no change is made that can't be undone. If
	// DevEx is stopped, it still lists everything that could have changed.
	recordPath := ""
	if plan.restore == "" {
		var err error
		if recordPath, err = writeWindowsRecord(plan.paths, "", featuresCommand, record); err != nil {
			return nil, err
		}
	}
	fmt.Println("\nApplying the changes...")
	var reports []featureReport
	runErr := runWindowsScript(ctx, sdk.ScopeSystem, featuresApplyScript, map[string]any{"items": operations}, func(line []byte) error {
		var report featureReport
		if err := json.Unmarshal(line, &report); err != nil {
			return err
		}
		reports = append(reports, report)
		return nil
	})
	var auth *sdk.AuthorizationError
	if errors.As(runErr, &auth) {
		if recordPath != "" {
			_ = os.Remove(recordPath)
		}
		return nil, windowsAdminError("changing Windows features", command, runErr)
	}
	record.Items = changedFeatures(reports, record.Items, runErr != nil)
	recordErr := finishFeaturesRecord(plan.paths, recordPath, record)
	results := plan.applied(reports)
	if runErr != nil {
		runErr = fmt.Errorf("change Windows features: %w", runErr)
	}
	return results, errors.Join(runErr, recordErr)
}

// changedFeatures returns the earlier state of everything that changed. After
// a run that stopped early, it keeps the planned items nothing is known about.
func changedFeatures(reports []featureReport, planned []featureItem, stopped bool) []featureItem {
	var changed []featureItem
	for _, report := range reports {
		before, _, known := report.Before.item()
		if after, _, _ := report.After.item(); known && before != after {
			changed = append(changed, before)
		}
	}
	if !stopped {
		return changed
	}
	for _, item := range planned {
		if !slices.ContainsFunc(reports, func(report featureReport) bool {
			return item.sameAs(featureItem{Kind: report.Kind, Name: report.Name})
		}) {
			changed = append(changed, item)
		}
	}
	return changed
}

// finishFeaturesRecord saves what really changed and says how to undo it. path
// is empty for --restore, which needs no record.
func finishFeaturesRecord(paths sdk.Paths, path string, record featuresRecord) error {
	if path == "" {
		return nil
	}
	if len(record.Items) == 0 {
		_ = os.Remove(path)
		return nil
	}
	if _, err := writeWindowsRecord(paths, path, featuresCommand, record); err != nil {
		if data, marshalErr := json.Marshal(record); marshalErr == nil {
			fmt.Printf("Save this as a .json file and pass it to --restore: %s\n", data)
		}
		return err
	}
	fmt.Printf("\nTo undo these changes, open a terminal with Run as administrator and run: %s\n",
		windowsCommand(featuresCommand, "--restore="+powershellQuote(path), SystemSettings{}))
	return nil
}

// applied reports what happened to every planned item, and to the features
// Windows switched along with them.
func (p featuresPlan) applied(reports []featureReport) []sdk.Result {
	var results []sdk.Result
	for _, step := range p.steps {
		if !step.changes() {
			results = append(results, step.result())
		}
	}
	restart := p.restartPending
	waits := slices.ContainsFunc(p.steps, featureStep.waits) || slices.ContainsFunc(reports, featureReport.waits)
	for _, report := range reports {
		result := p.outcome(report, waits)
		restart = restart || result.Data != nil
		results = append(results, result)
	}
	if restart {
		printRestartNeeded()
		results = append(results, restartResult)
	}
	return results
}

// waits reports whether the change only takes effect after a restart.
func (r featureReport) waits() bool {
	_, pending, _ := r.After.item()
	return r.Restart || pending
}

// outcome prints and returns the result of one item. waits means that at least
// one item in this run needs a restart.
func (p featuresPlan) outcome(report featureReport, waits bool) sdk.Result {
	before, _, _ := report.Before.item()
	after, _, _ := report.After.item()
	result := sdk.Result{Item: report.Name}
	if before != after {
		result.Changes = []sdk.Change{{Kind: "windows-" + report.Kind, Action: "set", Name: report.Name, Detail: map[string]any{"from": before.String(), "to": after.String()}}}
	}
	problem := report.Error
	if problem == "" && !report.Side && !report.Missing {
		problem = p.unmet(report, after)
	}
	switch {
	case problem != "":
		fmt.Printf("  ✗ %s: %s\n", report.Name, problem)
		result.Status, result.Error = sdk.StatusFailed, problem
	case report.Missing && waits:
		fmt.Printf("  ⚠ %s: restart needed before this service exists; run the command again after the restart\n", report.Name)
		result.Status, result.Data = sdk.StatusPlanned, restartData
	case report.Missing:
		result.Status, result.Error = sdk.StatusFailed, noService
		fmt.Printf("  ✗ %s: %s\n", report.Name, result.Error)
	case report.waits():
		fmt.Printf("  ⚠ %s: %s after a restart (restart needed)\n", report.Name, after)
		result.Status, result.Data = sdk.StatusPlanned, restartData
	case before == after:
		fmt.Printf("  ✓ %s: already %s\n", report.Name, after)
		result.Status = sdk.StatusAlreadyInstalled
	default:
		note := ""
		if report.Side {
			note = " (switched by Windows along with a listed feature)"
		}
		fmt.Printf("  ✓ %s: %s → %s%s\n", report.Name, before, after, note)
		result.Status = sdk.StatusInstalled
		if after.State == stateOff {
			result.Status = sdk.StatusRemoved
		}
	}
	return result
}

// unmet says how the state differs from the wanted one after a change that
// Windows reported as successful.
func (p featuresPlan) unmet(report featureReport, after featureItem) string {
	for _, step := range p.steps {
		if step.want.Kind == report.Kind && strings.EqualFold(step.want.Name, report.Name) && after != step.want {
			return fmt.Sprintf("Windows accepted the change, but the state is still %s", cmp.Or(after.String(), report.After.State))
		}
	}
	return ""
}
