package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/jameswlane/devex/apps/cli/internal/pluginschema"
	"github.com/jameswlane/devex/apps/cli/internal/redact"
	"github.com/jameswlane/devex/apps/cli/internal/types"
	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

type StepType string

const (
	StepTypeApp     StepType = "app"
	StepTypePlugin  StepType = "plugin"
	StepTypeShell   StepType = "shell"
	StepTypeFile    StepType = "file"
	StepTypeService StepType = "service"
	// StepTypeGroup is a logical dependency boundary in Phase 2 plans; executors treat it as a no-op.
	StepTypeGroup StepType = "group"
)

type ErrorPolicy string

const (
	ErrorPolicyStop     ErrorPolicy = "stop"
	ErrorPolicyContinue ErrorPolicy = "continue"
	ErrorPolicyRollback ErrorPolicy = "rollback"
)

type ExecutionRequest struct {
	Plugin     string            `json:"plugin" yaml:"plugin"`
	Command    string            `json:"command" yaml:"command"`
	Args       []string          `json:"args,omitempty" yaml:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty" yaml:"env,omitempty"`
	WorkingDir string            `json:"working_dir,omitempty" yaml:"working_dir,omitempty"`
	Metadata   map[string]any    `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	// MinPluginVersion is the oldest Plugin release the request supports.
	MinPluginVersion string `json:"min_plugin_version,omitempty" yaml:"min_plugin_version,omitempty"`
}

type ExecutionPlan struct {
	ID              string          `json:"id" yaml:"id"`
	TemplateID      string          `json:"template_id" yaml:"template_id"`
	TemplateVersion string          `json:"template_version" yaml:"template_version"`
	Action          LifecycleAction `json:"action" yaml:"action"`
	Inputs          map[string]any  `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Steps           []PlannedStep   `json:"steps" yaml:"steps"`
	SkippedSteps    []SkippedStep   `json:"skipped_steps,omitempty" yaml:"skipped_steps,omitempty"`
	CreatedAt       time.Time       `json:"created_at" yaml:"created_at"`
	RawInputs       map[string]any  `json:"-" yaml:"-"`
	SensitiveValues []string        `json:"-" yaml:"-"`
	CommandProbes   map[string]bool `json:"-" yaml:"-"`
	// AppProbes holds what TemplatePlanner.AppPresent answered for each catalog
	// app, by name.
	AppProbes map[string]bool `json:"-" yaml:"-"`
}

// SkippedStep records a step omitted during planning and why.
type SkippedStep struct {
	ID     string `json:"id" yaml:"id"`
	Reason string `json:"reason" yaml:"reason"`
}

type skippedStepError struct {
	reason string
}

func (e skippedStepError) Error() string {
	return e.reason
}

type PlannedStep struct {
	Idempotent  bool                  `json:"idempotent,omitempty" yaml:"idempotent,omitempty"`
	ID          string                `json:"id" yaml:"id"`
	Order       int                   `json:"order" yaml:"order"`
	Type        StepType              `json:"type" yaml:"type"`
	DisplayName string                `json:"display_name" yaml:"display_name"`
	Request     ExecutionRequest      `json:"request" yaml:"request"`
	Resources   []ResourceDeclaration `json:"resources,omitempty" yaml:"resources,omitempty"`
	OnError     ErrorPolicy           `json:"on_error" yaml:"on_error"`
	DependsOn   []string              `json:"depends_on,omitempty" yaml:"depends_on,omitempty"`
	Metadata    map[string]any        `json:"metadata,omitempty" yaml:"metadata,omitempty"`
	App         *types.AppConfig      `json:"app,omitempty" yaml:"app,omitempty"`
	// CatalogArgs marks an app step whose args come from its catalog or
	// directory template entry rather than from step args, so it installs with
	// the request `devex install` sends for that entry.
	CatalogArgs bool `json:"catalog_args,omitempty" yaml:"catalog_args,omitempty"`
	// Implicit marks a step that the template doesn't have: the planner added it
	// for a tool that another step needs.
	Implicit bool `json:"implicit,omitempty" yaml:"implicit,omitempty"`
}

// UsesPlugin reports whether the step sends its request to a plugin.
func (s PlannedStep) UsesPlugin() bool {
	return (s.Type == StepTypeApp || s.Type == StepTypePlugin) && s.Request.Plugin != ""
}

type ResourceDeclaration struct {
	Type       string         `json:"type" yaml:"type"`
	Name       string         `json:"name" yaml:"name"`
	ExternalID string         `json:"external_id,omitempty" yaml:"external_id,omitempty"`
	Metadata   map[string]any `json:"metadata,omitempty" yaml:"metadata,omitempty"`
}

type AppResolver interface {
	ResolveTemplateApp(ref string) (*types.AppConfig, error)
}

type TemplatePlanner struct {
	HasItemSchema func(context.Context, string) bool
	// Schemas tells which plugin settings in a step are secret. When nil, only
	// the template's sensitive inputs are hidden.
	Schemas     *pluginschema.Store
	Manager     *TemplateManager
	AppResolver AppResolver
	// DependencyAliases maps the names an app's depends_on may use (see
	// types.DependencyAliases) to catalog names. A step's own ref stays exact.
	DependencyAliases map[string]string
	PluginAvailable   func(ctx context.Context, name string) bool
	Now               func() time.Time
	// System overrides the host facts (`os`, `arch`) that conditions such as
	// platform("darwin") and {{ system.os }} see. Unset keys use runtime.GOOS
	// and runtime.GOARCH; tests use it to plan for other platforms.
	System map[string]string
	// LookPath overrides exec.LookPath for command_exists(...) conditions.
	// When nil, exec.LookPath is used on the CLI's PATH followed on non-Windows
	// hosts by standard system binary directories (/usr/local/sbin, /usr/sbin,
	// /sbin).
	LookPath func(file string) (string, error)
	// SystemBinaryDirs overrides the non-Windows system binary directories
	// searched after LookPath for command_exists(...) conditions. When nil,
	// default directories are searched only when LookPath is also nil, keeping
	// injected LookPath overrides hermetic.
	SystemBinaryDirs []string
	// AppBinaries returns the executable names that show a catalog app is
	// installed (such as verify.binary and likely command names), or nil when
	// none apply. A required tool, dependency, or sandbox prerequisite that a
	// template does not install itself is planned only when none of its
	// binaries is found, as catalog installs skip an installed app.
	AppBinaries func(name, declared string) []string
	// AppPresent decides whether such an app is already installed, given
	// whether one of its AppBinaries was found. It adds what the binaries can't
	// show, such as an app DevEx installed as a container. When nil, the
	// binaries decide.
	AppPresent func(name, declared string, commandFound bool) bool
}

// ReplayAppPresent returns an AppPresent function that replays recorded
// answers and delegates unrecorded apps to fallback. Without a fallback, the
// command probes decide for those.
func ReplayAppPresent(recorded map[string]bool, fallback func(name, declared string, commandFound bool) bool) func(name, declared string, commandFound bool) bool {
	snapshot := maps.Clone(recorded)
	return func(name, declared string, commandFound bool) bool {
		if present, ok := snapshot[name]; ok {
			return present
		}
		if fallback == nil {
			return commandFound
		}
		return fallback(name, declared, commandFound)
	}
}

