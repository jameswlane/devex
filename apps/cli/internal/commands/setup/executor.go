package setup

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/rivo/uniseg"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

type trailVisit struct {
	stepIndex int
	skipped   bool
	answers   map[string]interface{}
}

// SetupExecutor executes a dynamic setup workflow
type SetupExecutor struct {
	config        *types.SetupConfig
	state         *types.SetupState
	settings      config.CrossPlatformSettings
	repo          types.Repository
	platform      platform.DetectionResult
	conditionEval *ConditionEvaluator
	optionsLoader *OptionsLoader
	startErr      error // why the first step to show couldn't be determined
	trail         []trailVisit
	remembered    map[int]interface{}
}

// NewSetupExecutor creates a new setup executor
func NewSetupExecutor(
	cfg *types.SetupConfig,
	settings config.CrossPlatformSettings,
	repo types.Repository,
	detectedPlatform platform.DetectionResult,
) *SetupExecutor {
	state := &types.SetupState{
		CurrentStep:  0,
		Answers:      make(map[string]interface{}),
		SystemInfo:   buildSystemInfo(detectedPlatform),
		InstallState: make(map[string]interface{}),
		Errors:       []types.StepError{},
	}

	executor := &SetupExecutor{
		config:     cfg,
		state:      state,
		settings:   settings,
		repo:       repo,
		platform:   detectedPlatform,
		remembered: make(map[int]interface{}),
	}

	// Initialize helper components
	executor.conditionEval = NewConditionEvaluator(state, detectedPlatform)
	executor.optionsLoader = NewOptionsLoader(settings, detectedPlatform)

	if first, _, err := executor.findShownForward(0); err != nil {
		executor.startErr = err
	} else {
		state.CurrentStep = first
		if first < len(cfg.Steps) {
			executor.trail = []trailVisit{{stepIndex: first}}
		}
	}

	return executor
}

// GetCurrentStep returns the current step
func (e *SetupExecutor) GetCurrentStep() *types.SetupStep {
	if e.state.CurrentStep >= len(e.config.Steps) {
		return nil
	}
	return &e.config.Steps[e.state.CurrentStep]
}

// GetState returns the current state
func (e *SetupExecutor) GetState() *types.SetupState {
	return e.state
}

// NextStep advances to the next step to show, or past the last one. On an
// error the current step stays.
func (e *SetupExecutor) NextStep() error {
	next, skipped, err := e.nextStepTarget()
	if err != nil {
		return err
	}
	for _, stepIdx := range skipped {
		e.trail = append(e.trail, trailVisit{stepIndex: stepIdx, skipped: true})
	}
	if next < len(e.config.Steps) {
		e.trail = append(e.trail, trailVisit{stepIndex: next})
	}
	e.state.CurrentStep = next
	e.rebuildAnswers()
	return nil
}

// PrevStep goes back to the previous step to show. On an error the current
// step stays.
func (e *SetupExecutor) PrevStep() error {
	prev, rewound, err := e.prevStepTarget()
	if err != nil {
		return err
	}
	e.trail = rewound
	e.state.CurrentStep = prev
	e.rebuildAnswers()
	return nil
}

// nextStepIndex finds the step NextStep moves to without mutating state.
func (e *SetupExecutor) nextStepIndex() (int, error) {
	next, _, err := e.nextStepTarget()
	return next, err
}

// nextStepTarget finds the step NextStep moves to along with any steps skipped
// because their show_if was false. It has no side effects.
func (e *SetupExecutor) nextStepTarget() (int, []int, error) {
	currentStep := e.GetCurrentStep()
	if currentStep == nil {
		return 0, nil, fmt.Errorf("already at final step")
	}

	target := currentStep.Navigation.NextStep
	if target == "" {
		for _, rule := range currentStep.Navigation.NextStepIf {
			matches, err := e.evaluateSimpleCondition(rule.Condition)
			if err != nil {
				return 0, nil, fmt.Errorf("next_step_if %q: %w", rule.Condition, err)
			}
			if matches {
				target = rule.Step
				break
			}
		}
	}

	if target == "" {
		return e.findShownForward(e.state.CurrentStep + 1)
	}
	next, err := e.stepIndex(target)
	if err != nil {
		return 0, nil, err
	}
	return e.findShownForward(next)
}

