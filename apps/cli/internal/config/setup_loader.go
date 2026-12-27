package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	devexpaths "github.com/jameswlane/devex/packages/plugin-sdk/paths"

	"gopkg.in/yaml.v3"

	shipconfig "github.com/jameswlane/devex/apps/cli/config"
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
	// Try multiple locations for the default config
	searchPaths := []string{
		"config/setup.yaml",                        // Relative to working directory
		"./config/setup.yaml",                      // Explicit relative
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

	// Validate each step
	stepIDs := make(map[string]bool)
	for i, step := range config.Steps {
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

		if step.ShowIf != nil {
			if err := validateCondition(step.ShowIf); err != nil {
				return fmt.Errorf("step %s: show_if: %w", step.ID, err)
			}
		}

		// Validate step type
		if err := l.validateStepType(&step); err != nil {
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
	}

	return nil
}

// validateStepType validates step-specific configuration
func (l *SetupConfigLoader) validateStepType(step *types.SetupStep) error {
	switch step.Type {
	case types.StepTypeQuestion:
		if step.Question == nil {
			return fmt.Errorf("question configuration is required for question type")
		}
		return l.validateQuestion(step.Question)
	case types.StepTypeInfo:
		if step.Info == nil {
			return fmt.Errorf("info configuration is required for info type")
		}
		return l.validateInfo(step.Info)
	case types.StepTypeAction:
		if step.Action == nil {
			return fmt.Errorf("action configuration is required for action type")
		}
		return l.validateAction(step.Action)
	default:
		return fmt.Errorf("invalid step type: %s", step.Type)
	}
}

// validateQuestion validates question configuration
func (l *SetupConfigLoader) validateQuestion(q *types.Question) error {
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

	for i, opt := range q.Options {
		if opt.ShowIf != nil {
			if err := validateCondition(opt.ShowIf); err != nil {
				return fmt.Errorf("question.options[%d].show_if: %w", i, err)
			}
		}
	}

	return nil
}

// validateCondition rejects conditions the evaluator would treat as always
// true (empty ones), only partly check (several forms in one condition), or
// fail on at runtime (variable conditions with a missing or unknown operator).
func validateCondition(cond *types.Condition) error {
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
			if err := validateCondition(child); err != nil {
				return fmt.Errorf("and[%d]: %w", i, err)
			}
		}
	case cond.Or != nil:
		if len(cond.Or) == 0 {
			return fmt.Errorf("or: condition is empty")
		}
		for i, child := range cond.Or {
			if err := validateCondition(child); err != nil {
				return fmt.Errorf("or[%d]: %w", i, err)
			}
		}
	case cond.Not != nil:
		if err := validateCondition(cond.Not); err != nil {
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
		if cond.Operator == "" {
			return fmt.Errorf("operator is required: supported operators are %s", supportedConditionOperators())
		}
		if !slices.Contains(types.ConditionOperators, cond.Operator) {
			return fmt.Errorf("unsupported operator %q: supported operators are %s", cond.Operator, supportedConditionOperators())
		}
	}

	return nil
}

func supportedConditionOperators() string {
	names := make([]string, len(types.ConditionOperators))
	for i, op := range types.ConditionOperators {
		names[i] = string(op)
	}
	return strings.Join(names, ", ")
}

// validateInfo validates info configuration
func (l *SetupConfigLoader) validateInfo(info *types.InfoContent) error {
	if info.Message == "" {
		return fmt.Errorf("info.message is required")
	}
	return nil
}

// validateAction validates action configuration
func (l *SetupConfigLoader) validateAction(action *types.StepAction) error {
	// Validate action type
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

	if action.Type == types.ActionTypePlugin {
		if name, _ := action.Params["plugin_name"].(string); name == "" {
			return fmt.Errorf("plugin action requires params.plugin_name")
		}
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

// saveToCache saves configuration to cache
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

	// Write config data
	if err := os.WriteFile(cachePath, data, 0644); err != nil {
		return fmt.Errorf("failed to write cache file: %w", err)
	}

	// Write metadata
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
	if err := os.WriteFile(metaPath, metaData, 0644); err != nil {
		return fmt.Errorf("failed to write metadata file: %w", err)
	}

	return nil
}
