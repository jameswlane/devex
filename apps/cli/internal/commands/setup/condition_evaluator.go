package setup

import (
	"regexp"
	"strings"

	"github.com/jameswlane/devex/apps/cli/internal/config"
	"github.com/jameswlane/devex/apps/cli/internal/platform"
	"github.com/jameswlane/devex/apps/cli/internal/types"
)

// ConditionEvaluator evaluates conditional expressions
type ConditionEvaluator struct {
	state    *types.SetupState
	platform platform.DetectionResult
}

// NewConditionEvaluator creates a new condition evaluator
func NewConditionEvaluator(state *types.SetupState, platform platform.DetectionResult) *ConditionEvaluator {
	return &ConditionEvaluator{
		state:    state,
		platform: platform,
	}
}

// Evaluate evaluates a condition and returns true if it matches
func (ce *ConditionEvaluator) Evaluate(condition *types.Condition) (bool, error) {
	// Handle logical operators first
	if condition.And != nil {
		return ce.evaluateAnd(condition.And)
	}
	if condition.Or != nil {
		return ce.evaluateOr(condition.Or)
	}
	if condition.Not != nil {
		result, err := ce.Evaluate(condition.Not)
		return !result, err
	}

	// Handle system conditions
	if condition.System != nil {
		return ce.evaluateSystemCondition(condition.System), nil
	}

	// Handle variable conditions
	if condition.Variable != "" {
		return ce.evaluateVariableCondition(condition)
	}

	// No valid condition specified
	return true, nil
}

// evaluateAnd evaluates AND conditions
func (ce *ConditionEvaluator) evaluateAnd(conditions []*types.Condition) (bool, error) {
	for _, cond := range conditions {
		result, err := ce.Evaluate(cond)
		if err != nil {
			return false, err
		}
		if !result {
			return false, nil
		}
	}
	return true, nil
}

// evaluateOr evaluates OR conditions
func (ce *ConditionEvaluator) evaluateOr(conditions []*types.Condition) (bool, error) {
	for _, cond := range conditions {
		result, err := ce.Evaluate(cond)
		if err != nil {
			return false, err
		}
		if result {
			return true, nil
		}
	}
	return false, nil
}

// evaluateSystemCondition evaluates system-level conditions
func (ce *ConditionEvaluator) evaluateSystemCondition(sys *types.SystemCondition) bool {
	// Check OS
	if sys.OS != "" && !ce.matchString(ce.platform.OS, sys.OS) {
		return false
	}

	// Check distribution
	if sys.Distribution != "" && !ce.matchString(ce.platform.Distribution, sys.Distribution) {
		return false
	}

	// Check desktop environment
	if sys.Desktop != "" && !ce.matchString(ce.platform.DesktopEnv, sys.Desktop) {
		return false
	}

	// Check architecture
	if sys.Architecture != "" && !ce.matchString(ce.platform.Architecture, sys.Architecture) {
		return false
	}

	// Check has desktop
	if sys.HasDesktop != nil {
		hasDesktop := ce.platform.DesktopEnv != "none" &&
			ce.platform.DesktopEnv != "unknown" &&
			ce.platform.DesktopEnv != ""
		if hasDesktop != *sys.HasDesktop {
			return false
		}
	}

	return true
}

// evaluateVariableCondition evaluates variable-based conditions
func (ce *ConditionEvaluator) evaluateVariableCondition(condition *types.Condition) (bool, error) {
	test, err := config.CompileCondition(condition)
	if err != nil {
		return false, err
	}

	// Check in answers first, then system info.
	varValue, exists := ce.state.Answers[condition.Variable]
	if !exists {
		varValue, exists = ce.state.SystemInfo[condition.Variable]
	}

	return test(varValue, exists)
}

// matchString checks if a string matches a pattern (supports wildcards)
func (ce *ConditionEvaluator) matchString(value, pattern string) bool {
	// Exact match
	if value == pattern {
		return true
	}

	// Wildcard match
	if strings.Contains(pattern, "*") {
		// Convert glob pattern to regex
		regexPattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), "\\*", ".*") + "$"
		matched, err := regexp.MatchString(regexPattern, value)
		return err == nil && matched
	}

	return false
}
