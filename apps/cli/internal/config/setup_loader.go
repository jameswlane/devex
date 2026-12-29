package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"
	"text/template/parse"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"gopkg.in/yaml.v3"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
	"github.com/jameswlane/devex/apps/cli/internal/bootstrap"
	"github.com/jameswlane/devex/apps/cli/internal/homeowner"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// SetupConfigLoader handles loading and validation of setup configurations
type SetupConfigLoader struct {
	configPath string
}

// NewSetupConfigLoader creates a new setup config loader
func NewSetupConfigLoader(configPath string) *SetupConfigLoader {
	return &SetupConfigLoader{
		configPath: configPath,
	}
}

// Load loads the setup configuration from the specified path or defaults
func (l *SetupConfigLoader) Load() (*types.SetupConfig, error) {
	var data []byte
	var err error
	var isJSON bool

	// Load configuration based on path
	if l.configPath != "" {
		// Check if it's a URL
		if isURL(l.configPath) {
			return l.loadFromURL(l.configPath)
		}
		// Load from custom local path
		data, err = l.loadFromFile(l.configPath)
		if err != nil {
			return nil, fmt.Errorf("failed to load custom config: %w", err)
		}
		// Detect JSON from file extension
		isJSON = strings.HasSuffix(strings.ToLower(l.configPath), ".json")
	} else {
		// Load default embedded configuration
		data, err = l.loadDefaultConfig()
		if err != nil {
			return nil, fmt.Errorf("failed to load default config: %w", err)
		}
	}

	return l.parse(data, isJSON)
}

// jsonStringLiteral matches a JSON string literal so escapes yaml.v3 rejects
// (\/ and UTF-16 surrogate pairs like \ud83d\ude00) can be rewritten in place
// via json.Unmarshal/json.Marshal. JSON strings cannot contain raw newlines,
// so line numbers in YAML decode errors stay accurate.
var jsonStringLiteral = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)

func normalizeJSONForYAML(data []byte) []byte {
	return jsonStringLiteral.ReplaceAllFunc(data, func(match []byte) []byte {
		var s string
		if err := json.Unmarshal(match, &s); err != nil {
			return match
		}
		out, err := json.Marshal(s)
		if err != nil {
			return match
		}
		return out
	})
}

// parse decodes, validates and completes a setup configuration.
func (l *SetupConfigLoader) parse(data []byte, isJSON bool) (*types.SetupConfig, error) {
	format := "YAML"
	if isJSON {
		format = "JSON"
		var raw any
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("failed to parse setup config (JSON): %w", err)
		}
		data = normalizeJSONForYAML(data)
	}

	var config types.SetupConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&config); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("failed to parse setup config (%s): %w", format, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) && (err != nil || extra != nil) {
		return nil, fmt.Errorf("failed to parse setup config (%s): only one document is allowed; remove what follows the \"---\" line", format)
	}

	// Validate configuration
	if err := l.Validate(&config); err != nil {
		return nil, fmt.Errorf("invalid setup config: %w", err)
	}
	if err := checkNullShowIf(data); err != nil {
		return nil, fmt.Errorf("invalid setup config: %w", err)
	}

	// Set defaults for any missing values
	l.setDefaults(&config)

	return &config, nil
}