// hiddenSteps returns the given steps whose show_if is now false or can't be
// evaluated, so their answers no longer count. gone lists other steps whose
// answers don't count. The steps can depend on each other in any file
// order, so it evaluates them together until the result settles.
func (e *SetupExecutor) hiddenSteps(steps, gone []int) []int {
	var hidden []int
	for round := 0; ; round++ {
		var next []int
		for _, index := range steps {
			// A step's own answer counts: only the other steps can hide it.
			others := slices.DeleteFunc(slices.Clone(hidden), func(i int) bool { return i == index })
			show, err := e.showIf(index, slices.Concat(gone, others))
			// Without a cycle, the result settles within one round per step.
			// After that, steps only get hidden, so that a cycle ends too.
			if err != nil || !show || (round > len(steps) && slices.Contains(hidden, index)) {
				next = append(next, index)
			}
		}
		if slices.Equal(next, hidden) {
			return hidden
		}
		hidden = next
	}
}

// showIf evaluates a step's show_if without the answers of the gone steps.
func (e *SetupExecutor) showIf(index int, gone []int) (bool, error) {
	step := &e.config.Steps[index]
	if q := step.Question; q != nil && q.OptionsSource != nil && q.OptionsSource.Transform == "get_theme_names" && len(q.Options) == 0 && len(e.optionsLoader.getThemeOptions()) == 0 {
		return false, nil
	}
	if step.ShowIf == nil {
		return true, nil
	}
	show, err := NewConditionEvaluator(&types.SetupState{
		Answers:    deriveAnswersFromTrail(e.trail, gone),
		SystemInfo: e.state.SystemInfo,
	}, e.platform).Evaluate(step.ShowIf)
	if err != nil {
		return false, fmt.Errorf("step %q: failed to evaluate condition: %w", step.Title, err)
	}
	return show, nil
}

// earlierAnswers returns the steps with a show_if that still have an answer from
// before the wizard last looped back, wherever they are in the file.
func (e *SetupExecutor) earlierAnswers() []int {
	lastVisit := make(map[int]int, len(e.trail))
	loopStart := 0
	var path []int // steps shown so far, without those inside a finished loop
	for i, visit := range e.trail {
		lastVisit[visit.stepIndex] = i
		if visit.skipped {
			continue
		}
		if at := slices.Index(path, visit.stepIndex); at >= 0 {
			loopStart = i
			path = path[:at]
		}
		path = append(path, visit.stepIndex)
	}
	var earlier []int
	for index := range e.config.Steps {
		if e.config.Steps[index].ShowIf == nil {
			continue
		}
		if at, visited := lastVisit[index]; visited && at < loopStart && len(e.trail[at].answers) > 0 {
			earlier = append(earlier, index)
		}
	}
	return earlier
}

// prevStepIndex finds the step PrevStep moves to without mutating state.
func (e *SetupExecutor) prevStepIndex() (int, error) {
	prev, _, err := e.prevStepTarget()
	return prev, err
}

// prevStepTarget returns the step PrevStep moves to and its rewound trail.
// It has no side effects.
func (e *SetupExecutor) prevStepTarget() (int, []trailVisit, error) {
	currentStep := e.GetCurrentStep()
	if currentStep == nil {
		return 0, nil, fmt.Errorf("no current step")
	}
	if !currentStep.Navigation.AllowBack {
		return 0, nil, fmt.Errorf("cannot go back from this step")
	}

	if target := currentStep.Navigation.PrevStep; target != "" {
		idx, err := e.stepIndex(target)
		if err != nil {
			return 0, nil, err
		}
		for candidate := idx; candidate >= 0; candidate-- {
			rewound := e.rewindTrail(candidate)
			step := &e.config.Steps[candidate]
			if step.ShowIf == nil {
				return candidate, rewound, nil
			}
			eval := NewConditionEvaluator(&types.SetupState{
				Answers:    deriveAnswersFromTrail(rewound, nil),
				SystemInfo: e.state.SystemInfo,
			}, e.platform)
			show, err := eval.Evaluate(step.ShowIf)
			if err != nil {
				return 0, nil, fmt.Errorf("step %q: failed to evaluate condition: %w", step.Title, err)
			}
			if show {
				return candidate, rewound, nil
			}
		}
		return 0, nil, fmt.Errorf("already at first step")
	}

	for i := len(e.trail) - 2; i >= 0; i-- {
		if !e.trail[i].skipped {
			rewound := append([]trailVisit(nil), e.trail[:i+1]...)
			rewound[i].answers = nil
			return e.trail[i].stepIndex, rewound, nil
		}
	}
	return 0, nil, fmt.Errorf("already at first step")
}