type PlanOptions struct {
	Action          LifecycleAction
	InputOptions    InputResolverOptions
	KnownResources  map[string]ResourceDeclaration
	ValidatePlugins bool
}

func (p *TemplatePlanner) Plan(ctx context.Context, idOrPath string, opts PlanOptions) (*ExecutionPlan, error) {
	_, plan, err := p.PlanWithSpec(ctx, idOrPath, opts)
	return plan, err
}

func (p *TemplatePlanner) PlanWithSpec(ctx context.Context, idOrPath string, opts PlanOptions) (*TemplateSpec, *ExecutionPlan, error) {
	if p.Manager == nil {
		return nil, nil, fmt.Errorf("template manager is required")
	}
	if opts.Action == "" {
		opts.Action = LifecycleInstall
	}

	spec, err := p.Manager.GetTemplateSpecByIDOrPath(idOrPath)
	if err != nil {
		return nil, nil, err
	}
	if err := validateTemplateSpec(*spec, p.systemFacts()); err != nil {
		return nil, nil, err
	}

	steps, ok := spec.Lifecycle[opts.Action]
	if !ok {
		return nil, nil, fmt.Errorf("template '%s' does not define lifecycle action '%s'", spec.ID, opts.Action)
	}

	inputOptions := opts.InputOptions
	if opts.Action != LifecycleInstall {
		inputOptions.NotRequired = requiredInputsUnusedBy(*spec, steps)
	} else {
		loaded, err := inputOptions.WithAnswerFilesLoaded()
		if err != nil {
			return nil, nil, err
		}
		inputOptions = loaded
		notRequired := map[string]bool{}
		for key := range p.requiredInputsOnlyUsedBySkippedSteps(ctx, *spec, steps, inputOptions, opts.KnownResources) {
			notRequired[key] = true
		}
		for key, exempt := range opts.InputOptions.NotRequired {
			notRequired[key] = notRequired[key] || exempt
		}
		inputOptions.NotRequired = notRequired
	}
	inputs, err := ResolveInputs(ctx, *spec, inputOptions)
	if err != nil {
		return nil, nil, err
	}

	sensitive := sensitiveInputValues(spec.Inputs, inputs)
	hide := redact.New(sensitive)
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}

	var commandProbes map[string]bool
	recordCommandProbe := func(name string, exists bool) {
		if commandProbes == nil {
			commandProbes = make(map[string]bool)
		}
		commandProbes[name] = exists
	}
	appProbes := map[string]bool{}

	evalCtx := EvaluationContext{
		Inputs:           inputs,
		Resources:        opts.KnownResources,
		System:           p.systemFacts(),
		LookPath:         p.LookPath,
		SystemBinaryDirs: p.SystemBinaryDirs,
		OnCommandProbe:   recordCommandProbe,
	}

	planned := make([]PlannedStep, 0, len(steps))
	skippedSteps := slices.Clone(spec.skipped)
	for _, step := range steps {
		include, err := EvaluateCondition(step.If, evalCtx)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to evaluate condition for step '%s': %w", step.ID, err)
		}
		if !include {
			continue
		}

		plannedStep, err := p.planStep(ctx, step, evalCtx, opts.ValidatePlugins)
		if err != nil {
			var skipped skippedStepError
			if errors.As(err, &skipped) {
				skippedSteps = append(skippedSteps, SkippedStep{
					ID:     step.ID,
					Reason: skipped.reason,
				})
				continue
			}
			return nil, nil, hide.Error(fmt.Errorf("failed to plan step '%s': %w", step.ID, err))
		}
		planned = append(planned, plannedStep)
	}

	if opts.Action == LifecycleInstall || opts.Action == LifecycleMaintain {
		var skipped []SkippedStep
		planned, skipped, err = p.addProviderRequirements(ctx, steps, planned, evalCtx, appProbes, opts.ValidatePlugins)
		if err != nil {
			return nil, nil, hide.Error(err)
		}
		skippedSteps = append(skippedSteps, skipped...)
	}

	planned = pruneSkippedDependencies(planned)
	planned, err = sortPlannedSteps(planned)
	if err != nil {
		return nil, nil, err
	}

	createdAt := now()
	return spec, &ExecutionPlan{
		ID:              fmt.Sprintf("%s-%s-%d", spec.ID, opts.Action, createdAt.UnixNano()),
		TemplateID:      spec.ID,
		TemplateVersion: spec.Version,
		Action:          opts.Action,
		Inputs:          RedactSensitiveInputs(spec.Inputs, inputs),
		RawInputs:       cloneAnyMap(inputs),
		SensitiveValues: append(sensitive, SecretStepValues(ctx, p.Schemas, planned)...),
		Steps:           planned,
		SkippedSteps:    skippedSteps,
		CreatedAt:       createdAt,
		CommandProbes:   commandProbes,
		AppProbes:       appProbes,
	}, nil
}

// requiredInputsUnusedBy returns the required inputs that none of steps
// reference. Maintain, status and remove usually act on recorded resources, so
// an input that only chose what to install (such as which components) must not
// make them fail for a missing answer.
func requiredInputsUnusedBy(spec TemplateSpec, steps []TemplateStepSpec) map[string]bool {
	encoded, err := yaml.Marshal(steps)
	if err != nil {
		return nil
	}
	text := string(encoded)
	unused := map[string]bool{}
	for key, input := range spec.Inputs {
		if input.Required && !inputReferencePattern(key).MatchString(text) {
			unused[key] = true
		}
	}
	return unused
}

// requiredInputsOnlyUsedBySkippedSteps returns the required inputs that only
// install steps the plan leaves out reference: steps whose condition is false,
// such as a MySQL password when MySQL isn't selected, and optional app steps
// whose catalog app has no install option for the host. Conditions are
// evaluated with the inputs that resolve without prompting; a step whose
// condition reads a required input that isn't known yet counts as running, so
// its inputs stay required.
func (p *TemplatePlanner) requiredInputsOnlyUsedBySkippedSteps(ctx context.Context, spec TemplateSpec, steps []TemplateStepSpec, inputOptions InputResolverOptions, resources map[string]ResourceDeclaration) map[string]bool {
	required := map[string]bool{}
	for key, input := range spec.Inputs {
		if input.Required {
			required[key] = true
		}
	}
	if len(required) == 0 {
		return nil
	}

	known := inputOptions
	known.NonInteractive = true
	known.NotRequired = required
	inputs, err := ResolveInputs(ctx, spec, known)
	if err != nil {
		// The real resolution reports the error.
		return nil
	}
	evalCtx := EvaluationContext{
		Inputs:           inputs,
		Resources:        resources,
		System:           p.systemFacts(),
		LookPath:         p.LookPath,
		SystemBinaryDirs: p.SystemBinaryDirs,
	}

	var running, skipped []TemplateStepSpec
	for _, step := range steps {
		if stepSkipped(step, required, inputs, evalCtx) || p.optionalAppOmitted(step) {
			skipped = append(skipped, step)
		} else {
			running = append(running, step)
		}
	}
	if len(skipped) == 0 {
		return nil
	}

	// An input no step references keeps its required flag: it may feed a
	// file the template renders.
	unusedByRunning := requiredInputsUnusedBy(spec, running)
	unusedBySkipped := requiredInputsUnusedBy(spec, skipped)
	notRequired := map[string]bool{}
	for key := range unusedByRunning {
		if !unusedBySkipped[key] {
			notRequired[key] = true
		}
	}
	return notRequired
}