// checkNullShowIf rejects a show_if, or a key inside one, with nothing under
// it. Both decode as if the key weren't there, so Validate can't see them.
func checkNullShowIf(data []byte) error {
	var raw struct {
		Steps []struct {
			ID       string    `yaml:"id"`
			ShowIf   yaml.Node `yaml:"show_if"`
			Question struct {
				Options []struct {
					ShowIf yaml.Node `yaml:"show_if"`
				} `yaml:"options"`
			} `yaml:"question"`
		} `yaml:"steps"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return err
	}
	for _, step := range raw.Steps {
		if err := rejectNull("show_if", &step.ShowIf); err != nil {
			return fmt.Errorf("step %s: %w", step.ID, err)
		}
		for i, opt := range step.Question.Options {
			if err := rejectNull(fmt.Sprintf("question.options[%d].show_if", i), &opt.ShowIf); err != nil {
				return fmt.Errorf("step %s: %w", step.ID, err)
			}
		}
	}
	return nil
}

func rejectNull(path string, node *yaml.Node) error {
	if node.Tag == "!!null" {
		return fmt.Errorf("%s (line %d) is empty", path, node.Line)
	}
	switch node.Kind {
	case yaml.SequenceNode:
		for i, item := range node.Content {
			if err := rejectNull(fmt.Sprintf("%s[%d]", path, i), item); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			if key == "value" { // compared with an answer, so anything goes
				continue
			}
			if err := rejectNull(path+"."+key, node.Content[i+1]); err != nil {
				return err
			}
		}
	}
	return nil
}

// loadFromFile loads configuration from a file path
func (l *SetupConfigLoader) loadFromFile(path string) ([]byte, error) {
	// Expand home directory if needed
	if len(path) > 0 && path[0] == '~' {
		home, err := devexHomeDir()
		if err != nil {
			return nil, fmt.Errorf("failed to get home directory: %w", err)
		}
		path = filepath.Join(home, path[1:])
	}

	// Read file
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	return data, nil
}

// loadDefaultConfig loads the default configuration from standard locations
func (l *SetupConfigLoader) loadDefaultConfig() ([]byte, error) {
	// Try standard locations for the default config (never relative to cwd).
	searchPaths := []string{
		"/usr/local/share/devex/config/setup.yaml", // System installation
		"/usr/share/devex/config/setup.yaml",       // Alternative system location
	}

	// Add user home directory path
	if home, err := devexHomeDir(); err == nil {
		dirs := devexpaths.ForHome(home)
		searchPaths = append(searchPaths, filepath.Join(dirs.Config, "config", "setup.yaml"))
		searchPaths = append(searchPaths, filepath.Join(dirs.Defaults(), "setup.yaml"))
	}

	// Try each path
	for _, path := range searchPaths {
		if data, err := os.ReadFile(path); err == nil {
			return data, nil
		}
	}

	// Without an installed copy, use the flow shipped in the binary.
	return shipconfig.SetupYAML, nil
}

// LoadDefaultSetupConfig loads the flow plain `devex setup` follows: the
// user's setup.yaml in the DevEx configuration directory when there is one,
// otherwise the flow shipped in the binary.
func LoadDefaultSetupConfig() (*types.SetupConfig, error) {
	loader := NewSetupConfigLoader("")
	if home, err := devexHomeDir(); err == nil {
		paths := devexpaths.ForHome(home)
		path := filepath.Join(paths.Config, "config", "setup.yaml")
		if data, err := os.ReadFile(path); err == nil {
			config, err := loader.parse(data, false)
			if err != nil {
				return nil, fmt.Errorf("invalid setup flow %s: %w", path, err)
			}
			return config, nil
		}
	}
	return loader.parse(shipconfig.SetupYAML, false)
}

// AnswerTest compares an answer with a condition's value. answered is false when the question has no answer.
type AnswerTest func(answer any, answered bool) (bool, error)

// conditionOperators is the only list of show_if operators. compile checks the
// condition's value and returns the test the wizard runs.
var conditionOperators = []struct {
	name    types.ConditionOperator
	compile func(value any) (AnswerTest, error)
}{
	{types.OperatorEquals, func(value any) (AnswerTest, error) {
		return ifAnswered(false, func(answer any) bool { return equalValues(answer, value) }), nil
	}},
	{types.OperatorNotEquals, func(value any) (AnswerTest, error) {
		return ifAnswered(true, func(answer any) bool { return !equalValues(answer, value) }), nil
	}},
	{types.OperatorContains, func(value any) (AnswerTest, error) {
		return ifAnswered(false, func(answer any) bool { return containsValue(answer, value) }), nil
	}},
	{types.OperatorNotContains, func(value any) (AnswerTest, error) {
		return ifAnswered(true, func(answer any) bool { return !containsValue(answer, value) }), nil
	}},
	{types.OperatorExists, func(any) (AnswerTest, error) {
		return ifAnswered(false, hasValue), nil
	}},
	{types.OperatorNotExists, func(any) (AnswerTest, error) {
		return ifAnswered(true, func(answer any) bool { return !hasValue(answer) }), nil
	}},
	{types.OperatorGreaterThan, func(value any) (AnswerTest, error) {
		return compileNumericCondition(value, func(answer, limit float64) bool { return answer > limit })
	}},
	{types.OperatorLessThan, func(value any) (AnswerTest, error) {
		return compileNumericCondition(value, func(answer, limit float64) bool { return answer < limit })
	}},
	{types.OperatorMatches, func(value any) (AnswerTest, error) {
		re, err := compilePattern(value)
		if err != nil {
			return nil, err
		}
		return ifAnswered(false, func(answer any) bool { return matchesPattern(answer, re) }), nil
	}},
	{types.OperatorNotMatches, func(value any) (AnswerTest, error) {
		re, err := compilePattern(value)
		if err != nil {
			return nil, err
		}
		return ifAnswered(true, func(answer any) bool { return !matchesPattern(answer, re) }), nil
	}},
}

// ifAnswered runs test on an answer, or returns unanswered when there is none.
func ifAnswered(unanswered bool, test func(answer any) bool) AnswerTest {
	return func(answer any, answered bool) (bool, error) {
		if !answered {
			return unanswered, nil
		}
		return test(answer), nil
	}
}

// CompileCondition returns the test for a variable condition. Loading compiles
// every condition and the wizard runs the same test, so the two can't disagree.
func CompileCondition(cond *types.Condition) (AnswerTest, error) {
	if cond == nil {
		return nil, fmt.Errorf("condition is empty")
	}
	if cond.Operator == "" {
		return nil, fmt.Errorf("operator is required: supported operators are %s", supportedConditionOperators())
	}
	for _, op := range conditionOperators {
		if op.name == cond.Operator {
			return op.compile(cond.Value)
		}
	}
	return nil, fmt.Errorf("unsupported operator %q: supported operators are %s", cond.Operator, supportedConditionOperators())
}

// ParseSetupMessage parses a setup info message template with the shared helper functions.
func ParseSetupMessage(text string) (*template.Template, error) {
	tmpl, err := template.New("interpolate").Funcs(template.FuncMap{
		"join": strings.Join,
	}).Parse(text)
	if err != nil {
		return nil, err
	}
	// Parse accepts a call to a template that nothing defines; only running it fails.
	for _, defined := range tmpl.Templates() {
		if err := checkTemplateCalls(tmpl, defined.Root); err != nil {
			return nil, err
		}
	}
	return tmpl, nil
}

func checkTemplateCalls(tmpl *template.Template, list *parse.ListNode) error {
	if list == nil {
		return nil
	}
	for _, node := range list.Nodes {
		var branch parse.BranchNode
		switch n := node.(type) {
		case *parse.TemplateNode:
			if tmpl.Lookup(n.Name) == nil {
				return fmt.Errorf("template %q is not defined", n.Name)
			}
			continue
		case *parse.IfNode:
			branch = n.BranchNode
		case *parse.RangeNode:
			branch = n.BranchNode
		case *parse.WithNode:
			branch = n.BranchNode
		default:
			continue
		}
		if err := errors.Join(checkTemplateCalls(tmpl, branch.List), checkTemplateCalls(tmpl, branch.ElseList)); err != nil {
			return err
		}
	}
	return nil
}

func supportedConditionOperators() string {
	names := make([]string, len(conditionOperators))
	for i, op := range conditionOperators {
		names[i] = string(op.name)
	}
	return strings.Join(names, ", ")
}

// hasValue reports whether an answer was given: a missing answer, an empty
// string and a selection with nothing picked are all no value.
func hasValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []string:
		return len(v) > 0
	case []interface{}:
		return len(v) > 0
	}
	return true
}

// listItems returns the items of a list as text: a multiselect answer is a
// []string, a list in the flow file a []interface{}. Any other value is a list
// of one, and isList is false.
func listItems(value any) (items []string, isList bool) {
	switch v := value.(type) {
	case []string:
		return v, true
	case []interface{}:
		items = make([]string, len(v))
		for i, item := range v {
			items[i] = fmt.Sprint(item)
		}
		return items, true
	}
	return []string{fmt.Sprint(value)}, false
}

// equalValues compares an answer with a condition's value. A multiselect answer
// equals the options it picked, in any order.
func equalValues(answer, value any) bool {
	picked, isList := listItems(answer)
	if !isList {
		return fmt.Sprint(answer) == fmt.Sprint(value)
	}
	want, _ := listItems(value)
	return slices.Equal(slices.Sorted(slices.Values(picked)), slices.Sorted(slices.Values(want)))
}

// containsValue looks for whole options in a multiselect answer, all of them
// when value is a list, and for a substring in any other answer.
func containsValue(answer, value any) bool {
	picked, isList := listItems(answer)
	if !isList {
		return strings.Contains(fmt.Sprint(answer), fmt.Sprint(value))
	}
	want, _ := listItems(value)
	for _, option := range want {
		if !slices.Contains(picked, option) {
			return false
		}
	}
	return true
}

// matchesPattern tests each option of a multiselect answer on its own; one match is enough.
func matchesPattern(answer any, re *regexp.Regexp) bool {
	items, _ := listItems(answer)
	return slices.ContainsFunc(items, re.MatchString)
}

func compilePattern(value any) (*regexp.Regexp, error) {
	switch value.(type) {
	case nil:
		return nil, fmt.Errorf("value is required: write a regular expression")
	case map[string]any, map[any]any:
		return nil, fmt.Errorf("value must be a regular expression, not a mapping")
	}
	// YAML reads an unquoted [0-9] as a list, which prints as [0-9] again.
	pattern := fmt.Sprint(value)
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid regex pattern %q: %w", pattern, err)
	}
	return re, nil
}

func compileNumericCondition(value any, compare func(answer, limit float64) bool) (AnswerTest, error) {
	if value == nil {
		return nil, fmt.Errorf("value is required: write a number")
	}
	limit, ok := toFloat(value)
	if text, isText := value.(string); isText {
		// toFloat reads the leading number of an answer such as "16 GB". A
		// limit in the file must be a number and nothing else.
		parsed, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		limit, ok = parsed, err == nil
	}
	if !ok || math.IsNaN(limit) || math.IsInf(limit, 0) {
		return nil, fmt.Errorf("value must be a number, got %#v", value)
	}
	return func(answer any, answered bool) (bool, error) {
		if !answered {
			return false, nil
		}
		number, ok := toFloat(answer)
		if !ok {
			return false, fmt.Errorf("answer %q is not a number", fmt.Sprint(answer))
		}
		return compare(number, limit), nil
	}, nil
}

func toFloat(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint64:
		return float64(v), true
	case string:
		var f float64
		_, err := fmt.Sscanf(v, "%f", &f)
		return f, err == nil
	}
	return 0, false
}

var (
	systemConditionVariables = map[string]bool{
		"os":           true,
		"distribution": true,
		"desktop":      true,
		"architecture": true,
		"has_desktop":  true,
	}
	supportedConfigTransforms  = []string{"get_language_names", "get_theme_names", "filter_by_platform", "load_directory"}
	supportedSystemOptionTypes = []string{"shells", "desktop_environments"}
	installActionParams        = []string{"install_languages", "install_databases", "install_desktop_apps"}
	configureActionParams      = []string{"configure_shell", "configure_git"}
	executeActionParams        = []string{"command"}
	pluginActionParams         = []string{"plugin_name", "command", "config_mapping"}
)

// Validate validates the setup configuration
func (l *SetupConfigLoader) Validate(config *types.SetupConfig) error {
	// Validate metadata
	if config.Metadata.Name == "" {
		return fmt.Errorf("metadata.name is required")
	}
	if config.Metadata.Version == "" {
		return fmt.Errorf("metadata.version is required")
	}

	// Validate steps
	if len(config.Steps) == 0 {
		return fmt.Errorf("at least one step is required")
	}

	// Collect step IDs and question variable definitions first so cross-step
	// checks (navigation targets, variable types, action references) see the full flow.
	stepIDs := make(map[string]bool, len(config.Steps))
	questionsByVar := make(map[string][]*types.Question)
	for i := range config.Steps {
		step := &config.Steps[i]
		if step.ID == "" {
			return fmt.Errorf("step %d: id is required", i)
		}
		if stepIDs[step.ID] {
			return fmt.Errorf("step %d: duplicate step ID '%s'", i, step.ID)
		}
		stepIDs[step.ID] = true

		if step.Title == "" {
			return fmt.Errorf("step %s: title is required", step.ID)
		}
		if step.Type == types.StepTypeQuestion && step.Question != nil && step.Question.Variable != "" {
			questionsByVar[step.Question.Variable] = append(questionsByVar[step.Question.Variable], step.Question)
		}
	}

	for i := range config.Steps {
		step := &config.Steps[i]
		if step.ShowIf != nil {
			if err := validateCondition(step.ShowIf, questionsByVar); err != nil {
				return fmt.Errorf("step %s: show_if: %w", step.ID, err)
			}
		}

		if err := l.validateStepType(step, questionsByVar); err != nil {
			return fmt.Errorf("step %s: %w", step.ID, err)
		}
	}

	// Validate step navigation references
	for _, step := range config.Steps {
		if step.Navigation.NextStep != "" && !stepIDs[step.Navigation.NextStep] {
			return fmt.Errorf("step %s: next_step '%s' does not exist", step.ID, step.Navigation.NextStep)
		}
		if step.Navigation.PrevStep != "" && !stepIDs[step.Navigation.PrevStep] {
			return fmt.Errorf("step %s: prev_step '%s' does not exist", step.ID, step.Navigation.PrevStep)
		}
		for _, rule := range step.Navigation.NextStepIf {
			if !stepIDs[rule.Step] {
				return fmt.Errorf("step %s: next_step_if '%s': step '%s' does not exist", step.ID, rule.Condition, rule.Step)
			}
		}
	}

	return nil
}

// validateStepType validates step-specific configuration
func (l *SetupConfigLoader) validateStepType(step *types.SetupStep, questionsByVar map[string][]*types.Question) error {
	switch step.Type {
	case types.StepTypeQuestion:
		if step.Question == nil {
			return fmt.Errorf("question configuration is required for question type")
		}
		return l.validateQuestion(step.Question, questionsByVar)
	case types.StepTypeInfo:
		if step.Info == nil {
			return fmt.Errorf("info configuration is required for info type")
		}
		return l.validateInfo(step.Info)
	case types.StepTypeAction:
		if step.Action == nil {
			return fmt.Errorf("action configuration is required for action type")
		}
		return l.validateAction(step.Action, questionsByVar)
	default:
		return fmt.Errorf("invalid step type: %s", step.Type)
	}
}

// validateQuestion validates question configuration
func (l *SetupConfigLoader) validateQuestion(q *types.Question, questionsByVar map[string][]*types.Question) error {
	if q.Variable == "" {
		return fmt.Errorf("question.variable is required")
	}
	if q.Prompt == "" {
		return fmt.Errorf("question.prompt is required")
	}

	// Validate question type
	switch q.Type {
	case types.QuestionTypeText:
		// Text questions don't need options
	case types.QuestionTypeSelect, types.QuestionTypeMultiSelect:
		// Select questions need either options or options_source
		if len(q.Options) == 0 && q.OptionsSource == nil {
			return fmt.Errorf("select/multiselect questions require options or options_source")
		}
	case types.QuestionTypeBool:
		// Bool questions don't need options
	default:
		return fmt.Errorf("invalid question type: %s", q.Type)
	}

	// The wizard loads the options of every question, whatever its type.
	if len(q.Options) == 0 && q.OptionsSource != nil {
		if err := validateOptionsSource(q.OptionsSource); err != nil {
			return err
		}
	}

	if q.Validation != nil {
		if q.Validation.Pattern != "" {
			if _, err := regexp.Compile(q.Validation.Pattern); err != nil {
				return fmt.Errorf("question.validation.pattern: invalid regex pattern %q: %w", q.Validation.Pattern, err)
			}
		}
		if q.Validation.Min != nil && q.Validation.Max != nil && *q.Validation.Min > *q.Validation.Max {
			return fmt.Errorf("question.validation: min (%d) must not be greater than max (%d)", *q.Validation.Min, *q.Validation.Max)
		}
		if q.Validation.Max != nil && *q.Validation.Max < 1 {
			return fmt.Errorf("question.validation: max (%d) must be at least 1", *q.Validation.Max)
		}
	}

	for i, opt := range q.Options {
		if opt.ShowIf != nil {
			if err := validateCondition(opt.ShowIf, questionsByVar); err != nil {
				return fmt.Errorf("question.options[%d].show_if: %w", i, err)
			}
		}
	}

	return nil
}

func validateOptionsSource(src *types.OptionsSource) error {
	switch src.Type {
	case types.SourceTypeStatic, types.SourceTypePlugin:
		return fmt.Errorf("question.options_source.type %q provides no options; supported types are config, system", src.Type)
	case types.SourceTypeConfig:
		if !slices.Contains(supportedConfigTransforms, src.Transform) {
			return fmt.Errorf("question.options_source.transform %q is not supported; supported transforms are %s", src.Transform, strings.Join(supportedConfigTransforms, ", "))
		}
		if src.Transform == "load_directory" && strings.TrimSpace(src.Path) == "" {
			return fmt.Errorf("question.options_source.path is required for transform \"load_directory\"")
		}
		return nil
	case types.SourceTypeSystem:
		if !slices.Contains(supportedSystemOptionTypes, src.SystemType) {
			return fmt.Errorf("question.options_source.system_type %q is not supported; supported system_types are %s", src.SystemType, strings.Join(supportedSystemOptionTypes, ", "))
		}
		return nil
	default:
		return fmt.Errorf("unsupported question.options_source.type %q: supported types are config, system", src.Type)
	}
}

// variableCanBeNumeric reports whether some answer to the variable could be a
// number. A variable nothing sets is never compared.
func variableCanBeNumeric(name string, questionsByVar map[string][]*types.Question) bool {
	qs := questionsByVar[name]
	if len(qs) == 0 {
		return !systemConditionVariables[name]
	}
	for _, q := range qs {
		switch q.Type {
		case types.QuestionTypeText:
			return true
		case types.QuestionTypeSelect:
			if q.OptionsSource != nil && len(q.Options) == 0 {
				return true
			}
			for _, opt := range q.Options {
				if _, ok := toFloat(opt.Value); ok {
					return true
				}
			}
		}
	}
	return false
}

// validateCondition rejects conditions the evaluator would treat as always
// true (empty ones), only partly check (several forms in one condition), or
// fail on at runtime (missing/unknown operator, bad pattern/number, or numeric
// comparison on a variable that can never hold a number).
func validateCondition(cond *types.Condition, questionsByVar map[string][]*types.Question) error {
	if cond == nil {
		return fmt.Errorf("condition is empty")
	}

	var forms []string
	if cond.And != nil {
		forms = append(forms, "and")
	}
	if cond.Or != nil {
		forms = append(forms, "or")
	}
	if cond.Not != nil {
		forms = append(forms, "not")
	}
	if cond.System != nil {
		forms = append(forms, "system")
	}
	if cond.Variable != "" || cond.Operator != "" || cond.Value != nil {
		forms = append(forms, "variable")
	}

	if len(forms) == 0 {
		return fmt.Errorf("condition is empty")
	}
	if len(forms) > 1 {
		return fmt.Errorf("condition combines multiple forms (%s); nest them under 'and'", strings.Join(forms, ", "))
	}

	switch {
	case cond.And != nil:
		if len(cond.And) == 0 {
			return fmt.Errorf("and: condition is empty")
		}
		for i, child := range cond.And {
			if err := validateCondition(child, questionsByVar); err != nil {
				return fmt.Errorf("and[%d]: %w", i, err)
			}
		}
	case cond.Or != nil:
		if len(cond.Or) == 0 {
			return fmt.Errorf("or: condition is empty")
		}
		for i, child := range cond.Or {
			if err := validateCondition(child, questionsByVar); err != nil {
				return fmt.Errorf("or[%d]: %w", i, err)
			}
		}
	case cond.Not != nil:
		if err := validateCondition(cond.Not, questionsByVar); err != nil {
			return fmt.Errorf("not: %w", err)
		}
	case cond.System != nil:
		if *cond.System == (types.SystemCondition{}) {
			return fmt.Errorf("system: condition is empty")
		}
	default:
		if cond.Variable == "" {
			return fmt.Errorf("variable is required")
		}
		if _, err := CompileCondition(cond); err != nil {
			return err
		}
		if (cond.Operator == types.OperatorGreaterThan || cond.Operator == types.OperatorLessThan) &&
			!variableCanBeNumeric(cond.Variable, questionsByVar) {
			return fmt.Errorf("variable %q cannot be a number for %s comparison", cond.Variable, cond.Operator)
		}
	}

	return nil
}

// validateInfo validates info configuration
func (l *SetupConfigLoader) validateInfo(info *types.InfoContent) error {
	if info.Message == "" {
		return fmt.Errorf("info.message is required")
	}
	if _, err := ParseSetupMessage(info.Message); err != nil {
		return fmt.Errorf("info.message: invalid template: %w", err)
	}
	return nil
}

// validateAction validates action configuration
func (l *SetupConfigLoader) validateAction(action *types.StepAction, questionsByVar map[string][]*types.Question) error {
	switch action.Type {
	case types.ActionTypeInstall, types.ActionTypeConfigure, types.ActionTypeExecute, types.ActionTypePlugin:
		// Valid action types
	default:
		return fmt.Errorf("invalid action type: %s", action.Type)
	}

	switch action.OnError {
	case "", types.ErrorBehaviorStop, types.ErrorBehaviorContinue:
		// Valid error behaviors
	default:
		return fmt.Errorf("unsupported on_error %q: supported values are %q and %q", action.OnError, types.ErrorBehaviorStop, types.ErrorBehaviorContinue)
	}

	switch action.Type {
	case types.ActionTypeInstall:
		return validateInstallActionParams(action.Params, questionsByVar)
	case types.ActionTypeConfigure:
		return validateConfigureActionParams(action.Params, questionsByVar)
	case types.ActionTypeExecute:
		return validateExecuteActionParams(action.Params)
	case types.ActionTypePlugin:
		return validatePluginActionParams(action.Params, questionsByVar)
	}

	return nil
}

func rejectUnknownParams(params map[string]any, allowed []string) error {
	for _, name := range slices.Sorted(maps.Keys(params)) {
		if !slices.Contains(allowed, name) {
			return fmt.Errorf("unsupported param %q: supported params are %s", name, strings.Join(allowed, ", "))
		}
	}
	return nil
}

// onlyParam returns the one param an action takes out of allowed.
func onlyParam(params map[string]any, allowed []string) (string, error) {
	if err := rejectUnknownParams(params, allowed); err != nil {
		return "", err
	}
	if len(params) != 1 {
		return "", fmt.Errorf("action requires exactly one of the params %s", strings.Join(allowed, ", "))
	}
	for name := range params {
		return name, nil
	}
	return "", nil
}

// checkAnswerReference checks a param that is a "{{.variable}}" reference: a
// question must set the variable, with one of the given types. Other text passes.
func checkAnswerReference(param, value string, questionsByVar map[string][]*types.Question, allowed ...types.QuestionType) error {
	if !strings.Contains(value, "{{") {
		return nil
	}
	if !strings.HasPrefix(value, "{{.") || !strings.HasSuffix(value, "}}") {
		return fmt.Errorf("params.%s: invalid reference %q; write {{.variable}}", param, value)
	}
	variable := strings.TrimSpace(value[3 : len(value)-2])
	questions := questionsByVar[variable]
	if len(questions) == 0 {
		return fmt.Errorf("params.%s: no question sets the variable %q", param, variable)
	}
	for _, question := range questions {
		if !slices.Contains(allowed, question.Type) {
			return fmt.Errorf("params.%s: can't use the answer to a %s question (%q)", param, question.Type, variable)
		}
	}
	return nil
}

func validateInstallActionParams(params map[string]any, questionsByVar map[string][]*types.Question) error {
	param, err := onlyParam(params, installActionParams)
	if err != nil {
		return err
	}
	switch value := params[param].(type) {
	case string:
		return checkAnswerReference(param, value, questionsByVar, types.QuestionTypeText, types.QuestionTypeSelect, types.QuestionTypeMultiSelect)
	case []any:
		for i, item := range value {
			name, ok := item.(string)
			if !ok {
				return fmt.Errorf("params.%s[%d] must be a string", param, i)
			}
			if strings.Contains(name, "{{") {
				return fmt.Errorf("params.%s[%d]: a reference can't be part of a list; write %s: \"{{.variable}}\"", param, i, param)
			}
		}
		return nil
	default:
		return fmt.Errorf("params.%s must be a string or a list of strings", param)
	}
}

func validateConfigureActionParams(params map[string]any, questionsByVar map[string][]*types.Question) error {
	param, err := onlyParam(params, configureActionParams)
	if err != nil {
		return err
	}
	if param == "configure_git" {
		if _, ok := params[param].(bool); !ok {
			return fmt.Errorf("params.configure_git must be true or false")
		}
		return nil
	}
	shell, ok := params[param].(string)
	if !ok {
		return fmt.Errorf("params.configure_shell must be a string")
	}
	return checkAnswerReference(param, shell, questionsByVar, types.QuestionTypeText, types.QuestionTypeSelect)
}

func validateExecuteActionParams(params map[string]any) error {
	if err := rejectUnknownParams(params, executeActionParams); err != nil {
		return err
	}
	if command, _ := params["command"].(string); command == "" {
		return fmt.Errorf("execute action requires params.command")
	}
	return nil
}

func validatePluginActionParams(params map[string]any, questionsByVar map[string][]*types.Question) error {
	if err := rejectUnknownParams(params, pluginActionParams); err != nil {
		return err
	}
	if name, _ := params["plugin_name"].(string); name == "" {
		return fmt.Errorf("plugin action requires params.plugin_name")
	} else if err := bootstrap.ValidatePluginName(name); err != nil {
		return fmt.Errorf("params.plugin_name: %w", err)
	}
	if value, set := params["command"]; set {
		if command, _ := value.(string); command == "" {
			return fmt.Errorf("params.command must be a plugin command")
		}
	}
	value, set := params["config_mapping"]
	if !set {
		return nil
	}
	switch mapping := value.(type) {
	case string:
		if len(questionsByVar[mapping]) == 0 {
			return fmt.Errorf("params.config_mapping: no question sets the variable %q", mapping)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(mapping)) {
			// The plugin gets its settings as JSON, which has no infinity or NaN.
			if _, err := json.Marshal(mapping[key]); err != nil {
				return fmt.Errorf("params.config_mapping.%s: %w", key, err)
			}
			// References have no dot here. Any other value is sent as it is.
			text, _ := mapping[key].(string)
			if !strings.HasPrefix(text, "{{") || !strings.HasSuffix(text, "}}") {
				continue
			}
			variable := strings.TrimSpace(text[2 : len(text)-2])
			if len(questionsByVar[variable]) == 0 {
				return fmt.Errorf("params.config_mapping.%s: no question sets the variable %q; write {{variable}}, without a dot", key, variable)
			}
		}
	default:
		return fmt.Errorf("params.config_mapping must be a variable name or a mapping")
	}
	return nil
}

// setDefaults sets default values for missing configuration
func (l *SetupConfigLoader) setDefaults(config *types.SetupConfig) {
	// Set default timeouts if not specified
	if config.Timeouts.PluginInstall == 0 {
		config.Timeouts.PluginInstall = 5 * time.Minute
	}
	if config.Timeouts.PluginVerify == 0 {
		config.Timeouts.PluginVerify = 30 * time.Second
	}
	if config.Timeouts.PluginDownload == 0 {
		config.Timeouts.PluginDownload = 2 * time.Minute
	}
	if config.Timeouts.NetworkOperation == 0 {
		config.Timeouts.NetworkOperation = 30 * time.Second
	}

	// Set default navigation for steps
	// Note: For sequential steps without explicit next/prev, the executor handles flow automatically
	// This section is reserved for future navigation default settings if needed
	_ = config.Steps // Use config.Steps to prevent unused variable warning

	// Set default info style
	for i := range config.Steps {
		step := &config.Steps[i]
		if step.Type == types.StepTypeInfo && step.Info != nil {
			if step.Info.Style == "" {
				step.Info.Style = types.InfoStyleInfo
			}
		}
	}

	// Set default error behavior for actions
	for i := range config.Steps {
		step := &config.Steps[i]
		if step.Type == types.StepTypeAction && step.Action != nil {
			if step.Action.OnError == "" {
				step.Action.OnError = types.ErrorBehaviorStop
			}
		}
	}
}

// LoadSetupConfig is a convenience function to load setup configuration
func LoadSetupConfig(configPath string) (*types.SetupConfig, error) {
	loader := NewSetupConfigLoader(configPath)
	return loader.Load()
}

// ValidateSetupConfig validates a setup configuration without loading
func ValidateSetupConfig(config *types.SetupConfig) error {
	loader := NewSetupConfigLoader("")
	return loader.Validate(config)
}

// isURL checks if a string is a URL
func isURL(path string) bool {
	return strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://")
}

// loadFromURL loads configuration from a remote URL with caching
func (l *SetupConfigLoader) loadFromURL(url string) (*types.SetupConfig, error) {
	// Check cache first
	if data, isJSON, valid := l.loadFromCache(url); valid {
		if config, err := l.parse(data, isJSON); err == nil {
			return config, nil
		}
	}

	// Download from URL
	client := &http.Client{
		Timeout: 30 * time.Second,
	}

	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("failed to load remote config: failed to download config: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("failed to load remote config: failed to download config: HTTP %d", resp.StatusCode)
	}

	// Read response body
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to load remote config: failed to read config: %w", err)
	}

	// Detect format from content-type header or URL
	contentType := resp.Header.Get("Content-Type")
	var isJSON bool
	switch {
	case strings.Contains(contentType, "application/json"):
		isJSON = true
	case strings.Contains(contentType, "text/yaml"), strings.Contains(contentType, "application/yaml"):
		isJSON = false
	default:
		// Fallback to URL extension
		isJSON = strings.HasSuffix(strings.ToLower(url), ".json")
	}

	config, err := l.parse(data, isJSON)
	if err != nil {
		return nil, err
	}

	// Save to cache (ignore errors - cache failure shouldn't block usage)
	_ = l.saveToCache(url, data, isJSON)

	return config, nil
}

// getCacheDir returns the cache directory for setup configs
func (l *SetupConfigLoader) getCacheDir() (string, error) {
	home, err := devexHomeDir()
	if err != nil {
		return "", fmt.Errorf("failed to get home directory: %w", err)
	}
	return filepath.Join(devexpaths.ForHome(home).Cache, "setup"), nil
}

// getCachePath returns the cache file path for a URL
func (l *SetupConfigLoader) getCachePath(url string) (string, error) {
	cacheDir, err := l.getCacheDir()
	if err != nil {
		return "", err
	}

	// Create a hash of the URL for the cache filename
	hash := sha256.Sum256([]byte(url))
	hashStr := hex.EncodeToString(hash[:])

	return filepath.Join(cacheDir, hashStr), nil
}

// loadFromCache loads configuration from cache if valid
func (l *SetupConfigLoader) loadFromCache(url string) ([]byte, bool, bool) {
	cachePath, err := l.getCachePath(url)
	if err != nil {
		return nil, false, false
	}

	// Check if cache file exists
	info, err := os.Stat(cachePath)
	if err != nil {
		return nil, false, false
	}

	// Check if cache is still valid (24 hours)
	cacheDuration := 24 * time.Hour
	if time.Since(info.ModTime()) > cacheDuration {
		return nil, false, false
	}

	// Read cache file
	data, err := os.ReadFile(cachePath)
	if err != nil {
		return nil, false, false
	}

	// Read metadata file to determine format
	metaPath := cachePath + ".meta"
	metaData, err := os.ReadFile(metaPath)
	if err != nil {
		// Default to YAML if no metadata
		return data, false, true
	}

	var meta struct {
		IsJSON bool `json:"is_json"`
	}
	if err := json.Unmarshal(metaData, &meta); err != nil {
		return data, false, true
	}

	return data, meta.IsJSON, true
}

// saveToCache saves configuration to cache atomically, writing metadata first
// and the flow file last so an interrupted first save is a cache miss.
func (l *SetupConfigLoader) saveToCache(url string, data []byte, isJSON bool) error {
	cacheDir, err := l.getCacheDir()
	if err != nil {
		return err
	}

	// Create cache directory if it doesn't exist
	if err := homeowner.MkdirAll(cacheDir, 0755); err != nil {
		return fmt.Errorf("failed to create cache directory: %w", err)
	}

	cachePath, err := l.getCachePath(url)
	if err != nil {
		return err
	}

	// Write metadata first so an interrupted save leaves no cached flow.
	meta := struct {
		IsJSON bool      `json:"is_json"`
		URL    string    `json:"url"`
		Cached time.Time `json:"cached"`
	}{
		IsJSON: isJSON,
		URL:    url,
		Cached: time.Now(),
	}

	metaData, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("failed to marshal metadata: %w", err)
	}

	metaPath := cachePath + ".meta"
	if err := writeFileAtomic(metaPath, metaData); err != nil {
		return fmt.Errorf("failed to write metadata file: %w", err)
	}

	// Write config data last.
	if err := writeFileAtomic(cachePath, data); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	return nil
}

// writeFileAtomic replaces path in one step, so a reader never sees half a file.
// Only the user can read it, because a flow may hold private settings.
func writeFileAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".setup-cache-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // finds nothing after the rename

	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
