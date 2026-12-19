package providers

import (
	"fmt"
	"regexp"
)

// ItemFromOperand builds a catalog item from the provider's declarative
// operand rules (#1036), for a provider whose plugin cannot run on this
// machine. The first rule whose pattern matches the whole operand wins; ok is
// false when no rule matches, and the caller keeps its plain item.
func (p Provider) ItemFromOperand(operand string) (item map[string]any, ok bool, err error) {
	for _, rule := range p.OperandRules {
		pattern, err := regexp.Compile(`^(?:` + rule.Match + `)$`)
		if err != nil {
			return nil, false, fmt.Errorf("%s item_from_operand: invalid match %q: %w", p.Name, rule.Match, err)
		}
		match := pattern.FindStringSubmatchIndex(operand)
		if match == nil {
			continue
		}
		if len(rule.Item) == 0 {
			return nil, false, fmt.Errorf("%s item_from_operand: rule %q has no item", p.Name, rule.Match)
		}
		expanded, _ := expandOperand(rule.Item, pattern, operand, match).(map[string]any)
		return expanded, true, nil
	}
	return nil, false, nil
}

// expandOperand copies value, expanding $n group references in every string.
func expandOperand(value any, pattern *regexp.Regexp, operand string, match []int) any {
	switch v := value.(type) {
	case string:
		return string(pattern.ExpandString(nil, v, operand, match))
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, inner := range v {
			out[key] = expandOperand(inner, pattern, operand, match)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, inner := range v {
			out[i] = expandOperand(inner, pattern, operand, match)
		}
		return out
	default:
		return v
	}
}