// optionalAppOmitted reports whether planAppStep leaves step out of the plan
// because it is an optional app ref with no install option for the host.
func (p *TemplatePlanner) optionalAppOmitted(step TemplateStepSpec) bool {
	if step.App == nil || !step.App.Optional || p.AppResolver == nil {
		return false
	}
	resolved, err := p.AppResolver.ResolveTemplateApp(step.App.Ref)
	return err == nil && resolved != nil && strings.TrimSpace(resolved.InstallMethod) == ""
}

func stepSkipped(step TemplateStepSpec, required map[string]bool, inputs map[string]any, evalCtx EvaluationContext) bool {
	if strings.TrimSpace(step.If) == "" {
		return false
	}
	for key := range required {
		if _, ok := inputs[key]; !ok && inputReferencePattern(key).MatchString(step.If) {
			return false
		}
	}
	include, err := EvaluateCondition(step.If, evalCtx)
	return err == nil && !include
}

func inputReferencePattern(key string) *regexp.Regexp {
	return regexp.MustCompile(`\binputs\.` + regexp.QuoteMeta(key) + `\b`)
}

func defaultSystemFacts() map[string]string {
	return map[string]string{
		"os":   runtime.GOOS,
		"arch": runtime.GOARCH,
	}
}

func (p *TemplatePlanner) systemFacts() map[string]string {
	facts := defaultSystemFacts()
	for key, value := range p.System {
		facts[key] = value
	}
	return facts
}

func (p *TemplatePlanner) hostPlatformLabel() string {
	osName := types.CatalogOS()
	if osName == "" {
		osName = p.systemFacts()["os"]
	}
	if osName == "linux" {
		detected := types.CatalogPlatform()
		if (detected.OS == "" || detected.OS == "linux") && detected.Distribution != "" {
			return "linux/" + detected.Distribution
		}
	}
	return osName
}

func appNameOrRef(name, ref string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return ref
}

func (p *TemplatePlanner) planStep(ctx context.Context, step TemplateStepSpec, evalCtx EvaluationContext, validatePlugins bool) (PlannedStep, error) {
	if err := validateOnError(step.OnError); err != nil {
		return PlannedStep{}, err
	}
	result := PlannedStep{
		Idempotent: step.Idempotent,
		ID:         step.ID,
		Order:      step.Order,
		OnError:    parseErrorPolicy(step.OnError),
		DependsOn:  append([]string(nil), step.DependsOn...),
		Resources:  interpolateResources(step.Resources, evalCtx),
		Metadata:   map[string]any{"description": step.Description},
	}

	switch {
	case step.App != nil:
		return p.planAppStep(ctx, result, step, evalCtx, validatePlugins)
	case step.Plugin != nil:
		result.Type = StepTypePlugin
		result.DisplayName = step.Plugin.Name
		result.Request = ExecutionRequest{
			Plugin:     interpolateString(step.Plugin.Name, evalCtx),
			Command:    interpolateString(step.Plugin.Command, evalCtx),
			Args:       interpolateStringSlice(step.Plugin.Args, evalCtx),
			Env:        interpolateStringMap(step.Plugin.Env, evalCtx),
			WorkingDir: interpolateString(step.Plugin.WorkingDir, evalCtx),
			Metadata:   interpolateAnyMap(step.Plugin.Metadata, evalCtx),

			MinPluginVersion: step.Plugin.MinVersion,
		}
		if err := validatePlannedPluginRequest(result.Request); err != nil {
			return result, err
		}
	case step.Shell != nil:
		result.Type = StepTypeShell
		result.DisplayName = step.Shell.Command
		result.Request = ExecutionRequest{
			Command:    interpolateString(step.Shell.Command, evalCtx),
			Args:       interpolateStringSlice(step.Shell.Args, evalCtx),
			Env:        interpolateStringMap(step.Shell.Env, evalCtx),
			WorkingDir: interpolateString(step.Shell.WorkingDir, evalCtx),
		}
		if err := validatePlannedShellRequest(result.Request); err != nil {
			return result, err
		}
	case step.File != nil:
		result.Type = StepTypeFile
		result.DisplayName = step.File.Operation
		result.Request = ExecutionRequest{
			Command: interpolateString(step.File.Operation, evalCtx),
			Args:    fileStepArgs(step.File, evalCtx),
			Metadata: map[string]any{
				"source":      interpolateString(step.File.Source, evalCtx),
				"destination": interpolateString(step.File.Destination, evalCtx),
				"content":     interpolateString(step.File.Content, evalCtx),
			},
		}
		if err := validatePlannedFileRequest(result.Request); err != nil {
			return result, err
		}
	case step.Service != nil:
		result.Type = StepTypeService
		result.DisplayName = step.Service.Name
		result.Request = ExecutionRequest{
			Command: interpolateString(step.Service.Action, evalCtx),
			Args:    []string{interpolateString(step.Service.Name, evalCtx)},
		}
		if err := validatePlannedServiceRequest(result.Request); err != nil {
			return result, err
		}
	case step.Group != nil:
		result.Type = StepTypeGroup
		result.DisplayName = step.Group.Name
		result.Request = ExecutionRequest{
			Command: "group",
			Metadata: map[string]any{
				"execution": "logical no-op used for dependency ordering",
			},
		}
	default:
		return result, fmt.Errorf("step has no action")
	}

	if validatePlugins && stepTypeRequiresPlugin(result.Type) && result.Request.Plugin != "" && p.PluginAvailable != nil && !p.PluginAvailable(ctx, result.Request.Plugin) {
		return result, fmt.Errorf("plugin '%s' is not available", result.Request.Plugin)
	}
	return result, nil
}