// rewindTrail builds the trail for moving back to stepIdx without mutating
// e.trail. For a visited step it cuts at the last visit and clears its answers;
// for an unvisited step it keeps the contiguous prefix before the first visit
// at or after stepIdx.
func (e *SetupExecutor) rewindTrail(stepIdx int) []trailVisit {
	if trailIdx := e.lastVisitedTrailIndex(stepIdx); trailIdx >= 0 {
		rewound := append([]trailVisit(nil), e.trail[:trailIdx+1]...)
		rewound[trailIdx].answers = nil
		return rewound
	}
	cut := len(e.trail)
	for i, visit := range e.trail {
		if visit.stepIndex >= stepIdx {
			cut = i
			break
		}
	}
	rewound := make([]trailVisit, cut, cut+1)
	copy(rewound, e.trail[:cut])
	return append(rewound, trailVisit{stepIndex: stepIdx})
}

func (e *SetupExecutor) lastVisitedTrailIndex(stepIdx int) int {
	for i := len(e.trail) - 2; i >= 0; i-- {
		if !e.trail[i].skipped && e.trail[i].stepIndex == stepIdx {
			return i
		}
	}
	return -1
}

// findShownForward walks forward from index and returns the first step whose
// show_if is true (or len(Steps)), along with the steps whose answers no longer
// count: those it skipped, and those answered in an earlier round that are hidden
// now. It has no side effects.
func (e *SetupExecutor) findShownForward(index int) (int, []int, error) {
	earlier := e.earlierAnswers()
	var skipped []int
	for ; index < len(e.config.Steps); index++ {
		// Showing a step again removes its earlier answer, and so does skipping it.
		gone := append(slices.Clone(skipped), index)
		gone = append(gone, e.hiddenSteps(earlier, gone)...)
		show, err := e.showIf(index, gone)
		if err != nil {
			return 0, nil, err
		}
		if show {
			return index, slices.DeleteFunc(gone, func(i int) bool { return i == index }), nil
		}
		skipped = append(skipped, index)
	}
	return index, append(skipped, e.hiddenSteps(earlier, skipped)...), nil
}

// stepIndex finds a step by ID
func (e *SetupExecutor) stepIndex(stepID string) (int, error) {
	for i := range e.config.Steps {
		if e.config.Steps[i].ID == stepID {
			return i, nil
		}
	}
	return 0, fmt.Errorf("step not found: %s", stepID)
}

// SetAnswer sets an answer for a question variable on the current step visit.
func (e *SetupExecutor) SetAnswer(variable string, value interface{}) {
	if len(e.trail) == 0 || e.IsComplete() {
		e.state.Answers[variable] = value
		return
	}
	cur := &e.trail[len(e.trail)-1]
	if cur.answers == nil {
		cur.answers = make(map[string]interface{})
	}
	cur.answers[variable] = value
	if step := e.GetCurrentStep(); step != nil && step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Variable == variable {
		e.remembered[e.state.CurrentStep] = value
	}
	e.rebuildAnswers()
}

// GetAnswer gets an answer for a question variable
func (e *SetupExecutor) GetAnswer(variable string) (interface{}, bool) {
	value, ok := e.state.Answers[variable]
	return value, ok
}

// RememberedAnswer returns the last confirmed answer for the current step,
// used only to offer it again in the UI.
func (e *SetupExecutor) RememberedAnswer() (interface{}, bool) {
	value, ok := e.remembered[e.state.CurrentStep]
	return value, ok
}