func (p *TemplatePlanner) planAppStep(ctx context.Context, result PlannedStep, step TemplateStepSpec, evalCtx EvaluationContext, validatePlugins bool) (PlannedStep, error) {
	result.Type = StepTypeApp
	action := step.App

	var app *types.AppConfig
	switch {
	case action.Ref != "":
		if p.AppResolver == nil {
			return result, fmt.Errorf("app resolver is required for app ref '%s'", action.Ref)
		}
		resolved, err := p.AppResolver.ResolveTemplateApp(action.Ref)
		if err != nil {
			return result, err
		}
		if resolved == nil {
			return result, fmt.Errorf("app ref '%s' resolved to nil", action.Ref)
		}
		if strings.TrimSpace(resolved.InstallMethod) == "" && action.Optional {
			return PlannedStep{}, skippedStepError{
				reason: fmt.Sprintf("%s has no install option for %s", appNameOrRef(resolved.Name, action.Ref), p.hostPlatformLabel()),
			}
		}
		app = resolved
	case action.legacy:
		appCopy := *action.App
		app = &appCopy
	case action.App != nil:
		var err error
		app, err = fillDefinition(action.App, evalCtx)
		if err != nil {
			return result, err
		}
	default:
		method := interpolateString(action.Installer, evalCtx)
		args := interpolateStringSlice(action.Args, evalCtx)
		if !slices.ContainsFunc(args, func(arg string) bool { return strings.TrimSpace(arg) != "" }) {
			return result, fmt.Errorf("install command is required for app %s", interpolateString(action.Name, evalCtx))
		}
		command := types.JoinCommandWords(args)
		if method == "script" {
			// The CLI's shell runs a script, so its text stays as written.
			command = strings.Join(args, " ")
		}
		app = &types.AppConfig{
			BaseConfig: types.BaseConfig{
				Name:     interpolateString(action.Name, evalCtx),
				Category: interpolateString(action.Category, evalCtx),
			},
			InstallMethod:  method,
			InstallCommand: command,
		}
	}
	if err := app.Validate(); err != nil {
		return result, fmt.Errorf("application %s: %w", app.Name, err)
	}

	command := interpolateString(action.Command, evalCtx)
	if command == "" {
		command = "install"
	}
	plugin := "package-manager-" + app.InstallMethod
	// These install without a plugin: a script runs in the CLI's shell, and a
	// hook-driven curlpipe or config app does its work in its hooks and files.
	noPlugin := types.InstallsWithoutPlugin(app.InstallMethod) || (command == sdk.CommandInstall && app.IsHookDrivenCurlpipe())
	if app.InstallMethod == types.InstallMethodConfig && command != sdk.CommandInstall {
		return result, fmt.Errorf("app %s installs no package, so its step supports only the install command, not %q; 'devex uninstall --app %q' takes its configuration back", app.Name, command, app.Name)
	}
	if noPlugin {
		plugin = ""
		if action.Ref != "" && len(action.Args) > 0 {
			return result, fmt.Errorf("app %s installs without a plugin, so its step cannot set args", app.Name)
		}
	}
	result.DisplayName = app.Name
	result.App = app
	result.CatalogArgs = action.CatalogArgs
	result.Request = ExecutionRequest{
		Plugin:   plugin,
		Command:  command,
		Args:     interpolateStringSlice(action.Args, evalCtx),
		Metadata: interpolateAnyMap(action.Metadata, evalCtx),
	}
	if action.legacy {
		result.Request.Args = slices.Clone(action.Args)
	}
	if app.InstallMethod == types.InstallMethodPlugin {
		// The app's install_command is the whole plugin step. A template removes
		// such an app with its own plugin step, not through the app reference.
		switch result.Request.Command {
		case "install":
		case "remove", "uninstall":
			return result, &sdk.ManualRemovalRequiredError{Applications: []string{app.Name}}
		default:
			return result, fmt.Errorf("app %s installs through a plugin step and supports only the install command, not %q", app.Name, result.Request.Command)
		}
		name, args, err := types.ParsePluginCommand(app.InstallCommand)
		if err != nil {
			return result, fmt.Errorf("application %s: %w", app.Name, err)
		}
		plugin = name
		result.Request.Plugin, result.Request.Command, result.Request.Args = name, args[0], args[1:]
		if minVer := types.PluginCommandMinVersion(app.InstallCommand); minVer != "" {
			result.Request.MinPluginVersion = minVer
		}
	} else if len(result.Request.Args) == 0 {
		result.CatalogArgs = action.Ref != ""
		args, err := appInstallArgs(app)
		if err != nil {
			return result, err
		}
		result.Request.Args = args
	}
	if noPlugin {
		if err := validateLifecycleCommand(result.Request.Command); err != nil {
			return result, err
		}
		return result, nil
	}
	if IsStructuredCatalogStep(ctx, result, p.HasItemSchema) {
		if err := ValidateStructuredCatalogStepArgs(result); err != nil {
			return result, err
		}
	}
	if err := validatePlannedAppRequest(result.Request); err != nil {
		return result, err
	}
	if validatePlugins && p.PluginAvailable != nil && !p.PluginAvailable(ctx, plugin) {
		return result, fmt.Errorf("plugin '%s' is not available", plugin)
	}
	return result, nil
}

type requiredTool struct {
	tool     string
	declared string
	neededBy string
}

// stepInstallsApp reports whether an app step performs an installation rather
// than a removal or query (remove, uninstall, is-installed).
func stepInstallsApp(step PlannedStep) bool {
	if step.Type != StepTypeApp || step.App == nil {
		return false
	}
	return step.Request.Command == sdk.CommandInstall || step.App.InstallMethod == types.InstallMethodPlugin
}

// addProviderRequirements makes each installing app step wait for the tools
// its provider requires (mise before mise tools, Docker before containers) as
// well as its catalog dependencies and sandbox prerequisites, the way catalog
// plans do. A step that installs the tool, as a catalog app of that name or as
// a provider plugin's ensure-installed step that installs it, satisfies the
// requirement. An ensure-installed step that needs the tool instead, such as
// Docker's when it names images, waits for it like an app step. When
// the template declares such a step, it owns the tool: the app step waits for
// it when it is planned, and nothing is added when its condition leaves it
// out (Docker Desktop on macOS stays the user's choice). When the template
// declares none, the tool is added from the catalog as a new step; one with
// no install option for this host, or already installed, is reported as
// skipped, and the app step runs without it.
func (p *TemplatePlanner) addProviderRequirements(ctx context.Context, declared []TemplateStepSpec, planned []PlannedStep, evalCtx EvaluationContext, appProbes map[string]bool, validatePlugins bool) ([]PlannedStep, []SkippedStep, error) {
	var skipped []SkippedStep
	unavailable := map[string]bool{}
	// planned grows while it is walked, so added tools get their own
	// requirements (pnpm needs Node.js, which may need mise, which needs curl).
	for i := 0; i < len(planned); i++ {
		step := planned[i]
		var app *types.AppConfig
		var provider string
		var tools []requiredTool
		seenTools := map[string]bool{}
		addTool := func(tool, declaredName, neededBy string) {
			slug := types.AppSlug(tool)
			if slug == "" || seenTools[slug] {
				return
			}
			seenTools[slug] = true
			tools = append(tools, requiredTool{
				tool:     tool,
				declared: declaredName,
				neededBy: neededBy,
			})
		}
		addProviderTools := func() {
			for _, raw := range types.ProviderRequirements(provider) {
				declaredName := strings.TrimSpace(raw)
				addTool(p.canonicalAppName(declaredName), declaredName, fmt.Sprintf("the %s provider", provider))
			}
		}
		if stepInstallsApp(step) {
			app = step.App
			provider = strings.TrimSpace(app.InstallMethod)
			addProviderTools()
		} else if provider = StepProvider(step); provider != "" && step.Request.Command == sdk.CommandEnsureInstalled {
			if ensureInstallsTool(provider, stepNamesItems(step)) {
				app = p.catalogApp(provider)
			} else {
				app = &types.AppConfig{}
				addProviderTools()
			}
		}
		if app == nil {
			continue
		}
		for i, list := range [][]string{app.Dependencies, app.SandboxPrerequisites} {
			// Only depends_on takes package and tool names, as in devex install.
			resolve := p.dependencyApp
			if i > 0 {
				resolve = p.catalogApp
			}
			for _, raw := range list {
				// Names that match nothing in the catalog are ignored.
				resolved := resolve(raw)
				if resolved == nil {
					continue
				}
				declaredName := strings.TrimSpace(raw)
				canonical := strings.TrimSpace(resolved.Name)
				if canonical == "" {
					canonical = declaredName
				}
				addTool(canonical, declaredName, app.Name)
			}
		}
		appSlug := types.AppSlug(app.Name)
		for _, req := range tools {
			toolSlug := types.AppSlug(req.tool)
			if toolSlug == "" || toolSlug == appSlug {
				continue
			}
			if unavailable[toolSlug] {
				continue
			}
			allProviders := p.providerToolSteps(planned, i, req.tool)
			if slices.ContainsFunc(allProviders, func(id string) bool { return dependsOn(planned, step.ID, id) }) {
				continue
			}
			// A provider that already waits for this step can't run before it.
			providers := slices.DeleteFunc(slices.Clone(allProviders), func(id string) bool { return dependsOn(planned, id, step.ID) })
			if len(providers) == 0 {
				// If every existing provider of this tool already depends on
				// this step, adding another copy would loop or duplicate it.
				if len(allProviders) > 0 || p.declaresProviderTool(declared, step.ID, req.tool, evalCtx) {
					continue
				}
				added, err := p.planRequiredTool(ctx, planned, req, step, evalCtx, appProbes, validatePlugins)
				if err != nil {
					var skip skippedStepError
					if errors.As(err, &skip) {
						unavailable[toolSlug] = true
						skipped = append(skipped, SkippedStep{ID: added.ID, Reason: skip.reason})
						continue
					}
					return nil, nil, fmt.Errorf("failed to plan %s, which %s needs for step '%s': %w", req.tool, req.neededBy, step.ID, err)
				}
				planned = append(planned, added)
				providers = []string{added.ID}
			}
			if len(providers) > 0 && !slices.Contains(planned[i].DependsOn, providers[0]) {
				planned[i].DependsOn = append(planned[i].DependsOn, providers[0])
			}
		}
	}
	return planned, skipped, nil
}

// catalogApp returns the catalog entry name resolves to, or nil without one.
func (p *TemplatePlanner) catalogApp(name string) *types.AppConfig {
	if p.AppResolver == nil {
		return nil
	}
	app, err := p.AppResolver.ResolveTemplateApp(name)
	if err != nil {
		return nil
	}
	return app
}

// dependencyApp returns the catalog entry an app's dependency names, by name or
// by one of DependencyAliases, or nil without one.
func (p *TemplatePlanner) dependencyApp(name string) *types.AppConfig {
	if app := p.catalogApp(name); app != nil {
		return app
	}
	if canonical, ok := p.DependencyAliases[strings.ToLower(strings.TrimSpace(name))]; ok {
		return p.catalogApp(canonical)
	}
	return nil
}

// canonicalAppName resolves name through the catalog and returns its canonical
// Name, or name trimmed when no catalog entry matches.
func (p *TemplatePlanner) canonicalAppName(name string) string {
	if resolved := p.catalogApp(name); resolved != nil && strings.TrimSpace(resolved.Name) != "" {
		return strings.TrimSpace(resolved.Name)
	}
	return strings.TrimSpace(name)
}

// providesTool reports whether a step installs tool: an app step for the
// catalog app tool (by name or slug, so ref: node-js counts for Node.js) that
// installs rather than removes it, or a provider plugin's ensure-installed step
// when tool is that provider's own tool (mise for mise, docker for Docker) and
// the step installs it. namesItems says whether the step names things to
// install.
func providesTool(app, plugin, command string, namesItems bool, tool string) bool {
	toolSlug := types.AppSlug(tool)
	if toolSlug == "" {
		return false
	}
	installs := command == "" || command == "install" || command == sdk.CommandEnsureInstalled
	if app != "" && installs && types.AppSlug(app) == toolSlug {
		return true
	}
	if command == sdk.CommandEnsureInstalled {
		if provider, ok := strings.CutPrefix(strings.TrimSpace(plugin), "package-manager-"); ok && types.AppSlug(provider) == toolSlug {
			return ensureInstallsTool(provider, namesItems)
		}
	}
	return false
}

// ensureInstallsTool reports whether provider's ensure-installed command
// installs the provider's own tool when it is missing. Given items, Docker and
// Flatpak only install those, but mise still installs itself first. npm and
// pnpm only check that their tool is there.
func ensureInstallsTool(provider string, namesItems bool) bool {
	switch provider {
	case "mise":
		return true
	case "npm", "pnpm":
		return false
	default:
		return !namesItems
	}
}

// stepNamesItems reports whether a step's request names things to install: in
// its args, or in the provider section of its catalog app.
func stepNamesItems(step PlannedStep) bool {
	return argsNameItems(step.Request.Args) || (step.App != nil && len(step.App.ProviderConfig) > 0)
}

func argsNameItems(args []string) bool {
	_, items, _ := sdk.ParseFlagArgs(args)
	return slices.ContainsFunc(items, func(item string) bool { return strings.TrimSpace(item) != "" })
}

// providerToolSteps returns the IDs of planned steps, other than
// planned[self], that install tool.
func (p *TemplatePlanner) providerToolSteps(planned []PlannedStep, self int, tool string) []string {
	var ids []string
	for j, other := range planned {
		if j == self {
			continue
		}
		app := ""
		command := other.Request.Command
		if other.Type == StepTypeApp && other.App != nil {
			app = p.canonicalAppName(other.App.Name)
			if other.App.InstallMethod == types.InstallMethodPlugin {
				command = sdk.CommandInstall
			}
		}
		if providesTool(app, other.Request.Plugin, command, stepNamesItems(other), tool) {
			ids = append(ids, other.ID)
		}
	}
	return ids
}

// declaresProviderTool reports whether a template step other than self
// installs tool, whether or not its condition planned it.
func (p *TemplatePlanner) declaresProviderTool(declared []TemplateStepSpec, self, tool string, evalCtx EvaluationContext) bool {
	for _, other := range declared {
		if other.ID == self {
			continue
		}
		if other.App != nil {
			appName := p.canonicalAppName(declaredAppName(other.App, evalCtx))
			if providesTool(appName, "", other.App.Command, true, tool) {
				return true
			}
		}
		if other.Plugin != nil && providesTool("", other.Plugin.Name, other.Plugin.Command, argsNameItems(other.Plugin.Args), tool) {
			return true
		}
	}
	return false
}

// declaredAppName names the app a template app step installs, with
// planAppStep's precedence: ref, then definition, then name.
func declaredAppName(action *TemplateAppAction, evalCtx EvaluationContext) string {
	switch {
	case action.Ref != "":
		return action.Ref
	case action.legacy:
		return action.App.Name
	case action.App != nil:
		return interpolateString(action.App.Name, evalCtx)
	default:
		return interpolateString(action.Name, evalCtx)
	}
}

// WaitsFor reports whether step from runs after step to in every order.
func WaitsFor(planned []PlannedStep, from, to string) bool { return dependsOn(planned, from, to) }

// dependsOn reports whether step from waits for step to, directly or through
// other planned steps.
func dependsOn(planned []PlannedStep, from, to string) bool {
	byID := make(map[string][]string, len(planned))
	for _, step := range planned {
		byID[step.ID] = step.DependsOn
	}
	seen := map[string]bool{}
	queue := append([]string(nil), byID[from]...)
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		if id == to {
			return true
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		queue = append(queue, byID[id]...)
	}
	return false
}