func (e *SetupExecutor) rebuildAnswers() {
	e.state.Answers = deriveAnswersFromTrail(e.trail, nil)
}

func deriveAnswersFromTrail(trail []trailVisit, extraSkipped []int) map[string]interface{} {
	lastVisit := make(map[int]int, len(trail))
	for i, visit := range trail {
		lastVisit[visit.stepIndex] = i
	}
	for _, stepIdx := range extraSkipped {
		lastVisit[stepIdx] = -1
	}

	answers := make(map[string]interface{})
	for i, visit := range trail {
		if visit.skipped || lastVisit[visit.stepIndex] != i {
			continue
		}
		for k, v := range visit.answers {
			answers[k] = v
		}
	}
	return answers
}

// RecordStepError records a step's failure once, in the order steps first failed.
func (e *SetupExecutor) RecordStepError(step *types.SetupStep, err error) {
	err = fmt.Errorf("step %q failed: %w", step.Title, err)
	for i := range e.state.Errors {
		if e.state.Errors[i].StepID == step.ID {
			e.state.Errors[i].Err = err
			return
		}
	}
	e.state.Errors = append(e.state.Errors, types.StepError{StepID: step.ID, Err: err})
}

// ClearStepError drops any recorded failure for stepID.
func (e *SetupExecutor) ClearStepError(stepID string) {
	for i := range e.state.Errors {
		if e.state.Errors[i].StepID == stepID {
			e.state.Errors = append(e.state.Errors[:i], e.state.Errors[i+1:]...)
			return
		}
	}
}

// LoadOptions loads options for a question
func (e *SetupExecutor) LoadOptions(question *types.Question) ([]types.QuestionOption, error) {
	// If static options are provided, use them
	if len(question.Options) > 0 {
		filtered, err := e.filterOptions(question.Options)
		if err != nil {
			return nil, err
		}
		return markQuestionDefaults(question, filtered), nil
	}

	// If options source is provided, load dynamically
	if question.OptionsSource != nil {
		options, err := e.optionsLoader.Load(question.OptionsSource)
		if err != nil {
			return nil, err
		}
		return markQuestionDefaults(question, options), nil
	}

	return []types.QuestionOption{}, nil
}

// markQuestionDefaults marks the options a question's `default` names, by
// value or label: one name, or a list of them for a multiselect question.
func markQuestionDefaults(question *types.Question, options []types.QuestionOption) []types.QuestionOption {
	var names []string
	switch value := question.Default.(type) {
	case string:
		names = []string{value}
	case []string:
		names = value
	case []interface{}:
		for _, item := range value {
			if name, ok := item.(string); ok {
				names = append(names, name)
			}
		}
	}
	if len(names) == 0 {
		return options
	}
	marked := make([]types.QuestionOption, len(options))
	for i, option := range options {
		for _, name := range names {
			if strings.EqualFold(strings.TrimSpace(name), option.Value) || strings.EqualFold(strings.TrimSpace(name), option.Label) {
				option.Default = true
			}
		}
		marked[i] = option
	}
	return marked
}

// filterOptions filters options based on ShowIf conditions
func (e *SetupExecutor) filterOptions(options []types.QuestionOption) ([]types.QuestionOption, error) {
	filtered := make([]types.QuestionOption, 0, len(options))
	for _, opt := range options {
		if opt.ShowIf != nil {
			shouldShow, err := e.conditionEval.Evaluate(opt.ShowIf)
			if err != nil {
				return nil, fmt.Errorf("option %q: failed to evaluate condition: %w", opt.Label, err)
			}
			if !shouldShow {
				continue
			}
		}
		filtered = append(filtered, opt)
	}
	return filtered, nil
}

// InterpolateString interpolates variables in a string using Go templates
func (e *SetupExecutor) InterpolateString(text string) (string, error) {
	tmpl, err := config.ParseSetupMessage(text)
	if err != nil {
		return text, fmt.Errorf("failed to parse template: %w", err)
	}

	// Prepare data for template
	data := make(map[string]interface{})
	for k, v := range e.state.SystemInfo {
		data[k] = v
	}
	// An answer wins over system info of the same name, as in conditions.
	for k, v := range e.state.Answers {
		data[k] = v
	}
	errMessages := make([]string, 0, len(e.state.Errors))
	for _, stepErr := range e.state.Errors {
		errMessages = append(errMessages, stepErr.Err.Error())
	}
	data["has_errors"] = len(errMessages) > 0
	data["errors"] = errMessages

	// Execute template
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return text, fmt.Errorf("failed to interpolate: %w", err)
	}

	return buf.String(), nil
}