// commandNamePattern matches an executable name command_exists can probe.
var commandNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// planRequiredTool plans req's tool from the catalog as an install step for
// dependent, and records in appProbes whether the host already has it. It
// returns the step with its ID set even when the error reports that the tool
// was skipped.
func (p *TemplatePlanner) planRequiredTool(ctx context.Context, planned []PlannedStep, req requiredTool, dependent PlannedStep, evalCtx EvaluationContext, appProbes map[string]bool, validatePlugins bool) (PlannedStep, error) {
	tool := req.tool
	base := "requires-" + types.AppSlug(tool)
	id := base
	for n := 2; slices.ContainsFunc(planned, func(other PlannedStep) bool { return other.ID == id }); n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	if p.AppResolver == nil {
		return PlannedStep{ID: id}, skippedStepError{reason: fmt.Sprintf("no catalog to install %s from", tool)}
	}
	name := tool
	if resolved, err := p.AppResolver.ResolveTemplateApp(tool); err == nil && resolved != nil && resolved.Name != "" {
		name = resolved.Name
	}
	present := false
	if p.AppBinaries != nil {
		for _, binary := range p.AppBinaries(name, req.declared) {
			binary = strings.TrimSpace(binary)
			if !commandNamePattern.MatchString(binary) {
				continue
			}
			installed, err := EvaluateCondition(fmt.Sprintf("command_exists(%q)", binary), evalCtx)
			if err != nil {
				return PlannedStep{ID: id}, err
			}
			if installed {
				present = true
				break
			}
		}
	}
	if p.AppPresent != nil {
		present = p.AppPresent(name, req.declared, present)
		appProbes[name] = present
	}
	if present {
		return PlannedStep{ID: id}, skippedStepError{reason: fmt.Sprintf("%s is already installed", name)}
	}
	spec := TemplateStepSpec{
		ID:          id,
		Order:       dependent.Order,
		Idempotent:  true,
		Description: fmt.Sprintf("Install %s, which %s needs", tool, req.neededBy),
		App:         &TemplateAppAction{Ref: tool, Optional: true},
	}
	added, err := p.planStep(ctx, spec, evalCtx, validatePlugins)
	added.ID, added.Implicit = id, true
	return added, err
}

// StepProvider returns the package-manager provider name for step when it
// dispatches a package-manager-* plugin, or "" otherwise.
func StepProvider(step PlannedStep) string {
	if !strings.HasPrefix(step.Request.Plugin, "package-manager-") {
		return ""
	}
	return strings.TrimPrefix(step.Request.Plugin, "package-manager-")
}

// IsStructuredCatalogCommand reports whether command dispatches per-item
// payloads for a catalog-backed structured provider step.
func IsStructuredCatalogCommand(command string) bool {
	switch command {
	case sdk.CommandInstall,
		sdk.CommandUninstall,
		sdk.CommandIsInstalled,
		sdk.CommandEnsureInstalled,
		sdk.CommandUpgrade,
		"add-repository",
		"remove-repository":
		return true
	default:
		return false
	}
}

// IsStructuredCatalogStep reports whether step dispatches a structured
// catalog-backed provider item whose payload comes from step.App.ProviderConfig.
func IsStructuredCatalogStep(ctx context.Context, step PlannedStep, hasItemSchema func(context.Context, string) bool) bool {
	// A plugin-method app's install_command is the whole plugin step; its
	// config is not an item for that plugin (mise's ensure-installed).
	if step.App == nil || step.App.InstallMethod == types.InstallMethodPlugin || !IsStructuredCatalogCommand(step.Request.Command) {
		return false
	}
	opt := types.InstallOption{Provider: StepProvider(step), Config: step.App.ProviderConfig}
	return opt.UsesStructuredItem(func(provider string) bool {
		return hasItemSchema != nil && hasItemSchema(ctx, provider)
	})
}

func catalogAppPackages(app *types.AppConfig) ([]string, error) {
	if len(app.Packages) > 0 {
		return app.Packages, nil
	}
	if raw, ok := app.ProviderConfig["packages"]; ok {
		switch typed := raw.(type) {
		case []string:
			if len(typed) > 0 {
				return typed, nil
			}
		case []any:
			pkgs := make([]string, 0, len(typed))
			for _, elem := range typed {
				if s, ok := elem.(string); ok && strings.TrimSpace(s) != "" {
					pkgs = append(pkgs, s)
				}
			}
			if len(pkgs) > 0 {
				return pkgs, nil
			}
		}
	}
	args, err := appInstallArgs(app)
	if err != nil {
		return nil, err
	}
	_, pos, _ := sdk.ParseFlagArgs(args)
	return pos, nil
}

// ValidateStructuredCatalogStepArgs validates explicit positional args for a
// step already determined to dispatch a structured catalog provider item.
func ValidateStructuredCatalogStepArgs(step PlannedStep) error {
	if step.App == nil {
		return nil
	}
	_, positional, _ := sdk.ParseFlagArgs(step.Request.Args)
	if len(positional) == 0 {
		return nil
	}
	appPackages, err := catalogAppPackages(step.App)
	if err != nil {
		return err
	}
	if !slices.Equal(positional, appPackages) {
		return fmt.Errorf("step %s: args cannot override the packages of catalog app %s", step.ID, step.App.Name)
	}
	return nil
}

// pruneSkippedDependencies drops depends_on references to steps whose `if`
// condition left them out of the plan. A skipped dependency counts as
// satisfied, so a step can depend on a platform-guarded setup step (such as
// installing Docker Engine on Linux only). ValidateTemplateSpec has already
// rejected references to step IDs that do not exist at all.
func pruneSkippedDependencies(steps []PlannedStep) []PlannedStep {
	included := make(map[string]bool, len(steps))
	for _, step := range steps {
		included[step.ID] = true
	}
	for index, step := range steps {
		if len(step.DependsOn) == 0 {
			continue
		}
		kept := make([]string, 0, len(step.DependsOn))
		for _, dep := range step.DependsOn {
			if included[dep] {
				kept = append(kept, dep)
			}
		}
		if len(kept) == 0 {
			kept = nil
		}
		steps[index].DependsOn = kept
	}
	return steps
}

func sortPlannedSteps(steps []PlannedStep) ([]PlannedStep, error) {
	ordered := append([]PlannedStep(nil), steps...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Order == ordered[j].Order {
			return ordered[i].ID < ordered[j].ID
		}
		return ordered[i].Order < ordered[j].Order
	})

	byID := make(map[string]PlannedStep, len(ordered))
	for _, step := range ordered {
		byID[step.ID] = step
	}

	visited := make(map[string]bool, len(ordered))
	visiting := make(map[string]bool, len(ordered))
	result := make([]PlannedStep, 0, len(ordered))

	var visit func(PlannedStep) error
	visit = func(step PlannedStep) error {
		if visiting[step.ID] {
			return fmt.Errorf("dependency cycle includes step '%s'", step.ID)
		}
		if visited[step.ID] {
			return nil
		}
		visiting[step.ID] = true
		for _, dep := range step.DependsOn {
			depStep, ok := byID[dep]
			if !ok {
				return fmt.Errorf("step '%s' depends on unknown step '%s'", step.ID, dep)
			}
			if err := visit(depStep); err != nil {
				return err
			}
		}
		visiting[step.ID] = false
		visited[step.ID] = true
		result = append(result, step)
		return nil
	}

	for _, step := range ordered {
		if err := visit(step); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func parseErrorPolicy(value string) ErrorPolicy {
	switch ErrorPolicy(value) {
	case ErrorPolicyContinue:
		return ErrorPolicyContinue
	case ErrorPolicyRollback:
		return ErrorPolicyRollback
	default:
		return ErrorPolicyStop
	}
}

func stepTypeRequiresPlugin(stepType StepType) bool {
	switch stepType {
	case StepTypePlugin:
		return true
	default:
		return false
	}
}

func RedactSensitiveInputs(defs map[string]TemplateInput, values map[string]any) map[string]any {
	redacted := make(map[string]any, len(values))
	for key, value := range values {
		if def, ok := defs[key]; ok && def.Sensitive {
			redacted[key] = "[REDACTED]"
			continue
		}
		redacted[key] = value
	}
	return redacted
}

// SecretStepValues returns the values in steps' plugin requests that the
// plugins' schemas mark secret. A template can carry one that is not an answer,
// such as a literal --token in a step's args.
func SecretStepValues(ctx context.Context, schemas *pluginschema.Store, steps []PlannedStep) []string {
	if schemas == nil {
		return nil
	}
	var values []string
	for _, step := range steps {
		if !step.UsesPlugin() {
			continue
		}
		req, err := sdk.RequestFromArgs(step.Request.Command, step.Request.Args)
		if err != nil {
			// The step refuses these arguments, but the plan still shows them.
			// Only the request options before -- can be invalid, so read the rest.
			tail := false
			req, _ = sdk.RequestFromArgs(step.Request.Command, slices.DeleteFunc(slices.Clone(step.Request.Args), func(arg string) bool {
				tail = tail || arg == "--"
				flags, _, _ := sdk.ParseFlagArgs([]string{arg})
				return !tail && (flags["scope"] != nil || flags["dry_run"] != nil)
			}))
		}
		if step.App != nil && step.App.InstallMethod != types.InstallMethodPlugin && len(step.App.ProviderConfig) > 0 {
			if item, err := sdk.MarshalItem(step.App.ProviderConfig); err == nil {
				req.Items = append(req.Items, item)
			}
		}
		values = append(values, schemas.SecretValues(ctx, step.Request.Plugin, req.Settings, req.Items)...)
	}
	return compactSensitiveValues(values)
}

func RedactPlan(spec TemplateSpec, rawPlan ExecutionPlan) ExecutionPlan {
	plan := cloneExecutionPlan(rawPlan)
	plan.Inputs = RedactSensitiveInputs(spec.Inputs, firstNonEmptyMap(rawPlan.RawInputs, rawPlan.Inputs))
	plan.SensitiveValues = append(plan.SensitiveValues, sensitiveInputValues(spec.Inputs, firstNonEmptyMap(rawPlan.RawInputs, rawPlan.Inputs))...)
	return RedactPlanWithSensitiveValues(plan)
}

func RedactPlanWithSensitiveValues(rawPlan ExecutionPlan) ExecutionPlan {
	plan := cloneExecutionPlan(rawPlan)
	values := compactSensitiveValues(plan.SensitiveValues)
	if len(values) == 0 {
		plan.RawInputs = nil
		plan.SensitiveValues = nil
		return plan
	}
	plan.TemplateID = redactString(plan.TemplateID, values)
	plan.TemplateVersion = redactString(plan.TemplateVersion, values)
	plan.Inputs = redactAnyMap(plan.Inputs, values)
	for stepIndex := range plan.Steps {
		step := &plan.Steps[stepIndex]
		step.ID = redactString(step.ID, values)
		step.DependsOn = redactStringSlice(step.DependsOn, values)
		step.DisplayName = redactString(step.DisplayName, values)
		step.Request = redactExecutionRequest(step.Request, values)
		step.Resources = redactResourceDeclarations(step.Resources, values)
		step.Metadata = redactAnyMap(step.Metadata, values)
		if step.App != nil {
			step.App = redactAppConfig(step.App, values)
		}
	}
	for index := range plan.SkippedSteps {
		plan.SkippedSteps[index].ID = redactString(plan.SkippedSteps[index].ID, values)
		plan.SkippedSteps[index].Reason = redactString(plan.SkippedSteps[index].Reason, values)
	}
	plan.RawInputs = nil
	plan.SensitiveValues = nil
	return plan
}

// RedactStringWithSensitiveValues redacts sensitive input values from text
// shown to the user, such as an error that quotes a resolved step.
func RedactStringWithSensitiveValues(value string, values []string) string {
	return redactString(value, compactSensitiveValues(values))
}

func RedactMapWithSensitiveValues(source map[string]any, values []string) map[string]any {
	return redactAnyMap(source, compactSensitiveValues(values))
}

func sensitiveInputValues(defs map[string]TemplateInput, values map[string]any) []string {
	var sensitive []string
	for key, input := range defs {
		if !input.Sensitive {
			continue
		}
		appendSensitiveValue(&sensitive, values[key])
	}
	return compactSensitiveValues(sensitive)
}

func appendSensitiveValue(values *[]string, value any) {
	switch typed := value.(type) {
	case nil:
		return
	case string:
		*values = append(*values, typed)
	case []string:
		*values = append(*values, typed...)
	case []any:
		for _, item := range typed {
			appendSensitiveValue(values, item)
		}
	default:
		*values = append(*values, fmt.Sprint(typed))
	}
}

func compactSensitiveValues(values []string) []string {
	seen := make(map[string]bool, len(values))
	compacted := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || value == "[REDACTED]" || seen[value] {
			continue
		}
		seen[value] = true
		compacted = append(compacted, value)
	}
	return compacted
}

func redactExecutionRequest(request ExecutionRequest, values []string) ExecutionRequest {
	return ExecutionRequest{
		Plugin:     redactString(request.Plugin, values),
		Command:    redactString(request.Command, values),
		Args:       redactStringSlice(request.Args, values),
		Env:        redactStringMap(request.Env, values),
		WorkingDir: redactString(request.WorkingDir, values),
		Metadata:   redactAnyMap(request.Metadata, values),

		MinPluginVersion: redactString(request.MinPluginVersion, values),
	}
}

func redactResourceDeclarations(resources []ResourceDeclaration, values []string) []ResourceDeclaration {
	if len(resources) == 0 {
		return nil
	}
	redacted := make([]ResourceDeclaration, len(resources))
	for index, resource := range resources {
		redacted[index] = ResourceDeclaration{
			Type:       redactString(resource.Type, values),
			Name:       redactString(resource.Name, values),
			ExternalID: redactString(resource.ExternalID, values),
			Metadata:   redactAnyMap(resource.Metadata, values),
		}
	}
	return redacted
}

func redactAnyMap(source map[string]any, values []string) map[string]any {
	if len(source) == 0 {
		return nil
	}
	redacted := make(map[string]any, len(source))
	for key, value := range source {
		redacted[redactString(key, values)] = redactAnyValue(value, values)
	}
	return redacted
}