// ValidateAnswer validates an answer against the question's validation rules
func (e *SetupExecutor) ValidateAnswer(question *types.Question, answer interface{}) error {
	if question.Validation == nil {
		return nil
	}

	val := question.Validation
	selection, isSelection := answer.([]string) // a multiselect answer

	// Check required
	if val.Required && (answer == nil || answer == "" || (isSelection && len(selection) == 0)) {
		if val.Message != "" {
			return fmt.Errorf("%s", val.Message)
		}
		return fmt.Errorf("this field is required")
	}

	// Skip further validation if answer is empty and not required. An empty
	// selection still has to reach min.
	if answer == nil || answer == "" {
		return nil
	}

	// String-based validations
	if str, ok := answer.(string); ok {
		length := uniseg.GraphemeClusterCount(str)
		// Check min length
		if val.Min != nil && length < *val.Min {
			if val.Message != "" {
				return fmt.Errorf("%s", val.Message)
			}
			return fmt.Errorf("minimum length is %d characters", *val.Min)
		}

		// Check max length
		if val.Max != nil && length > *val.Max {
			if val.Message != "" {
				return fmt.Errorf("%s", val.Message)
			}
			return fmt.Errorf("maximum length is %d characters", *val.Max)
		}

		// Check pattern
		if val.Pattern != "" {
			matched, err := regexp.MatchString(val.Pattern, str)
			if err != nil {
				return fmt.Errorf("invalid regex pattern: %w", err)
			}
			if !matched {
				if val.Message != "" {
					return fmt.Errorf("%s", val.Message)
				}
				return fmt.Errorf("value does not match required pattern")
			}
		}
	}

	// Selection-based validations (for multi-select)
	if isSelection {
		// Check min selections
		if val.Min != nil && len(selection) < *val.Min {
			if val.Message != "" {
				return fmt.Errorf("%s", val.Message)
			}
			return fmt.Errorf("select at least %d option(s)", *val.Min)
		}

		// Check max selections
		if val.Max != nil && len(selection) > *val.Max {
			if val.Message != "" {
				return fmt.Errorf("%s", val.Message)
			}
			return fmt.Errorf("select at most %d option(s)", *val.Max)
		}
	}

	return nil
}

// evaluateSimpleCondition evaluates a simple condition string (for NextStepIf):
// "variable=value" tests like show_if's equals, "variable" like exists.
func (e *SetupExecutor) evaluateSimpleCondition(conditionStr string) (bool, error) {
	variable, value, hasValue := strings.Cut(conditionStr, "=")
	condition := &types.Condition{Variable: strings.TrimSpace(variable), Operator: types.OperatorExists}
	if hasValue {
		condition.Operator = types.OperatorEquals
		condition.Value = strings.TrimSpace(value)
	}
	test, err := config.CompileCondition(condition)
	if err != nil {
		return false, err
	}
	return test(e.GetAnswer(condition.Variable))
}

// buildSystemInfo creates the system info map from platform detection
func buildSystemInfo(platform platform.DetectionResult) map[string]interface{} {
	hasDesktop := hasDesktopEnvironment(platform)

	return map[string]interface{}{
		"os":           platform.OS,
		"distribution": platform.Distribution,
		"desktop":      platform.DesktopEnv,
		"architecture": platform.Architecture,
		"has_desktop":  hasDesktop,
	}
}

// IsComplete returns true if all steps have been completed
func (e *SetupExecutor) IsComplete() bool {
	return e.state.CurrentStep >= len(e.config.Steps)
}

// GetProgress returns the current progress as a percentage
func (e *SetupExecutor) GetProgress() float64 {
	if len(e.config.Steps) == 0 {
		return 100.0
	}
	return float64(e.state.CurrentStep) / float64(len(e.config.Steps)) * 100.0
}