func redactAnyValue(value any, values []string) any {
	switch typed := value.(type) {
	case string:
		return redactString(typed, values)
	case []string:
		return redactStringSlice(typed, values)
	case []any:
		redacted := make([]any, len(typed))
		for index, item := range typed {
			redacted[index] = redactAnyValue(item, values)
		}
		return redacted
	case map[string]any:
		return redactAnyMap(typed, values)
	case map[string]string:
		return redactStringMap(typed, values)
	case nil, bool:
		return value
	default:
		// A number is hidden when it is the whole value, as in plugin output.
		if raw, err := json.Marshal(value); err == nil && slices.Contains(values, string(raw)) {
			return "[REDACTED]"
		}
		return value
	}
}

func redactStringSlice(source []string, values []string) []string {
	if len(source) == 0 {
		return nil
	}
	redacted := make([]string, len(source))
	for index, value := range source {
		redacted[index] = redactString(value, values)
	}
	return redacted
}

func redactStringMap(source map[string]string, values []string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	redacted := make(map[string]string, len(source))
	for key, value := range source {
		redacted[redactString(key, values)] = redactString(value, values)
	}
	return redacted
}

func redactString(value string, values []string) string {
	return redact.Values(value, values)
}

func firstNonEmptyMap(first map[string]any, second map[string]any) map[string]any {
	if len(first) > 0 {
		return first
	}
	return second
}

func redactAppConfig(app *types.AppConfig, values []string) *types.AppConfig {
	if app == nil {
		return nil
	}
	redacted := mapDefinition(app, redact.New(values).Redact)
	redacted.InstallCommand = redactInstallCommand(app.InstallMethod, app.InstallCommand, values)
	redacted.UninstallCommand = redactInstallCommand(removalCommandMethod(app.InstallMethod), app.UninstallCommand, values)
	redacted.ProviderConfig = redactAnyMap(app.ProviderConfig, values)
	options, _ := redacted.ProviderConfig[redactString("options", values)].(map[string]any)
	original, _ := app.ProviderConfig["options"].(map[string]any)
	for _, key := range providerCommandKeys(app.InstallMethod) {
		if cmd, ok := original[key].(string); ok && options != nil {
			options[redactString(key, values)] = redactInstallCommand(app.InstallMethod, cmd, values)
		}
	}
	return redacted
}

func redactInstallCommand(method, command string, values []string) string {
	if command == "" {
		return ""
	}
	if method == "script" {
		// Keep shell syntax intact, including when a value is part of a larger word.
		forms := slices.Clone(values)
		for _, value := range values {
			if strings.Contains(value, "'") {
				quoted := types.JoinCommandWords([]string{value})
				forms = append(forms, quoted[1:len(quoted)-1])
			}
		}
		return redactString(command, forms)
	}
	words, err := types.SplitInstallCommand(method, command)
	if err != nil {
		return "[REDACTED]"
	}
	return types.JoinCommandWords(redactStringSlice(words, values))
}

func cloneExecutionPlan(source ExecutionPlan) ExecutionPlan {
	clone := source
	clone.Inputs = cloneAnyMap(source.Inputs)
	clone.RawInputs = cloneAnyMap(source.RawInputs)
	clone.SensitiveValues = append([]string(nil), source.SensitiveValues...)
	clone.CommandProbes = maps.Clone(source.CommandProbes)
	clone.AppProbes = maps.Clone(source.AppProbes)
	clone.Steps = make([]PlannedStep, len(source.Steps))
	for index, step := range source.Steps {
		clone.Steps[index] = clonePlannedStep(step)
	}
	if len(source.SkippedSteps) > 0 {
		clone.SkippedSteps = append([]SkippedStep(nil), source.SkippedSteps...)
	}
	return clone
}

func clonePlannedStep(source PlannedStep) PlannedStep {
	clone := source
	clone.Request = cloneExecutionRequest(source.Request)
	clone.Resources = cloneResourceDeclarations(source.Resources)
	clone.DependsOn = append([]string(nil), source.DependsOn...)
	clone.Metadata = cloneAnyMap(source.Metadata)
	if source.App != nil {
		appCopy := *source.App
		clone.App = &appCopy
	}
	return clone
}

func cloneExecutionRequest(source ExecutionRequest) ExecutionRequest {
	return ExecutionRequest{
		Plugin:     source.Plugin,
		Command:    source.Command,
		Args:       append([]string(nil), source.Args...),
		Env:        cloneStringMap(source.Env),
		WorkingDir: source.WorkingDir,
		Metadata:   cloneAnyMap(source.Metadata),

		MinPluginVersion: source.MinPluginVersion,
	}
}

func cloneResourceDeclarations(source []ResourceDeclaration) []ResourceDeclaration {
	if len(source) == 0 {
		return nil
	}
	clone := make([]ResourceDeclaration, len(source))
	for index, resource := range source {
		clone[index] = ResourceDeclaration{
			Type:       resource.Type,
			Name:       resource.Name,
			ExternalID: resource.ExternalID,
			Metadata:   cloneAnyMap(resource.Metadata),
		}
	}
	return clone
}

func cloneAnyMap(source map[string]any) map[string]any {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[string]any, len(source))
	for key, value := range source {
		clone[key] = cloneAnyValue(value)
	}
	return clone
}

func cloneAnyValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneAnyMap(typed)
	case map[string]string:
		return cloneStringMap(typed)
	case []any:
		clone := make([]any, len(typed))
		for index, item := range typed {
			clone[index] = cloneAnyValue(item)
		}
		return clone
	case []string:
		return append([]string(nil), typed...)
	default:
		return value
	}
}

func cloneStringMap(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	clone := make(map[string]string, len(source))
	for key, value := range source {
		clone[key] = value
	}
	return clone
}

func fileStepArgs(action *TemplateFileAction, evalCtx EvaluationContext) []string {
	args := make([]string, 0, 3)
	if source := interpolateString(action.Source, evalCtx); source != "" {
		args = append(args, "--source="+source)
	}
	if destination := interpolateString(action.Destination, evalCtx); destination != "" {
		args = append(args, "--destination="+destination)
	}
	if content := interpolateString(action.Content, evalCtx); content != "" {
		args = append(args, "--content="+content)
	}
	return args
}

type settingsAppResolver struct {
	resolve func(string) (*types.AppConfig, error)
}

func NewAppResolver(resolve func(string) (*types.AppConfig, error)) AppResolver {
	return settingsAppResolver{resolve: resolve}
}

func (r settingsAppResolver) ResolveTemplateApp(ref string) (*types.AppConfig, error) {
	return r.resolve(ref)
}

func (tm *TemplateManager) GetTemplateSpecByIDOrPath(idOrPath string) (*TemplateSpec, error) {
	if isTemplatePath(idOrPath) {
		return tm.LoadTemplateSpecFile(idOrPath)
	}
	return tm.GetTemplateSpec(idOrPath)
}

func isTemplatePath(value string) bool {
	if strings.ContainsRune(value, os.PathSeparator) {
		return true
	}
	return strings.HasSuffix(value, ".yaml") || strings.HasSuffix(value, ".yml")
}
